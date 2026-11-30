package core

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

// recordSnapshot stores a driver snapshot and makes it the sandbox's boot source.
func (c *Core) recordSnapshot(ctx context.Context, sb *store.Sandbox, ref runtime.SnapshotRef) (*store.Snapshot, error) {
	snaps, _ := c.st.ListSnapshots(ctx, sb.ID)
	gen := int64(1)
	if len(snaps) > 0 {
		gen = snaps[0].Generation + 1
	}
	at := ref.CreatedAt
	if at.IsZero() {
		at = c.now()
	}
	sn := &store.Snapshot{ID: NewID("snap"), Ref: ref.ID, SandboxID: sb.ID, OrgID: sb.OrgID, Kind: ref.Kind, Generation: gen, CreatedAt: at.UTC(), SizeBytes: ref.SizeBytes}
	if sn.Kind == "" {
		sn.Kind = "auto"
	}
	if err := c.st.PutSnapshot(ctx, sn); err != nil {
		return nil, err
	}
	_, err := c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		cur.SourceSnapshot = ref.ID
		t := sn.CreatedAt
		cur.SnapshotCompletedAt = &t
		return nil
	})
	sb.SourceSnapshot = ref.ID
	return sn, err
}

func SnapshotView(sn *store.Snapshot) api.Snapshot {
	t := sn.CreatedAt
	size := sn.SizeBytes
	return api.Snapshot{ID: sn.ID, SandboxID: sn.SandboxID, Status: "completed", Kind: sn.Kind, Generation: sn.Generation,
		CreatedAt: sn.CreatedAt, CompletedAt: &t, SizeBytes: &size, Origin: "captured"}
}

func (c *Core) SandboxSnapshots(ctx context.Context, p *Principal, ref string) ([]api.Snapshot, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSnapshotRead)
	if err != nil {
		return nil, err
	}
	snaps, err := c.st.ListSnapshots(ctx, sb.ID)
	if err != nil {
		return nil, err
	}
	out := []api.Snapshot{}
	for i := range snaps {
		out = append(out, SnapshotView(&snaps[i]))
	}
	return out, nil
}

func (c *Core) LatestSnapshot(ctx context.Context, p *Principal, ref string) (*api.Snapshot, error) {
	l, err := c.SandboxSnapshots(ctx, p, ref)
	if err != nil || len(l) == 0 {
		return nil, err
	}
	return &l[0], nil
}

func (c *Core) OrgSnapshots(ctx context.Context, p *Principal, limit int) ([]api.Snapshot, error) {
	if err := p.Require(ActSnapshotRead); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	snaps, err := c.st.ListOrgSnapshots(ctx, p.OrgID(), limit)
	if err != nil {
		return nil, err
	}
	out := []api.Snapshot{}
	for i := range snaps {
		sb, err := c.st.GetSandbox(ctx, snaps[i].SandboxID)
		if err != nil || c.canSee(p, sb) != nil || p.sandboxInScope(sb) != nil {
			continue
		}
		out = append(out, SnapshotView(&snaps[i]))
	}
	return out, nil
}

// snapshotFor loads a snapshot p can access, with its sandbox.
func (c *Core) snapshotFor(ctx context.Context, p *Principal, id, action string) (*store.Snapshot, *store.Sandbox, error) {
	if err := p.Require(action); err != nil {
		return nil, nil, err
	}
	sn, err := c.st.GetSnapshot(ctx, id)
	if err != nil {
		return nil, nil, NotFound("snapshot")
	}
	sb, err := c.st.GetSandbox(ctx, sn.SandboxID)
	if err != nil {
		return nil, nil, NotFound("snapshot")
	}
	if err := c.canSee(p, sb); err != nil {
		return nil, nil, NotFound("snapshot")
	}
	if err := p.sandboxInScope(sb); err != nil {
		return nil, nil, err
	}
	return sn, sb, nil
}

