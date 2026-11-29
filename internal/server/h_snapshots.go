package server

import (
	"io"
	"net/http"
	"strings"

	"github.com/invertix-ai/ship/internal/core"
	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

func (s *Server) handleOrgSnapshots(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	limit, err := qLimit(r, 100, 500)
	if err != nil {
		return err
	}
	l, err := s.c.OrgSnapshots(r.Context(), p, limit)
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.SnapshotList{Envelope: env("snapshot.list"), Snapshots: l, PageInfo: api.PageInfo{Limit: limit}})
	return nil
}

func (s *Server) handleDeleteSnapshot(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	d, err := s.c.DeleteSnapshot(r.Context(), p, r.PathValue("snapshotId"))
	if err != nil {
		return err
	}
	op := d.DeletionOperation
	writeJSON(w, 202, api.DeletionResponse{Envelope: env("snapshot.deleting"), Operation: &op, Operations: []api.DeletionOperation{op}})
	return nil
}

func (s *Server) handleSnapshotTree(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	limit, err := qLimit(r, 1000, 10000)
	if err != nil {
		return err
	}
	t, err := s.c.SnapshotTree(r.Context(), p, r.PathValue("snapshotId"), r.URL.Query().Get("path"), limit)
	if err != nil {
		return err
	}
	writeJSON(w, 200, t)
	return nil
}

func (s *Server) handleSnapshotFiles(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	path := r.URL.Query().Get("path")
	if path == "" {
		return core.BadRequest("path is required")
	}
	rc, isTar, err := s.c.SnapshotFile(r.Context(), p, r.PathValue("snapshotId"), path)
	if err != nil {
		return err
	}
	defer rc.Close()
	name := baseName(strings.TrimRight(path, "/"))
	if isTar {
		w.Header().Set("Content-Type", "application/x-tar")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.tar"`)
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	}
	_, _ = io.Copy(w, rc)
	return nil
}

func (s *Server) handleSnapshotDownload(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	id := r.PathValue("snapshotId")
	// Validate access before committing to a 200.
	if _, err := s.c.SnapshotTree(r.Context(), p, id, "/home/user", 1); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+id+`.tar.gz"`)
	if err := s.c.SnapshotDownload(r.Context(), p, id, qBool(r, "whole"), w); err != nil {
		s.log.Warn("snapshot download", "snapshot", id, "err", err)
	}
	return nil
}

func (s *Server) handleSnapshotRestore(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req struct {
		SandboxID string `json:"sandboxId"`
	}
	if err := decode(r, &req); err != nil {
		return err
	}
	sb, err := s.c.RestoreSnapshot(r.Context(), p, r.PathValue("snapshotId"), qBool(r, "wait"))
	if err != nil {
		return err
	}
	writeJSON(w, 201, s.sandboxResponse(r, p, "snapshot.restored", []*store.Sandbox{sb}))
	return nil
}

func (s *Server) handleListSaved(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	l, err := s.c.ListSaved(r.Context(), p)
	if err != nil {
		return err
	}
	writeJSON(w, 200, l)
	return nil
}

func (s *Server) handleCreateSaved(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	var req api.SavedSnapshotRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	sv, err := s.c.SaveSnapshot(r.Context(), p, req)
	if err != nil {
		return err
	}
	writeJSON(w, 202, api.SavedSnapshotResponse{Envelope: env("saved_snapshot.saving"), Status: sv.Status, Snapshot: core.SavedView(sv)})
	return nil
}

func (s *Server) handleGetSaved(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sv, err := s.c.GetSaved(r.Context(), p, r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.SavedSnapshotResponse{Envelope: env("saved_snapshot.info"), Status: sv.Status, Snapshot: core.SavedView(sv)})
	return nil
}

func (s *Server) handleDeleteSaved(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if err := s.c.DeleteSaved(r.Context(), p, r.PathValue("name")); err != nil {
		return err
	}
	writeJSON(w, 200, api.SimpleResponse{Envelope: env("saved_snapshot.deleted"), Success: true})
	return nil
}

func (s *Server) handleListShares(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	l, err := s.c.ListShares(r.Context(), p, r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.SnapshotShareList{Envelope: env("saved_snapshot.shares"), Name: r.PathValue("name"), Shares: l})
	return nil
}

func (s *Server) handleCreateShare(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sh, code, err := s.c.CreateShare(r.Context(), p, r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, 201, api.SnapshotShareResponse{Envelope: env("saved_snapshot.share_created"), Name: r.PathValue("name"), ShareCode: code, Share: core.ShareView(sh)})
	return nil
}

func (s *Server) handleRevokeShare(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	sh, err := s.c.RevokeShare(r.Context(), p, r.PathValue("name"), r.PathValue("shareId"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, api.SnapshotShareResponse{Envelope: env("saved_snapshot.share_revoked"), Name: r.PathValue("name"), Share: core.ShareView(sh)})
	return nil
}
