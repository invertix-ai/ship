package client

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Prompt queues a prompt for the integrated coding agent of the sandbox.
func (c *Client) Prompt(ctx context.Context, id string, req *api.PromptRequest) (*api.PromptResponse, error) {
	var out api.PromptResponse
	return &out, c.do(ctx, &request{method: http.MethodPost, path: sbPath(id, "prompt"), body: req, noRetry: true}, &out)
}

// GetPrompt returns the run of one prompt.
func (c *Client) GetPrompt(ctx context.Context, id, promptID string) (*api.PromptResponse, error) {
	var out api.PromptResponse
	return &out, c.get(ctx, sbPath(id, "prompts", esc(promptID)), nil, &out)
}

// WaitPrompt polls a prompt until it is done and returns its final run.
func (c *Client) WaitPrompt(ctx context.Context, id, promptID string) (*api.PromptRun, error) {
	delay := 500 * time.Millisecond
	for {
		p, err := c.GetPrompt(ctx, id, promptID)
		if err != nil {
			return nil, err
		}
		if p.PromptRun.Done {
			return &p.PromptRun, nil
		}
		select {
		case <-ctx.Done():
			return &p.PromptRun, ctx.Err()
		case <-time.After(delay):
		}
		if delay < 3*time.Second {
			delay += 250 * time.Millisecond
		}
	}
}

// EventsOptions filters sandbox events.
type EventsOptions struct {
	Types        []string // event types; empty = all
	Conversation string
	Prompt       string
	After        string // event id; only newer events
	Limit        int
}

func (o *EventsOptions) values() url.Values {
	q := query()
	if o == nil {
		return q
	}
	q = query("conversation", o.Conversation, "prompt", o.Prompt, "after", o.After, "limit", itoa(o.Limit))
	for _, t := range o.Types {
		q.Add("type", t)
	}
	return q
}

// Events returns one page of events of a sandbox.
func (c *Client) Events(ctx context.Context, id string, o *EventsOptions) (*api.EventList, error) {
	var out api.EventList
	return &out, c.get(ctx, sbPath(id, "events"), o.values(), &out)
}

// FollowEvents streams events (NDJSON) as they happen. Heartbeat events arrive every 15 s.
// The stream never ends by itself: cancel ctx or Close it.
func (c *Client) FollowEvents(ctx context.Context, id string, o *EventsOptions) (*Stream[api.Event], error) {
	q := o.values()
	q.Set("follow", "1")
	resp, err := c.send(ctx, &request{method: http.MethodGet, path: sbPath(id, "events"), query: q, accept: "application/x-ndjson"})
	if err != nil {
		return nil, err
	}
	return newStream[api.Event](resp.Body), nil
}

// PromptAndWait queues a prompt, calls onEvent for each event of the prompt while it runs
// (onEvent may be nil), and returns the final run with its result.
func (c *Client) PromptAndWait(ctx context.Context, id string, req *api.PromptRequest, onEvent func(*api.Event)) (*api.PromptResponse, *api.PromptRun, error) {
	p, err := c.Prompt(ctx, id, req)
	if err != nil {
		return nil, nil, err
	}
	if onEvent != nil {
		if s, err := c.FollowEvents(ctx, id, &EventsOptions{Prompt: p.PromptID}); err == nil {
			for {
				ev, err := s.Next()
				if err == io.EOF || err != nil {
					break
				}
				if ev.Type == "heartbeat" {
					continue
				}
				if ev.TaskID != nil && *ev.TaskID != p.PromptID {
					continue
				}
				onEvent(ev)
				if ev.Type == "turn.completed" || ev.Type == "turn.failed" || ev.Type == "turn.interrupted" {
					break
				}
			}
			s.Close()
		}
	}
	run, err := c.WaitPrompt(ctx, id, p.PromptID)
	return p, run, err
}

// Conversations lists the agent conversations of a sandbox.
func (c *Client) Conversations(ctx context.Context, id string) (*api.ConversationList, error) {
	var out api.ConversationList
	return &out, c.get(ctx, sbPath(id, "conversations"), nil, &out)
}

// Steer adds a message to the running turn.
func (c *Client) Steer(ctx context.Context, id string, req *api.SteerRequest) (*api.SteerResponse, error) {
	var out api.SteerResponse
	q := query()
	if req.Conversation != nil {
		q.Set("conversation", *req.Conversation)
	}
	return &out, c.do(ctx, &request{method: http.MethodPost, path: sbPath(id, "steer"), query: q, body: req, noRetry: true}, &out)
}

// Interrupt discards the running turn (of one conversation, or all when conversation is "").
func (c *Client) Interrupt(ctx context.Context, id, conversation string) (*api.LifecycleResponse, error) {
	var out api.LifecycleResponse
	return &out, c.do(ctx, &request{method: http.MethodPost, path: sbPath(id, "interrupt"), query: query("conversation", conversation), body: struct{}{}}, &out)
}

// ProviderModels lists the agent harnesses and their models.
func (c *Client) ProviderModels(ctx context.Context) (*api.ProviderModels, error) {
	var out api.ProviderModels
	return &out, c.get(ctx, "/provider-models", nil, &out)
}
