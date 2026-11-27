package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"

	"github.com/VishiATChoudhary/ship/internal/runtime"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// tempContainer creates a stopped helper container from a snapshot image so its files can
// be read with `docker cp`. The caller must call the returned cleanup.
func (d *Driver) tempContainer(ctx context.Context, ref string) (string, func(), error) {
	if !isShipImage(ref) {
		return "", nil, fmt.Errorf("%w: snapshot %q", runtime.ErrNotFound, ref)
	}
	var b [6]byte
	rand.Read(b[:])
	name := "ship-tmp-" + hex.EncodeToString(b[:])
	if err := d.exec(ctx, "create", "--name", name, "--pull", "never", "--network", "none",
		"--label", LabelManaged+"=1", "--label", LabelTemp+"=1", ref); err != nil {
		return "", nil, err
	}
	cleanup := func() { d.exec(context.WithoutCancel(ctx), "rm", "-f", name) }
	return name, cleanup, nil
}

// copyOut streams `docker cp <ctr>:<path> -` (a tar). Closing the reader stops the copy.
func (d *Driver) copyOut(ctx context.Context, ctr, p string, follow bool) io.ReadCloser {
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	args := []string{"cp"}
	if follow {
		args = append(args, "-L")
	}
	args = append(args, ctr+":"+p, "-")
	go func() {
		err := d.run.Run(ctx, IO{Stdout: pw}, args...)
		pw.CloseWithError(mapErr(err))
	}()
	return &funcCloser{Reader: pr, close: func() error {
		cancel()
		return pr.Close()
	}}
}

type funcCloser struct {
	io.Reader
	once  sync.Once
	close func() error
}

func (f *funcCloser) Close() error {
	var err error
	f.once.Do(func() { err = f.close() })
	return err
}

func cleanPath(p string) (string, error) {
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("docker driver: path must be absolute: %q", p)
	}
	return path.Clean(p), nil
}

// SnapshotTree lists up to max entries under root (recursively) inside a snapshot.
func (d *Driver) SnapshotTree(ctx context.Context, ref, root string, max int) ([]api.TreeEntry, bool, error) {
	root, err := cleanPath(root)
	if err != nil {
		return nil, false, err
	}
	ctr, cleanup, err := d.tempContainer(ctx, ref)
	if err != nil {
		return nil, false, err
	}
	defer cleanup()
	rc := d.copyOut(ctx, ctr, root, false)
	defer rc.Close()
	return treeFromTar(rc, root, max)
}

// treeFromTar converts a `docker cp` tar of root into tree entries. docker cp names entries
// relative to the parent of root, so "/home/user" yields "user/...".
func treeFromTar(r io.Reader, root string, max int) ([]api.TreeEntry, bool, error) {
	if max <= 0 {
		max = 1000
	}
	base := path.Base(root)
	parent := path.Dir(root)
	tr := tar.NewReader(r)
	var entries []api.TreeEntry
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return entries, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		name := strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/")
		if root == "/" {
			name = strings.TrimPrefix(name, "/")
			if name == "" {
				continue
			}
			name = "/" + name
		} else {
			if name == base {
				continue // the root itself
			}
			name = path.Join(parent, name)
		}
		e := api.TreeEntry{Path: name}
		switch h.Typeflag {
		case tar.TypeDir:
			e.Kind = "dir"
		case tar.TypeSymlink:
			e.Kind = "symlink"
		case tar.TypeReg, tar.TypeLink:
			e.Kind = "file"
			e.Size = h.Size
		default:
			continue // devices, fifos
		}
		if len(entries) == max {
			return entries, true, nil
		}
		entries = append(entries, e)
	}
}

// SnapshotRead streams one file of a snapshot, or a directory as a tar (isTar true).
func (d *Driver) SnapshotRead(ctx context.Context, ref, p string) (io.ReadCloser, bool, error) {
	p, err := cleanPath(p)
	if err != nil {
		return nil, false, err
	}
	ctr, cleanup, err := d.tempContainer(ctx, ref)
	if err != nil {
		return nil, false, err
	}
	rc := d.copyOut(context.WithoutCancel(ctx), ctr, p, true)
	body, isTar, err := splitTar(rc)
	if err != nil {
		rc.Close()
		cleanup()
		return nil, false, err
	}
	return &funcCloser{Reader: body, close: func() error {
		err := rc.Close()
		cleanup()
		return err
	}}, isTar, nil
}

// splitTar peeks at the first tar header. A regular file yields its content; anything
// else yields the whole tar stream unchanged.
func splitTar(r io.Reader) (io.Reader, bool, error) {
	rec := &recorder{r: r, on: true}
	tr := tar.NewReader(rec)
	h, err := tr.Next()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, false, runtime.ErrNotFound
		}
		return nil, false, err
	}
	rec.on = false
	if h.Typeflag == tar.TypeReg {
		return io.LimitReader(tr, h.Size), false, nil
	}
	// tar.Reader consumes exactly the header blocks, so seen + rest is the original stream.
	return io.MultiReader(&rec.buf, r), true, nil
}

// recorder copies what is read through it into buf while on is set.
type recorder struct {
	r   io.Reader
	buf bytes.Buffer
	on  bool
}

func (c *recorder) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if c.on {
		c.buf.Write(p[:n])
	}
	return n, err
}
