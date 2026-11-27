package oauth

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// Error is an API-mappable error for the management methods.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string     { return e.Code + ": " + e.Message }
func (e *Error) HTTPStatus() int   { return e.Status }
func (e *Error) ErrorCode() string { return e.Code }

func errf(status int, code, format string, a ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, a...)}
}

func view(c *Client) api.OAuthApp {
	v := api.OAuthApp{ClientID: c.ClientID, Name: c.Name, RedirectURIs: append([]string{}, c.RedirectURIs...),
		Public: c.Public, Dynamic: c.Dynamic, CreatedAt: c.CreatedAt}
	if c.OwnerID != "" {
		v.OwnerID = &c.OwnerID
	}
	return v
}

func checkRedirects(uris []string) error {
	if len(uris) == 0 || len(uris) > 20 {
		return errors.New("give 1 to 20 redirect URIs")
	}
	for _, u := range uris {
		if err := ValidateRedirectURI(u); err != nil {
			return fmt.Errorf("%s: %v", u, err)
		}
	}
	return nil
}

func (s *Server) newClient(ctx context.Context, ownerID string, req api.CreateOAuthAppRequest, dynamic bool) (*Client, string, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 100 {
		return nil, "", errf(400, "invalid_name", "an app name is 1 to 100 characters")
	}
	if err := checkRedirects(req.RedirectURIs); err != nil {
		return nil, "", errf(400, "invalid_redirect_uri", "%v", err)
	}
	c := &Client{ClientID: randToken("shipapp_", 16), Name: name, RedirectURIs: req.RedirectURIs, Public: req.NoSecret,
		Dynamic: dynamic, OwnerID: ownerID, CreatedAt: s.cfg.Now().UTC()}
	secret := ""
	if !c.Public {
		secret = randToken("shipsecret_", 32)
		c.SecretHash = hashTok(secret)
	}
	return c, secret, s.store.PutClient(ctx, c)
}

// CreateApp backs POST /oauth-apps. The secret is returned once.
func (s *Server) CreateApp(ctx context.Context, ownerID string, req api.CreateOAuthAppRequest) (api.OAuthAppResponse, error) {
	c, secret, err := s.newClient(ctx, ownerID, req, false)
	if err != nil {
		return api.OAuthAppResponse{}, err
	}
	return api.OAuthAppResponse{Envelope: api.Envelope{OK: true, Type: "oauth_app.created"}, App: view(c), ClientSecret: secret}, nil
}

func (s *Server) ownApp(ctx context.Context, ownerID, clientID string) (*Client, error) {
	c, err := s.store.GetClient(ctx, clientID)
	if err != nil || c.OwnerID != ownerID || ownerID == "" {
		return nil, errf(404, "not_found", "no OAuth app %q", clientID)
	}
	return c, nil
}

// ListApps backs GET /oauth-apps.
func (s *Server) ListApps(ctx context.Context, ownerID string) (api.OAuthAppList, error) {
	cs, err := s.store.ListClients(ctx, ownerID)
	out := api.OAuthAppList{Envelope: api.Envelope{OK: true, Type: "oauth_app.list"}, Apps: []api.OAuthApp{}}
	for _, c := range cs {
		out.Apps = append(out.Apps, view(c))
	}
	return out, err
}

// UpdateApp backs PUT /oauth-apps/{id}.
func (s *Server) UpdateApp(ctx context.Context, ownerID, clientID string, req api.UpdateOAuthAppRequest) (api.OAuthAppResponse, error) {
	c, err := s.ownApp(ctx, ownerID, clientID)
	if err != nil {
		return api.OAuthAppResponse{}, err
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" || len(n) > 100 {
			return api.OAuthAppResponse{}, errf(400, "invalid_name", "an app name is 1 to 100 characters")
		}
		c.Name = n
	}
	if req.RedirectURIs != nil {
		if err := checkRedirects(req.RedirectURIs); err != nil {
			return api.OAuthAppResponse{}, errf(400, "invalid_redirect_uri", "%v", err)
		}
		c.RedirectURIs = req.RedirectURIs
	}
	return api.OAuthAppResponse{Envelope: api.Envelope{OK: true, Type: "oauth_app.info"}, App: view(c)}, s.store.PutClient(ctx, c)
}

// RotateSecret backs POST /oauth-apps/{id}/secret: a new secret, the old one stops.
func (s *Server) RotateSecret(ctx context.Context, ownerID, clientID string) (api.OAuthAppResponse, error) {
	c, err := s.ownApp(ctx, ownerID, clientID)
	if err != nil {
		return api.OAuthAppResponse{}, err
	}
	if c.Public {
		return api.OAuthAppResponse{}, errf(400, "public_client", "this app has no secret")
	}
	secret := randToken("shipsecret_", 32)
	c.SecretHash = hashTok(secret)
	return api.OAuthAppResponse{Envelope: api.Envelope{OK: true, Type: "oauth_app.secret"}, App: view(c), ClientSecret: secret},
		s.store.PutClient(ctx, c)
}

// DeleteApp backs DELETE /oauth-apps/{id}: every user of the app is disconnected.
func (s *Server) DeleteApp(ctx context.Context, ownerID, clientID string) error {
	if _, err := s.ownApp(ctx, ownerID, clientID); err != nil {
		return err
	}
	if err := s.revokeAll(ctx, "", clientID); err != nil {
		return err
	}
	return s.store.DeleteClient(ctx, clientID)
}

func (s *Server) revokeAll(ctx context.Context, userID, clientID string) error {
	gs, err := s.store.ListGrants(ctx, userID, clientID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range gs {
		if err := s.revokeGrant(ctx, g.ID); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// Connections backs GET /oauth-connections: the apps a user allowed.
func (s *Server) Connections(ctx context.Context, userID string) (api.OAuthConnectionList, error) {
	out := api.OAuthConnectionList{Envelope: api.Envelope{OK: true, Type: "oauth_connection.list"}, Connections: []api.OAuthConnection{}}
	gs, err := s.store.ListGrants(ctx, userID, "")
	if err != nil {
		return out, err
	}
	for _, g := range gs {
		name := g.ClientID
		if c, err := s.store.GetClient(ctx, g.ClientID); err == nil {
			name = c.Name
		}
		out.Connections = append(out.Connections, api.OAuthConnection{ClientID: g.ClientID, AppName: name,
			Scopes: append([]string{}, g.Scopes...), CreatedAt: g.CreatedAt, LastUsedAt: g.LastUsedAt})
	}
	return out, nil
}

// Disconnect backs DELETE /oauth-connections/{clientId}: the app's tokens stop at once.
func (s *Server) Disconnect(ctx context.Context, userID, clientID string) error {
	return s.revokeAll(ctx, userID, clientID)
}
