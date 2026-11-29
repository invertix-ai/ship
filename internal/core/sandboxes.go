package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/invertix-ai/ship/internal/runtime"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

// SandboxFor loads a sandbox by id (or name within the org) and checks that p may perform
// action on it.
func (c *Core) SandboxFor(ctx context.Context, p *Principal, ref, action string) (*store.Sandbox, error) {
	if err := p.Require(action); err != nil {
		return nil, err
	}
	sb, err := c.st.GetSandbox(ctx, ref)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if err != nil || sb.Deleted {
		page, _, lerr := c.st.ListSandboxes(ctx, store.SandboxFilter{OrgID: p.OrgID(), Name: ref, Limit: 2})
		if lerr != nil || len(page) == 0 {
			return nil, NotFound("sandbox")
		}
		if len(page) > 1 {
			return nil, Conflict("ambiguous_name", "several sandboxes are named %q; use the id", ref)
		}
		sb = &page[0]
	}
	if err := c.canSee(p, sb); err != nil {
		return nil, err
	}
	if err := p.sandboxInScope(sb); err != nil {
		return nil, err
	}
	if c.access(p, sb) == "view" && action != ActSandboxRead && action != ActSnapshotRead {
		return nil, Forbidden("forbidden", "you have view access to this sandbox")
	}
	return sb, nil
}

func (c *Core) canSee(p *Principal, sb *store.Sandbox) error {
	if b := p.BoundSandbox(); b != "" && b == sb.ID {
		return nil
	}
	if sb.OrgID != p.OrgID() {
		return NotFound("sandbox")
	}
	if sb.CreatedByID != p.UserID() && sb.Visibility != "shared" && !(p.Role == "owner" && p.Org.Type == "org") {
		return NotFound("sandbox")
	}
	return nil
}

func (c *Core) access(p *Principal, sb *store.Sandbox) string {
	if p == nil || sb.CreatedByID == p.UserID() {
		return "owner"
	}
	if p.Role == "owner" {
		return "use"
	}
	if sb.Visibility == "shared" {
		return "use"
	}
	return "view"
}

// canExecOn reports whether p may run commands in sb.
func (c *Core) canExecOn(p *Principal, sb *store.Sandbox) bool {
	return p != nil && p.Can(ActSandboxExec) && p.sandboxInScope(sb) == nil && c.access(p, sb) != "view"
}

// View converts a sandbox record to the API shape for p (p may be nil for webhooks).
func (c *Core) View(ctx context.Context, p *Principal, sb *store.Sandbox) api.Sandbox {
	return c.view(ctx, p, sb)
}

func (c *Core) view(ctx context.Context, p *Principal, sb *store.Sandbox) api.Sandbox {
	sz := c.cfg.Sizes[sb.Type]
	dash := c.cfg.PublicURL + "/sandboxes/" + sb.ID
	out := api.Sandbox{
		ID: sb.ID, Name: sb.Name, State: sb.State, Error: sb.Error, Labels: sb.Labels, Health: sb.Health,
		HealthReason: sb.HealthReason, DegradedSince: sb.DegradedAt, Hydrated: sb.Hydrated, HydratedAt: sb.HydratedAt,
		Type: sb.Type, VCPU: sz.VCPU, MemoryGB: sz.MemoryGB, DiskGB: sz.DiskGB, BillingMultiplier: c.multiplier(sb.Type),
		MachineProvider: sb.Provider, Node: sb.Node, Subdomain: sb.Subdomain, URL: &dash, IPv6: sb.IPv6,
		SSHEndpoint: sb.SSHEndpoint, CreatedAt: sb.CreatedAt, UpdatedAt: sb.UpdatedAt, StoppedAt: sb.StoppedAt,
		ArchiveAfter: sb.ArchiveAfter, TTLSeconds: sb.TTLSeconds, DataExpiredAt: sb.DataExpiredAt,
		DesktopAvailable: true, Snapshots: sb.Snapshots, Monitoring: sb.Monitoring, Network: sb.Network,
		SnapshotAvailable: sb.SourceSnapshot != "" && sb.DataExpiredAt == nil, SnapshotCompletedAt: sb.SnapshotCompletedAt,
		EnvironmentID: sb.EnvironmentID, EnvironmentVersion: sb.EnvironmentVersion, ForkedFrom: sb.ForkedFrom,
		FromSnapshot: sb.FromSnapshot, Access: c.access(p, sb), Visibility: sb.Visibility,
	}
	// The private IPv4 address only goes to callers who could read it from inside the
	// sandbox anyway (ip addr): exec scope and more than view access. Webhooks (p nil) and
	// read-only keys do not get it.
	if c.canExecOn(p, sb) {
		out.IP = sb.IP
	}
	if out.Labels == nil {
		out.Labels = map[string]string{}
	}
	if out.Network.Allow == nil {
		out.Network.Allow = []string{}
	}
	if out.Network.InboundAllow == nil {
		out.Network.InboundAllow = []string{}
	}
	if sb.CreatedByID != "" {
		id, login := sb.CreatedByID, sb.CreatedBy
		out.CreatedByID, out.CreatedBy = &id, &login
	}
	if org, err := c.st.GetOrg(ctx, sb.OrgID); err == nil && org.Type == "org" {
		out.Team = &api.TeamRef{ID: org.ID, Name: org.Name}
	}
	for _, hp := range sb.HostedPorts {
		if !hp.Hidden {
			out.HostedPorts = append(out.HostedPorts, c.HostedPortView(sb, hp))
		}
	}
	if sb.DesktopStarted && sb.State.Live() {
		u := c.desktopURL(sb, false)
		out.DesktopURL = &u
	}
	out.Cost = c.sandboxCost(ctx, sb)
	return out
}

