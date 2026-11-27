package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ---------- data retention ----------

func (c *Core) DataRetention(p *Principal) *api.DataRetention {
	o := p.Org
	return &api.DataRetention{Envelope: api.Envelope{OK: true, Type: "data_retention.info"}, Enabled: o.ZDR, EnabledAt: o.ZDRAt,
		SnapshotsOff: o.SnapshotsOff, SnapshotsOffAt: o.SnapshotsOffAt, MonitoringOff: o.MonitoringOff, MonitoringOffAt: o.MonitoringOffAt,
		RetentionDays: int(c.cfg.Defaults.Retention / (24 * time.Hour))}
}

func (c *Core) SetDataRetention(ctx context.Context, p *Principal, req api.DataRetentionRequest) (*api.DataRetention, error) {
	if p.Key != nil && !p.Can(ActAll) {
		return nil, Forbidden("insufficient_scope", "changing data retention needs a full key")
	}
	if p.Org.Type == "org" && p.Role != "owner" {
		return nil, Forbidden("forbidden", "only org owners can change data retention")
	}
	o, err := c.st.GetOrg(ctx, p.OrgID())
	if err != nil {
		return nil, err
	}
	now := c.now()
	if req.Enabled != nil && *req.Enabled != o.ZDR {
		if *req.Enabled && req.Confirmation != "DELETE MY DATA" {
			return nil, BadRequest(`enabling zero data retention deletes sandbox data at each stop; send confirmation: "DELETE MY DATA"`)
		}
		o.ZDR = *req.Enabled
		o.ZDRAt = nil
		if o.ZDR {
			o.ZDRAt = &now
		}
	}
	if req.SnapshotsOff != nil && *req.SnapshotsOff != o.SnapshotsOff {
		o.SnapshotsOff, o.SnapshotsOffAt = *req.SnapshotsOff, nil
		if o.SnapshotsOff {
			o.SnapshotsOffAt = &now
		}
	}
	if req.MonitoringOff != nil && *req.MonitoringOff != o.MonitoringOff {
		o.MonitoringOff, o.MonitoringOffAt = *req.MonitoringOff, nil
		if o.MonitoringOff {
			o.MonitoringOffAt = &now
		}
	}
	if err := c.st.PutOrg(ctx, o); err != nil {
		return nil, err
	}
	p.Org = o
	if o.ZDR {
		// Stopped sandboxes keep no data under ZDR.
		sbs, _, _ := c.st.ListSandboxes(ctx, store.SandboxFilter{OrgID: o.ID, States: []string{string(api.StateArchived)}})
		for i := range sbs {
			if sbs[i].DataExpiredAt == nil {
				sb := sbs[i]
				c.bg(func(bctx context.Context) { c.purgeData(bctx, &sb, "zdr") })
			}
		}
	}
	out := c.DataRetention(p)
	out.Type = "data_retention.updated"
	return out, nil
}

// CloseAccount stops every sandbox of the user's personal org and marks the account closed.
func (c *Core) CloseAccount(ctx context.Context, p *Principal) error {
	if p.Key != nil && !p.Can(ActAll) {
		return Forbidden("insufficient_scope", "closing the account needs a full key")
	}
	u, err := c.st.GetUser(ctx, p.UserID())
	if err != nil {
		return err
	}
	now := c.now()
	u.Status, u.ClosedAt = "closed", &now
	if err := c.st.UpdateUser(ctx, u); err != nil {
		return err
	}
	sbs, _, _ := c.st.ListSandboxes(ctx, store.SandboxFilter{OrgID: u.PersonalOrgID})
	for i := range sbs {
		if sbs[i].State.Live() {
			_, _, _ = c.stop(ctx, sbs[i].ID, true, "account")
		}
	}
	return c.st.DeleteUserSessions(ctx, u.ID)
}

func (c *Core) ReopenAccount(ctx context.Context, p *Principal) error {
	u, err := c.st.GetUser(ctx, p.UserID())
	if err != nil {
		return err
	}
	if u.Status != "closed" {
		return nil
	}
	u.Status, u.ClosedAt = "active", nil
	return c.st.UpdateUser(ctx, u)
}

