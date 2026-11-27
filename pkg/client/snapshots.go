package client

import (
	"context"
	"net/http"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// SnapshotListOptions pages snapshot lists.
type SnapshotListOptions struct {
	Limit  int
	Cursor string
}

func (o *SnapshotListOptions) q() map[string][]string {
	if o == nil {
		return nil
	}
	return query("limit", itoa(o.Limit), "cursor", o.Cursor)
}

// ListSnapshots lists the automatic snapshots of every sandbox of the account.
func (c *Client) ListSnapshots(ctx context.Context, o *SnapshotListOptions) (*api.SnapshotList, error) {
	var out api.SnapshotList
	return &out, c.get(ctx, "/snapshots", o.q(), &out)
}

// SandboxSnapshots lists the snapshots of one sandbox, newest first.
func (c *Client) SandboxSnapshots(ctx context.Context, id string, o *SnapshotListOptions) (*api.SnapshotList, error) {
	var out api.SnapshotList
	return &out, c.get(ctx, sbPath(id, "snapshots"), o.q(), &out)
}

// LatestSnapshot returns the newest completed snapshot of a sandbox.
func (c *Client) LatestSnapshot(ctx context.Context, id string) (*api.SnapshotResponse, error) {
	var out api.SnapshotResponse
	return &out, c.get(ctx, sbPath(id, "snapshots", "latest"), nil, &out)
}

// DeleteSandboxSnapshots deletes every snapshot of a sandbox.
func (c *Client) DeleteSandboxSnapshots(ctx context.Context, id string) (*api.DeletionResponse, error) {
	var out api.DeletionResponse
	return &out, c.del(ctx, sbPath(id, "snapshots"), nil, &out)
}

// DeleteSnapshot deletes one snapshot.
func (c *Client) DeleteSnapshot(ctx context.Context, snapshotID string) (*api.DeletionResponse, error) {
	var out api.DeletionResponse
	return &out, c.del(ctx, "/snapshots/"+esc(snapshotID), nil, &out)
}

// SnapshotTree lists the files of a snapshot under path (default /home/user).
func (c *Client) SnapshotTree(ctx context.Context, snapshotID, path string, limit int) (*api.SnapshotTree, error) {
	var out api.SnapshotTree
	return &out, c.get(ctx, "/snapshots/"+esc(snapshotID)+"/tree", query("path", path, "limit", itoa(limit)), &out)
}

// SnapshotFile streams one file of a snapshot (a folder comes back as a tar archive).
func (c *Client) SnapshotFile(ctx context.Context, snapshotID, path string) (*Artifact, error) {
	resp, err := c.send(ctx, &request{method: http.MethodGet, path: "/snapshots/" + esc(snapshotID) + "/files", query: query("path", path), accept: "*/*"})
	if err != nil {
		return nil, err
	}
	ct := resp.Header.Get("Content-Type")
	return &Artifact{ReadCloser: resp.Body, ContentType: ct, Size: resp.ContentLength, IsTar: ct == "application/x-tar"}, nil
}

// DownloadSnapshot streams a tar.gz of /home/user of the snapshot (whole: the whole filesystem).
func (c *Client) DownloadSnapshot(ctx context.Context, snapshotID string, whole bool) (*Artifact, error) {
	resp, err := c.send(ctx, &request{method: http.MethodGet, path: "/snapshots/" + esc(snapshotID) + "/download", query: query("whole", boolq(whole)), accept: "*/*"})
	if err != nil {
		return nil, err
	}
	return &Artifact{ReadCloser: resp.Body, ContentType: resp.Header.Get("Content-Type"), Size: resp.ContentLength}, nil
}

// RestoreSnapshot starts a new sandbox from an older snapshot.
func (c *Client) RestoreSnapshot(ctx context.Context, snapshotID string) (*api.SandboxResponse, error) {
	var out api.SandboxResponse
	return &out, c.do(ctx, &request{method: http.MethodPost, path: "/snapshots/" + esc(snapshotID) + "/restore", body: struct{}{}, header: idemHeader(""), idempotent: true}, &out)
}

// ---------- Saved (named) snapshots ----------

// SaveSnapshot saves the current disk of a sandbox under a name, for `new --from name`.
func (c *Client) SaveSnapshot(ctx context.Context, sandboxID, name string) (*api.SavedSnapshotResponse, error) {
	var out api.SavedSnapshotResponse
	return &out, c.post(ctx, "/saved-snapshots", &api.SavedSnapshotRequest{SandboxID: sandboxID, Name: name}, &out)
}

// ListSavedSnapshots lists saved snapshots (namePrefix optional).
func (c *Client) ListSavedSnapshots(ctx context.Context, namePrefix string) (*api.SavedSnapshotList, error) {
	var out api.SavedSnapshotList
	return &out, c.get(ctx, "/saved-snapshots", query("namePrefix", namePrefix), &out)
}

// GetSavedSnapshot returns one saved snapshot.
func (c *Client) GetSavedSnapshot(ctx context.Context, name string) (*api.SavedSnapshotResponse, error) {
	var out api.SavedSnapshotResponse
	return &out, c.get(ctx, "/saved-snapshots/"+esc(name), nil, &out)
}

// DeleteSavedSnapshot removes a saved snapshot and releases its storage.
func (c *Client) DeleteSavedSnapshot(ctx context.Context, name string) (*api.DeletionResponse, error) {
	var out api.DeletionResponse
	return &out, c.del(ctx, "/saved-snapshots/"+esc(name), nil, &out)
}

// ShareSavedSnapshot creates a share code (shown once) another account can start from.
func (c *Client) ShareSavedSnapshot(ctx context.Context, name string) (*api.SnapshotShareResponse, error) {
	var out api.SnapshotShareResponse
	return &out, c.post(ctx, "/saved-snapshots/"+esc(name)+"/shares", struct{}{}, &out)
}

// ListSnapshotShares lists the share codes of a saved snapshot.
func (c *Client) ListSnapshotShares(ctx context.Context, name string) (*api.SnapshotShareList, error) {
	var out api.SnapshotShareList
	return &out, c.get(ctx, "/saved-snapshots/"+esc(name)+"/shares", nil, &out)
}

// RevokeSnapshotShare revokes one share code.
func (c *Client) RevokeSnapshotShare(ctx context.Context, name, shareID string) (*api.SnapshotShareResponse, error) {
	var out api.SnapshotShareResponse
	return &out, c.del(ctx, "/saved-snapshots/"+esc(name)+"/shares/"+esc(shareID), nil, &out)
}
