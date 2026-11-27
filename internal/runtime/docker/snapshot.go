package docker

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/internal/runtime"
)

// Snapshot commits the container to ship-snap:<id>-<unixnano>. When the image would get too
// deep (overlayfs limits lower layers), it flattens instead via export | import.
func (d *Driver) Snapshot(ctx context.Context, sandboxID, kind string) (runtime.SnapshotRef, error) {
	c, err := d.inspectContainer(ctx, sandboxID)
	if err != nil {
		return runtime.SnapshotRef{}, err
	}
	if kind == "" {
		kind = "auto"
	}
	now := time.Now()
	ref := fmt.Sprintf("%s:%s-%d", SnapRepo, sandboxID, now.UnixNano())
	labels := map[string]string{
		LabelManaged: "1",
		LabelSandbox: sandboxID,
		LabelKind:    kind,
		LabelCreated: strconv.FormatInt(now.UnixNano(), 10),
	}

	layers, err := d.layerCount(ctx, c.Image)
	if err != nil {
		return runtime.SnapshotRef{}, err
	}
	if layers+1 > d.cfg.FlattenLayers {
		err = d.flatten(ctx, c, ref, labels)
	} else {
		args := []string{"commit"}
		for _, k := range sortedKeys(labels) {
			args = append(args, "--change", "LABEL "+k+"="+labels[k])
		}
		err = d.exec(ctx, append(args, containerName(sandboxID), ref)...)
	}
	if err != nil {
		return runtime.SnapshotRef{}, fmt.Errorf("docker driver: snapshot: %w", err)
	}
	size, _ := d.imageSize(ctx, ref)
	return runtime.SnapshotRef{ID: ref, SandboxID: sandboxID, Kind: kind, CreatedAt: now, SizeBytes: size}, nil
}

func (d *Driver) layerCount(ctx context.Context, image string) (int, error) {
	out, err := d.output(ctx, "image", "inspect", "--format", "{{len .RootFS.Layers}}", image)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

func (d *Driver) imageSize(ctx context.Context, ref string) (int64, error) {
	out, err := d.output(ctx, "image", "inspect", "--format", "{{.Size}}", ref)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(out, 10, 64)
}

// imageConfig is the part of the image config that `docker import --change` must restore.
type imageConfig struct {
	Cmd          []string          `json:"Cmd"`
	Entrypoint   []string          `json:"Entrypoint"`
	Env          []string          `json:"Env"`
	WorkingDir   string            `json:"WorkingDir"`
	User         string            `json:"User"`
	StopSignal   string            `json:"StopSignal"`
	ExposedPorts map[string]any    `json:"ExposedPorts"`
	Labels       map[string]string `json:"Labels"`
}

// flatten writes the container filesystem as a single-layer image. The container is paused
// while it is exported so the copy is consistent.
func (d *Driver) flatten(ctx context.Context, c *containerJSON, ref string, labels map[string]string) error {
	out, err := d.output(ctx, "image", "inspect", "--format", "{{json .Config}}", c.Image)
	if err != nil {
		return err
	}
	var ic imageConfig
	if err := json.Unmarshal([]byte(out), &ic); err != nil {
		return err
	}
	name := containerName(labels[LabelSandbox])
	if c.State.Running && !c.State.Paused {
		if err := d.exec(ctx, "pause", name); err != nil {
			return err
		}
		defer d.exec(context.WithoutCancel(ctx), "unpause", name)
	}
	args := append([]string{"import"}, importChanges(ic, labels)...)
	args = append(args, "-", ref)
	return d.pipe(ctx, []string{"export", name}, args)
}

// importChanges rebuilds the Dockerfile instructions lost by docker export.
func importChanges(ic imageConfig, labels map[string]string) []string {
	var ch []string
	add := func(s string) { ch = append(ch, "--change", s) }
	for _, e := range ic.Env {
		if k, v, ok := strings.Cut(e, "="); ok {
			add("ENV " + k + "=" + strconv.Quote(v))
		}
	}
	if len(ic.Entrypoint) > 0 {
		b, _ := json.Marshal(ic.Entrypoint)
		add("ENTRYPOINT " + string(b))
	}
	if len(ic.Cmd) > 0 {
		b, _ := json.Marshal(ic.Cmd)
		add("CMD " + string(b))
	}
	if ic.WorkingDir != "" {
		add("WORKDIR " + ic.WorkingDir)
	}
	if ic.User != "" {
		add("USER " + ic.User)
	}
	if ic.StopSignal != "" {
		add("STOPSIGNAL " + ic.StopSignal)
	}
	for _, p := range sortedKeys(ic.ExposedPorts) {
		add("EXPOSE " + p)
	}
	merged := map[string]string{}
	for k, v := range ic.Labels {
		merged[k] = v
	}
	for k, v := range labels {
		merged[k] = v
	}
	for _, k := range sortedKeys(merged) {
		add("LABEL " + k + "=" + strconv.Quote(merged[k]))
	}
	return ch
}

// pipe runs `docker from... | docker to...`.
func (d *Driver) pipe(ctx context.Context, from, to []string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	errc := make(chan error, 1)
	go func() {
		err := d.run.Run(ctx, IO{Stdout: pw}, from...)
		pw.CloseWithError(err)
		errc <- err
	}()
	err := d.run.Run(ctx, IO{Stdin: pr, Stdout: io.Discard}, to...)
	pr.CloseWithError(errors.New("reader done"))
	if err != nil {
		cancel()
		<-errc
		return mapErr(err)
	}
	return mapErr(<-errc)
}

// imageRow is one line of `docker images --format '{{json .}}'`.
type imageRow struct {
	Repository string `json:"Repository"`
	Tag        string `json:"Tag"`
	ID         string `json:"ID"`
}

// ListSnapshots lists ship-snap images of the sandbox, newest first.
func (d *Driver) ListSnapshots(ctx context.Context, sandboxID string) ([]runtime.SnapshotRef, error) {
	if err := checkID(sandboxID); err != nil {
		return nil, err
	}
	out, err := d.output(ctx, "images", "--no-trunc",
		"--filter", "label="+LabelSandbox+"="+sandboxID,
		"--filter", "reference="+SnapRepo+":*",
		"--format", "{{json .}}")
	if err != nil {
		return nil, err
	}
	var refs []runtime.SnapshotRef
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		var row imageRow
		if json.Unmarshal(sc.Bytes(), &row) != nil || row.Repository != SnapRepo {
			continue
		}
		ref := SnapRepo + ":" + row.Tag
		info, err := d.snapshotInfo(ctx, ref)
		if err != nil {
			continue // removed concurrently
		}
		if info.SandboxID != sandboxID {
			continue
		}
		refs = append(refs, info)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].CreatedAt.After(refs[j].CreatedAt) })
	return refs, nil
}

