package mcp

import (
	"context"
	"encoding/base64"
	"errors"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// maxFileChars bounds read_file content returned to the model.
const maxFileChars = 200 * 1024

type ReadFileIn struct {
	ID       string `json:"id" jsonschema:"sandbox id"`
	Path     string `json:"path" jsonschema:"file path, absolute or relative to /home/user"`
	Encoding string `json:"encoding,omitempty" jsonschema:"utf8 (default) or base64 for binary files"`
}

type ReadFileOut struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Encoding  string `json:"encoding"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty" jsonschema:"content was cut at 200 KB; use download_url for the whole file"`
}

type WriteFileIn struct {
	ID       string `json:"id" jsonschema:"sandbox id"`
	Path     string `json:"path" jsonschema:"file path; parent folders are created"`
	Content  string `json:"content" jsonschema:"the whole new file content"`
	Encoding string `json:"encoding,omitempty" jsonschema:"utf8 (default) or base64 when content is base64 encoded binary"`
	Mode     string `json:"mode,omitempty" jsonschema:"octal permissions such as 0755"`
}

type WriteFileOut struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type PathIn struct {
	ID   string `json:"id" jsonschema:"sandbox id"`
	Path string `json:"path,omitempty" jsonschema:"folder path. Default /home/user"`
}

type FileEntry struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	IsDir      bool   `json:"isDir,omitempty"`
	IsSymlink  bool   `json:"isSymlink,omitempty"`
	Size       int64  `json:"size"`
	Mode       string `json:"mode,omitempty"`
	ModifiedAt string `json:"modifiedAt,omitempty"`
}

type ListFilesOut struct {
	Path      string      `json:"path"`
	Files     []FileEntry `json:"files"`
	Truncated bool        `json:"truncated,omitempty"`
}

type SearchIn struct {
	ID      string `json:"id" jsonschema:"sandbox id"`
	Path    string `json:"path,omitempty" jsonschema:"folder to search under. Default /home/user"`
	Pattern string `json:"pattern" jsonschema:"glob on file names, e.g. *.go or **/test_*.py"`
}

type SearchOut struct {
	Files     []string `json:"files"`
	Truncated bool     `json:"truncated,omitempty"`
}

type FindIn struct {
	ID      string `json:"id" jsonschema:"sandbox id"`
	Path    string `json:"path,omitempty" jsonschema:"file or folder to search. Default /home/user"`
	Pattern string `json:"pattern" jsonschema:"text to find (literal unless regex is true)"`
	Regex   bool   `json:"regex,omitempty" jsonschema:"treat pattern as a regular expression"`
}

type FindOut struct {
	Matches   []api.FindMatch `json:"matches"`
	Truncated bool            `json:"truncated,omitempty"`
}

type ReplaceIn struct {
	ID       string   `json:"id" jsonschema:"sandbox id"`
	Paths    []string `json:"paths" jsonschema:"files to edit"`
	Pattern  string   `json:"pattern" jsonschema:"literal text to replace (every occurrence)"`
	NewValue string   `json:"newValue" jsonschema:"replacement text"`
}

type ReplaceOut struct {
	Results []api.ReplaceResult `json:"results"`
	Total   int                 `json:"totalReplacements"`
}

type URLIn struct {
	ID         string `json:"id" jsonschema:"sandbox id"`
	Path       string `json:"path" jsonschema:"file path in the sandbox"`
	TTLSeconds int    `json:"ttlSeconds,omitempty" jsonschema:"how long the URL works. Default 900, max 86400"`
}

type URLOut struct {
	URL       string `json:"url"`
	Method    string `json:"method" jsonschema:"HTTP method to use with the URL (GET to download, PUT the raw bytes to upload)"`
	Path      string `json:"path"`
	ExpiresAt string `json:"expiresAt"`
}