func (c *Core) multiplier(typ string) float64 {
	base := c.cfg.Sizes[c.cfg.Defaults.Type].PricePerHour
	if base == 0 {
		return 1
	}
	return roundTo(c.cfg.Sizes[typ].PricePerHour/base, 4)
}

// ---------- create ----------

// CreateResult is the answer of Create: one sandbox, or several when count > 1.
type CreateResult struct {
	Sandboxes []*store.Sandbox
}

// Create validates the request, applies limits and starts the boot in the background.
// When wait is true it blocks until the sandbox(es) are ready or failed.
func (c *Core) Create(ctx context.Context, p *Principal, req api.CreateSandboxRequest, ttlNull bool, wait bool) (*CreateResult, error) {
	if err := p.Require(ActSandboxCreate); err != nil {
		return nil, err
	}
	if p.BoundSandbox() != "" {
		return nil, Forbidden("sandbox_bound", "a sandbox-bound key cannot create sandboxes")
	}
	if p.User.Status != "active" {
		return nil, Forbidden("account_"+p.User.Status, "account is %s", p.User.Status)
	}
	if req.Org != "" && req.Org != p.OrgID() {
		o, _, err := c.resolveOrg(ctx, p, req.Org)
		if err != nil {
			return nil, err
		}
		cp := *p
		cp.Org = o
		p = &cp
	}
	count := req.Count
	if count <= 0 {
		count = 1
	}
	if count > 20 {
		return nil, BadRequest("count must be at most 20")
	}
	typ := req.Type
	if typ == "" {
		typ = c.cfg.Defaults.Type
	}
	if _, ok := c.cfg.Sizes[typ]; !ok {
		return nil, BadRequest("unknown type %q (one of %s)", typ, strings.Join(c.cfg.SizeNames(), ", "))
	}
	// Source: base image, saved snapshot or share code.
	src := runtime.Source{Image: req.Image}
	var fromName *string
	prefer := ""
	if req.From != "" {
		saved, err := c.resolveFrom(ctx, p, req.From)
		if err != nil {
			return nil, err
		}
		if saved.Status != "ready" {
			return nil, Conflict("snapshot_not_ready", "saved snapshot %q is %s", saved.Name, saved.Status)
		}
		src = runtime.Source{Snapshot: saved.Ref}
		n := saved.Name
		fromName = &n
		prefer = saved.Node
		if req.Type == "" && saved.Type != "" {
			typ = saved.Type
		}
	}
	if src.Image == "" && src.Snapshot == "" {
		src.Image = c.cfg.Defaults.Image
	}
	env, err := c.resolveEnv(ctx, p, req.Environment, req.NoEnv)
	if err != nil {
		return nil, err
	}
	if err := c.checkStart(ctx, p.Org, count); err != nil {
		return nil, err
	}
	sz := c.size(typ)
	if req.FailFast && !c.sched.HasCapacity(ctx, sz, prefer) {
		return nil, NoCapacity("no machine with room for a %s sandbox is ready; retry later", typ)
	}
	var files []api.FileSpec
	for _, f := range req.Files {
		if !strings.HasPrefix(f.Path, "/") && !strings.HasPrefix(f.Path, "~/") {
			return nil, BadRequest("file path %q must be absolute or start with ~/", f.Path)
		}
		files = append(files, f)
	}
	if err := ValidateEnv(req.Env); err != nil {
		return nil, err
	}
	if err := ValidateName("name", req.Name); err != nil {
		return nil, err
	}
	if err := ValidateLabels(req.Labels); err != nil {
		return nil, err
	}
	res := &CreateResult{}
	for i := 0; i < count; i++ {
		name := req.Name
		if count > 1 && name != "" {
			name = fmt.Sprintf("%s-%d", name, i+1)
		}
		sb, err := c.newRecord(ctx, p, newRecordOpts{
			name: name, typ: typ, labels: req.Labels, ttl: req.TTLSeconds, ttlNull: ttlNull || req.NoAutoStop,
			env: env, noEnv: req.NoEnv, reqEnv: req.Env, files: files, setup: req.SetupScript,
			snapshots: req.Snapshots, monitoring: req.Monitoring, network: req.Network, visibility: req.Visibility,
			image: src.Image, fromSnapshot: fromName, sourceSnapshot: src.Snapshot, node: prefer,
		})
		if err != nil {
			return nil, err
		}
		for _, hp := range req.HostedPorts {
			proto := "http"
			sb.HostedPorts = append(sb.HostedPorts, store.HostedPort{Port: hp.Port, Public: hp.Public, Localhost: hp.Localhost, Title: hp.Title, Protocol: proto})
		}
		if err := c.st.CreateSandbox(ctx, sb); err != nil {
			return nil, err
		}
		_ = c.st.RecordStart(ctx, p.OrgID(), c.now())
		res.Sandboxes = append(res.Sandboxes, sb)
		c.startBoot(sb, bootFresh, src)
	}
	if wait {
		for i, sb := range res.Sandboxes {
			res.Sandboxes[i] = c.waitBoot(ctx, sb.ID)
		}
	}
	return res, nil
}

