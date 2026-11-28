package mcp

import (
	"context"
	"errors"
	"fmt"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

// toolError turns an API error into a tool error message the model can act on.
func toolError(err error) error {
	if err == nil {
		return nil
	}
	e, ok := client.AsError(err)
	if !ok {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("timed out waiting: %v (the operation may still finish; check again with sandbox_get or command_status)", err)
		}
		return err
	}
	msg := fmt.Sprintf("Ship API error: %s (code %s, status %d)", e.Message, e.Code, e.Status)
	switch {
	case e.Status == 404:
		msg += ". Check the id (sandbox_list lists sandboxes)."
	case e.Status == 401 || e.Status == 403:
		msg += ". The API key is missing, expired or lacks this permission."
	case e.Status == 409:
		msg += ". The sandbox may be in the wrong state (stopped sandboxes need sandbox_resume first)."
	case e.Status == 429 || e.Status == 503:
		if e.RetryAfter > 0 {
			msg += fmt.Sprintf(". Retry after %s.", e.RetryAfter)
		} else {
			msg += ". Retry shortly."
		}
	}
	return errors.New(msg)
}

// SandboxSummary is the compact view of a sandbox returned by the tools.
type SandboxSummary struct {
	ID           string            `json:"id"`
	Name         string            `json:"name,omitempty"`
	State        string            `json:"state" jsonschema:"provisioning, ready, idle, running (agent prompt), archiving, archived (stopped) or error"`
	Type         string            `json:"type,omitempty"`
	VCPU         int               `json:"vcpu,omitempty"`
	MemoryGB     int               `json:"memoryGB,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	Error        string            `json:"error,omitempty"`
	URL          string            `json:"url,omitempty"`
	IP           string            `json:"ip,omitempty"`
	AutoStopAt   string            `json:"autoStopAt,omitempty" jsonschema:"when the sandbox stops by itself (RFC 3339); empty = never"`
	CreatedAt    string            `json:"createdAt,omitempty"`
	ForkedFrom   string            `json:"forkedFrom,omitempty"`
	FromSnapshot string            `json:"fromSnapshot,omitempty"`
	Network      string            `json:"network,omitempty"`
	HostedPorts  []PortInfo        `json:"hostedPorts,omitempty"`
	CostDollars  float64           `json:"costDollars,omitempty"`
}

// PortInfo is one exposed port.
type PortInfo struct {
	Port        int    `json:"port"`
	URL         string `json:"url"`
	Access      string `json:"access,omitempty"`
	Protocol    string `json:"protocol,omitempty"`
	RawEndpoint string `json:"rawEndpoint,omitempty"`
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func ts(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func summarize(s *api.Sandbox) SandboxSummary {
	out := SandboxSummary{
		ID: s.ID, Name: s.Name, State: string(s.State), Type: s.Type, VCPU: s.VCPU, MemoryGB: s.MemoryGB,
		Labels: s.Labels, Error: str(s.Error), URL: str(s.URL), IP: str(s.IP), AutoStopAt: ts(s.ArchiveAfter),
		CreatedAt: ts(&s.CreatedAt), ForkedFrom: str(s.ForkedFrom), FromSnapshot: str(s.FromSnapshot),
		Network: s.Network.Mode, CostDollars: s.Cost.Dollars,
	}
	for _, p := range s.HostedPorts {
		out.HostedPorts = append(out.HostedPorts, portInfo(&p))
	}
	return out
}

func portInfo(p *api.HostedPort) PortInfo {
	return PortInfo{Port: p.Port, URL: p.URL, Access: p.Access, Protocol: p.Protocol, RawEndpoint: str(p.RawEndpoint)}
}

// ---------- inputs and outputs ----------

type SandboxID struct {
	ID string `json:"id" jsonschema:"sandbox id (from sandbox_create or sandbox_list)"`
}

type CreateIn struct {
	Type        string            `json:"type,omitempty" jsonschema:"machine size: small, default (medium), large or xlarge. Default: default"`
	Name        string            `json:"name,omitempty" jsonschema:"display name"`
	Labels      map[string]string `json:"labels,omitempty" jsonschema:"key/value labels to find the sandbox later"`
	Env         map[string]string `json:"env,omitempty" jsonschema:"environment variables set in the sandbox"`
	Environment string            `json:"environment,omitempty" jsonschema:"name or id of a saved environment (secrets, repos, setup script). Default: the account default"`
	From        string            `json:"from,omitempty" jsonschema:"saved snapshot name or share code (shc_...) to start from"`
	TTLSeconds  int               `json:"ttlSeconds,omitempty" jsonschema:"seconds until auto-stop. Default 3600"`
	NoAutoStop  bool              `json:"noAutoStop,omitempty" jsonschema:"never auto-stop (remember to delete it)"`
	Network     string            `json:"network,omitempty" jsonschema:"outbound policy: open (default), deny, or allow (only the allow list)"`
	Allow       []string          `json:"allow,omitempty" jsonschema:"domains (*.example.com), IPs or CIDRs reachable when network is allow"`
	Wait        *bool             `json:"wait,omitempty" jsonschema:"wait until the sandbox is ready. Default true"`
}

type SandboxOut struct {
	Sandbox SandboxSummary `json:"sandbox"`
}

type SandboxesOut struct {
	Sandboxes []SandboxSummary `json:"sandboxes"`
}

type ListIn struct {
	State  string            `json:"state,omitempty" jsonschema:"filter by state, comma-separated (e.g. ready,idle or archived)"`
	Labels map[string]string `json:"labels,omitempty" jsonschema:"only sandboxes with all these labels"`
	All    bool              `json:"all,omitempty" jsonschema:"include sandboxes of other org members you can see"`
}

type StopIn struct {
	ID    string `json:"id" jsonschema:"sandbox id"`
	Force bool   `json:"force,omitempty" jsonschema:"stop without waiting for a clean snapshot"`
	Wait  bool   `json:"wait,omitempty" jsonschema:"wait until stopped. Default false"`
}

type ResumeIn struct {
	ID   string `json:"id" jsonschema:"sandbox id"`
	Type string `json:"type,omitempty" jsonschema:"resume on another machine size"`
	Wait *bool  `json:"wait,omitempty" jsonschema:"wait until ready. Default true"`
}

type ForkIn struct {
	ID    string `json:"id" jsonschema:"sandbox id to copy (it is not changed)"`
	Count int    `json:"count,omitempty" jsonschema:"number of forks. Default 1"`
	Name  string `json:"name,omitempty" jsonschema:"name of the fork(s)"`
	Type  string `json:"type,omitempty" jsonschema:"machine size of the fork(s)"`
	Wait  *bool  `json:"wait,omitempty" jsonschema:"wait until every fork is ready. Default true"`
	Cold  bool   `json:"cold,omitempty" jsonschema:"copy only the disk and boot. Default: a running sandbox is copied live, with memory and running programs"`
}

type DeleteOut struct {
	ID      string `json:"id"`
	Deleted bool   `json:"deleted"`
	Status  string `json:"status,omitempty"`
}

type ExtendIn struct {
	ID         string `json:"id" jsonschema:"sandbox id"`
	Hours      int    `json:"hours,omitempty" jsonschema:"auto-stop this many hours from now"`
	Minutes    int    `json:"minutes,omitempty" jsonschema:"plus this many minutes"`
	NoAutoStop bool   `json:"noAutoStop,omitempty" jsonschema:"never auto-stop"`
}

func wantWait(p *bool) bool { return p == nil || *p }

func (t *tools) addSandboxTools(s *sdk.Server) {
	sdk.AddTool(s, &sdk.Tool{Name: "sandbox_create", Description: "Create a new cloud sandbox (an isolated Ubuntu VM with root, Docker and network). " +
		"By default it waits until the sandbox is ready and returns its id, which every other tool takes. It auto-stops after 1 hour unless ttlSeconds or noAutoStop is set. " +
		"Use `from` to start from a saved snapshot with dependencies preinstalled."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in CreateIn) (*sdk.CallToolResult, SandboxOut, error) {
			req := &api.CreateSandboxRequest{Type: in.Type, Name: in.Name, Labels: in.Labels, Env: in.Env, Environment: in.Environment, From: in.From, NoAutoStop: in.NoAutoStop}
			if in.TTLSeconds > 0 {
				req.TTLSeconds = &in.TTLSeconds
			}
			if in.Network != "" || len(in.Allow) > 0 {
				mode := in.Network
				if mode == "" {
					mode = "allow"
				}
				req.Network = &api.NetworkPolicyRequest{Mode: mode, Allow: in.Allow}
			}
			res, err := t.c.CreateSandbox(ctx, req)
			if err != nil {
				return nil, SandboxOut{}, toolError(err)
			}
			sb := &res.Sandbox
			if wantWait(in.Wait) {
				if sb, err = t.c.WaitReady(ctx, sb.ID); err != nil {
					return nil, SandboxOut{}, toolError(err)
				}
			}
			return nil, SandboxOut{Sandbox: summarize(sb)}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "sandbox_list", Description: "List your sandboxes with their state, size, labels and auto-stop time. Use it to find an existing sandbox before creating a new one.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, _ *sdk.CallToolRequest, in ListIn) (*sdk.CallToolResult, SandboxesOut, error) {
			list, err := t.c.ListAllSandboxes(ctx, &client.ListSandboxesOptions{State: in.State, Labels: in.Labels, All: in.All})
			if err != nil {
				return nil, SandboxesOut{}, toolError(err)
			}
			out := SandboxesOut{Sandboxes: []SandboxSummary{}}
			for i := range list {
				out.Sandboxes = append(out.Sandboxes, summarize(&list[i]))
			}
			return nil, out, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "sandbox_get", Description: "Get one sandbox: state, IP, exposed ports, auto-stop time and cost so far.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, _ *sdk.CallToolRequest, in SandboxID) (*sdk.CallToolResult, SandboxOut, error) {
			sb, err := t.c.GetSandbox(ctx, in.ID)
			if err != nil {
				return nil, SandboxOut{}, toolError(err)
			}
			return nil, SandboxOut{Sandbox: summarize(sb)}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "sandbox_stop", Description: "Stop a sandbox. Its disk is kept (running processes end) and sandbox_resume starts it again. Stopped sandboxes cost nothing but storage."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in StopIn) (*sdk.CallToolResult, SandboxOut, error) {
			res, err := t.c.StopSandbox(ctx, in.ID, in.Force)
			if err != nil {
				return nil, SandboxOut{}, toolError(err)
			}
			var sb *api.Sandbox
			if in.Wait {
				sb, err = t.c.WaitStopped(ctx, in.ID)
			} else if res.Sandbox != nil {
				sb = res.Sandbox
			} else {
				sb, err = t.c.GetSandbox(ctx, in.ID)
			}
			if err != nil {
				return nil, SandboxOut{}, toolError(err)
			}
			return nil, SandboxOut{Sandbox: summarize(sb)}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "sandbox_resume", Description: "Start a stopped sandbox again from its disk. Waits until ready by default."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in ResumeIn) (*sdk.CallToolResult, SandboxOut, error) {
			res, err := t.c.ResumeSandbox(ctx, in.ID, &api.ResumeRequest{Type: in.Type})
			if err != nil {
				return nil, SandboxOut{}, toolError(err)
			}
			sb := res.Sandbox
			if wantWait(in.Wait) || sb == nil {
				if wantWait(in.Wait) {
					sb, err = t.c.WaitReady(ctx, in.ID)
				} else {
					sb, err = t.c.GetSandbox(ctx, in.ID)
				}
				if err != nil {
					return nil, SandboxOut{}, toolError(err)
				}
			}
			return nil, SandboxOut{Sandbox: summarize(sb)}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "sandbox_fork", Description: "Copy a sandbox (files, installed packages, and state; a running sandbox also its memory, running programs and desktop) into one or more new sandboxes. " +
		"Use it to try alternatives or run test shards in parallel from the same setup. The source is not changed. Waits until the forks are ready by default."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in ForkIn) (*sdk.CallToolResult, SandboxesOut, error) {
			res, err := t.c.ForkSandbox(ctx, in.ID, &api.ForkRequest{Count: in.Count, Name: in.Name, Type: in.Type, Cold: in.Cold})
			if err != nil {
				return nil, SandboxesOut{}, toolError(err)
			}
			forks := res.Sandboxes
			if len(forks) == 0 && res.Sandbox != nil {
				forks = []api.Sandbox{*res.Sandbox}
			}
			out := SandboxesOut{Sandboxes: []SandboxSummary{}}
			for i := range forks {
				sb := &forks[i]
				if wantWait(in.Wait) {
					if sb, err = t.c.WaitReady(ctx, sb.ID); err != nil {
						return nil, SandboxesOut{}, toolError(err)
					}
				}
				out.Sandboxes = append(out.Sandboxes, summarize(sb))
			}
			return nil, out, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "sandbox_delete", Description: "Delete a sandbox and its disk for good. Do this when you are done with a sandbox. Cannot be undone.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: ptr(true), IdempotentHint: true}},
		func(ctx context.Context, _ *sdk.CallToolRequest, in SandboxID) (*sdk.CallToolResult, DeleteOut, error) {
			res, err := t.c.DeleteSandbox(ctx, in.ID)
			if err != nil {
				return nil, DeleteOut{}, toolError(err)
			}
			out := DeleteOut{ID: in.ID, Deleted: true}
			if res.Operation != nil {
				out.Status = res.Operation.Status
			}
			return nil, out, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "sandbox_extend", Description: "Push back the auto-stop of a sandbox: it will stop hours+minutes from now. Or set noAutoStop to keep it running until stopped or deleted."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in ExtendIn) (*sdk.CallToolResult, SandboxOut, error) {
			req := &api.UpdateSandboxRequest{}
			if in.NoAutoStop {
				req.NoAutoStop = ptr(true)
			} else {
				secs := in.Hours*3600 + in.Minutes*60
				if secs <= 0 {
					return nil, SandboxOut{}, errors.New("give hours and/or minutes greater than 0, or noAutoStop: true")
				}
				req.TTLSeconds = &secs
			}
			sb, err := t.c.UpdateSandbox(ctx, in.ID, req)
			if err != nil {
				return nil, SandboxOut{}, toolError(err)
			}
			return nil, SandboxOut{Sandbox: summarize(sb)}, nil
		})
}
