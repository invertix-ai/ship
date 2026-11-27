package client

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ReadFile returns a file of up to 5 MiB. encoding: "" or utf8, or base64 for binary files.
func (c *Client) ReadFile(ctx context.Context, id, path, encoding string) (*api.FileContent, error) {
	var out api.FileContent
	return &out, c.get(ctx, sbPath(id, "files"), query("path", path, "encoding", encoding), &out)
}

// ReadFileBytes returns the decoded bytes of a file of up to 5 MiB.
func (c *Client) ReadFileBytes(ctx context.Context, id, path string) ([]byte, error) {
	fc, err := c.ReadFile(ctx, id, path, "base64")
	if err != nil {
		return nil, err
	}
	if fc.Encoding == "base64" {
		return base64.StdEncoding.DecodeString(fc.Content)
	}
	return []byte(fc.Content), nil
}

// WriteFile writes a file, creating parent folders.
func (c *Client) WriteFile(ctx context.Context, id string, req *api.WriteFileRequest) (*api.FileWritten, error) {
	var out api.FileWritten
	return &out, c.put(ctx, sbPath(id, "files"), req, &out)
}

// WriteFileBytes writes binary content (base64 on the wire).
func (c *Client) WriteFileBytes(ctx context.Context, id, path string, data []byte, mode string) (*api.FileWritten, error) {
	return c.WriteFile(ctx, id, &api.WriteFileRequest{Path: path, Content: base64.StdEncoding.EncodeToString(data), Encoding: "base64", Mode: mode})
}

// DeleteFile removes a file, or a folder when recursive.
func (c *Client) DeleteFile(ctx context.Context, id, path string, recursive bool) error {
	return c.del(ctx, sbPath(id, "files"), query("path", path, "recursive", boolq(recursive)), nil)
}

// ListFiles lists a folder.
func (c *Client) ListFiles(ctx context.Context, id, path string) (*api.FileList, error) {
	var out api.FileList
	return &out, c.get(ctx, sbPath(id, "files", "list"), query("path", path), &out)
}

// StatFile returns details of one path.
func (c *Client) StatFile(ctx context.Context, id, path string) (*api.FileInfoResponse, error) {
	var out api.FileInfoResponse
	return &out, c.get(ctx, sbPath(id, "files", "info"), query("path", path), &out)
}

// SearchFiles finds files whose names match a glob under path.
func (c *Client) SearchFiles(ctx context.Context, id, path, pattern string) (*api.FileSearch, error) {
	var out api.FileSearch
	return &out, c.get(ctx, sbPath(id, "files", "search"), query("path", path, "pattern", pattern), &out)
}

// FindInFiles greps file contents under path (regex when regex is true, else literal).
func (c *Client) FindInFiles(ctx context.Context, id, path, pattern string, regex bool) (*api.FileFind, error) {
	var out api.FileFind
	return &out, c.get(ctx, sbPath(id, "files", "find"), query("path", path, "pattern", pattern, "regex", boolq(regex)), &out)
}

// MakeDir creates a folder and its parents.
func (c *Client) MakeDir(ctx context.Context, id, path, mode string) (*api.FileInfoResponse, error) {
	var out api.FileInfoResponse
	return &out, c.post(ctx, sbPath(id, "files", "folder"), &api.PathRequest{Path: path, Mode: mode}, &out)
}

// MoveFile moves or renames a path.
func (c *Client) MoveFile(ctx context.Context, id string, req *api.MoveRequest) (*api.MoveResponse, error) {
	var out api.MoveResponse
	return &out, c.post(ctx, sbPath(id, "files", "move"), req, &out)
}

// Chmod sets the mode (octal string such as "0755") of a path.
func (c *Client) Chmod(ctx context.Context, id, path, mode string) (*api.FileInfoResponse, error) {
	var out api.FileInfoResponse
	return &out, c.post(ctx, sbPath(id, "files", "permissions"), &api.PathRequest{Path: path, Mode: mode}, &out)
}

// ReplaceInFiles replaces literal text in the given files.
func (c *Client) ReplaceInFiles(ctx context.Context, id string, req *api.ReplaceRequest) (*api.ReplaceResponse, error) {
	var out api.ReplaceResponse
	return &out, c.post(ctx, sbPath(id, "files", "replace"), req, &out)
}

// DownloadURL returns a signed GET URL for a file that needs no auth (ttl default 900 s).
func (c *Client) DownloadURL(ctx context.Context, id, path string, ttlSeconds int) (*api.SignedURL, error) {
	var out api.SignedURL
	return &out, c.post(ctx, sbPath(id, "files", "download-url"), &api.SignedURLRequest{Path: path, TTLSeconds: ttlSeconds}, &out)
}

// UploadURL returns a signed PUT URL: send the raw file as the body.
func (c *Client) UploadURL(ctx context.Context, id, path string, ttlSeconds int) (*api.SignedURL, error) {
	var out api.SignedURL
	return &out, c.post(ctx, sbPath(id, "files", "upload-url"), &api.SignedURLRequest{Path: path, TTLSeconds: ttlSeconds}, &out)
}

// Artifact is a raw download. Close it when done.
type Artifact struct {
	io.ReadCloser
	ContentType string
	Size        int64 // -1 when unknown
	IsTar       bool  // the path was a folder and the body is a tar archive
}

// DownloadArtifact streams a file of any size. A folder comes back as a tar archive.
func (c *Client) DownloadArtifact(ctx context.Context, id, path string) (*Artifact, error) {
	resp, err := c.send(ctx, &request{method: http.MethodGet, path: sbPath(id, "artifacts"), query: query("path", path), accept: "*/*"})
	if err != nil {
		return nil, err
	}
	ct := resp.Header.Get("Content-Type")
	return &Artifact{ReadCloser: resp.Body, ContentType: ct, Size: resp.ContentLength, IsTar: ct == "application/x-tar"}, nil
}

// UploadArtifact streams r to path. With extract, r is a tar archive unpacked into the folder path.
func (c *Client) UploadArtifact(ctx context.Context, id, path string, r io.Reader, extract bool) error {
	return c.do(ctx, &request{
		method: http.MethodPut, path: sbPath(id, "artifacts"),
		query:      query("path", path, "extract", boolq(extract)),
		bodyReader: r, contentType: artifactType(extract),
	}, nil)
}

func artifactType(tar bool) string {
	if tar {
		return "application/x-tar"
	}
	return "application/octet-stream"
}