type newRecordOpts struct {
	name, typ, image, setup, visibility, sourceSnapshot, node string
	labels, reqEnv                                            map[string]string
	ttl                                                       *int
	ttlNull, noEnv                                            bool
	env                                                       *store.Environment
	files                                                     []api.FileSpec
	snapshots, monitoring                                     *bool
	network                                                   *api.NetworkPolicyRequest
	fromSnapshot, forkedFrom                                  *string
}

func (c *Core) newRecord(ctx context.Context, p *Principal, o newRecordOpts) (*store.Sandbox, error) {
	now := c.now()
	id := NewID("sb")
	sb := &store.Sandbox{
		ID: id, Name: o.name, OrgID: p.OrgID(), CreatedByID: p.UserID(), CreatedBy: p.User.Login,
		State: api.StateProvisioning, Labels: maps.Clone(o.labels), Health: "ok", Type: o.typ, Image: o.image,
		Provider: c.providerName(), Subdomain: DefaultSubdomain(id), CreatedAt: now, UpdatedAt: now,
		Snapshots: !p.Org.SnapshotsOff, Monitoring: !p.Org.MonitoringOff, NoEnv: o.noEnv,
		FromSnapshot: o.fromSnapshot, ForkedFrom: o.forkedFrom, SetupScript: o.setup, ConfigGeneration: 1,
		SourceSnapshot: o.sourceSnapshot, Node: o.node,
	}
	if sb.Name == "" {
		sb.Name = id
	}
	if p.Key != nil {
		sb.APIKeyID = p.Key.ID
	}
	if o.snapshots != nil {
		sb.Snapshots = *o.snapshots && !p.Org.SnapshotsOff
	}
	if o.monitoring != nil {
		sb.Monitoring = *o.monitoring && !p.Org.MonitoringOff
	}
	switch o.visibility {
	case "":
		sb.Visibility = "shared"
		if p.Org.Type == "personal" || p.Org.NewSandboxesPrivate {
			sb.Visibility = "private"
		}
	case "private", "shared":
		sb.Visibility = o.visibility
	default:
		return nil, BadRequest("visibility must be private or shared")
	}
	// TTL: absent = default, null/noAutoStop = never.
	if !o.ttlNull {
		ttl := c.cfg.Defaults.TTLSeconds
		if o.ttl != nil {
			if *o.ttl < 60 {
				return nil, BadRequest("ttlSeconds must be at least 60")
			}
			ttl = *o.ttl
		}
		sb.TTLSeconds = &ttl
	}
	if o.env != nil {
		eid := o.env.ID
		sb.EnvironmentID, sb.EnvironmentVersion = &eid, o.env.LatestVersionNumber
	}
	if o.network != nil {
		if err := validateNetwork(o.network); err != nil {
			return nil, err
		}
		if err := c.checkEgress(p.Org, o.network); err != nil {
			return nil, err
		}
		n := *o.network
		sb.NetworkRequest = &n
	}
	sb.Network = c.effectiveNetwork(sb, o.env)
	tok := RandomString(48)
	var err error
	if sb.AgentTokenSealed, err = c.keys.Seal([]byte(tok)); err != nil {
		return nil, err
	}
	if sb.EnvSealed, err = c.keys.SealJSON(o.reqEnv); err != nil {
		return nil, err
	}
	if sb.FilesSealed, err = c.keys.SealJSON(o.files); err != nil {
		return nil, err
	}
	return sb, nil
}

