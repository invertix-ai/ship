package guest

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

const (
	maxListEntries   = 10000
	maxSearchResults = 1000
	maxWalkEntries   = 200000
	maxFindMatches   = 1000
	maxFindFileSize  = 10 << 20
	maxMatchLine     = 500
	maxErrors        = 20
)

func (s *Server) fileRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /v1/files", s.handleFileRead)
	m.HandleFunc("PUT /v1/files", s.handleFileWrite)
	m.HandleFunc("POST /v1/files", s.handleFileWrite)
	m.HandleFunc("DELETE /v1/files", s.handleFileDelete)
	m.HandleFunc("GET /v1/files/list", s.handleFileList)
	m.HandleFunc("GET /v1/files/info", s.handleFileInfo)
	m.HandleFunc("GET /v1/files/search", s.handleFileSearch)
	m.HandleFunc("GET /v1/files/find", s.handleFileFind)
	m.HandleFunc("POST /v1/files/folder", s.handleMkdir)
	m.HandleFunc("POST /v1/files/move", s.handleMove)
	m.HandleFunc("POST /v1/files/permissions", s.handleChmod)
	m.HandleFunc("POST /v1/files/replace", s.handleReplace)
	m.HandleFunc("GET /v1/files/raw", s.handleRawGet)
	m.HandleFunc("PUT /v1/files/raw", s.handleRawPut)
}

// resolvePath makes p absolute: "~" and relative paths resolve against the home dir.
func (s *Server) resolvePath(p string) string {
	switch {
	case p == "~":
		return filepath.Clean(s.cfg.HomeDir)
	case strings.HasPrefix(p, "~/"):
		return filepath.Join(s.cfg.HomeDir, p[2:])
	case filepath.IsAbs(p):
		return filepath.Clean(p)
	default:
		return filepath.Join(s.cfg.HomeDir, p)
	}
}

// pathArg resolves a required path parameter.
func (s *Server) pathArg(p string) (string, error) {
	if strings.TrimSpace(p) == "" || strings.ContainsRune(p, 0) {
		return "", errf(http.StatusBadRequest, "invalid_path", "path is required")
	}
	return s.resolvePath(p), nil
}

func fileInfo(path string, fi os.FileInfo) api.FileInfo {
	return api.FileInfo{
		Name: fi.Name(), Path: path, IsDir: fi.IsDir(), IsSymlink: fi.Mode()&os.ModeSymlink != 0,
		Size: fi.Size(), Mode: formatMode(fi.Mode()), ModifiedAt: fi.ModTime().UTC(),
	}
}

// statInfo stats path (following a symlink for type/size but reporting isSymlink).
func statInfo(path string) (api.FileInfo, error) {
	lfi, err := os.Lstat(path)
	if err != nil {
		return api.FileInfo{}, err
	}
	info := fileInfo(path, lfi)
	if info.IsSymlink {
		if fi, err := os.Stat(path); err == nil {
			info.IsDir, info.Size = fi.IsDir(), fi.Size()
		}
	}
	return info, nil
}

func (s *Server) handleFileRead(w http.ResponseWriter, r *http.Request) {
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
	if fi.IsDir() {
		writeErr(w, http.StatusBadRequest, "is_directory", path+" is a directory")
		return
	}
	if fi.Size() > agentapi.MaxFileRead {
		writeErr(w, http.StatusRequestEntityTooLarge, "file_too_large", "file is larger than 5 MiB, use /files/raw")
		return
	}
	b, err := readLimited(path, agentapi.MaxFileRead)
	if err != nil {
		fail(w, err)
		return
	}
	enc := r.URL.Query().Get("encoding")
	if enc == "" {
		enc = "utf8"
		if !utf8.Valid(b) {
			enc = "base64"
		}
	}
	content := string(b)
	switch enc {
	case "utf8":
	case "base64":
		content = base64.StdEncoding.EncodeToString(b)
	default:
		writeErr(w, http.StatusBadRequest, "invalid_request", "encoding must be utf8 or base64")
		return
	}
	writeJSON(w, http.StatusOK, api.FileContent{Envelope: okEnv("file.content"), Success: true, Path: path, Encoding: enc, Size: int64(len(b)), Content: content})
}

func readLimited(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errf(http.StatusRequestEntityTooLarge, "file_too_large", "file is larger than 5 MiB")
	}
	return b, nil
}

