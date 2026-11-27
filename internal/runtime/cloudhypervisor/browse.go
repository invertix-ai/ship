package cloudhypervisor

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/VishiATChoudhary/ship/internal/storage"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

var errNotFound = errors.New("not found")

// browseCache keeps snapshot mounts open for a short while: the dashboard lists a tree
// and then reads files from the same snapshot, and each mount costs a clone + mount.
type browseCache struct {
	disks storage.Backend
	idle  time.Duration

	mu sync.Mutex
	m  map[string]*mount
}

type mount struct {
	c       *browseCache
	ref     string
	root    *os.Root
	cleanup func() error
	refs    int
	last    time.Time
}

func newBrowseCache(disks storage.Backend) *browseCache {
	c := &browseCache{disks: disks, idle: 2 * time.Minute, m: map[string]*mount{}}
	go func() {
		for range time.Tick(30 * time.Second) {
			c.expire()
		}
	}()
	return c
}

func (c *browseCache) open(ctx context.Context, ref string) (*mount, error) {
	c.mu.Lock()
	if m, ok := c.m[ref]; ok {
		m.refs++
		m.last = time.Now()
		c.mu.Unlock()
		return m, nil
	}
	c.mu.Unlock()

	dir, cleanup, err := c.disks.OpenSnapshotReadOnly(ctx, ref)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		cleanup()
		return nil, err
	}
	m := &mount{c: c, ref: ref, root: root, cleanup: cleanup, refs: 1, last: time.Now()}
	c.mu.Lock()
	if other, ok := c.m[ref]; ok { // raced with another open
		other.refs++
		c.mu.Unlock()
		root.Close()
		cleanup()
		return other, nil
	}
	c.m[ref] = m
	c.mu.Unlock()
	return m, nil
}

func (m *mount) release() {
	m.c.mu.Lock()
	m.refs--
	m.last = time.Now()
	m.c.mu.Unlock()
}

func (c *browseCache) expire() {
	c.mu.Lock()
	var done []*mount
	for ref, m := range c.m {
		if m.refs <= 0 && time.Since(m.last) > c.idle {
			done = append(done, m)
			delete(c.m, ref)
		}
	}
	c.mu.Unlock()
	for _, m := range done {
		m.root.Close()
		m.cleanup()
	}
}

// drop closes the mount of ref (before the snapshot is deleted).
func (c *browseCache) drop(ref string) {
	c.mu.Lock()
	m, ok := c.m[ref]
	if ok {
		delete(c.m, ref)
	}
	c.mu.Unlock()
	if ok {
		m.root.Close()
		m.cleanup()
	}
}

// dropSandbox closes every mount of a sandbox's snapshots (before DeleteDisk).
func (c *browseCache) dropSandbox(id string) {
	c.mu.Lock()
	var refs []string
	for ref := range c.m {
		if info, err := c.disks.ParseRef(ref); err == nil && info.SandboxID == id {
			refs = append(refs, ref)
		}
	}
	c.mu.Unlock()
	for _, r := range refs {
		c.drop(r)
	}
}

func (c *browseCache) closeAll() {
	c.mu.Lock()
	all := c.m
	c.m = map[string]*mount{}
	c.mu.Unlock()
	for _, m := range all {
		m.root.Close()
		m.cleanup()
	}
}

// rel turns an absolute guest path into a path relative to the snapshot root (os.Root
// refuses anything that escapes it, including through symlinks).
func rel(p string) string {
	p = path.Clean("/" + p)
	if p == "/" {
		return "."
	}
	return strings.TrimPrefix(p, "/")
}

// walkTree lists everything under root (not following symlinks), at most max entries.
// Paths in the result are absolute guest paths.
func walkTree(r *os.Root, root string, max int) ([]api.TreeEntry, bool, error) {
	if max <= 0 {
		max = 10000
	}
	start := rel(root)
	st, err := r.Lstat(start)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, errNotFound
		}
		return nil, false, err
	}
	var out []api.TreeEntry
	if !st.IsDir() {
		return []api.TreeEntry{entry(start, st)}, false, nil
	}
	truncated := false
	errStop := errors.New("stop")
	err = fs.WalkDir(r.FS(), start, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			if p == start {
				return err
			}
			return nil // unreadable subtree: skip
		}
		if p == start {
			return nil
		}
		if len(out) >= max {
			truncated = true
			return errStop
		}
		info, err := de.Info()
		if err != nil {
			return nil
		}
		out = append(out, entry(p, info))
		return nil
	})
	if err != nil && !errors.Is(err, errStop) {
		return nil, false, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, truncated, nil
}

func entry(p string, fi fs.FileInfo) api.TreeEntry {
	e := api.TreeEntry{Path: "/" + strings.TrimPrefix(p, "./"), Kind: "file"}
	if p == "." {
		e.Path = "/"
	}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		e.Kind = "symlink"
	case fi.IsDir():
		e.Kind = "dir"
	default:
		e.Size = fi.Size()
	}
	return e
}

// readPath opens a file, or streams a directory as tar.
func readPath(r *os.Root, p string) (io.ReadCloser, bool, error) {
	rp := rel(p)
	st, err := r.Stat(rp)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, errNotFound
		}
		return nil, false, err
	}
	if !st.IsDir() {
		if !st.Mode().IsRegular() {
			return nil, false, errors.New("not a regular file")
		}
		f, err := r.Open(rp)
		if err != nil {
			return nil, false, err
		}
		return f, false, nil
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(writeTar(r, rp, pw)) }()
	return pr, true, nil
}

// writeTar writes the directory dir (relative to r) as a tar stream with paths relative
// to dir's parent, like `tar -C parent dir`.
func writeTar(r *os.Root, dir string, w io.Writer) error {
	tw := tar.NewWriter(w)
	base := path.Dir(dir)
	err := fs.WalkDir(r.FS(), dir, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, err := de.Info()
		if err != nil {
			return nil
		}
		link := ""
		if fi.Mode()&fs.ModeSymlink != 0 {
			if link, err = r.Readlink(p); err != nil {
				return nil
			}
		}
		if !fi.Mode().IsRegular() && !fi.IsDir() && fi.Mode()&fs.ModeSymlink == 0 {
			return nil // devices, sockets, fifos
		}
		hdr, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return nil
		}
		name := p
		if base != "." {
			name = strings.TrimPrefix(p, base+"/")
		}
		hdr.Name = name
		if fi.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			f, err := r.Open(p)
			if err != nil {
				return err
			}
			_, err = io.Copy(tw, f)
			f.Close()
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	return tw.Close()
}