func (c *Core) providerName() string {
	if ns := c.sched.Nodes(); len(ns) > 0 {
		return ns[0].Driver().Name()
	}
	return c.cfg.Driver
}

func (c *Core) size(typ string) runtime.Size {
	s := c.cfg.Sizes[typ]
	return runtime.Size{Name: typ, VCPU: s.VCPU, MemoryMB: s.MemoryGB * 1024, DiskGB: s.DiskGB}
}

func validEnvKey(k string) bool {
	if k == "" {
		return false
	}
	for i, ch := range k {
		if !(ch == '_' || ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || i > 0 && ch >= '0' && ch <= '9') {
			return false
		}
	}
	return true
}

// ---------- list / update ----------

type ListOptions struct {
	States     []string
	Name       string
	NamePrefix string
	Labels     map[string]string
	Limit      int
	Cursor     string
	Sort       string // createdAt (asc) | -createdAt (default)
	All        bool   // include other members' shared sandboxes (default true for org owners)
}

func (c *Core) List(ctx context.Context, p *Principal, o ListOptions) ([]api.Sandbox, string, error) {
	if err := p.Require(ActSandboxRead); err != nil {
		return nil, "", err
	}
	cur, err := store.ParseCursor(o.Cursor)
	if err != nil {
		return nil, "", BadRequest("invalid cursor")
	}
	if o.Limit <= 0 || o.Limit > 200 {
		o.Limit = 50
	}
	f := store.SandboxFilter{OrgID: p.OrgID(), States: o.States, Name: o.Name, NamePrefix: o.NamePrefix, Labels: o.Labels,
		Limit: o.Limit, Cursor: cur, Asc: o.Sort == "createdAt"}
	if !(p.Role == "owner" && p.Org.Type == "org") {
		f.UserID = p.UserID()
	}
	if b := p.BoundSandbox(); b != "" {
		sb, err := c.st.GetSandbox(ctx, b)
		if err != nil || sb.Deleted {
			return []api.Sandbox{}, "", nil
		}
		return []api.Sandbox{c.view(ctx, p, sb)}, "", nil
	}
	sbs, next, err := c.st.ListSandboxes(ctx, f)
	if err != nil {
		return nil, "", err
	}
	out := []api.Sandbox{}
	for i := range sbs {
		if p.sandboxInScope(&sbs[i]) != nil {
			continue
		}
		out = append(out, c.view(ctx, p, &sbs[i]))
	}
	return out, next, nil
}

