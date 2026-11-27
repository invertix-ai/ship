package client

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// CallOption tunes one call.
type CallOption func(*request)

// IdempotencyKey sets the Idempotency-Key header (create and fork generate one when unset,
// so their automatic retries never make two sandboxes).
func IdempotencyKey(key string) CallOption {
	return func(r *request) {
		if r.header == nil {
			r.header = http.Header{}
		}
		r.header.Set(api.HeaderIdempotencyKey, key)
	}
}

func apply(r *request, opts []CallOption) *request {
	for _, o := range opts {
		o(r)
	}
	return r
}

// ListSandboxesOptions filters GET /sandboxes.
type ListSandboxesOptions struct {
	State      string            // comma-separated states
	Name       string            // exact name
	NamePrefix string            //
	Labels     map[string]string // label=k=v, all must match
	Limit      int
	Cursor     string
	Sort       string
	All        bool // include every sandbox you can see in the org, not only yours
}

// ListSandboxes lists one page of sandboxes.
func (c *Client) ListSandboxes(ctx context.Context, o *ListSandboxesOptions) (*api.SandboxListResponse, error) {
	q := url.Values{}
	if o != nil {
		q = query("state", o.State, "name", o.Name, "namePrefix", o.NamePrefix,
			"limit", itoa(o.Limit), "cursor", o.Cursor, "sort", o.Sort, "all", boolq(o.All))
		for k, v := range o.Labels {
			q.Add("label", k+"="+v)
		}
	}
	var out api.SandboxListResponse
	return &out, c.get(ctx, "/sandboxes", q, &out)
}

// ListAllSandboxes follows the cursor and returns every sandbox.
func (c *Client) ListAllSandboxes(ctx context.Context, o *ListSandboxesOptions) ([]api.Sandbox, error) {
	opts := ListSandboxesOptions{}
	if o != nil {
		opts = *o
	}
	var all []api.Sandbox
	for {
		page, err := c.ListSandboxes(ctx, &opts)
		if err != nil {
			return all, err
		}
		all = append(all, page.Sandboxes...)
		if !page.PageInfo.HasMore || page.PageInfo.NextCursor == nil || *page.PageInfo.NextCursor == "" {
			return all, nil
		}
		opts.Cursor = *page.PageInfo.NextCursor
	}
}

// CreateSandbox creates one or more sandboxes (POST /sandboxes). It returns as soon as the
// sandbox exists (state provisioning); call WaitReady to wait.
func (c *Client) CreateSandbox(ctx context.Context, req *api.CreateSandboxRequest, opts ...CallOption) (*api.SandboxResponse, error) {
	if req == nil {
		req = &api.CreateSandboxRequest{}
	}
	r := apply(&request{method: http.MethodPost, path: "/sandboxes", body: req, header: idemHeader(""), idempotent: true}, opts)
	var out api.SandboxResponse
	return &out, c.do(ctx, r, &out)
}

// GetSandbox returns one sandbox.
func (c *Client) GetSandbox(ctx context.Context, id string) (*api.Sandbox, error) {
	var out api.SandboxResponse
	if err := c.get(ctx, sbPath(id), nil, &out); err != nil {
		return nil, err
	}
	return &out.Sandbox, nil
}

// UpdateSandbox renames, relabels or extends a sandbox (PATCH /sandboxes/{id}).
func (c *Client) UpdateSandbox(ctx context.Context, id string, req *api.UpdateSandboxRequest) (*api.Sandbox, error) {
	var out api.SandboxResponse
	if err := c.patch(ctx, sbPath(id), req, &out); err != nil {
		return nil, err
	}
	return &out.Sandbox, nil
}

// DeleteSandbox deletes a sandbox and its disks. It sends the confirmation header itself.
func (c *Client) DeleteSandbox(ctx context.Context, id string) (*api.DeletionResponse, error) {
	var out api.DeletionResponse
	r := &request{method: http.MethodDelete, path: sbPath(id), header: http.Header{api.HeaderConfirmDelete: []string{id}}}
	return &out, c.do(ctx, r, &out)
}

