package agentclient

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ReadFile returns a file of at most 5 MiB. encoding is "", "utf8" or "base64" ("" picks
// base64 for non UTF-8 content).
func (c *Client) ReadFile(ctx context.Context, path, encoding string) (*api.FileContent, error) {
	q := url.Values{"path": {path}}
	setIf(q, "encoding", encoding)
	return get[api.FileContent](c, ctx, "/v1/files", q)
}

func (c *Client) WriteFile(ctx context.Context, req api.WriteFileRequest) (*api.FileWritten, error) {
	return send[api.FileWritten](c, ctx, http.MethodPut, "/v1/files", req)
}

func (c *Client) DeleteFile(ctx context.Context, path string, recursive bool) (*api.SimpleResponse, error) {
	var out api.SimpleResponse
	q := url.Values{"path": {path}, "recursive": {strconv.FormatBool(recursive)}}
	if err := c.do(ctx, http.MethodDelete, "/v1/files", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ListFiles(ctx context.Context, path string) (*api.FileList, error) {
	return get[api.FileList](c, ctx, "/v1/files/list", url.Values{"path": {path}})
}

func (c *Client) FileInfo(ctx context.Context, path string) (*api.FileInfoResponse, error) {
	return get[api.FileInfoResponse](c, ctx, "/v1/files/info", url.Values{"path": {path}})
}

// SearchFiles finds files whose names match a glob ("*.go", "src/**/*.ts").
func (c *Client) SearchFiles(ctx context.Context, path, pattern string) (*api.FileSearch, error) {
	return get[api.FileSearch](c, ctx, "/v1/files/search", url.Values{"path": {path}, "pattern": {pattern}})
}

// FindInFiles greps text (literal, or a Go regexp when regex is true).
func (c *Client) FindInFiles(ctx context.Context, path, pattern string, regex bool) (*api.FileFind, error) {
	q := url.Values{"path": {path}, "pattern": {pattern}, "regex": {strconv.FormatBool(regex)}}
	return get[api.FileFind](c, ctx, "/v1/files/find", q)
}

func (c *Client) MakeDir(ctx context.Context, req api.PathRequest) (*api.FileInfoResponse, error) {
	return send[api.FileInfoResponse](c, ctx, http.MethodPost, "/v1/files/folder", req)
}

func (c *Client) Move(ctx context.Context, req api.MoveRequest) (*api.MoveResponse, error) {
	return send[api.MoveResponse](c, ctx, http.MethodPost, "/v1/files/move", req)
}

func (c *Client) Chmod(ctx context.Context, req api.PathRequest) (*api.FileInfoResponse, error) {
	return send[api.FileInfoResponse](c, ctx, http.MethodPost, "/v1/files/permissions", req)
}

func (c *Client) Replace(ctx context.Context, req api.ReplaceRequest) (*api.ReplaceResponse, error) {
	return send[api.ReplaceResponse](c, ctx, http.MethodPost, "/v1/files/replace", req)
}

// DownloadRaw streams a file, or a directory as a tar (Content-Type application/x-tar).
// The caller closes the response body.
func (c *Client) DownloadRaw(ctx context.Context, path string) (*http.Response, error) {
	return c.Raw(ctx, http.MethodGet, "/v1/files/raw?"+url.Values{"path": {path}}.Encode(), nil, "")
}

// UploadRaw writes body to path (mkdir -p). mode is optional ("0755").
func (c *Client) UploadRaw(ctx context.Context, path, mode string, body io.Reader) (*api.FileWritten, error) {
	q := url.Values{"path": {path}}
	setIf(q, "mode", mode)
	return c.putRaw(ctx, q, body)
}

// UploadTar extracts an uncompressed tar stream into dir.
func (c *Client) UploadTar(ctx context.Context, dir string, tar io.Reader) error {
	q := url.Values{"path": {dir}, "extract": {"1"}}
	resp, err := c.Raw(ctx, http.MethodPut, "/v1/files/raw?"+q.Encode(), tar, "application/x-tar")
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func (c *Client) putRaw(ctx context.Context, q url.Values, body io.Reader) (*api.FileWritten, error) {
	resp, err := c.Raw(ctx, http.MethodPut, "/v1/files/raw?"+q.Encode(), body, "application/octet-stream")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out api.FileWritten
	if err := decodeJSON(resp.Body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