// DeleteSnapshot queues deletion of one snapshot (not the one the sandbox boots from).
func (c *Core) DeleteSnapshot(ctx context.Context, p *Principal, id string) (*store.Deletion, error) {
	sn, sb, err := c.snapshotFor(ctx, p, id, ActSnapshotWrite)
	if err != nil {
		return nil, err
	}
	if sn.Ref == sb.SourceSnapshot && !sb.State.Live() {
		return nil, Conflict("snapshot_in_use", "this is the snapshot the stopped sandbox resumes from; delete the sandbox instead")
	}
	return c.queueSnapshotDeletion(ctx, sn, "explicit")
}

// DeleteSandboxSnapshots queues deletion of every snapshot of a sandbox except its boot source.
func (c *Core) DeleteSandboxSnapshots(ctx context.Context, p *Principal, ref string) ([]store.Deletion, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSnapshotWrite)
	if err != nil {
		return nil, err
	}
	snaps, err := c.st.ListSnapshots(ctx, sb.ID)
	if err != nil {
		return nil, err
	}
	out := []store.Deletion{}
	for i := range snaps {
		if snaps[i].Ref == sb.SourceSnapshot {
			continue
		}
		d, err := c.queueSnapshotDeletion(ctx, &snaps[i], "explicit")
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, nil
}

func (c *Core) queueSnapshotDeletion(ctx context.Context, sn *store.Snapshot, reason string) (*store.Deletion, error) {
	del := &store.Deletion{OrgID: sn.OrgID, DeletionOperation: api.DeletionOperation{ID: NewID("del"), Kind: "snapshot",
		TargetID: sn.ID, Reason: reason, Status: "pending", Stage: "removing", RequestedAt: c.now()}}
	if err := c.st.PutDeletion(ctx, del); err != nil {
		return nil, err
	}
	c.bg(func(bctx context.Context) { c.runDeletion(bctx, del) })
	return del, nil
}

func (c *Core) deleteSnapshotData(ctx context.Context, id string) error {
	sn, err := c.st.GetSnapshot(ctx, id)
	if err != nil {
		return nil
	}
	sb, err := c.st.GetSandbox(ctx, sn.SandboxID)
	if err == nil {
		c.wakeNode(ctx, sb.Node)
		if d, err := c.driverFor(sb); err == nil {
			if err := d.DeleteSnapshot(ctx, sn.Ref); err != nil && !errors.Is(err, runtime.ErrNotFound) {
				return err
			}
		}
	}
	return c.st.DeleteSnapshot(ctx, id)
}

// SnapshotTree lists files of a snapshot.
func (c *Core) SnapshotTree(ctx context.Context, p *Principal, id, root string, limit int) (*api.SnapshotTree, error) {
	sn, sb, err := c.snapshotFor(ctx, p, id, ActSnapshotRead)
	if err != nil {
		return nil, err
	}
	if root == "" {
		root = "/home/user"
	}
	if limit <= 0 || limit > 10000 {
		limit = 1000
	}
	out := &api.SnapshotTree{Envelope: api.Envelope{OK: true, Type: "snapshot.tree"}, SnapshotID: sn.ID, SandboxID: sb.ID,
		Generation: sn.Generation, Entries: []api.TreeEntry{}}
	d, err := c.driverFor(sb)
	if err != nil {
		return nil, err
	}
	entries, truncated, err := d.SnapshotTree(ctx, sn.Ref, root, limit)
	if errors.Is(err, runtime.ErrUnsupported) {
		return out, nil
	}
	if err != nil {
		return nil, upstreamError(502, "snapshot_read_failed", "reading the snapshot failed", err)
	}
	out.TreeAvailable, out.Truncated, out.Entries = true, truncated, entries
	for _, e := range entries {
		if e.Kind == "file" {
			out.FileCount++
			out.TotalSizeBytes += e.Size
		}
	}
	if out.Entries == nil {
		out.Entries = []api.TreeEntry{}
	}
	return out, nil
}

