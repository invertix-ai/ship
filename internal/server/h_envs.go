package server

import (
	"net/http"

	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

func (s *Server) envResponse(w http.ResponseWriter, status int, typ string, e *store.Environment) {
	writeJSON(w, status, api.EnvironmentResponse{Envelope: env(typ), Success: true, Environment: s.c.EnvironmentView(e),
		VersionID: e.LatestVersionID, VersionNumber: e.LatestVersionNumber})
}

func (s *Server) handleListEnvs(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	l, err := s.c.ListEnvironments(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.EnvironmentList{Envelope: env("environment.list"), Environments: l})
	return nil
}

func (s *Server) handleCreateEnv(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.CreateEnvironmentRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	e, err := s.c.CreateEnvironment(r.Context(), p, req.Name)
	if err != nil {
		return err
	}
	s.envResponse(w, 201, "environment.created", e)
	return nil
}

func (s *Server) handleGetEnv(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	e, err := s.c.GetEnvironment(r.Context(), p, r.PathValue("envId"))
	if err != nil {
		return err
	}
	s.envResponse(w, 200, "environment.info", e)
	return nil
}

func (s *Server) handleUpdateEnv(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.UpdateEnvironmentRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	e, err := s.c.UpdateEnvironment(r.Context(), p, r.PathValue("envId"), req)
	if err != nil {
		return err
	}
	s.envResponse(w, 200, "environment.updated", e)
	return nil
}

func (s *Server) handleDeleteEnv(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.c.DeleteEnvironment(r.Context(), p, r.PathValue("envId")); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("environment.deleted"), Success: true, ID: r.PathValue("envId")})
	return nil
}

func (s *Server) handleSetVar(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.ValueRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	e, err := s.c.SetVar(r.Context(), p, r.PathValue("envId"), r.PathValue("key"), &req.Value)
	if err != nil {
		return err
	}
	s.envResponse(w, 200, "environment.updated", e)
	return nil
}

func (s *Server) handleDeleteVar(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	e, err := s.c.SetVar(r.Context(), p, r.PathValue("envId"), r.PathValue("key"), nil)
	if err != nil {
		return err
	}
	s.envResponse(w, 200, "environment.updated", e)
	return nil
}

func (s *Server) handleSetSecretFile(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.SecretFile
	if err := decode(r, &req); err != nil {
		return err
	}
	e, err := s.c.SetSecretFile(r.Context(), p, r.PathValue("envId"), req.Path, &req.Contents)
	if err != nil {
		return err
	}
	s.envResponse(w, 200, "environment.updated", e)
	return nil
}

func (s *Server) handleDeleteSecretFile(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	e, err := s.c.SetSecretFile(r.Context(), p, r.PathValue("envId"), r.URL.Query().Get("path"), nil)
	if err != nil {
		return err
	}
	s.envResponse(w, 200, "environment.updated", e)
	return nil
}

func (s *Server) handleAddRepo(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.EnvRepository
	if err := decode(r, &req); err != nil {
		return err
	}
	e, err := s.c.AddRepo(r.Context(), p, r.PathValue("envId"), req)
	if err != nil {
		return err
	}
	s.envResponse(w, 200, "environment.updated", e)
	return nil
}

func (s *Server) handleRemoveRepo(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	e, err := s.c.RemoveRepo(r.Context(), p, r.PathValue("envId"), r.PathValue("repoId"))
	if err != nil {
		return err
	}
	s.envResponse(w, 200, "environment.updated", e)
	return nil
}

func (s *Server) handleUpgradeEnv(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.UpgradeRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	out, err := s.c.UpgradeEnvironment(r.Context(), p, r.PathValue("envId"), req.SandboxIDs)
	if err != nil {
		return err
	}
	writeJSON(w, 200, out)
	return nil
}

// /secrets reads and writes the env contents and secret files of the default environment.
type secretsBody struct {
	api.Envelope
	Success       bool             `json:"success"`
	EnvironmentID string           `json:"environmentId"`
	EnvContents   string           `json:"envContents"`
	SecretFiles   []api.SecretFile `json:"secretFiles"`
}

func (s *Server) secretsResponse(w http.ResponseWriter, typ string, e *store.Environment) {
	v := s.c.EnvironmentView(e)
	writeJSON(w, 200, secretsBody{Envelope: env(typ), Success: true, EnvironmentID: e.ID, EnvContents: v.EnvContents, SecretFiles: v.SecretFiles})
}

func (s *Server) handleGetSecrets(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := p.Require(core.ActEnvRead); err != nil {
		return err
	}
	e, err := s.c.DefaultEnvironment(r.Context(), p, false)
	if err != nil {
		writeJSON(w, 200, secretsBody{Envelope: env("secrets.info"), Success: true, SecretFiles: []api.SecretFile{}})
		return nil
	}
	s.secretsResponse(w, "secrets.info", e)
	return nil
}

func (s *Server) handleSetSecrets(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req struct {
		EnvContents *string          `json:"envContents"`
		SecretFiles []api.SecretFile `json:"secretFiles"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := p.Require(core.ActEnvWrite); err != nil {
		return err
	}
	e, err := s.c.DefaultEnvironment(r.Context(), p, true)
	if err != nil {
		return err
	}
	e, err = s.c.UpdateEnvironment(r.Context(), p, e.ID, api.UpdateEnvironmentRequest{EnvContents: req.EnvContents, SecretFiles: req.SecretFiles})
	if err != nil {
		return err
	}
	s.secretsResponse(w, "secrets.updated", e)
	return nil
}

// POST /repos {repositoryId, baseBranch}: add a repo to the default environment.
func (s *Server) handleAddDefaultRepo(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.EnvRepository
	if err := decode(r, &req); err != nil {
		return err
	}
	if err := p.Require(core.ActEnvWrite); err != nil {
		return err
	}
	e, err := s.c.DefaultEnvironment(r.Context(), p, true)
	if err != nil {
		return err
	}
	e, err = s.c.AddRepo(r.Context(), p, e.ID, req)
	if err != nil {
		return err
	}
	v := s.c.EnvironmentView(e)
	writeJSON(w, 200, map[string]any{"ok": true, "type": "repo.added", "success": true, "environmentId": e.ID, "selectedRepositories": v.Repositories})
	return nil
}
