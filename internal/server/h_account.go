package server

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

var errNotImplemented = core.ErrNotImplemented

func notFound(what string) error { return core.NotFound(what) }

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	name := s.c.Config().Driver
	if ns := s.c.Scheduler().Nodes(); len(ns) > 0 {
		name = ns[0].Driver().Name()
	}
	writeJSON(w, 200, api.Health{Envelope: env("health"), Version: s.c.Version(), Driver: name, Nodes: len(s.c.Scheduler().Nodes())})
}

func (s *Server) setSession(w http.ResponseWriter, r *http.Request, tok string) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https", Expires: time.Now().Add(30 * 24 * time.Hour)})
}

func (s *Server) loginResponse(w http.ResponseWriter, r *http.Request, login, password string) error {
	u, tok, err := s.c.Login(r.Context(), login, password)
	if err != nil {
		return err
	}
	s.setSession(w, r, tok)
	org, _ := s.c.Store().GetOrg(r.Context(), u.ActiveOrgID)
	resp := api.LoginResponse{Envelope: env("auth.session"), User: s.c.APIUser(u, org)}
	if qBool(r, "apiKey") {
		secret, err := s.c.AdminCreateKey(r.Context(), u.Login, "login "+time.Now().UTC().Format("2006-01-02 15:04"), 90*24*time.Hour)
		if err != nil {
			return err
		}
		resp.Secret = secret
	}
	writeJSON(w, 200, resp)
	return nil
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) error {
	var req api.LoginRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	return s.loginResponse(w, r, req.Login, req.Password)
}

func (s *Server) handleSignup(w http.ResponseWriter, r *http.Request) error {
	var req api.LoginRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if _, err := s.c.Signup(r.Context(), req); err != nil {
		return err
	}
	return s.loginResponse(w, r, req.Login, req.Password)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.c.Logout(r.Context(), p); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("auth.logged_out"), Success: true})
	return nil
}

func (s *Server) handleSetPassword(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if p.Key != nil && !p.Can(core.ActAll) {
		return core.Forbidden("insufficient_scope", "changing the password needs a full key")
	}
	var req api.LoginRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.c.SetPassword(r.Context(), p.UserID(), req.Password); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("auth.password_set"), Success: true})
	return nil
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	resp := api.MeResponse{Envelope: env("user.info"), User: s.c.APIUser(p.User, p.Org), ActiveOrg: s.c.OrgRef(p.Org)}
	if p.Key != nil {
		k := s.c.APIKeyView(p.Key)
		resp.APIKey = &k
	}
	writeJSON(w, 200, resp)
	return nil
}

func (s *Server) handleCallerAddress(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	ip := s.clientIP(r)
	writeJSON(w, 200, api.CallerAddress{Envelope: env("caller.address"), Address: &ip})
	return nil
}

// ---------- orgs ----------

func (s *Server) handleOrgs(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	orgs, err := s.c.ListOrgs(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.OrgList{Envelope: env("org.list"), Orgs: orgs})
	return nil
}

func (s *Server) handleCreateOrg(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.OrgRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	name := ""
	if req.Name != nil {
		name = *req.Name
	}
	o, err := s.c.CreateOrg(r.Context(), p, name)
	if err != nil {
		return err
	}
	writeJSON(w, 201, map[string]any{"ok": true, "type": "org.created", "org": api.Org{ID: o.ID, Name: o.Name, Type: o.Type, Role: "owner", MemberCount: 1}})
	return nil
}

func (s *Server) handleActiveOrg(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.OrgRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	ref := ""
	if req.Org != nil {
		ref = *req.Org
	}
	o, err := s.c.SetActiveOrg(r.Context(), p, ref)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"ok": true, "type": "org.active", "active": s.c.OrgRef(o)})
	return nil
}

func (s *Server) handleUpdateOrg(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.OrgRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	o, err := s.c.UpdateOrg(r.Context(), p, r.PathValue("org"), req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"ok": true, "type": "org.updated", "success": true, "name": o.Name, "newSandboxesPrivate": o.NewSandboxesPrivate})
	return nil
}