// writeUserFile writes data to path with mkdir -p, keeping the mode of an existing file
// unless mode is given, and gives new files in the home dir to the user.
func (s *Server) writeUserFile(path string, data []byte, modeStr string) error {
	mode, err := parseMode(modeStr, 0o644)
	if err != nil {
		return err
	}
	old, statErr := os.Stat(path)
	if statErr == nil {
		if old.IsDir() {
			return errf(http.StatusBadRequest, "is_directory", "%s is a directory", path)
		}
		if modeStr == "" {
			mode = old.Mode()
		}
	}
	if err := s.mkdirAllOwned(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := writeFileAtomic(path, data, mode.Perm()); err != nil {
		return err
	}
	if mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		_ = os.Chmod(path, mode)
	}
	// The atomic write made a new inode owned by root: keep the previous owner, or give a
	// new file in the home dir to the user.
	if statErr == nil {
		s.restoreOwner(path, old)
	} else {
		s.chownUser(path)
	}
	return nil
}

func (s *Server) handleFileWrite(w http.ResponseWriter, r *http.Request) {
	var req api.WriteFileRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	path, err := s.pathArg(req.Path)
	if err != nil {
		fail(w, err)
		return
	}
	data := []byte(req.Content)
	enc := req.Encoding
	if enc == "" {
		enc = "utf8"
	}
	switch enc {
	case "utf8":
	case "base64":
		if data, err = base64.StdEncoding.DecodeString(req.Content); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request", "content is not valid base64")
			return
		}
	default:
		writeErr(w, http.StatusBadRequest, "invalid_request", "encoding must be utf8 or base64")
		return
	}
	if err := s.writeUserFile(path, data, req.Mode); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, api.FileWritten{Envelope: okEnv("file.written"), Success: true, Path: path, Encoding: enc, Size: int64(len(data))})
}

func (s *Server) handleFileDelete(w http.ResponseWriter, r *http.Request) {
	path, err := s.pathArg(r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	if path == "/" || path == filepath.Clean(s.cfg.HomeDir) {
		writeErr(w, http.StatusBadRequest, "invalid_path", "refusing to delete "+path)
		return
	}
	fi, err := os.Lstat(path)
	if err != nil {
		fail(w, err)
		return
	}
	recursive, _ := strconv.ParseBool(r.URL.Query().Get("recursive"))
	if fi.IsDir() && recursive {
		err = os.RemoveAll(path)
	} else {
		err = os.Remove(path)
		if err != nil && fi.IsDir() {
			writeErr(w, http.StatusConflict, "directory_not_empty", "directory is not empty, pass recursive=true")
			return
		}
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, api.SimpleResponse{Envelope: okEnv("file.deleted"), Success: true, Path: path})
}

func (s *Server) handleFileList(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" {
		p = "~"
	}
	path, err := s.pathArg(p)
	if err != nil {
		fail(w, err)
		return
	}
	ents, err := os.ReadDir(path)
	if err != nil {
		if fi, serr := os.Stat(path); serr == nil && !fi.IsDir() {
			writeErr(w, http.StatusBadRequest, "not_a_directory", path+" is not a directory")
			return
		}
		fail(w, err)
		return
	}
	out := make([]api.FileInfo, 0, len(ents))
	truncated := false
	for _, e := range ents {
		if len(out) >= maxListEntries {
			truncated = true
			break
		}
		if info, err := statInfo(filepath.Join(path, e.Name())); err == nil {
			out = append(out, info)
		}
	}
	writeJSON(w, http.StatusOK, api.FileList{Envelope: okEnv("file.list"), Success: true, Path: path, Files: out, Truncated: truncated})
}

func (s *Server) handleFileInfo(w http.ResponseWriter, r *http.Request) {
	path, err := s.pathArg(r.URL.Query().Get("path"))
	if err != nil {
		fail(w, err)
		return
	}
	info, err := statInfo(path)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, api.FileInfoResponse{Envelope: okEnv("file.info"), Success: true, FileInfo: info})
}

// walk visits files below root, bounded by maxWalkEntries. fn returns false to stop.
func walk(root string, fn func(path string, d fs.DirEntry) bool, errs *[]string) (truncated bool) {
	n := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if len(*errs) < maxErrors {
				*errs = append(*errs, err.Error())
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if n++; n > maxWalkEntries {
			truncated = true
			return fs.SkipAll
		}
		if p != root && d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return fs.SkipDir
		}
		if !fn(p, d) {
			truncated = true
			return fs.SkipAll
		}
		return nil
	})
	return truncated
}