// SnapshotFile streams a file (or a folder as tar) out of a snapshot.
func (c *Core) SnapshotFile(ctx context.Context, p *Principal, id, path string) (io.ReadCloser, bool, error) {
	sn, sb, err := c.snapshotFor(ctx, p, id, ActSnapshotRead)
	if err != nil {
		return nil, false, err
	}
	if !strings.HasPrefix(path, "/") {
		return nil, false, BadRequest("path must be absolute")
	}
	d, err := c.driverFor(sb)
	if err != nil {
		return nil, false, err
	}
	rc, isTar, err := d.SnapshotRead(ctx, sn.Ref, path)
	if errors.Is(err, runtime.ErrNotFound) {
		return nil, false, NotFound("path " + path)
	}
	if err != nil {
		return nil, false, upstreamError(502, "snapshot_read_failed", "reading the snapshot failed", err)
	}
	return rc, isTar, nil
}

// SnapshotDownload writes a tar.gz of /home/user (or "/" when whole) to w.
func (c *Core) SnapshotDownload(ctx context.Context, p *Principal, id string, whole bool, w io.Writer) error {
	path := "/home/user"
	if whole {
		path = "/"
	}
	rc, isTar, err := c.SnapshotFile(ctx, p, id, path)
	if err != nil {
		return err
	}
	defer rc.Close()
	gz := gzip.NewWriter(w)
	if isTar {
		if _, err := io.Copy(gz, rc); err != nil {
			return err
		}
	} else {
		// A single file: wrap it in a tar.
		b, err := io.ReadAll(rc)
		if err != nil {
			return err
		}
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{Name: strings.TrimPrefix(path, "/"), Mode: 0o644, Size: int64(len(b)), ModTime: time.Now()})
		_, _ = tw.Write(b)
		_ = tw.Close()
	}
	return gz.Close()
}

// RestoreSnapshot starts a new sandbox from an older snapshot.
func (c *Core) RestoreSnapshot(ctx context.Context, p *Principal, id string, wait bool) (*store.Sandbox, error) {
	sn, src, err := c.snapshotFor(ctx, p, id, ActSnapshotRead)
	if err != nil {
		return nil, err
	}
	if err := p.Require(ActSandboxCreate); err != nil {
		return nil, err
	}
	if err := c.checkStart(ctx, p.Org, 1); err != nil {
		return nil, err
	}
	var env *store.Environment
	if src.EnvironmentID != nil {
		env, _ = c.st.GetEnvironment(ctx, *src.EnvironmentID)
	}
	var reqEnv map[string]string
	_ = c.keys.OpenJSON(src.EnvSealed, &reqEnv)
	srcID := src.ID
	sb, err := c.newRecord(ctx, p, newRecordOpts{name: src.Name + "-restore", typ: src.Type, labels: src.Labels, ttl: src.TTLSeconds,
		ttlNull: src.TTLSeconds == nil, env: env, reqEnv: reqEnv, image: src.Image, forkedFrom: &srcID, network: src.NetworkRequest,
		sourceSnapshot: sn.Ref, node: src.Node})
	if err != nil {
		return nil, err
	}
	sb.ConfigGeneration = src.ConfigGeneration
	if err := c.st.CreateSandbox(ctx, sb); err != nil {
		return nil, err
	}
	_ = c.st.RecordStart(ctx, p.OrgID(), c.now())
	c.startBoot(sb, bootFresh, runtime.Source{Snapshot: sn.Ref})
	if wait {
		sb = c.waitBoot(ctx, sb.ID)
	}
	return sb, nil
}

// ---------- saved snapshots ----------

func SavedView(s *store.SavedSnapshot) api.SavedSnapshot {
	return api.SavedSnapshot{Name: s.Name, Status: s.Status, Error: s.Error, SourceSandboxID: s.SourceSandboxID,
		SnapshotID: s.SnapshotID, Type: s.Type, SizeBytes: s.SizeBytes, CreatedAt: s.CreatedAt, SharedFrom: s.SharedFrom}
}

