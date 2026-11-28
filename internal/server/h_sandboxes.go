package server

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func (s *Server) sandboxResponse(r *http.Request, p *core.Principal, typ string, sbs []*store.Sandbox) api.SandboxResponse {
	out := api.SandboxResponse{Envelope: env(typ)}
	for i, sb := range sbs {
		v := s.c.View(r.Context(), p, sb)
		if i == 0 {
			out.Sandbox, out.TTLSeconds = v, sb.TTLSeconds
			out.Status = string(sb.State)
		}
		if len(sbs) > 1 {
			out.Sandboxes = append(out.Sandboxes, v)
		}
	}
	return out
}

func (s *Server) handleCreateSandbox(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	body, err := rawJSON(r)
	if err != nil {
		return err
	}
	var req api.CreateSandboxRequest
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return core.BadRequest("invalid JSON body: %v", err)
		}
	}
	res, err := s.c.Create(r.Context(), p, req, hasNull(body, "ttlSeconds"), qBool(r, "wait"))
	if err != nil {
		return err
	}
	writeJSON(w, 201, s.sandboxResponse(r, p, "sandbox.created", res.Sandboxes))
	return nil
}

func (s *Server) handleListSandboxes(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	q := r.URL.Query()
	o := core.ListOptions{Name: q.Get("name"), NamePrefix: q.Get("namePrefix"), Limit: qInt(r, "limit", 50), Cursor: q.Get("cursor"), Sort: q.Get("sort")}
	for _, st := range q["state"] {
		for _, x := range strings.Split(st, ",") {
			if x = strings.TrimSpace(x); x != "" {
				o.States = append(o.States, x)
			}
		}
	}
	for _, l := range q["label"] {
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			return core.BadRequest("label filter must be key=value")
		}
		if o.Labels == nil {
			o.Labels = map[string]string{}
		}
		o.Labels[k] = v
	}
	sbs, next, err := s.c.List(r.Context(), p, o)
	if err != nil {
		return err
	}
	limit := o.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := api.SandboxListResponse{Envelope: env("sandbox.list"), Sandboxes: sbs, PageInfo: pageInfo(next, limit)}
	if qBool(r, "deletedCost") {
		out.DeletedCost = s.c.DeletedCost(r.Context(), p, time.Now().AddDate(0, -1, 0))
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleGetSandbox(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxRead)
	if err != nil {
		return err
	}
	writeJSON(w, 200, s.sandboxResponse(r, p, "sandbox.info", []*store.Sandbox{sb}))
	return nil
}

func (s *Server) handleUpdateSandbox(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	body, err := rawJSON(r)
	if err != nil {
		return err
	}
	var req api.UpdateSandboxRequest
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return core.BadRequest("invalid JSON body: %v", err)
		}
	}
	if hasNull(body, "ttlSeconds") {
		t := true
		req.NoAutoStop = &t
	}
	sb, err := s.c.Update(r.Context(), p, r.PathValue("id"), req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, s.sandboxResponse(r, p, "sandbox.updated", []*store.Sandbox{sb}))
	return nil
}

func (s *Server) handleDeleteSandbox(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxDelete)
	if err != nil {
		return err
	}
	confirm := r.Header.Get("X-Ship-Confirm-Delete")
	if confirm != sb.ID && confirm != r.PathValue("id") {
		return core.Errf(428, "confirmation_required", "send header X-Ship-Confirm-Delete: %s to delete this sandbox and all its data", sb.ID)
	}
	d, err := s.c.Delete(r.Context(), p, sb.ID)
	if err != nil {
		return err
	}
	op := d.DeletionOperation
	writeJSON(w, 202, api.DeletionResponse{Envelope: env("sandbox.deleting"), Operation: &op})
	return nil
}

func (s *Server) statusURL(id, opID string) *string {
	u := s.c.PublicURL() + api.BasePath + "/sandboxes/" + id + "/stops/" + opID
	return &u
}