func (c *Core) Update(ctx context.Context, p *Principal, ref string, req api.UpdateSandboxRequest) (*store.Sandbox, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxLifecycle)
	if err != nil {
		return nil, err
	}
	unlock := c.locks.Lock(sb.ID)
	defer unlock()
	if sb, err = c.st.GetSandbox(ctx, sb.ID); err != nil {
		return nil, err
	}
	if req.Name != nil {
		if err := ValidateName("name", *req.Name); err != nil {
			return nil, err
		}
		if strings.TrimSpace(*req.Name) == "" {
			return nil, BadRequest("name cannot be empty")
		}
		sb.Name = strings.TrimSpace(*req.Name)
	}
	if req.Labels != nil {
		if err := ValidateLabels(req.Labels); err != nil {
			return nil, err
		}
		if sb.Labels == nil {
			sb.Labels = map[string]string{}
		}
		for k, v := range req.Labels {
			if v == "" {
				delete(sb.Labels, k)
			} else {
				sb.Labels[k] = v
			}
		}
	}
	if req.NoAutoStop != nil && *req.NoAutoStop {
		sb.TTLSeconds, sb.ArchiveAfter = nil, nil
	} else if req.TTLSeconds != nil {
		if *req.TTLSeconds < 60 {
			return nil, BadRequest("ttlSeconds must be at least 60")
		}
		ttl := *req.TTLSeconds
		sb.TTLSeconds = &ttl
		if sb.State.Live() || sb.State == api.StateProvisioning {
			t := c.now().Add(time.Duration(ttl) * time.Second)
			sb.ArchiveAfter = &t
		}
	}
	if req.Subdomain != nil {
		sub := strings.ToLower(strings.TrimSpace(*req.Subdomain))
		if sub == "" {
			sub = DefaultSubdomain(sb.ID)
		}
		if !ValidSubdomain(sub) {
			return nil, BadRequest("subdomain must be 3-40 chars of a-z, 0-9 and inner '-'")
		}
		if sub != sb.Subdomain {
			if taken, _ := c.st.SubdomainTaken(ctx, sub); taken {
				return nil, Conflict("subdomain_taken", "subdomain %q is taken", sub)
			}
			sb.Subdomain = sub
		}
	}
	if err := c.st.UpdateSandbox(ctx, sb); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, Conflict("subdomain_taken", "subdomain is taken")
		}
		return nil, err
	}
	return sb, nil
}

// SetVisibility shares (shared) or unshares (private) a sandbox within its org.
func (c *Core) SetVisibility(ctx context.Context, p *Principal, ref, vis string) (*store.Sandbox, error) {
	sb, err := c.SandboxFor(ctx, p, ref, ActSandboxLifecycle)
	if err != nil {
		return nil, err
	}
	if sb.CreatedByID != p.UserID() && p.Role != "owner" {
		return nil, Forbidden("forbidden", "only the creator can change sharing")
	}
	unlock := c.locks.Lock(sb.ID)
	defer unlock()
	sb, _ = c.st.GetSandbox(ctx, sb.ID)
	sb.Visibility = vis
	return sb, c.st.UpdateSandbox(ctx, sb)
}

// GetSandbox implements AgentHost.
func (c *Core) GetSandbox(ctx context.Context, id string) (*store.Sandbox, error) {
	return c.st.GetSandbox(ctx, id)
}

// SetPromptRunning implements AgentHost: ready <-> running, and pushes auto-stop out.
func (c *Core) SetPromptRunning(ctx context.Context, id string, running bool) error {
	unlock := c.locks.Lock(id)
	defer unlock()
	sb, err := c.st.GetSandbox(ctx, id)
	if err != nil {
		return err
	}
	if !sb.State.Live() {
		return nil
	}
	if running {
		sb.State = api.StateRunning
	} else {
		sb.State = api.StateReady
		c.bumpArchiveAfter(sb)
	}
	return c.st.UpdateSandbox(ctx, sb)
}

func (c *Core) bumpArchiveAfter(sb *store.Sandbox) {
	if sb.TTLSeconds == nil {
		sb.ArchiveAfter = nil
		return
	}
	t := c.now().Add(time.Duration(*sb.TTLSeconds) * time.Second)
	if sb.ArchiveAfter == nil || t.After(*sb.ArchiveAfter) {
		sb.ArchiveAfter = &t
	}
}

// SetAIBlocked records PUT /sandboxes/{id}/ai-access (the AI proxy reads AIBlocked).
func (c *Core) SetAIBlocked(ctx context.Context, id string, blocked bool) (*store.Sandbox, error) {
	return c.mutate(ctx, id, func(cur *store.Sandbox) error {
		cur.AIBlocked = blocked
		return nil
	})
}

// KeepAlive pushes the auto-stop deadline of a live sandbox (agents call it while a turn runs).
func (c *Core) KeepAlive(ctx context.Context, id string) {
	_, _ = c.mutate(ctx, id, func(cur *store.Sandbox) error {
		if !cur.State.Live() {
			return errSkip
		}
		c.bumpArchiveAfter(cur)
		return nil
	})
}