func validSnapshotName(n string) bool {
	if len(n) < 1 || len(n) > 64 || strings.HasPrefix(n, "shc_") {
		return false
	}
	for _, c := range n {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// SaveSnapshot makes a durable named copy of a sandbox's newest snapshot.
func (c *Core) SaveSnapshot(ctx context.Context, p *Principal, req api.SavedSnapshotRequest) (*store.SavedSnapshot, error) {
	if err := p.Require(ActSnapshotWrite); err != nil {
		return nil, err
	}
	if !validSnapshotName(req.Name) {
		return nil, BadRequest("name must be 1-64 chars of letters, digits, '-', '_' or '.'")
	}
	sb, err := c.SandboxFor(ctx, p, req.SandboxID, ActSnapshotWrite)
	if err != nil {
		return nil, err
	}
	pl := c.plan(p.Org)
	saved, _ := c.st.ListSaved(ctx, p.OrgID())
	if pl.SavedSnapshots > 0 && len(saved) >= pl.SavedSnapshots {
		return nil, RateLimited("limit_reached", 0, "saved snapshot allowance reached (%d); delete one first", pl.SavedSnapshots)
	}
	if _, err := c.st.GetSaved(ctx, p.OrgID(), req.Name); err == nil {
		return nil, Conflict("name_taken", "a saved snapshot named %q exists", req.Name)
	}
	sn, err := c.forkSnapshot(ctx, sb)
	if err != nil {
		return nil, err
	}
	sv := &store.SavedSnapshot{ID: NewID("ssn"), OrgID: p.OrgID(), Name: req.Name, Status: "saving", SourceSandboxID: sb.ID,
		SnapshotID: sn.ID, Type: sb.Type, Image: sb.Image, Node: sb.Node, CreatedAt: c.now()}
	if err := c.st.PutSaved(ctx, sv); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, Conflict("name_taken", "a saved snapshot named %q exists", req.Name)
		}
		return nil, err
	}
	d, err := c.driverFor(sb)
	if err != nil {
		return nil, err
	}
	ref := sn.Ref
	bgsv := *sv // the caller keeps sv; the background save updates its own copy
	c.bg(func(bctx context.Context) {
		sv := &bgsv
		r, err := d.SaveSnapshot(bctx, ref, sv.ID)
		if err != nil {
			sv.Status, sv.Error = "failed", err.Error()
		} else {
			sv.Status, sv.Ref, sv.SizeBytes = "ready", r.ID, r.SizeBytes
		}
		if err := c.st.PutSaved(bctx, sv); err != nil {
			c.log.Warn("save snapshot record", "name", sv.Name, "err", err)
		}
	})
	return sv, nil
}

func (c *Core) ListSaved(ctx context.Context, p *Principal) (*api.SavedSnapshotList, error) {
	if err := p.Require(ActSnapshotRead); err != nil {
		return nil, err
	}
	l, err := c.st.ListSaved(ctx, p.OrgID())
	if err != nil {
		return nil, err
	}
	out := &api.SavedSnapshotList{Envelope: api.Envelope{OK: true, Type: "saved_snapshot.list"}, Snapshots: []api.SavedSnapshot{}}
	for i := range l {
		out.Snapshots = append(out.Snapshots, SavedView(&l[i]))
	}
	pl := c.plan(p.Org)
	out.Allowance.Included, out.Allowance.Used = pl.SavedSnapshots, len(l)
	if pl.SavedSnapshots > 0 && len(l) > pl.SavedSnapshots {
		out.Allowance.Extra = len(l) - pl.SavedSnapshots
	}
	return out, nil
}

func (c *Core) GetSaved(ctx context.Context, p *Principal, name string) (*store.SavedSnapshot, error) {
	if err := p.Require(ActSnapshotRead); err != nil {
		return nil, err
	}
	sv, err := c.st.GetSaved(ctx, p.OrgID(), name)
	if err != nil {
		return nil, NotFound("saved snapshot " + name)
	}
	return sv, nil
}