// ---------- agent self-signup ----------

const agentAuthTTL = 15 * time.Minute

func (c *Core) AgentAuthStart(ctx context.Context, agentName string) (*api.AgentAuthStart, error) {
	if len(agentName) > 100 {
		agentName = agentName[:100]
	}
	poll := "pt_" + RandomString(40)
	a := &store.AgentAuth{ID: NewID("aa"), ClaimCode: ClaimCode(), PollHash: HashSecret(poll), AgentName: agentName,
		Status: "pending", ExpiresAt: c.now().Add(agentAuthTTL), CreatedAt: c.now()}
	if err := c.st.PutAgentAuth(ctx, a); err != nil {
		return nil, err
	}
	return &api.AgentAuthStart{Envelope: api.Envelope{OK: true, Type: "agent_auth.started"}, ClaimCode: a.ClaimCode,
		ClaimURL: c.cfg.PublicURL + "/claim?code=" + url.QueryEscape(a.ClaimCode), PollToken: poll, ExpiresAt: a.ExpiresAt, Interval: 3}, nil
}

// AgentAuthPoll returns the key once after a human claimed the request.
func (c *Core) AgentAuthPoll(ctx context.Context, pollToken string) (*api.AgentAuthPoll, error) {
	a, err := c.st.GetAgentAuthByPoll(ctx, HashSecret(pollToken))
	if err != nil {
		return nil, NotFound("agent auth request")
	}
	if a.Status == "pending" && c.now().After(a.ExpiresAt) {
		return nil, Errf(410, "expired", "the claim code expired; start again")
	}
	switch a.Status {
	case "pending":
		return &api.AgentAuthPoll{Envelope: api.Envelope{OK: true, Type: "agent_auth.pending"}, Status: "pending"}, nil
	case "claimed":
		secret := c.keys.OpenString(a.SecretSealed)
		a.Status, a.SecretSealed = "delivered", ""
		if err := c.st.PutAgentAuth(ctx, a); err != nil {
			return nil, err
		}
		return &api.AgentAuthPoll{Envelope: api.Envelope{OK: true, Type: "agent_auth.claimed"}, Status: "claimed", Secret: secret}, nil
	}
	return nil, Errf(410, "already_delivered", "the key of this request was already delivered")
}

// AgentAuthClaim approves an agent request as p and mints a key for the agent.
func (c *Core) AgentAuthClaim(ctx context.Context, p *Principal, code string) error {
	if p.Key != nil && !p.Can(ActKeysManage) {
		return Forbidden("insufficient_scope", "claiming needs keys.manage")
	}
	a, err := c.st.GetAgentAuthByClaim(ctx, strings.ToUpper(strings.TrimSpace(code)))
	if err != nil || a.Status != "pending" || c.now().After(a.ExpiresAt) {
		return NotFound("claim code (it may have expired)")
	}
	name := "agent"
	if a.AgentName != "" {
		name = "agent: " + a.AgentName
	}
	exp := c.now().Add(90 * 24 * time.Hour)
	actions := []string{}
	for _, act := range AllActions {
		if act != ActKeysManage && p.Can(act) {
			actions = append(actions, act)
		}
	}
	_, secret, err := c.createKey(ctx, p.User, p.OrgID(), name, actions, nil, nil, &exp, nil)
	if err != nil {
		return err
	}
	if a.SecretSealed, err = c.keys.Seal([]byte(secret)); err != nil {
		return err
	}
	a.Status, a.ClaimedBy = "claimed", p.UserID()
	return c.st.PutAgentAuth(ctx, a)
}

// ---------- signed URLs ----------

type signedClaims struct {
	S string `json:"s"` // sandbox id
	P string `json:"p"` // path
	M string `json:"m"` // GET | PUT
	E int64  `json:"e"` // unix expiry
}

