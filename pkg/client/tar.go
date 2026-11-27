package client

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// UploadOptions tunes UploadDir.
type UploadOptions struct {
	// Exclude skips paths (slash separated, relative to the folder) for which it returns true.
	Exclude func(rel string, d fs.DirEntry) bool
}

// UploadDir copies the local folder localDir into remoteDir on the sandbox (created when
// missing) as one streamed tar archive. Entry names are relative to localDir.
func (c *Client) UploadDir(ctx context.Context, id, localDir, remoteDir string, o *UploadOptions) error {
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(WriteTar(pw, localDir, o))
	}()
	err := c.UploadArtifact(ctx, id, remoteDir, pr, true)
	pr.CloseWithError(io.ErrClosedPipe)
	return err
}

// WriteTar writes the tree under root to w as a tar archive with relative names.
func WriteTar(w io.Writer, root string, o *UploadOptions) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." {
			return err
		}
		rel = filepath.ToSlash(rel)
		if o != nil && o.Exclude != nil && o.Exclude(rel, d) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		} else if !info.Mode().IsRegular() && !info.IsDir() {
			return nil // sockets, devices, pipes
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = rel
		if info.IsDir() {
			hdr.Name += "/"
		}
		hdr.Uname, hdr.Gname, hdr.Uid, hdr.Gid = "", "", 0, 0
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			f, err := os.Open(p)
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

// DownloadDir copies the sandbox folder remoteDir into localDir (created when missing).
func (c *Client) DownloadDir(ctx context.Context, id, remoteDir, localDir string) error {
	a, err := c.DownloadArtifact(ctx, id, remoteDir)
	if err != nil {
		return err
	}
	defer a.Close()
	return ExtractTar(a, localDir)
}

// ExtractTar unpacks a tar stream into dir. Entries that would land outside dir are refused.
func ExtractTar(r io.Reader, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean("/" + strings.TrimPrefix(hdr.Name, "./"))
		if name == "/" {
			continue
		}
		target := filepath.Join(root, filepath.FromSlash(name))
		if !strings.HasPrefix(target, root+string(os.PathSeparator)) {
			return fmt.Errorf("ship: tar entry %q escapes %s", hdr.Name, dir)
		}
		mode := fs.FileMode(hdr.Mode).Perm()
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, mode|0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode|0o200)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		case tar.TypeSymlink:
			if filepath.IsAbs(hdr.Linkname) || !strings.HasPrefix(filepath.Join(filepath.Dir(target), hdr.Linkname), root) {
				continue // never follow links out of the folder
			}
			_ = os.Remove(target)
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		}
	}
}
