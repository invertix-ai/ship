package server

import (
	"net/http"
	"net/http/httptest"

	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/internal/mcp"

	"github.com/invertix-ai/ship/pkg/api"
)

func (s *Server) routes() {
	m := s.mux
	b := api.BasePath
	h := func(pattern string, fn handler) { m.HandleFunc(pattern, s.authed(fn)) }
	pub := func(pattern string, fn func(http.ResponseWriter, *http.Request) error) {
		m.HandleFunc(pattern, s.public(fn))
	}

	// Unauthenticated.
	m.HandleFunc("GET /health", s.handleHealth)
	m.HandleFunc("GET "+b+"/health", s.handleHealth)
	pub("POST "+b+"/auth/login", s.handleLogin)
	pub("POST "+b+"/auth/signup", s.handleSignup)
	pub("GET "+b+"/auth/methods", s.handleAuthMethods)
	pub("GET "+b+"/auth/google", s.handleGoogleStart)
	pub("GET "+b+"/auth/google/callback", s.handleGoogleCallback)
	pub("POST "+b+"/agent-auth/start", s.handleAgentAuthStart)
	pub("POST "+b+"/agent-auth/poll", s.handleAgentAuthPoll)
	pub("GET "+b+"/signed/{token}", s.handleSignedGet)
	pub("HEAD "+b+"/signed/{token}", s.handleSignedGet)
	pub("PUT "+b+"/signed/{token}", s.handleSignedPut)
	m.HandleFunc("GET /internal/tls-ask", s.handleTLSAsk)
	m.HandleFunc("GET /terms", s.legalHandler("terms", "Terms of service"))
	m.HandleFunc("GET /acceptable-use", s.legalHandler("acceptable-use", "Acceptable use policy"))
	m.HandleFunc("GET /abuse", s.legalHandler("abuse", "Report abuse"))
	m.HandleFunc("GET /llms.txt", s.serveDocs)
	m.HandleFunc("GET /docs", s.serveDocs)
	m.HandleFunc("GET /docs/", s.serveDocs)
	// Remote MCP (streamable HTTP). Auth: Authorization: Bearer <ship api key>; the tools
	// call this API in-process with that key.
	mcpH := mcp.NewHTTPHandler(s.c.PublicURL(), &mcp.HTTPOptions{HTTPClient: &http.Client{Transport: loopback{s}}})
	if s.mcpAuth != "" {
		inner := mcpH
		mcpH = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if bearer(r) == "" {
				w.Header().Set("WWW-Authenticate", s.mcpAuth)
				s.writeErr(w, r, core.Errf(401, "unauthorized", "sign in with OAuth or send Authorization: Bearer <ship api key>"))
				return
			}
			inner.ServeHTTP(w, r)
		})
	}
	m.Handle("/mcp", mcpH)
	m.Handle("/mcp/", mcpH)

	for _, rt := range s.extra {
		if rt.Public != nil {
			m.Handle(rt.Pattern, rt.Public)
		} else {
			m.HandleFunc(rt.Pattern, s.authed(rt.Authed))
		}
	}

	// Account, auth, orgs.
	h("POST "+b+"/auth/logout", s.handleLogout)
	h("POST "+b+"/auth/password", s.handleSetPassword)
	h("POST "+b+"/agent-auth/claim", s.handleAgentAuthClaim)
	h("GET "+b+"/me", s.handleMe)
	h("GET "+b+"/caller-address", s.handleCallerAddress)
	h("GET "+b+"/orgs", s.handleOrgs)
	h("POST "+b+"/orgs", s.handleCreateOrg)
	h("PATCH "+b+"/orgs/active", s.handleActiveOrg)
	h("POST "+b+"/orgs/join", s.handleJoinOrg)
	h("PATCH "+b+"/orgs/{org}", s.handleUpdateOrg)
	h("GET "+b+"/orgs/{org}/members", s.handleOrgMembers)
	h("POST "+b+"/orgs/{org}/invites", s.handleInvite)
	h("DELETE "+b+"/orgs/{org}/members/{userId}", s.handleRemoveMember)
	h("PUT "+b+"/orgs/{org}/members/{userId}", s.handleUpdateMember)
	h("GET "+b+"/account/data-retention", s.handleGetRetention)
	h("PATCH "+b+"/account/data-retention", s.handleSetRetention)
	h("POST "+b+"/account/close", s.handleCloseAccount)
	h("POST "+b+"/account/reopen", s.handleReopenAccount)
	h("GET "+b+"/deletion-operations", s.handlePendingDeletions)
	h("GET "+b+"/deletion-operations/{id}", s.handleDeletionOp)
	h("GET "+b+"/limits", s.handleLimits)
	h("GET "+b+"/usage", s.handleUsage)

	// API keys.
	h("GET "+b+"/api-keys", s.handleListKeys)
	h("POST "+b+"/api-keys/scoped", s.handleCreateKey)
	h("POST "+b+"/api-keys", s.handleCreateKey)
	h("DELETE "+b+"/api-keys/{id}", s.handleRevokeKey)
	h("POST "+b+"/api-keys/{id}/rotate", s.handleRotateKey)
	h("GET "+b+"/api-keys/{id}/usage", s.handleKeyUsage)

	// Sandboxes.
	h("GET "+b+"/sandboxes", s.handleListSandboxes)
	h("POST "+b+"/sandboxes", s.idempotent(s.handleCreateSandbox))
	h("GET "+b+"/sandboxes/{id}", s.handleGetSandbox)
	h("PATCH "+b+"/sandboxes/{id}", s.handleUpdateSandbox)
	h("DELETE "+b+"/sandboxes/{id}", s.handleDeleteSandbox)
	h("POST "+b+"/sandboxes/{id}/stop", s.handleStop)
	h("GET "+b+"/sandboxes/{id}/stops/{stopId}", s.handleStopStatus)
	h("POST "+b+"/sandboxes/{id}/resume", s.handleResume)
	h("POST "+b+"/sandboxes/{id}/fork", s.idempotent(s.handleFork))
	h("POST "+b+"/sandboxes/{id}/recover", s.handleRecover)
	h("POST "+b+"/sandboxes/{id}/share", s.handleShare)
	h("POST "+b+"/sandboxes/{id}/unshare", s.handleUnshare)
	h("GET "+b+"/sandboxes/{id}/usage", s.handleSandboxUsage)
	h("GET "+b+"/sandboxes/{id}/events", s.handleEvents)
	h("GET "+b+"/sandboxes/{id}/network", s.handleGetNetwork)
	h("PUT "+b+"/sandboxes/{id}/network", s.handleSetNetwork)
	h("POST "+b+"/sandboxes/{id}/host", s.handleHost)
	h("GET "+b+"/sandboxes/{id}/host", s.handleListHost)
	h("DELETE "+b+"/sandboxes/{id}/host/{port}", s.handleUnhost)
	h("POST "+b+"/sandboxes/{id}/desktop", s.handleDesktop)
	h("POST "+b+"/sandboxes/{id}/sshkey", s.handleSSHKey)
	h("GET "+b+"/sandboxes/{id}/ssh/tunnel", s.handleSSHTunnel)
	h("GET "+b+"/sandboxes/{id}/pty", s.handlePTY)
	h("GET "+b+"/sandboxes/{id}/forward", s.handleForward)
	h("GET "+b+"/sandboxes/{id}/snapshots", s.handleSandboxSnapshots)
	h("GET "+b+"/sandboxes/{id}/snapshots/latest", s.handleLatestSnapshot)
	h("DELETE "+b+"/sandboxes/{id}/snapshots", s.handleDeleteSandboxSnapshots)

	// Commands, processes, files.
	h("POST "+b+"/sandboxes/{id}/commands", s.handleCommand)
	h("GET "+b+"/sandboxes/{id}/commands/{pid}", s.handleCommandStatus)
	h("GET "+b+"/sandboxes/{id}/commands/{pid}/stream", s.handleCommandAttach)
	h("POST "+b+"/sandboxes/{id}/commands/{pid}/stdin", s.handleCommandStdin)
	h("DELETE "+b+"/sandboxes/{id}/commands/{pid}", s.handleCommandKill)
	h("GET "+b+"/sandboxes/{id}/command-history", s.handleHistory)
	h("GET "+b+"/sandboxes/{id}/command-history/{cid}", s.handleHistoryGet)
	h("GET "+b+"/sandboxes/{id}/command-history/{cid}/logs", s.handleHistoryLogs)
	h("GET "+b+"/sandboxes/{id}/processes", s.handleProcesses)
	h("GET "+b+"/sandboxes/{id}/files", s.filesProxy("/v1/files"))
	h("PUT "+b+"/sandboxes/{id}/files", s.filesProxy("/v1/files"))
	h("DELETE "+b+"/sandboxes/{id}/files", s.filesProxy("/v1/files"))
	for _, sub := range []string{"list", "info", "search", "find"} {
		h("GET "+b+"/sandboxes/{id}/files/"+sub, s.filesProxy("/v1/files/"+sub))
	}
	for _, sub := range []string{"folder", "move", "permissions", "replace"} {
		h("POST "+b+"/sandboxes/{id}/files/"+sub, s.filesProxy("/v1/files/"+sub))
	}
	h("POST "+b+"/sandboxes/{id}/files/download-url", s.handleSignURL("GET"))
	h("POST "+b+"/sandboxes/{id}/files/upload-url", s.handleSignURL("PUT"))
	h("GET "+b+"/sandboxes/{id}/artifacts", s.handleArtifactGet)
	h("PUT "+b+"/sandboxes/{id}/artifacts", s.handleArtifactPut)

	// Integrated agents (AgentService).
	h("POST "+b+"/sandboxes/{id}/prompt", s.handlePrompt)
	h("GET "+b+"/sandboxes/{id}/prompts/{promptId}", s.handleGetPrompt)
	h("POST "+b+"/sandboxes/{id}/steer", s.handleSteer)
	h("POST "+b+"/sandboxes/{id}/interrupt", s.handleInterrupt)
	h("GET "+b+"/sandboxes/{id}/conversations", s.handleConversations)
	h("GET "+b+"/provider-models", s.handleProviderModels)

	// AI credentials and proxy (CredentialService).
	h("PUT "+b+"/sandboxes/{id}/ai-access", s.handleAIAccess)
	h("GET "+b+"/sandboxes/{id}/ai-usage", s.handleSandboxAIUsage)
	h("GET "+b+"/ai-usage", s.handleAIUsage)
	h("GET "+b+"/ai-proxy", s.handleGetAIProxy)
	h("PUT "+b+"/ai-proxy", s.handleSetAIProxy)
	h("GET "+b+"/credential-profiles", s.handleListProfiles)
	h("POST "+b+"/credential-profiles", s.handleCreateProfile)
	h("PUT "+b+"/credential-profiles/{profile}", s.handleUpdateProfile)
	h("DELETE "+b+"/credential-profiles/{profile}", s.handleDeleteProfile)
	h("GET "+b+"/credential-profiles/{profile}/accounts/{credential}", s.handleListAccounts)
	h("POST "+b+"/credential-profiles/{profile}/accounts/{credential}", s.handleAddAccount)
	h("DELETE "+b+"/credential-profiles/{profile}/accounts/{credential}/{account}", s.handleDeleteAccount)
	h("PUT "+b+"/credential-profiles/{profile}/accounts/{credential}/{account}/active", s.handleActivateAccount)
	h("PUT "+b+"/credential-profiles/{profile}/keys/{credential}", s.handleSetKey)
	h("DELETE "+b+"/credential-profiles/{profile}/keys/{credential}", s.handleDeleteKey)
	h("PUT "+b+"/credential-profiles/{profile}/custom-apis/{name}", s.handleSetCustomAPI)
	h("DELETE "+b+"/credential-profiles/{profile}/custom-apis/{name}", s.handleDeleteCustomAPI)
	h("PUT "+b+"/github", s.handleSetGitHub)
	h("GET "+b+"/repos", s.handleRepos)
	h("POST "+b+"/repos", s.handleAddDefaultRepo)

	// Snapshots.
	h("GET "+b+"/snapshots", s.handleOrgSnapshots)
	h("DELETE "+b+"/snapshots/{snapshotId}", s.handleDeleteSnapshot)
	h("GET "+b+"/snapshots/{snapshotId}/tree", s.handleSnapshotTree)
	h("GET "+b+"/snapshots/{snapshotId}/files", s.handleSnapshotFiles)
	h("GET "+b+"/snapshots/{snapshotId}/download", s.handleSnapshotDownload)
	h("POST "+b+"/snapshots/{snapshotId}/restore", s.handleSnapshotRestore)
	for _, base := range []string{"/saved-snapshots", "/named-snapshots"} {
		h("GET "+b+base, s.handleListSaved)
		h("POST "+b+base, s.handleCreateSaved)
		h("GET "+b+base+"/{name}", s.handleGetSaved)
		h("DELETE "+b+base+"/{name}", s.handleDeleteSaved)
		h("GET "+b+base+"/{name}/shares", s.handleListShares)
		h("POST "+b+base+"/{name}/shares", s.handleCreateShare)
		h("DELETE "+b+base+"/{name}/shares/{shareId}", s.handleRevokeShare)
	}

	// Environments.
	h("GET "+b+"/environments", s.handleListEnvs)
	h("POST "+b+"/environments", s.handleCreateEnv)
	h("GET "+b+"/environments/{envId}", s.handleGetEnv)
	h("PUT "+b+"/environments/{envId}", s.handleUpdateEnv)
	h("PATCH "+b+"/environments/{envId}", s.handleUpdateEnv)
	h("DELETE "+b+"/environments/{envId}", s.handleDeleteEnv)
	h("PUT "+b+"/environments/{envId}/vars/{key}", s.handleSetVar)
	h("DELETE "+b+"/environments/{envId}/vars/{key}", s.handleDeleteVar)
	h("PUT "+b+"/environments/{envId}/secret-files", s.handleSetSecretFile)
	h("DELETE "+b+"/environments/{envId}/secret-files", s.handleDeleteSecretFile)
	h("POST "+b+"/environments/{envId}/repos", s.handleAddRepo)
	h("DELETE "+b+"/environments/{envId}/repos/{repoId...}", s.handleRemoveRepo)
	h("POST "+b+"/environments/{envId}/upgrade", s.handleUpgradeEnv)
	h("GET "+b+"/secrets", s.handleGetSecrets)
	h("POST "+b+"/secrets", s.handleSetSecrets)

	// Webhooks, telemetry.
	h("GET "+b+"/webhooks", s.handleListWebhooks)
	h("POST "+b+"/webhooks", s.handleCreateWebhook)
	h("GET "+b+"/webhooks/{id}", s.handleGetWebhook)
	h("PATCH "+b+"/webhooks/{id}", s.handleUpdateWebhook)
	h("DELETE "+b+"/webhooks/{id}", s.handleDeleteWebhook)
	h("POST "+b+"/webhooks/{id}/rotate", s.handleRotateWebhook)
	h("GET "+b+"/telemetry", s.handleGetTelemetry)
	h("PUT "+b+"/telemetry", s.handleSetTelemetry)
	h("DELETE "+b+"/telemetry", s.handleDeleteTelemetry)

	// AI proxy for sandboxes (auth by proxy token, implemented by CredentialService).
	m.HandleFunc("/ai/", func(w http.ResponseWriter, r *http.Request) {
		if ph := s.c.Credentials().ProxyHandler(); ph != nil {
			ph.ServeHTTP(w, r)
			return
		}
		s.writeErr(w, r, errNotImplemented)
	})

	// Unknown API paths are JSON 404s; everything else is the dashboard.
	m.HandleFunc(b+"/", func(w http.ResponseWriter, r *http.Request) {
		s.writeErr(w, r, notFound("route "+r.Method+" "+r.URL.Path))
	})
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if s.web == nil {
			writeJSON(w, 200, map[string]any{"ok": true, "type": "ship", "api": s.c.PublicURL() + api.BasePath})
			return
		}
		s.web.ServeHTTP(w, r)
	})
}

// loopback serves API requests made by in-process clients (the MCP handler) without a
// network round trip.
type loopback struct{ s *Server }

func (l loopback) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.RemoteAddr = "127.0.0.1:0"
	r.RequestURI = req.URL.RequestURI()
	rec := httptest.NewRecorder()
	l.s.serveAPI(rec, r)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}