// SignURL returns a URL that downloads (GET) or uploads (PUT) a file without auth.
func (c *Core) SignURL(ctx context.Context, sb *store.Sandbox, method, path string, ttl int) (*api.SignedURL, error) {
	if !strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "~/") {
		return nil, BadRequest("path must be absolute")
	}
	if ttl <= 0 {
		ttl = 900
	}
	if ttl > 86400 {
		return nil, BadRequest("ttlSeconds must be at most 86400")
	}
	exp := c.now().Add(time.Duration(ttl) * time.Second)
	b, _ := json.Marshal(signedClaims{S: sb.ID, P: path, M: method, E: exp.Unix()})
	payload := base64.RawURLEncoding.EncodeToString(b)
	tok := payload + "." + c.keys.MAC("signed-url", payload)
	typ := "file.download_url"
	if method == "PUT" {
		typ = "file.upload_url"
	}
	return &api.SignedURL{Envelope: api.Envelope{OK: true, Type: typ}, URL: c.cfg.PublicURL + api.BasePath + "/signed/" + tok,
		Method: method, Path: path, ExpiresAt: exp}, nil
}

// VerifySignedURL checks a token for method and returns sandbox id and path.
func (c *Core) VerifySignedURL(tok, method string) (string, string, error) {
	payload, mac, ok := strings.Cut(tok, ".")
	if !ok || !c.keys.CheckMAC(mac, "signed-url", payload) {
		return "", "", Forbidden("invalid_signature", "invalid signed URL")
	}
	b, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", "", Forbidden("invalid_signature", "invalid signed URL")
	}
	var cl signedClaims
	if json.Unmarshal(b, &cl) != nil {
		return "", "", Forbidden("invalid_signature", "invalid signed URL")
	}
	if c.now().Unix() > cl.E {
		return "", "", Forbidden("expired", "signed URL expired")
	}
	if cl.M != method && !(cl.M == "GET" && method == "HEAD") {
		return "", "", Errf(405, "method_not_allowed", "this URL accepts %s", cl.M)
	}
	return cl.S, cl.P, nil
}

// ---------- webhooks ----------

var WebhookEvents = []string{"sandbox.ready", "sandbox.error", "sandbox.archived", "sandbox.hydrated", "sandbox.degraded", "sandbox.recovered", "prompt.finished"}

func WebhookView(w *store.Webhook) api.Webhook {
	ev := w.Events
	if ev == nil {
		ev = []string{}
	}
	return api.Webhook{ID: w.ID, Name: w.Name, URL: w.URL, Events: ev, CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt}
}

func validWebhookURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return BadRequest("url must be an http(s) URL")
	}
	return nil
}

func (c *Core) ListWebhooks(ctx context.Context, p *Principal) ([]store.Webhook, error) {
	if err := p.Require(ActWebhooksManage); err != nil {
		return nil, err
	}
	return c.st.ListWebhooks(ctx, p.OrgID())
}

func (c *Core) CreateWebhook(ctx context.Context, p *Principal, req api.WebhookRequest) (*store.Webhook, string, error) {
	if err := p.Require(ActWebhooksManage); err != nil {
		return nil, "", err
	}
	if err := validWebhookURL(req.URL); err != nil {
		return nil, "", err
	}
	for _, e := range req.Events {
		if !contains(WebhookEvents, e) {
			return nil, "", BadRequest("unknown event %q", e)
		}
	}
	secret := "whsec_" + RandomString(40)
	sealed, err := c.keys.Seal([]byte(secret))
	if err != nil {
		return nil, "", err
	}
	now := c.now()
	w := &store.Webhook{ID: NewID("wh"), OrgID: p.OrgID(), Name: req.Name, URL: req.URL, Events: req.Events, SecretSealed: sealed, CreatedAt: now, UpdatedAt: now}
	return w, secret, c.st.PutWebhook(ctx, w)
}

func (c *Core) WebhookFor(ctx context.Context, p *Principal, id string) (*store.Webhook, error) {
	if err := p.Require(ActWebhooksManage); err != nil {
		return nil, err
	}
	w, err := c.st.GetWebhook(ctx, id)
	if err != nil || w.OrgID != p.OrgID() {
		return nil, NotFound("webhook")
	}
	return w, nil
}