func (s *Server) handleFileSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p := q.Get("path")
	if p == "" {
		p = "~"
	}
	root, err := s.pathArg(p)
	if err != nil {
		fail(w, err)
		return
	}
	pattern := q.Get("pattern")
	if pattern == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "pattern is required")
		return
	}
	if _, err := filepath.Match(strings.ReplaceAll(pattern, "**", "*"), ""); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_pattern", err.Error())
		return
	}
	if _, err := os.Stat(root); err != nil {
		fail(w, err)
		return
	}
	files := []string{}
	errs := []string{}
	trunc := walk(root, func(path string, d fs.DirEntry) bool {
		if path == root {
			return true
		}
		rel, _ := filepath.Rel(root, path)
		if globMatch(pattern, rel) {
			if len(files) >= maxSearchResults {
				return false
			}
			files = append(files, path)
		}
		return true
	}, &errs)
	sort.Strings(files)
	writeJSON(w, http.StatusOK, api.FileSearch{Envelope: okEnv("file.search"), Success: true, Files: files, Truncated: trunc, Errors: errs})
}

// globMatch matches a glob against a slash separated relative path. A pattern without a
// slash matches the base name at any depth ("*.go"); "**" matches any number of segments.
func globMatch(pattern, rel string) bool {
	rel = filepath.ToSlash(rel)
	if !strings.Contains(pattern, "/") && !strings.Contains(pattern, "**") {
		ok, _ := filepath.Match(pattern, filepath.Base(rel))
		return ok
	}
	return matchSegs(strings.Split(strings.TrimPrefix(pattern, "./"), "/"), strings.Split(rel, "/"))
}

func matchSegs(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for i := 0; i <= len(segs); i++ {
				if matchSegs(pat[1:], segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		if ok, _ := filepath.Match(pat[0], segs[0]); !ok {
			return false
		}
		pat, segs = pat[1:], segs[1:]
	}
	return len(segs) == 0
}

func (s *Server) handleFileFind(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	p := q.Get("path")
	if p == "" {
		p = "~"
	}
	root, err := s.pathArg(p)
	if err != nil {
		fail(w, err)
		return
	}
	pattern := q.Get("pattern")
	if pattern == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "pattern is required")
		return
	}
	isRegex, _ := strconv.ParseBool(q.Get("regex"))
	var match func(string) bool
	if isRegex {
		re, err := regexp.Compile(pattern)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_pattern", err.Error())
			return
		}
		match = re.MatchString
	} else {
		match = func(l string) bool { return strings.Contains(l, pattern) }
	}
	if _, err := os.Stat(root); err != nil {
		fail(w, err)
		return
	}
	matches := []api.FindMatch{}
	errs := []string{}
	full := false
	trunc := walk(root, func(path string, d fs.DirEntry) bool {
		if !d.Type().IsRegular() {
			return true
		}
		ok := findInFile(path, match, func(m api.FindMatch) bool {
			if len(matches) >= maxFindMatches {
				full = true
				return false
			}
			matches = append(matches, m)
			return true
		})
		return ok
	}, &errs)
	writeJSON(w, http.StatusOK, api.FileFind{Envelope: okEnv("file.find"), Success: true, Matches: matches, Truncated: trunc || full, Errors: errs})
}

// findInFile scans one text file. It returns false when add asked to stop.
func findInFile(path string, match func(string) bool, add func(api.FindMatch) bool) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.Size() > maxFindFileSize {
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 64<<10)
	if head, _ := br.Peek(8000); bytes.IndexByte(head, 0) >= 0 {
		return true // binary
	}
	sc := bufio.NewScanner(br)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for line := 1; sc.Scan(); line++ {
		t := sc.Text()
		if match(t) {
			if len(t) > maxMatchLine {
				t = string(trimPartialRune([]byte(t[:maxMatchLine])))
			}
			if !add(api.FindMatch{File: path, Line: line, Content: t}) {
				return false
			}
		}
	}
	return true
}