func (s *Server) handleOrgMembers(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	ms, err := s.c.OrgMembers(r.Context(), p, r.PathValue("org"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.OrgMembers{Envelope: env("org.members"), Members: ms})
	return nil
}

func (s *Server) handleInvite(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.InviteRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	code, err := s.c.CreateInvite(r.Context(), p, r.PathValue("org"), req)
	if err != nil {
		return err
	}
	writeJSON(w, 201, api.InviteResponse{Envelope: env("org.invite"), InviteCode: code})
	return nil
}

func (s *Server) handleJoinOrg(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req struct {
		InviteCode string `json:"inviteCode"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	o, err := s.c.JoinOrg(r.Context(), p, req.InviteCode)
	if err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"ok": true, "type": "org.joined", "org": s.c.OrgRef(o)})
	return nil
}

func (s *Server) handleRemoveMember(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.c.RemoveMember(r.Context(), p, r.PathValue("org"), r.PathValue("userId")); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("org.member_removed"), Success: true})
	return nil
}

func (s *Server) handleUpdateMember(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req struct {
		Role            string   `json:"role"`
		UsageCapDollars *float64 `json:"usageCapDollars"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.c.UpdateMember(r.Context(), p, r.PathValue("org"), r.PathValue("userId"), req.Role, req.UsageCapDollars); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("org.member_updated"), Success: true})
	return nil
}

// ---------- data retention, deletion, limits, usage ----------

func (s *Server) handleGetRetention(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	writeJSON(w, 200, s.c.DataRetention(p))
	return nil
}

func (s *Server) handleSetRetention(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.DataRetentionRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	out, err := s.c.SetDataRetention(r.Context(), p, req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleCloseAccount(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.c.CloseAccount(r.Context(), p); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("account.closed"), Success: true})
	return nil
}

func (s *Server) handleReopenAccount(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.c.ReopenAccount(r.Context(), p); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("account.reopened"), Success: true})
	return nil
}

func (s *Server) handleDeletionOp(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	d, err := s.c.GetDeletion(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	op := d.DeletionOperation
	writeJSON(w, 200, api.DeletionResponse{Envelope: env("deletion.operation"), Operation: &op})
	return nil
}

// GET /deletion-operations: operations of the org that are still pending.
func (s *Server) handlePendingDeletions(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	ops, err := s.c.PendingDeletions(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.DeletionResponse{Envelope: env("deletion.list"), Operations: ops})
	return nil
}

func (s *Server) handleLimits(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	l, err := s.c.Limits(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, 200, l)
	return nil
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	since, err := qTime(r, "since")
	if err != nil {
		return err
	}
	until, err := qTime(r, "until")
	if err != nil {
		return err
	}
	u, err := s.c.AccountUsage(r.Context(), p, since, until)
	if err != nil {
		return err
	}
	writeJSON(w, 200, u)
	return nil
}

// ---------- api keys ----------

func (s *Server) handleListKeys(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	keys, err := s.c.ListAPIKeys(r.Context(), p)
	if err != nil {
		return err
	}
	out := api.APIKeyList{Envelope: env("api_key.list"), APIKeys: []api.APIKey{}}
	for i := range keys {
		out.APIKeys = append(out.APIKeys, s.c.APIKeyView(&keys[i]))
	}
	out.Catalog.Actions = core.AllActions
	out.Catalog.Presets = core.Presets
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleCreateKey(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.CreateAPIKeyRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	k, secret, err := s.c.CreateAPIKey(r.Context(), p, req)
	if err != nil {
		return err
	}
	writeJSON(w, 201, api.APIKeyResponse{Envelope: env("api_key.created"), APIKey: s.c.APIKeyView(k), Secret: secret})
	return nil
}

func (s *Server) handleRevokeKey(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	k, err := s.c.RevokeAPIKey(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.APIKeyResponse{Envelope: env("api_key.revoked"), APIKey: s.c.APIKeyView(k)})
	return nil
}

func (s *Server) handleRotateKey(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	k, secret, err := s.c.RotateAPIKey(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.APIKeyResponse{Envelope: env("api_key.rotated"), APIKey: s.c.APIKeyView(k), Secret: secret})
	return nil
}

func (s *Server) handleKeyUsage(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	u, err := s.c.APIKeyUsage(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, u)
	return nil
}

// ---------- agent self-signup ----------

func (s *Server) handleAgentAuthStart(w http.ResponseWriter, r *http.Request) error {
	var req api.AgentAuthRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	out, err := s.c.AgentAuthStart(r.Context(), req.AgentName)
	if err != nil {
		return err
	}
	writeJSON(w, 201, out)
	return nil
}

func (s *Server) handleAgentAuthPoll(w http.ResponseWriter, r *http.Request) error {
	var req api.AgentAuthRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	out, err := s.c.AgentAuthPoll(r.Context(), req.PollToken)
	if err != nil {
		return err
	}
	status := 200
	if out.Status == "pending" {
		status = 202
	}
	writeJSON(w, status, out)
	return nil
}

func (s *Server) handleAgentAuthClaim(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.AgentAuthRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.c.AgentAuthClaim(r.Context(), p, req.ClaimCode); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("agent_auth.claimed"), Success: true})
	return nil
}