func (c *Core) UpdateWebhook(ctx context.Context, p *Principal, id string, req api.WebhookRequest) (*store.Webhook, error) {
	w, err := c.WebhookFor(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if req.URL != "" {
		if err := validWebhookURL(req.URL); err != nil {
			return nil, err
		}
		w.URL = req.URL
	}
	if req.Name != nil {
		w.Name = req.Name
	}
	if req.Events != nil {
		for _, e := range req.Events {
			if !contains(WebhookEvents, e) {
				return nil, BadRequest("unknown event %q", e)
			}
		}
		w.Events = req.Events
	}
	w.UpdatedAt = c.now()
	return w, c.st.PutWebhook(ctx, w)
}

func (c *Core) RotateWebhook(ctx context.Context, p *Principal, id string) (*store.Webhook, string, error) {
	w, err := c.WebhookFor(ctx, p, id)
	if err != nil {
		return nil, "", err
	}
	secret := "whsec_" + RandomString(40)
	if w.SecretSealed, err = c.keys.Seal([]byte(secret)); err != nil {
		return nil, "", err
	}
	w.UpdatedAt = c.now()
	return w, secret, c.st.PutWebhook(ctx, w)
}

func (c *Core) DeleteWebhook(ctx context.Context, p *Principal, id string) error {
	w, err := c.WebhookFor(ctx, p, id)
	if err != nil {
		return err
	}
	return c.st.DeleteWebhook(ctx, w.ID)
}

// ---------- telemetry config ----------

func TelemetryView(t *store.Telemetry) *api.Telemetry {
	if t == nil {
		return nil
	}
	out := &api.Telemetry{Endpoint: t.Endpoint, Headers: t.HeaderNames, LastExportAt: t.LastExportAt, CreatedAt: t.CreatedAt}
	if out.Headers == nil {
		out.Headers = []string{}
	}
	if t.LastError != "" && t.LastErrorAt != nil {
		out.LastError = &struct {
			Message string    `json:"message"`
			Status  *int      `json:"status"`
			At      time.Time `json:"at"`
		}{t.LastError, t.LastStatus, *t.LastErrorAt}
	}
	return out
}

func (c *Core) GetTelemetry(ctx context.Context, p *Principal) (*store.Telemetry, error) {
	if err := p.Require(ActAccountRead); err != nil {
		if err2 := p.Require(ActWebhooksManage); err2 != nil {
			return nil, err
		}
	}
	t, err := c.st.GetTelemetry(ctx, p.OrgID())
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return t, err
}

func (c *Core) SetTelemetry(ctx context.Context, p *Principal, req api.TelemetryRequest) (*store.Telemetry, error) {
	if err := p.Require(ActWebhooksManage); err != nil {
		return nil, err
	}
	u, err := url.Parse(req.Endpoint)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, BadRequest("endpoint must be an http(s) URL (OTLP/HTTP base)")
	}
	t, err := c.st.GetTelemetry(ctx, p.OrgID())
	if err != nil {
		t = &store.Telemetry{OrgID: p.OrgID(), CreatedAt: c.now()}
	}
	t.Endpoint = strings.TrimRight(req.Endpoint, "/")
	if req.Headers != nil {
		names := make([]string, 0, len(req.Headers))
		for k := range req.Headers {
			names = append(names, k)
		}
		sort.Strings(names)
		t.HeaderNames = names
		if t.HeadersSealed, err = c.keys.SealJSON(req.Headers); err != nil {
			return nil, err
		}
	}
	return t, c.st.PutTelemetry(ctx, t)
}

// TelemetryHeaders returns the decrypted export headers.
func (c *Core) TelemetryHeaders(t *store.Telemetry) map[string]string {
	var h map[string]string
	_ = c.keys.OpenJSON(t.HeadersSealed, &h)
	return h
}

func (c *Core) DeleteTelemetry(ctx context.Context, p *Principal) error {
	if err := p.Require(ActWebhooksManage); err != nil {
		return err
	}
	return c.st.DeleteTelemetry(ctx, p.OrgID())
}

// WebhookSecret returns the decrypted signing secret.
func (c *Core) WebhookSecret(w *store.Webhook) string { return c.keys.OpenString(w.SecretSealed) }

// itoa helper for handlers.
func Itoa(n int) string { return strconv.Itoa(n) }
