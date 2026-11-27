package mcp

import (
	"context"
	"errors"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

type SaveSnapshotIn struct {
	ID   string `json:"id" jsonschema:"sandbox id to save"`
	Name string `json:"name" jsonschema:"snapshot name; start new sandboxes from it with sandbox_create from=<name>"`
}

type SavedSnapshotOut struct {
	Name            string `json:"name"`
	Status          string `json:"status" jsonschema:"saving, ready or failed"`
	Error           string `json:"error,omitempty"`
	SourceSandboxID string `json:"sourceSandboxId,omitempty"`
	Type            string `json:"type,omitempty"`
	SizeBytes       int64  `json:"sizeBytes,omitempty"`
	CreatedAt       string `json:"createdAt,omitempty"`
}

type SavedSnapshotsOut struct {
	Snapshots []SavedSnapshotOut `json:"snapshots"`
}

type SnapshotOut struct {
	ID          string `json:"id"`
	Kind        string `json:"kind" jsonschema:"auto (every minute), stop or base"`
	Generation  int64  `json:"generation"`
	CreatedAt   string `json:"createdAt"`
	CompletedAt string `json:"completedAt,omitempty"`
	SizeBytes   int64  `json:"sizeBytes,omitempty"`
}

type SnapshotsOut struct {
	Snapshots []SnapshotOut `json:"snapshots"`
	HasMore   bool          `json:"hasMore,omitempty"`
}

type SnapshotListIn struct {
	ID    string `json:"id" jsonschema:"sandbox id"`
	Limit int    `json:"limit,omitempty" jsonschema:"max snapshots, newest first. Default 20"`
}

type SavedListIn struct {
	NamePrefix string `json:"namePrefix,omitempty" jsonschema:"only names starting with this"`
}

type PromptIn struct {
	ID             string `json:"id" jsonschema:"sandbox id"`
	Prompt         string `json:"prompt" jsonschema:"the task for the coding agent running inside the sandbox"`
	Provider       string `json:"provider,omitempty" jsonschema:"agent harness: claude, codex, pi, opencode, prime, kimi or mistral. Default: the account default"`
	Model          string `json:"model,omitempty" jsonschema:"provider-specific model id. Default: the harness default"`
	Effort         string `json:"effort,omitempty" jsonschema:"reasoning effort: none, low, medium, high, xhigh or max (model dependent)"`
	New            bool   `json:"new,omitempty" jsonschema:"start a new conversation instead of continuing the current one"`
	ConversationID string `json:"conversationId,omitempty" jsonschema:"continue this conversation"`
	Cwd            string `json:"cwd,omitempty" jsonschema:"working directory of the agent"`
	Wait           *bool  `json:"wait,omitempty" jsonschema:"wait for the agent to finish and return its final answer. Default true. With false, follow it with agent_events"`
}

type PromptOut struct {
	PromptID       string          `json:"promptId"`
	ConversationID string          `json:"conversationId,omitempty"`
	Status         string          `json:"status" jsonschema:"queued, running, finished, failed or interrupted"`
	Done           bool            `json:"done"`
	Provider       string          `json:"provider,omitempty"`
	Model          string          `json:"model,omitempty"`
	Result         string          `json:"result,omitempty" jsonschema:"the agent's final message"`
	Error          string          `json:"error,omitempty"`
	Usage          *api.TokenUsage `json:"usage,omitempty"`
}

type EventsIn struct {
	ID           string   `json:"id" jsonschema:"sandbox id"`
	Types        []string `json:"types,omitempty" jsonschema:"only these event types, e.g. message, tool.call, turn.completed"`
	Conversation string   `json:"conversation,omitempty" jsonschema:"only this conversation"`
	Prompt       string   `json:"prompt,omitempty" jsonschema:"only events of this prompt id"`
	After        string   `json:"after,omitempty" jsonschema:"only events after this event id (pass the last id you saw to poll for new ones)"`
	Limit        int      `json:"limit,omitempty" jsonschema:"max events. Default 50"`
}

type EventsOut struct {
	Events  []api.Event `json:"events"`
	LastID  string      `json:"lastId,omitempty" jsonschema:"pass as after to get newer events"`
	HasMore bool        `json:"hasMore,omitempty"`
}

type SteerIn struct {
	ID           string `json:"id" jsonschema:"sandbox id"`
	Message      string `json:"message" jsonschema:"guidance added to the agent's running turn"`
	Conversation string `json:"conversation,omitempty" jsonschema:"conversation to steer. Default: the current one"`
}

type SteerOut struct {
	PromptID       string `json:"promptId,omitempty"`
	ConversationID string `json:"conversationId,omitempty"`
	Mode           string `json:"mode,omitempty" jsonschema:"native (delivered mid-turn), fallback (queued as the next prompt) or late"`
	Status         string `json:"status,omitempty"`
}

type InterruptIn struct {
	ID           string `json:"id" jsonschema:"sandbox id"`
	Conversation string `json:"conversation,omitempty" jsonschema:"only this conversation. Default: every running turn"`
}

type InterruptOut struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

type EnvironmentOut struct {
	ID                  string   `json:"id"`
	Name                string   `json:"name"`
	IsDefault           bool     `json:"isDefault,omitempty"`
	Version             int      `json:"version"`
	Vars                []string `json:"vars,omitempty" jsonschema:"variable names (values are secret)"`
	Repos               []string `json:"repos,omitempty"`
	Network             string   `json:"network,omitempty"`
	HasSetup            bool     `json:"hasSetupScript,omitempty"`
	SafeForThirdParties bool     `json:"safeForThirdParties,omitempty"`
}

type EnvironmentsOut struct {
	Environments []EnvironmentOut `json:"environments"`
}

type LimitsOut struct {
	Plan               string            `json:"plan"`
	CanStart           bool              `json:"canStart"`
	StartBlockedReason string            `json:"startBlockedReason,omitempty"`
	ActiveSandboxes    int               `json:"activeSandboxes"`
	MaxActiveSandboxes int               `json:"maxActiveSandboxes"`
	MachineTypes       []api.MachineType `json:"machineTypes"`
	IncludedSeconds    int64             `json:"includedSeconds,omitempty"`
	UsedSeconds        int64             `json:"usedSeconds,omitempty"`
	SavedSnapshotsUsed int               `json:"savedSnapshotsUsed"`
	SavedSnapshotsMax  int               `json:"savedSnapshotsLimit"`
}

type Empty struct{}

func savedOut(s *api.SavedSnapshot) SavedSnapshotOut {
	return SavedSnapshotOut{Name: s.Name, Status: s.Status, Error: s.Error, SourceSandboxID: s.SourceSandboxID, Type: s.Type, SizeBytes: s.SizeBytes, CreatedAt: ts(&s.CreatedAt)}
}

func promptOut(p *api.PromptResponse, run *api.PromptRun) PromptOut {
	out := PromptOut{PromptID: p.PromptID, ConversationID: str(p.ConversationID), Status: p.Status, Provider: p.Provider, Model: str(p.Model)}
	if run != nil {
		out.Status, out.Done, out.Result, out.Error, out.Usage = run.Status, run.Done, str(run.Result), str(run.Error), run.Usage
		if run.ConversationID != nil {
			out.ConversationID = *run.ConversationID
		}
		if run.Provider != "" {
			out.Provider = run.Provider
		}
		if run.Model != nil {
			out.Model = *run.Model
		}
	}
	return out
}

func (t *tools) addMiscTools(s *sdk.Server) {
	ro := &sdk.ToolAnnotations{ReadOnlyHint: true}

	sdk.AddTool(s, &sdk.Tool{Name: "snapshot_save", Description: "Save the disk of a sandbox under a name (a saved snapshot), e.g. after installing dependencies. " +
		"New sandboxes can then start from it in seconds with sandbox_create from=<name>."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in SaveSnapshotIn) (*sdk.CallToolResult, SavedSnapshotOut, error) {
			r, err := t.c.SaveSnapshot(ctx, in.ID, in.Name)
			if err != nil {
				return nil, SavedSnapshotOut{}, toolError(err)
			}
			return nil, savedOut(&r.Snapshot), nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "snapshot_list", Description: "List the automatic snapshots of one sandbox (taken every minute and at stop), newest first.", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, in SnapshotListIn) (*sdk.CallToolResult, SnapshotsOut, error) {
			limit := in.Limit
			if limit <= 0 {
				limit = 20
			}
			l, err := t.c.SandboxSnapshots(ctx, in.ID, &client.SnapshotListOptions{Limit: limit})
			if err != nil {
				return nil, SnapshotsOut{}, toolError(err)
			}
			out := SnapshotsOut{Snapshots: []SnapshotOut{}, HasMore: l.PageInfo.HasMore}
			for _, sn := range l.Snapshots {
				o := SnapshotOut{ID: sn.ID, Kind: sn.Kind, Generation: sn.Generation, CreatedAt: ts(&sn.CreatedAt), CompletedAt: ts(sn.CompletedAt)}
				if sn.SizeBytes != nil {
					o.SizeBytes = *sn.SizeBytes
				}
				out.Snapshots = append(out.Snapshots, o)
			}
			return nil, out, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "saved_snapshot_list", Description: "List saved (named) snapshots you can start new sandboxes from.", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, in SavedListIn) (*sdk.CallToolResult, SavedSnapshotsOut, error) {
			l, err := t.c.ListSavedSnapshots(ctx, in.NamePrefix)
			if err != nil {
				return nil, SavedSnapshotsOut{}, toolError(err)
			}
			out := SavedSnapshotsOut{Snapshots: []SavedSnapshotOut{}}
			for i := range l.Snapshots {
				out.Snapshots = append(out.Snapshots, savedOut(&l.Snapshots[i]))
			}
			return nil, out, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "agent_prompt", Description: "Give a task to a coding agent (Claude Code, Codex, ...) that runs inside the sandbox with its own tools. " +
		"By default waits until the agent finishes and returns its final answer; this can take many minutes. With wait false it returns the promptId at once: follow with agent_events."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in PromptIn) (*sdk.CallToolResult, PromptOut, error) {
			if in.Prompt == "" {
				return nil, PromptOut{}, errors.New("prompt is required")
			}
			req := &api.PromptRequest{Provider: in.Provider, Prompt: in.Prompt, New: in.New, Cwd: in.Cwd}
			if in.Model != "" {
				req.Model = &in.Model
			}
			if in.Effort != "" {
				req.ReasoningEffort = &in.Effort
			}
			if in.ConversationID != "" {
				req.ConversationID = &in.ConversationID
			}
			if !wantWait(in.Wait) {
				p, err := t.c.Prompt(ctx, in.ID, req)
				if err != nil {
					return nil, PromptOut{}, toolError(err)
				}
				return nil, promptOut(p, &p.PromptRun), nil
			}
			p, run, err := t.c.PromptAndWait(ctx, in.ID, req, nil)
			if err != nil {
				if p != nil && run != nil {
					return nil, promptOut(p, run), nil // ctx ended: report progress so far
				}
				return nil, PromptOut{}, toolError(err)
			}
			return nil, promptOut(p, run), nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "agent_events", Description: "Read what the in-sandbox agent did: messages, tool calls, results and turn ends (plus sandbox lifecycle events). " +
		"Poll with after=<lastId> to get only new events.", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, in EventsIn) (*sdk.CallToolResult, EventsOut, error) {
			limit := in.Limit
			if limit <= 0 {
				limit = 50
			}
			l, err := t.c.Events(ctx, in.ID, &client.EventsOptions{Types: in.Types, Conversation: in.Conversation, Prompt: in.Prompt, After: in.After, Limit: limit})
			if err != nil {
				return nil, EventsOut{}, toolError(err)
			}
			out := EventsOut{Events: l.Events, HasMore: l.PageInfo.HasMore}
			if out.Events == nil {
				out.Events = []api.Event{}
			}
			if n := len(out.Events); n > 0 {
				out.LastID = out.Events[n-1].ID
			}
			return nil, out, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "agent_steer", Description: "Add guidance to the agent's running turn without stopping it (e.g. 'skip the integration tests')."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in SteerIn) (*sdk.CallToolResult, SteerOut, error) {
			req := &api.SteerRequest{Message: in.Message}
			if in.Conversation != "" {
				req.Conversation = &in.Conversation
			}
			r, err := t.c.Steer(ctx, in.ID, req)
			if err != nil {
				return nil, SteerOut{}, toolError(err)
			}
			return nil, SteerOut{PromptID: r.PromptID, ConversationID: r.ConversationID, Mode: r.Mode, Status: r.Status}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "agent_interrupt", Description: "Stop the agent's running turn (discarding it) in one conversation or all of them."},
		func(ctx context.Context, _ *sdk.CallToolRequest, in InterruptIn) (*sdk.CallToolResult, InterruptOut, error) {
			r, err := t.c.Interrupt(ctx, in.ID, in.Conversation)
			if err != nil {
				return nil, InterruptOut{}, toolError(err)
			}
			return nil, InterruptOut{ID: in.ID, Status: r.Status}, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "environment_list", Description: "List saved environments (variables, secret files, repositories, setup script, network policy) that sandboxes can start with via sandbox_create environment=<name>.", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, _ Empty) (*sdk.CallToolResult, EnvironmentsOut, error) {
			l, err := t.c.ListEnvironments(ctx)
			if err != nil {
				return nil, EnvironmentsOut{}, toolError(err)
			}
			out := EnvironmentsOut{Environments: []EnvironmentOut{}}
			for _, e := range l.Environments {
				o := EnvironmentOut{ID: e.ID, Name: e.Name, IsDefault: e.IsDefault, Version: e.LatestVersionNumber, HasSetup: e.SetupScript != "", SafeForThirdParties: e.SafeForThirdParties}
				for k := range e.Vars {
					o.Vars = append(o.Vars, k)
				}
				for _, r := range e.Repositories {
					o.Repos = append(o.Repos, firstNonEmpty(r.FullName, r.RepositoryID))
				}
				if e.Network != nil {
					o.Network = e.Network.Mode
				}
				out.Environments = append(out.Environments, o)
			}
			return nil, out, nil
		})

	sdk.AddTool(s, &sdk.Tool{Name: "limits", Description: "Show account limits: whether a sandbox can start now, active sandboxes vs maximum, machine types with sizes and prices, and included usage.", Annotations: ro},
		func(ctx context.Context, _ *sdk.CallToolRequest, _ Empty) (*sdk.CallToolResult, LimitsOut, error) {
			l, err := t.c.Limits(ctx)
			if err != nil {
				return nil, LimitsOut{}, toolError(err)
			}
			out := LimitsOut{Plan: l.Plan, CanStart: l.CanStart, StartBlockedReason: str(l.StartBlockedReason), ActiveSandboxes: l.ActiveSandboxes,
				MaxActiveSandboxes: l.MaxActiveSandboxes, MachineTypes: l.MachineTypes, IncludedSeconds: l.IncludedSeconds, UsedSeconds: l.UsedSeconds,
				SavedSnapshotsUsed: l.SavedSnapshots.Used, SavedSnapshotsMax: l.SavedSnapshots.Limit}
			if out.MachineTypes == nil {
				out.MachineTypes = []api.MachineType{}
			}
			return nil, out, nil
		})
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