// ---------- webhooks, telemetry ----------

func (s *Server) handleListWebhooks(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	hs, err := s.c.ListWebhooks(r.Context(), p)
	if err != nil {
		return err
	}
	out := api.WebhookList{Envelope: env("webhook.list"), Webhooks: []api.Webhook{}}
	for i := range hs {
		out.Webhooks = append(out.Webhooks, core.WebhookView(&hs[i]))
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleCreateWebhook(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.WebhookRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	wh, secret, err := s.c.CreateWebhook(r.Context(), p, req)
	if err != nil {
		return err
	}
	writeJSON(w, 201, api.WebhookResponse{Envelope: env("webhook.created"), Webhook: core.WebhookView(wh), Secret: secret})
	return nil
}

func (s *Server) handleGetWebhook(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	wh, err := s.c.WebhookFor(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.WebhookResponse{Envelope: env("webhook.info"), Webhook: core.WebhookView(wh)})
	return nil
}

func (s *Server) handleUpdateWebhook(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.WebhookRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	wh, err := s.c.UpdateWebhook(r.Context(), p, r.PathValue("id"), req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.WebhookResponse{Envelope: env("webhook.info"), Webhook: core.WebhookView(wh)})
	return nil
}

func (s *Server) handleDeleteWebhook(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.c.DeleteWebhook(r.Context(), p, r.PathValue("id")); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("webhook.deleted"), Success: true, ID: r.PathValue("id")})
	return nil
}

func (s *Server) handleRotateWebhook(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	wh, secret, err := s.c.RotateWebhook(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.WebhookResponse{Envelope: env("webhook.rotated"), Webhook: core.WebhookView(wh), Secret: secret})
	return nil
}

func (s *Server) handleGetTelemetry(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	t, err := s.c.GetTelemetry(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.TelemetryResponse{Envelope: env("telemetry.info"), Telemetry: core.TelemetryView(t)})
	return nil
}

func (s *Server) handleSetTelemetry(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.TelemetryRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	t, err := s.c.SetTelemetry(r.Context(), p, req)
	if err != nil {
		return err
	}
	out := api.TelemetryResponse{Envelope: env("telemetry.updated"), Telemetry: core.TelemetryView(t)}
	if s.tel != nil {
		ok, st, msg := s.tel.Test(r.Context(), t)
		out.Test = &struct {
			OK      bool    `json:"ok"`
			Status  *int    `json:"status"`
			Message *string `json:"message"`
		}{ok, st, msg}
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleDeleteTelemetry(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.c.DeleteTelemetry(r.Context(), p); err != nil {
		return err
	}
	writeJSON(w, 200, api.TelemetryResponse{Envelope: env("telemetry.deleted")})
	return nil
}

// handleTLSAsk answers Caddy's on-demand TLS "ask": 200 for the API host and for hosts of
// existing sandboxes (<sub>-<port>.<hostDomain>), 404 otherwise, so certificates are only
// issued for names shipd serves.
func (s *Server) handleTLSAsk(w http.ResponseWriter, r *http.Request) {
	domain := strings.ToLower(strings.TrimSuffix(r.URL.Query().Get("domain"), "."))
	if domain == "" {
		http.Error(w, "domain required", http.StatusBadRequest)
		return
	}
	if u, err := url.Parse(s.c.PublicURL()); err == nil && strings.EqualFold(u.Hostname(), domain) {
		w.WriteHeader(http.StatusOK)
		return
	}
	if sub, _, ok := s.edge.Parse(domain); ok {
		if sb, err := s.c.Store().GetSandboxBySubdomain(r.Context(), sub); err == nil && !sb.Deleted {
			w.WriteHeader(http.StatusOK)
			return
		}
	}
	http.Error(w, "unknown domain", http.StatusNotFound)
}