func (s *Server) handleMkdir(w http.ResponseWriter, r *http.Request) {
	var req api.PathRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	path, err := s.pathArg(req.Path)
	if err != nil {
		fail(w, err)
		return
	}
	mode, err := parseMode(req.Mode, 0o755)
	if err != nil {
		fail(w, err)
		return
	}
	if err := s.mkdirAllOwned(path, mode.Perm()); err != nil {
		fail(w, err)
		return
	}
	if req.Mode != "" {
		_ = os.Chmod(path, mode)
	}
	info, err := statInfo(path)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, api.FileInfoResponse{Envelope: okEnv("folder.created"), Success: true, FileInfo: info})
}

func (s *Server) handleMove(w http.ResponseWriter, r *http.Request) {
	var req api.MoveRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	src, err := s.pathArg(req.Source)
	if err != nil {
		fail(w, err)
		return
	}
	dst, err := s.pathArg(req.Destination)
	if err != nil {
		fail(w, err)
		return
	}
	if _, err := os.Lstat(src); err != nil {
		fail(w, err)
		return
	}
	if fi, err := os.Lstat(dst); err == nil {
		if !req.Overwrite {
			writeErr(w, http.StatusConflict, "already_exists", dst+" already exists, pass overwrite=true")
			return
		}
		if fi.IsDir() {
			if err := os.RemoveAll(dst); err != nil {
				fail(w, err)
				return
			}
		}
	}
	if err := s.mkdirAllOwned(filepath.Dir(dst), 0o755); err != nil {
		fail(w, err)
		return
	}
	if err := os.Rename(src, dst); err != nil {
		// Across filesystems: let mv copy.
		if out, merr := exec.Command("mv", "-f", "--", src, dst).CombinedOutput(); merr != nil {
			writeErr(w, http.StatusInternalServerError, "move_failed", strings.TrimSpace(string(out))+" "+err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, api.MoveResponse{Envelope: okEnv("file.moved"), Success: true, Path: src, Destination: dst})
}

func (s *Server) handleChmod(w http.ResponseWriter, r *http.Request) {
	var req api.PathRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	path, err := s.pathArg(req.Path)
	if err != nil {
		fail(w, err)
		return
	}
	if req.Mode == "" {
		writeErr(w, http.StatusBadRequest, "invalid_mode", "mode is required")
		return
	}
	mode, err := parseMode(req.Mode, 0)
	if err != nil {
		fail(w, err)
		return
	}
	if err := os.Chmod(path, mode); err != nil {
		fail(w, err)
		return
	}
	info, err := statInfo(path)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, api.FileInfoResponse{Envelope: okEnv("file.permissions_set"), Success: true, FileInfo: info})
}

func (s *Server) handleReplace(w http.ResponseWriter, r *http.Request) {
	var req api.ReplaceRequest
	if err := decodeBody(r, &req); err != nil {
		fail(w, err)
		return
	}
	if req.Pattern == "" || len(req.Paths) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request", "paths and pattern are required")
		return
	}
	results := make([]api.ReplaceResult, 0, len(req.Paths))
	all := true
	for _, p := range req.Paths {
		res := api.ReplaceResult{File: p}
		path, err := s.pathArg(p)
		if err == nil {
			res.File = path
			res.Replacements, err = s.replaceInFile(path, req.Pattern, req.NewValue)
		}
		if err != nil {
			res.Error = err.Error()
			all = false
		} else {
			res.Success = true
		}
		results = append(results, res)
	}
	writeJSON(w, http.StatusOK, api.ReplaceResponse{Envelope: okEnv("file.replaced"), Success: all, Results: results})
}

func (s *Server) replaceInFile(path, old, new string) (int, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if fi.IsDir() {
		return 0, errf(http.StatusBadRequest, "is_directory", "%s is a directory", path)
	}
	b, err := readLimited(path, 64<<20)
	if err != nil {
		return 0, err
	}
	n := strings.Count(string(b), old)
	if n == 0 {
		return 0, nil
	}
	out := strings.ReplaceAll(string(b), old, new)
	if err := writeFileAtomic(path, []byte(out), fi.Mode().Perm()); err != nil {
		return 0, err
	}
	s.restoreOwner(path, fi)
	return n, nil
}

// restoreOwner sets the owner of path back to the one recorded in fi (root agent only).
func (s *Server) restoreOwner(path string, fi os.FileInfo) {
	if !s.cfg.System {
		return
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		_ = os.Lchown(path, int(st.Uid), int(st.Gid))
	}
}
