package server

import (
	"net/http"
	"time"

	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Routes in this file are implemented by core.AgentService and core.CredentialService
// (internal/agents, internal/aiproxy). Until those are wired they answer 501.

func (s *Server) liveSandbox(r *http.Request, p *core.Principal, action string) (*store.Sandbox, error) {
	return s.c.SandboxFor(r.Context(), p, r.PathValue("id"), action)
}

func (s *Server) handlePrompt(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.PromptRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	sb, err := s.liveSandbox(r, p, core.ActAgentPrompt)
	if err != nil {
		return err
	}
	out, err := s.c.Agents().Prompt(r.Context(), p, sb, req)
	if err != nil {
		return err
	}
	writeJSON(w, 202, out)
	return nil
}

func (s *Server) handleGetPrompt(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.liveSandbox(r, p, core.ActSandboxRead)
	if err != nil {
		return err
	}
	out, err := s.c.Agents().GetPrompt(r.Context(), p, sb, r.PathValue("promptId"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleSteer(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.SteerRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	sb, err := s.liveSandbox(r, p, core.ActAgentPrompt)
	if err != nil {
		return err
	}
	out, err := s.c.Agents().Steer(r.Context(), p, sb, req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleInterrupt(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.liveSandbox(r, p, core.ActAgentPrompt)
	if err != nil {
		return err
	}
	out, err := s.c.Agents().Interrupt(r.Context(), p, sb, r.URL.Query().Get("conversation"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleConversations(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sb, err := s.liveSandbox(r, p, core.ActSandboxRead)
	if err != nil {
		return err
	}
	out, err := s.c.Agents().Conversations(r.Context(), p, sb)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleProviderModels(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	out, err := s.c.Agents().ProviderModels(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

// ---------- credentials ----------

func (s *Server) handleAIAccess(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.AIAccessRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := p.Require(core.ActCredWrite); err != nil {
		return err
	}
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxRead)
	if err != nil {
		return err
	}
	if p.BoundSandbox() != "" {
		return core.Forbidden("sandbox_bound", "a sandbox cannot change its own AI access")
	}
	sb, err = s.c.SetAIBlocked(r.Context(), sb.ID, req.Blocked)
	if err != nil {
		return err
	}
	if err := s.c.Credentials().SetAIBlocked(r.Context(), sb, req.Blocked); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"ok": true, "type": "ai_access.updated", "sandboxId": sb.ID, "blocked": req.Blocked})
	return nil
}

func since(r *http.Request) (time.Time, error) {
	t, err := qTime(r, "since")
	if err != nil {
		return t, err
	}
	if t.IsZero() {
		t = time.Now().AddDate(0, 0, -30)
	}
	return t, nil
}

func (s *Server) handleSandboxAIUsage(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	t, err := since(r)
	if err != nil {
		return err
	}
	sb, err := s.c.SandboxFor(r.Context(), p, r.PathValue("id"), core.ActSandboxRead)
	if err != nil {
		return err
	}
	out, err := s.c.Credentials().SandboxAIUsage(r.Context(), p, sb, t)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleAIUsage(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	t, err := since(r)
	if err != nil {
		return err
	}
	out, err := s.c.Credentials().AIUsage(r.Context(), p, t)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleGetAIProxy(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := p.Require(core.ActCredRead); err != nil {
		return err
	}
	out, err := s.c.Credentials().GetAIProxy(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleSetAIProxy(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.AIProxyRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := p.Require(core.ActCredWrite); err != nil {
		return err
	}
	out, err := s.c.Credentials().SetAIProxy(r.Context(), p, req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) credRead(p *core.Principal) error  { return p.Require(core.ActCredRead) }
func (s *Server) credWrite(p *core.Principal) error { return p.Require(core.ActCredWrite) }

func (s *Server) handleListProfiles(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.credRead(p); err != nil {
		return err
	}
	out, err := s.c.Credentials().ListProfiles(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleCreateProfile(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.CreateProfileRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.credWrite(p); err != nil {
		return err
	}
	out, err := s.c.Credentials().CreateProfile(r.Context(), p, req)
	if err != nil {
		return err
	}
	writeJSON(w, 201, out)
	return nil
}

func (s *Server) handleUpdateProfile(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.UpdateProfileRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.credWrite(p); err != nil {
		return err
	}
	out, err := s.c.Credentials().UpdateProfile(r.Context(), p, r.PathValue("profile"), req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.credWrite(p); err != nil {
		return err
	}
	if err := s.c.Credentials().DeleteProfile(r.Context(), p, r.PathValue("profile")); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("credential_profile.deleted"), Success: true})
	return nil
}

func (s *Server) handleListAccounts(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.credRead(p); err != nil {
		return err
	}
	out, err := s.c.Credentials().ListAccounts(r.Context(), p, r.PathValue("profile"), r.PathValue("credential"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleAddAccount(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.ValueRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.credWrite(p); err != nil {
		return err
	}
	out, err := s.c.Credentials().AddAccount(r.Context(), p, r.PathValue("profile"), r.PathValue("credential"), req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.credWrite(p); err != nil {
		return err
	}
	out, err := s.c.Credentials().DeleteAccount(r.Context(), p, r.PathValue("profile"), r.PathValue("credential"), r.PathValue("account"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleActivateAccount(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.credWrite(p); err != nil {
		return err
	}
	out, err := s.c.Credentials().ActivateAccount(r.Context(), p, r.PathValue("profile"), r.PathValue("credential"), r.PathValue("account"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleSetKey(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.ValueRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.credWrite(p); err != nil {
		return err
	}
	out, err := s.c.Credentials().SetKey(r.Context(), p, r.PathValue("profile"), r.PathValue("credential"), req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleDeleteKey(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.credWrite(p); err != nil {
		return err
	}
	out, err := s.c.Credentials().DeleteKey(r.Context(), p, r.PathValue("profile"), r.PathValue("credential"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleSetCustomAPI(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.ValueRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.credWrite(p); err != nil {
		return err
	}
	out, err := s.c.Credentials().SetCustomAPI(r.Context(), p, r.PathValue("profile"), r.PathValue("name"), req)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleDeleteCustomAPI(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.credWrite(p); err != nil {
		return err
	}
	out, err := s.c.Credentials().DeleteCustomAPI(r.Context(), p, r.PathValue("profile"), r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

func (s *Server) handleSetGitHub(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req struct {
		Token string `json:"token"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := s.credWrite(p); err != nil {
		return err
	}
	if err := s.c.Credentials().SetGitHubToken(r.Context(), p, req.Token); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("github.updated"), Success: true})
	return nil
}

func (s *Server) handleRepos(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := p.Require(core.ActEnvRead); err != nil {
		return err
	}
	out, err := s.c.Credentials().ListRepos(r.Context(), p, r.URL.Query().Get("q"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}