func (t *tools) addFileTools(s *sdk.Server) {
	ro := &sdk.ToolAnnotations{ReadOnlyHint: true}

	sdk.AddTool(s, &sdk.Tool{Name: "read_file", Description: "Read a file of a sandbox (text by default, up to 5 MB; content is cut at 200 KB). Use encoding base64 for binary files.", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, in ReadFileIn) (*sdk.CallToolResult, ReadFileOut, error) {
			fc, err := t.c.ReadFile(ctx, in.ID, in.Path, in.Encoding)
			if err != nil {
				return nil, ReadFileOut{}, toolError(err)
			}
			out := ReadFileOut{Path: fc.Path, Size: fc.Size, Encoding: fc.Encoding, Content: fc.Content}
			if len(out.Content) > maxFileChars {
				cut := maxFileChars
				for cut > 0 && !utf8.RuneStart(out.Content[cut]) {
					cut--
				}
				out.Content, out.Truncated = out.Content[:cut], true
			}
			return nil, out, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "write_file", Description: "Create or overwrite a file in a sandbox with the given content (parent folders are created). For small edits to big files prefer replace_in_files.",
		Annotations: &sdk.ToolAnnotations{IdempotentHint: true}},
		func(ctx context.Context, _ *sdk.CallToolRequest, in WriteFileIn) (*sdk.CallToolResult, WriteFileOut, error) {
			if in.Encoding == "base64" {
				if _, err := base64.StdEncoding.DecodeString(in.Content); err != nil {
					return nil, WriteFileOut{}, errors.New("content is not valid base64")
				}
			}
			w, err := t.c.WriteFile(ctx, in.ID, &api.WriteFileRequest{Path: in.Path, Content: in.Content, Encoding: in.Encoding, Mode: in.Mode})
			if err != nil {
				return nil, WriteFileOut{}, toolError(err)
			}
			return nil, WriteFileOut{Path: w.Path, Size: w.Size}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "list_files", Description: "List the entries of a folder in a sandbox (name, size, type, mode, modified time).", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, in PathIn) (*sdk.CallToolResult, ListFilesOut, error) {
			l, err := t.c.ListFiles(ctx, in.ID, in.Path)
			if err != nil {
				return nil, ListFilesOut{}, toolError(err)
			}
			out := ListFilesOut{Path: l.Path, Truncated: l.Truncated, Files: []FileEntry{}}
			for _, f := range l.Files {
				out.Files = append(out.Files, FileEntry{Name: f.Name, Path: f.Path, IsDir: f.IsDir, IsSymlink: f.IsSymlink, Size: f.Size, Mode: f.Mode, ModifiedAt: ts(&f.ModifiedAt)})
			}
			return nil, out, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "search_files", Description: "Find files by name (glob pattern) under a folder of a sandbox. Returns matching paths.", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, in SearchIn) (*sdk.CallToolResult, SearchOut, error) {
			r, err := t.c.SearchFiles(ctx, in.ID, in.Path, in.Pattern)
			if err != nil {
				return nil, SearchOut{}, toolError(err)
			}
			if r.Files == nil {
				r.Files = []string{}
			}
			return nil, SearchOut{Files: r.Files, Truncated: r.Truncated}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "find_in_files", Description: "Search file contents (like grep -rn) under a path of a sandbox. Returns file, line number and line text of each match.", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, in FindIn) (*sdk.CallToolResult, FindOut, error) {
			r, err := t.c.FindInFiles(ctx, in.ID, in.Path, in.Pattern, in.Regex)
			if err != nil {
				return nil, FindOut{}, toolError(err)
			}
			if r.Matches == nil {
				r.Matches = []api.FindMatch{}
			}
			return nil, FindOut{Matches: r.Matches, Truncated: r.Truncated}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "replace_in_files", Description: "Replace every occurrence of a literal text with new text in the given files of a sandbox. Returns the number of replacements per file."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in ReplaceIn) (*sdk.CallToolResult, ReplaceOut, error) {
			r, err := t.c.ReplaceInFiles(ctx, in.ID, &api.ReplaceRequest{Paths: in.Paths, Pattern: in.Pattern, NewValue: in.NewValue})
			if err != nil {
				return nil, ReplaceOut{}, toolError(err)
			}
			out := ReplaceOut{Results: r.Results}
			if out.Results == nil {
				out.Results = []api.ReplaceResult{}
			}
			for _, x := range r.Results {
				out.Total += x.Replacements
			}
			return nil, out, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "upload_url", Description: "Get a signed URL to upload a file of any size into a sandbox: HTTP PUT the raw bytes to it (no auth header needed), e.g. curl -T file '<url>'."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in URLIn) (*sdk.CallToolResult, URLOut, error) {
			u, err := t.c.UploadURL(ctx, in.ID, in.Path, in.TTLSeconds)
			if err != nil {
				return nil, URLOut{}, toolError(err)
			}
			return nil, signed(u, "PUT"), nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "download_url", Description: "Get a signed URL to download a file of a sandbox with a plain HTTP GET (no auth). Share it with the user or fetch large files with it.", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, in URLIn) (*sdk.CallToolResult, URLOut, error) {
			u, err := t.c.DownloadURL(ctx, in.ID, in.Path, in.TTLSeconds)
			if err != nil {
				return nil, URLOut{}, toolError(err)
			}
			return nil, signed(u, "GET"), nil
		})
}

func signed(u *api.SignedURL, method string) URLOut {
	if u.Method != "" {
		method = u.Method
	}
	return URLOut{URL: u.URL, Method: method, Path: u.Path, ExpiresAt: ts(&u.ExpiresAt)}
}