// waitState polls the sandbox until it leaves the given transitional states (?wait=1).
func (s *Server) waitState(r *http.Request, id string, transitional ...api.SandboxState) *store.Sandbox {
	deadline := time.Now().Add(3 * time.Minute)
	for {
		sb, err := s.c.Store().GetSandbox(r.Context(), id)
		if err != nil {
			return nil
		}
		busy := false
		for _, t := range transitional {
			if sb.State == t {
				busy = true
			}
		}
		if !busy || time.Now().After(deadline) {
			return sb
		}
		select {
		case <-r.Context().Done():
			return sb
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.StopRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if qBool(r, "force") {
		req.Force = true
	}
	sb, op, err := s.c.Stop(r.Context(), p, r.PathValue("id"), req.Force)
	if err != nil {
		return err
	}
	status := 202
	if qBool(r, "wait") {
		if cur := s.waitState(r, sb.ID, api.StateArchiving); cur != nil {
			sb = cur
			if cur.LastStop != nil {
				op = cur.LastStop
			}
		}
		status = 200
	}
	v := s.c.View(r.Context(), p, sb)
	writeJSON(w, status, api.LifecycleResponse{Envelope: env("sandbox.stopping"), ID: sb.ID, Status: op.Status, Sandbox: &v,
		Forced: req.Force, Operation: op, StatusURL: s.statusURL(sb.ID, op.ID)})
	return nil
}

func (s *Server) handleStopStatus(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxRead)
	if err != nil {
		return err
	}
	if sb.LastStop == nil || sb.LastStop.ID != r.PathValue("stopId") {
		return core.NotFound("stop operation")
	}
	writeJSON(w, 200, api.StopStatusResponse{Envelope: env("sandbox.stop"), ID: sb.ID, Stop: *sb.LastStop})
	return nil
}

func (s *Server) handleResume(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	body, err := rawJSON(r)
	if err != nil {
		return err
	}
	var req api.ResumeRequest
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return core.BadRequest("invalid JSON body: %v", err)
		}
	}
	if hasNull(body, "ttlSeconds") {
		req.NoAutoStop = true
	}
	wait := qBool(r, "wait")
	sb, err := s.c.Resume(r.Context(), p, r.PathValue("id"), req, wait)
	if err != nil {
		return err
	}
	v := s.c.View(r.Context(), p, sb)
	status := 202
	if sb.State.Live() {
		status = 200
	}
	writeJSON(w, status, api.LifecycleResponse{Envelope: env("sandbox.resuming"), ID: sb.ID, Status: string(sb.State), Sandbox: &v})
	return nil
}

func (s *Server) handleFork(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	body, err := rawJSON(r)
	if err != nil {
		return err
	}
	var req api.ForkRequest
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return core.BadRequest("invalid JSON body: %v", err)
		}
	}
	forks, err := s.c.Fork(r.Context(), p, r.PathValue("id"), req, hasNull(body, "ttlSeconds"), qBool(r, "wait"))
	if err != nil {
		return err
	}
	out := api.LifecycleResponse{Envelope: env("sandbox.forked"), ID: r.PathValue("id")}
	for i, f := range forks {
		v := s.c.View(r.Context(), p, f)
		if i == 0 {
			out.Sandbox, out.Status = &v, string(f.State)
		}
		out.Sandboxes = append(out.Sandboxes, v)
	}
	writeJSON(w, 201, out)
	return nil
}

func (s *Server) handleRecover(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.c.Recover(r.Context(), p, r.PathValue("id"), qBool(r, "wait"))
	if err != nil {
		return err
	}
	v := s.c.View(r.Context(), p, sb)
	writeJSON(w, 202, api.LifecycleResponse{Envelope: env("sandbox.recovering"), ID: sb.ID, Status: string(sb.State), Sandbox: &v})
	return nil
}

func (s *Server) handleShare(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	return s.setVisibility(w, r, p, "shared")
}

func (s *Server) handleUnshare(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	return s.setVisibility(w, r, p, "private")
}

func (s *Server) setVisibility(w http.ResponseWriter, r *http.Request, p *core.Principal, vis string) error {
	sb, err := s.c.SetVisibility(r.Context(), p, r.PathValue("id"), vis)
	if err != nil {
		return err
	}
	writeJSON(w, 200, s.sandboxResponse(r, p, "sandbox.updated", []*store.Sandbox{sb}))
	return nil
}

func (s *Server) handleSandboxUsage(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	since, err := qTime(r, "since")
	if err != nil {
		return err
	}
	until, err := qTime(r, "until")
	if err != nil {
		return err
	}
	u, err := s.c.SandboxUsage(r.Context(), p, r.PathValue("id"), since, until)
	if err != nil {
		return err
	}
	writeJSON(w, 200, u)
	return nil
}

