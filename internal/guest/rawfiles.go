package guest

import (
	"archive/tar"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// handleRawGet streams a file, or a directory as an uncompressed tar of its contents.
func (s *Server) handleRawGet(w http.ResponseWriter, r *http.Request) {
	path, err := s.pathArg(r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	fi, err := os.Stat(path)
	if err != nil {
		fail(w, err)
		return
	}
	if !fi.IsDir() {
		f, err := os.Open(path)
		if err != nil {
			fail(w, err)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
		w.Header().Set("X-Ship-File-Mode", formatMode(fi.Mode()))
		_, _ = io.Copy(w, f)
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(path)+`.tar"`)
	_ = writeTar(w, path)
}

// writeTar writes the tree below root with paths relative to root.
func writeTar(w io.Writer, root string) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // skip unreadable entries
		}
		if p == root {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		link := ""
		if fi.Mode()&os.ModeSymlink != 0 {
			link, _ = os.Readlink(p)
		}
		hdr, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return nil
		}
		hdr.Name = filepath.ToSlash(rel)
		if fi.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			_, err = io.CopyN(tw, f, hdr.Size)
			f.Close()
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// handleRawPut writes the raw body to path, or with extract=1 extracts a tar into path.
func (s *Server) handleRawPut(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	path, err := s.pathArg(q.Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	if extract, _ := strconv.ParseBool(q.Get("extract")); extract {
		n, err := s.extractTar(r.Body, path)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, api.SimpleResponse{Envelope: okEnv("file.extracted"), Success: true, Path: path, Message: strconv.Itoa(n) + " entries"})
		return
	}
	mode, err := parseMode(q.Get("mode"), 0o644)
	if err != nil {
		fail(w, err)
		return
	}
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		writeErr(w, http.StatusBadRequest, "is_directory", path+" is a directory")
		return
	}
	if err := s.mkdirAllOwned(filepath.Dir(path), 0o755); err != nil {
		fail(w, err)
		return
	}
	_, existed := os.Lstat(path)
	f, err := os.CreateTemp(filepath.Dir(path), ".upload-*")
	if err != nil {
		fail(w, err)
		return
	}
	n, err := io.Copy(f, r.Body)
	if err == nil {
		err = f.Chmod(mode.Perm())
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
		fail(w, err)
		return
	}
	if existed != nil {
		s.chownUser(path)
	}
	writeJSON(w, http.StatusOK, api.FileWritten{Envelope: okEnv("file.written"), Success: true, Path: path, Encoding: "raw", Size: n})
}

// extractTar extracts into dir, rejecting entries that would escape it.
func (s *Server) extractTar(r io.Reader, dir string) (int, error) {
	if err := s.mkdirAllOwned(dir, 0o755); err != nil {
		return 0, err
	}
	tr := tar.NewReader(r)
	n := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, errf(http.StatusBadRequest, "invalid_archive", "tar: %v", err)
		}
		name := filepath.Clean(filepath.FromSlash(hdr.Name))
		if name == "." {
			continue
		}
		target := filepath.Join(dir, name)
		if !within(dir, target) {
			return n, errf(http.StatusBadRequest, "invalid_archive", "entry %q escapes the target directory", hdr.Name)
		}
		mode := os.FileMode(hdr.Mode).Perm()
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := s.mkdirAllOwned(target, 0o755); err != nil {
				return n, err
			}
			_ = os.Chmod(target, mode|0o700)
		case tar.TypeReg:
			if err := s.mkdirAllOwned(filepath.Dir(target), 0o755); err != nil {
				return n, err
			}
			_ = os.Remove(target) // replace symlinks rather than writing through them
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return n, err
			}
			_, err = io.Copy(f, tr)
			f.Close()
			if err != nil {
				return n, err
			}
			_ = os.Chmod(target, mode)
		case tar.TypeSymlink:
			dest := hdr.Linkname
			abs := dest
			if !filepath.IsAbs(abs) {
				abs = filepath.Join(filepath.Dir(target), dest)
			}
			if !within(dir, abs) {
				return n, errf(http.StatusBadRequest, "invalid_archive", "symlink %q points outside the target directory", hdr.Name)
			}
			if err := s.mkdirAllOwned(filepath.Dir(target), 0o755); err != nil {
				return n, err
			}
			_ = os.Remove(target)
			if err := os.Symlink(dest, target); err != nil {
				return n, err
			}
		default:
			continue // devices, fifos, hard links: skipped
		}
		s.chownUser(target)
		n++
	}
}

func within(dir, p string) bool {
	dir, p = filepath.Clean(dir), filepath.Clean(p)
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}
