package wire

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/oauth"
	"github.com/VishiATChoudhary/ship/internal/server"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ---------- oauth.Store ----------

type oauthStore struct {
	clients kvDocs[oauth.Client]
	codes   kvDocs[oauth.Code]
	grants  kvDocs[oauth.Grant]
}

func newOAuthStore(c *core.Core) *oauthStore {
	st := c.Store()
	return &oauthStore{kvDocs[oauth.Client]{st, "oauth.client"}, kvDocs[oauth.Code]{st, "oauth.code"}, kvDocs[oauth.Grant]{st, "oauth.grant"}}
}

func (s *oauthStore) PutClient(ctx context.Context, c *oauth.Client) error {
	return s.clients.put(ctx, c.ClientID, c)
}
func (s *oauthStore) GetClient(ctx context.Context, id string) (*oauth.Client, error) {
	return s.clients.get(ctx, id, oauth.ErrNotFound)
}
func (s *oauthStore) ListClients(ctx context.Context, ownerID string) ([]*oauth.Client, error) {
	all, err := s.clients.all(ctx)
	if err != nil {
		return nil, err
	}
	var out []*oauth.Client
	for _, c := range all {
		if c.OwnerID == ownerID {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}
func (s *oauthStore) DeleteClient(ctx context.Context, id string) error {
	return s.clients.del(ctx, id)
}
func (s *oauthStore) PutCode(ctx context.Context, c *oauth.Code) error {
	return s.codes.put(ctx, c.Hash, c)
}
func (s *oauthStore) GetCode(ctx context.Context, h string) (*oauth.Code, error) {
	return s.codes.get(ctx, h, oauth.ErrNotFound)
}
func (s *oauthStore) PutGrant(ctx context.Context, g *oauth.Grant) error {
	return s.grants.put(ctx, g.ID, g)
}
func (s *oauthStore) GetGrant(ctx context.Context, id string) (*oauth.Grant, error) {
	return s.grants.get(ctx, id, oauth.ErrNotFound)
}
func (s *oauthStore) FindGrant(ctx context.Context, h string) (*oauth.Grant, error) {
	if h == "" {
		return nil, oauth.ErrNotFound
	}
	return s.grants.find(ctx, func(g *oauth.Grant) bool {
		return g.RefreshHash == h || g.PrevRefreshHash == h || g.AccessHash == h
	}, oauth.ErrNotFound)
}
func (s *oauthStore) ListGrants(ctx context.Context, userID, clientID string) ([]*oauth.Grant, error) {
	all, err := s.grants.all(ctx)
	if err != nil {
		return nil, err
	}
	var out []*oauth.Grant
	for _, g := range all {
		if (userID == "" || g.UserID == userID) && (clientID == "" || g.ClientID == clientID) {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}
func (s *oauthStore) DeleteGrant(ctx context.Context, id string) error { return s.grants.del(ctx, id) }

// ---------- sessions and keys ----------

type oauthSessions struct{ c *core.Core }

func (s oauthSessions) User(r *http.Request) (string, string, bool) {
	ck, err := r.Cookie(server.SessionCookie)
	if err != nil || ck.Value == "" {
		return "", "", false
	}
	p, err := s.c.AuthenticateSession(r.Context(), ck.Value)
	if err != nil || p.User.Status != "active" {
		return "", "", false
	}
	return p.UserID(), p.User.DisplayName, true
}

// LoginURL is the dashboard sign-in page, which returns to next after signing in.
func (s oauthSessions) LoginURL(next string) string {
	return "/signin?next=" + url.QueryEscape(next)
}

type oauthKeys struct{ c *core.Core }

func (k oauthKeys) Mint(ctx context.Context, userID string, req oauth.MintRequest) (oauth.MintedKey, error) {
	key, secret, err := k.c.MintKey(ctx, userID, req.Name, req.ClientID, req.Actions, req.TTL)
	if err != nil {
		return oauth.MintedKey{}, err
	}
	return oauth.MintedKey{ID: key.ID, Secret: secret, ExpiresAt: *key.Scope.ExpiresAt}, nil
}

func (k oauthKeys) Revoke(ctx context.Context, keyID string) error {
	return k.c.RevokeKeyID(ctx, keyID)
}

// NewOAuth builds the Sign in with Ship server and its routes.
func NewOAuth(c *core.Core, log *slog.Logger) (*oauth.Server, []server.Route) {
	srv := oauth.NewServer(newOAuthStore(c), oauthSessions{c}, oauthKeys{c}, oauth.Config{
		Issuer: strings.TrimRight(c.PublicURL(), "/"), CSRFSecret: []byte(c.Keyring().MAC("oauth-csrf")), Log: log,
	})
	h := srv.Handler()
	b := api.BasePath
	routes := []server.Route{
		{Pattern: "/.well-known/oauth-authorization-server", Public: h},
		{Pattern: "/.well-known/oauth-authorization-server/", Public: h},
		{Pattern: "/.well-known/oauth-protected-resource", Public: h},
		{Pattern: "/.well-known/oauth-protected-resource/", Public: h},
		{Pattern: "/oauth/", Public: h},
	}
	// Management endpoints act for the signed-in user (session or a full key).
	mgmt := func(pattern string, fn func(w http.ResponseWriter, r *http.Request, p *core.Principal) error) {
		routes = append(routes, server.Route{Pattern: pattern, Authed: func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
			if p.Key != nil && !p.Can(core.ActAll) {
				return core.Forbidden("insufficient_scope", "managing OAuth apps needs a full key or a browser session")
			}
			return fn(w, r, p)
		}})
	}
	ok := func(w http.ResponseWriter, v any, err error) error {
		if err != nil {
			return err
		}
		server.WriteJSON(w, 200, v)
		return nil
	}
	mgmt("GET "+b+"/oauth-apps", func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		v, err := srv.ListApps(r.Context(), p.UserID())
		return ok(w, v, err)
	})
	mgmt("POST "+b+"/oauth-apps", func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		var req api.CreateOAuthAppRequest
		if err := decodeBody(r, &req); err != nil {
			return err
		}
		v, err := srv.CreateApp(r.Context(), p.UserID(), req)
		if err != nil {
			return err
		}
		server.WriteJSON(w, 201, v)
		return nil
	})
	mgmt("PUT "+b+"/oauth-apps/{id}", func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		var req api.UpdateOAuthAppRequest
		if err := decodeBody(r, &req); err != nil {
			return err
		}
		v, err := srv.UpdateApp(r.Context(), p.UserID(), r.PathValue("id"), req)
		return ok(w, v, err)
	})
	mgmt("POST "+b+"/oauth-apps/{id}/secret", func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		v, err := srv.RotateSecret(r.Context(), p.UserID(), r.PathValue("id"))
		return ok(w, v, err)
	})
	mgmt("DELETE "+b+"/oauth-apps/{id}", func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		err := srv.DeleteApp(r.Context(), p.UserID(), r.PathValue("id"))
		return ok(w, api.SimpleResponse{Envelope: api.Envelope{OK: true, Type: "oauth_app.deleted"}, Success: true}, err)
	})
	mgmt("GET "+b+"/oauth-connections", func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		v, err := srv.Connections(r.Context(), p.UserID())
		return ok(w, v, err)
	})
	mgmt("DELETE "+b+"/oauth-connections/{clientId}", func(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
		err := srv.Disconnect(r.Context(), p.UserID(), r.PathValue("clientId"))
		return ok(w, api.SimpleResponse{Envelope: api.Envelope{OK: true, Type: "oauth_connection.deleted"}, Success: true}, err)
	})
	return srv, routes
}

func decodeBody(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return core.BadRequest("reading body: %v", err)
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		return core.BadRequest("invalid JSON body: %v", err)
	}
	return nil
}