func (c *Core) DeleteSaved(ctx context.Context, p *Principal, name string) error {
	if err := p.Require(ActSnapshotWrite); err != nil {
		return err
	}
	sv, err := c.st.GetSaved(ctx, p.OrgID(), name)
	if err != nil {
		return NotFound("saved snapshot " + name)
	}
	if sv.Ref != "" {
		if n, err := c.sched.Node(sv.Node); err == nil {
			if err := n.Driver().DeleteSnapshot(ctx, sv.Ref); err != nil && !errors.Is(err, runtime.ErrNotFound) {
				return fmt.Errorf("delete saved snapshot: %w", err)
			}
		}
	}
	return c.st.DeleteSaved(ctx, sv.ID)
}

// resolveFrom finds the saved snapshot named by `from`: a name of p's org or a share code.
func (c *Core) resolveFrom(ctx context.Context, p *Principal, from string) (*store.SavedSnapshot, error) {
	if strings.HasPrefix(from, "shc_") {
		sh, err := c.st.GetShareByHash(ctx, HashSecret(from))
		if err != nil || sh.Status != "active" {
			return nil, NotFound("share code")
		}
		sv, err := c.st.GetSavedByID(ctx, sh.SavedID)
		if err != nil {
			return nil, NotFound("share code")
		}
		now := c.now()
		sh.UseCount++
		sh.LastUsedAt = &now
		_ = c.st.PutShare(ctx, sh)
		return sv, nil
	}
	sv, err := c.st.GetSaved(ctx, p.OrgID(), from)
	if err != nil {
		return nil, NotFound("saved snapshot " + from)
	}
	return sv, nil
}

func ShareView(sh *store.Share) api.SnapshotShare {
	return api.SnapshotShare{ID: sh.ID, CodePrefix: sh.CodePrefix, Status: sh.Status, UseCount: sh.UseCount,
		LastUsedAt: sh.LastUsedAt, RevokedAt: sh.RevokedAt, CreatedAt: sh.CreatedAt}
}

// CreateShare makes a share code (returned once) for a saved snapshot.
func (c *Core) CreateShare(ctx context.Context, p *Principal, name string) (*store.Share, string, error) {
	if err := p.Require(ActSnapshotWrite); err != nil {
		return nil, "", err
	}
	sv, err := c.st.GetSaved(ctx, p.OrgID(), name)
	if err != nil {
		return nil, "", NotFound("saved snapshot " + name)
	}
	code := "shc_" + RandomString(32)
	sh := &store.Share{ID: NewID("shr"), SavedID: sv.ID, CodeHash: HashSecret(code), CodePrefix: code[:8], Status: "active", CreatedAt: c.now()}
	return sh, code, c.st.PutShare(ctx, sh)
}

func (c *Core) ListShares(ctx context.Context, p *Principal, name string) ([]api.SnapshotShare, error) {
	sv, err := c.GetSaved(ctx, p, name)
	if err != nil {
		return nil, err
	}
	l, err := c.st.ListShares(ctx, sv.ID)
	if err != nil {
		return nil, err
	}
	out := []api.SnapshotShare{}
	for i := range l {
		out = append(out, ShareView(&l[i]))
	}
	return out, nil
}

func (c *Core) RevokeShare(ctx context.Context, p *Principal, name, shareID string) (*store.Share, error) {
	if err := p.Require(ActSnapshotWrite); err != nil {
		return nil, err
	}
	sv, err := c.st.GetSaved(ctx, p.OrgID(), name)
	if err != nil {
		return nil, NotFound("saved snapshot " + name)
	}
	sh, err := c.st.GetShare(ctx, shareID)
	if err != nil || sh.SavedID != sv.ID {
		return nil, NotFound("share")
	}
	now := c.now()
	sh.Status, sh.RevokedAt = "revoked", &now
	return sh, c.st.PutShare(ctx, sh)
}