// handleEvents lists events, or with follow=1 streams NDJSON forever (heartbeat every 15 s).
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxRead)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	f := store.EventFilter{SandboxID: sb.ID, ConversationID: q.Get("conversation"), PromptID: q.Get("prompt"), Limit: qInt(r, "limit", 100)}
	for _, t := range q["type"] {
		for _, x := range strings.Split(t, ",") {
			if x = strings.TrimSpace(x); x != "" {
				f.Types = append(f.Types, x)
			}
		}
	}
	if a := q.Get("after"); a != "" {
		n, err := strconv.ParseInt(strings.TrimPrefix(a, "evt_"), 10, 64)
		if err != nil {
			return core.BadRequest("after must be an event id or seq")
		}
		f.After = n
	}
	if !qBool(r, "follow") {
		evs, more, err := s.c.Events(r.Context(), f)
		if err != nil {
			return err
		}
		pi := api.PageInfo{Limit: f.Limit, HasMore: more}
		if more && len(evs) > 0 {
			c := evs[len(evs)-1].ID
			pi.NextCursor = &c
		}
		writeJSON(w, 200, api.EventList{Envelope: env("event.list"), ID: sb.ID, Events: evs, PageInfo: pi})
		return nil
	}
	ch, cancel := s.c.Follow(sb.ID)
	defer cancel()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	fl, _ := w.(http.Flusher)
	enc := json.NewEncoder(w)
	match := func(ev api.Event) bool {
		if len(f.Types) > 0 {
			ok := false
			for _, t := range f.Types {
				if t == ev.Type || (strings.HasSuffix(t, "*") && strings.HasPrefix(ev.Type, strings.TrimSuffix(t, "*"))) {
					ok = true
				}
			}
			if !ok {
				return false
			}
		}
		if f.ConversationID != "" && (ev.ConversationID == nil || *ev.ConversationID != f.ConversationID) {
			return false
		}
		if f.PromptID != "" && (ev.TaskID == nil || *ev.TaskID != f.PromptID) {
			return false
		}
		return true
	}
	last := f.After
	// Backlog, then live events (re-reading the store when the live channel overflowed).
	drain := func() error {
		for {
			f.After, f.Limit = last, 500
			evs, more, err := s.c.Events(r.Context(), f)
			if err != nil {
				return err
			}
			for _, ev := range evs {
				if err := enc.Encode(ev); err != nil {
					return err
				}
				last = ev.Seq
			}
			if !more {
				break
			}
		}
		if fl != nil {
			fl.Flush()
		}
		return nil
	}
	if err := drain(); err != nil {
		return nil
	}
	hb := time.NewTicker(15 * time.Second)
	defer hb.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case ev := <-ch:
			if ev.Seq <= last {
				continue
			}
			if ev.Seq > last+1 {
				if drain() != nil {
					return nil
				}
				continue
			}
			last = ev.Seq
			if !match(ev) {
				continue
			}
			if enc.Encode(ev) != nil {
				return nil
			}
			if fl != nil {
				fl.Flush()
			}
		case <-hb.C:
			if enc.Encode(api.Event{Type: "heartbeat", Timestamp: time.Now().UnixMilli(), Data: map[string]any{}}) != nil {
				return nil
			}
			if fl != nil {
				fl.Flush()
			}
		}
	}
}

func (s *Server) handleGetNetwork(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	n, err := s.c.NetworkInfo(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, n)
	return nil
}

func (s *Server) handleSetNetwork(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.NetworkPolicyRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	n, err := s.c.SetNetwork(r.Context(), p, r.PathValue("id"), req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, n)
	return nil
}

func (s *Server) handleHost(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.HostRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	_, hp, err := s.c.Host(r.Context(), p, r.PathValue("id"), req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.HostResponse{Envelope: env("host.exposed"), Success: true, HostedPort: hp})
	return nil
}

func (s *Server) handleListHost(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxRead)
	if err != nil {
		return err
	}
	out := api.HostListResponse{Envelope: env("host.list"), Ports: []api.HostedPort{}}
	for _, hp := range sb.HostedPorts {
		if !hp.Hidden {
			out.Ports = append(out.Ports, s.c.HostedPortView(sb, hp))
		}
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleUnhost(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil {
		return core.BadRequest("port must be a number")
	}
	if err := s.c.Unhost(r.Context(), p, r.PathValue("id"), port); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("host.hidden"), Success: true})
	return nil
}

// handleDesktop starts the desktop. The stream is the body's "stream" or ?stream=
// (selkies by default, vnc for noVNC).
func (s *Server) handleDesktop(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.DesktopStreamRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if q := r.URL.Query().Get("stream"); q != "" {
		req.Stream = q
	}
	out, err := s.c.DesktopStream(r.Context(), p, r.PathValue("id"), req)
	if err != nil {
		return err
	}
	if !qBool(r, "vnc") {
		out.VNCURL = nil
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleSSHKey(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.SSHKeyRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	out, err := s.c.AddSSHKey(r.Context(), p, r.PathValue("id"), req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleSandboxSnapshots(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	l, err := s.c.SandboxSnapshots(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.SnapshotList{Envelope: env("snapshot.list"), Snapshots: l, PageInfo: api.PageInfo{Limit: len(l)}})
	return nil
}

func (s *Server) handleLatestSnapshot(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sn, err := s.c.LatestSnapshot(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.SnapshotResponse{Envelope: env("snapshot.info"), Snapshot: sn})
	return nil
}

func (s *Server) handleDeleteSandboxSnapshots(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	ds, err := s.c.DeleteSandboxSnapshots(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	out := api.DeletionResponse{Envelope: env("snapshot.deleting"), Operations: []api.DeletionOperation{}}
	for _, d := range ds {
		out.Operations = append(out.Operations, d.DeletionOperation)
	}
	writeJSON(w, 202, out)
	return nil
}