// StopSandbox stops (archives) a sandbox. The disk is kept; ResumeSandbox starts it again.
func (c *Client) StopSandbox(ctx context.Context, id string, force bool) (*api.LifecycleResponse, error) {
	var out api.LifecycleResponse
	return &out, c.post(ctx, sbPath(id, "stop"), &api.StopRequest{Force: force}, &out)
}

// StopStatus returns the state of a stop operation.
func (c *Client) StopStatus(ctx context.Context, id, stopID string) (*api.StopStatusResponse, error) {
	var out api.StopStatusResponse
	return &out, c.get(ctx, sbPath(id, "stops", esc(stopID)), nil, &out)
}

// ResumeSandbox starts a stopped sandbox.
func (c *Client) ResumeSandbox(ctx context.Context, id string, req *api.ResumeRequest) (*api.LifecycleResponse, error) {
	if req == nil {
		req = &api.ResumeRequest{}
	}
	var out api.LifecycleResponse
	return &out, c.post(ctx, sbPath(id, "resume"), req, &out)
}

// ForkSandbox copies a sandbox (disk and, when live, a consistent snapshot) into new ones.
func (c *Client) ForkSandbox(ctx context.Context, id string, req *api.ForkRequest, opts ...CallOption) (*api.LifecycleResponse, error) {
	if req == nil {
		req = &api.ForkRequest{}
	}
	r := apply(&request{method: http.MethodPost, path: sbPath(id, "fork"), body: req, header: idemHeader(""), idempotent: true}, opts)
	var out api.LifecycleResponse
	return &out, c.do(ctx, r, &out)
}

// RecoverSandbox restarts the machine of a degraded or errored sandbox from its disk.
func (c *Client) RecoverSandbox(ctx context.Context, id string) (*api.LifecycleResponse, error) {
	var out api.LifecycleResponse
	return &out, c.post(ctx, sbPath(id, "recover"), struct{}{}, &out)
}

// ShareSandbox lets every member of the org use the sandbox.
func (c *Client) ShareSandbox(ctx context.Context, id string) (*api.SandboxResponse, error) {
	var out api.SandboxResponse
	return &out, c.post(ctx, sbPath(id, "share"), struct{}{}, &out)
}

// UnshareSandbox makes the sandbox private to its creator.
func (c *Client) UnshareSandbox(ctx context.Context, id string) (*api.SandboxResponse, error) {
	var out api.SandboxResponse
	return &out, c.post(ctx, sbPath(id, "unshare"), struct{}{}, &out)
}

// SandboxUsage returns the compute usage of one sandbox. Zero times are omitted.
func (c *Client) SandboxUsage(ctx context.Context, id string, since, until time.Time) (*api.SandboxUsageResponse, error) {
	var out api.SandboxUsageResponse
	return &out, c.get(ctx, sbPath(id, "usage"), timeRange(since, until), &out)
}

func timeRange(since, until time.Time) url.Values {
	q := url.Values{}
	if !since.IsZero() {
		q.Set("since", since.UTC().Format(time.RFC3339))
	}
	if !until.IsZero() {
		q.Set("until", until.UTC().Format(time.RFC3339))
	}
	return q
}

// GetNetwork returns the network policy of a sandbox.
func (c *Client) GetNetwork(ctx context.Context, id string) (*api.NetworkResponse, error) {
	var out api.NetworkResponse
	return &out, c.get(ctx, sbPath(id, "network"), nil, &out)
}

// SetNetwork replaces the network policy of a sandbox. Mode "environment" follows the environment.
func (c *Client) SetNetwork(ctx context.Context, id string, req *api.NetworkPolicyRequest) (*api.NetworkResponse, error) {
	var out api.NetworkResponse
	return &out, c.put(ctx, sbPath(id, "network"), req, &out)
}