// snapshotInfo reads the labels and size of a snapshot image.
func (d *Driver) snapshotInfo(ctx context.Context, ref string) (runtime.SnapshotRef, error) {
	out, err := d.output(ctx, "image", "inspect", "--format", "{{json .Config.Labels}}|{{.Size}}|{{.Created}}", ref)
	if err != nil {
		return runtime.SnapshotRef{}, err
	}
	return parseSnapshotInfo(ref, out)
}

func parseSnapshotInfo(ref, out string) (runtime.SnapshotRef, error) {
	parts := strings.SplitN(out, "|", 3)
	if len(parts) != 3 {
		return runtime.SnapshotRef{}, fmt.Errorf("docker driver: unexpected inspect output %q", out)
	}
	var labels map[string]string
	json.Unmarshal([]byte(parts[0]), &labels)
	size, _ := strconv.ParseInt(parts[1], 10, 64)
	r := runtime.SnapshotRef{ID: ref, SandboxID: labels[LabelSandbox], Kind: labels[LabelKind], SizeBytes: size}
	if ns, err := strconv.ParseInt(labels[LabelCreated], 10, 64); err == nil {
		r.CreatedAt = time.Unix(0, ns)
	} else if t, err := time.Parse(time.RFC3339Nano, parts[2]); err == nil {
		r.CreatedAt = t
	}
	if strings.HasPrefix(ref, SavedRepo+":") {
		r.Kind = "saved"
	}
	return r, nil
}

// DeleteSnapshot removes one snapshot tag. Only ship-snap and ship-saved references are
// accepted, so the driver never deletes unrelated images. Layers still used by another
// tag or container stay.
func (d *Driver) DeleteSnapshot(ctx context.Context, ref string) error {
	if !isShipImage(ref) {
		return fmt.Errorf("%w: snapshot %q", runtime.ErrNotFound, ref)
	}
	return d.exec(ctx, "rmi", "-f", ref)
}

// SaveSnapshot tags ref as ship-saved:<name>. The tag keeps the image alive after
// DeleteDisk removes the sandbox's ship-snap tags.
func (d *Driver) SaveSnapshot(ctx context.Context, ref, name string) (runtime.SnapshotRef, error) {
	if !isShipImage(ref) {
		return runtime.SnapshotRef{}, fmt.Errorf("%w: snapshot %q", runtime.ErrNotFound, ref)
	}
	saved := SavedRepo + ":" + savedTag(name)
	if err := d.exec(ctx, "tag", ref, saved); err != nil {
		return runtime.SnapshotRef{}, err
	}
	info, err := d.snapshotInfo(ctx, saved)
	if err != nil {
		return runtime.SnapshotRef{}, err
	}
	info.CreatedAt = time.Now()
	return info, nil
}

var tagRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
var badTagChar = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// savedTag maps an arbitrary snapshot name to a valid, unique image tag. Valid names are
// used as is; others are sanitized and suffixed with a short hash of the original.
func savedTag(name string) string {
	if tagRe.MatchString(name) {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	h := hex.EncodeToString(sum[:4])
	s := badTagChar.ReplaceAllString(name, "_")
	s = strings.TrimLeft(s, ".-")
	if len(s) > 100 {
		s = s[:100]
	}
	if s == "" {
		return "x-" + h
	}
	return s + "-" + h
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
