# internal/oauth: "Sign in with Ship" wiring guide

An OAuth 2.1 authorization server. Access tokens are ordinary scoped Ship API keys (1 hour),
so the rest of shipd needs no OAuth awareness. Public types are in `pkg/api/x_harness.go`.

## Construct and mount

```go
srv := oauth.NewServer(store oauth.Store, sessions oauth.Sessions, keys oauth.KeyMinter, oauth.Config{
	Issuer:     "https://api.<domain>", // metadata, endpoints and the MCP resource hang off it
	CSRFSecret: key,                    // stable across restarts
	// Prefix "/oauth", MCPPath "/mcp", AccessTTL 1h, CodeTTL 5m, ReuseGrace 1m are the defaults
})
h := srv.Handler()
mux.Handle("/.well-known/oauth-authorization-server", h)
mux.Handle("/.well-known/oauth-authorization-server/", h)
mux.Handle("/.well-known/oauth-protected-resource", h)
mux.Handle("/.well-known/oauth-protected-resource/", h)
mux.Handle("/oauth/", h) // authorize (GET page, POST consent), token, revoke, register
```

On a 401 from `/mcp`, set `WWW-Authenticate: srv.WWWAuthenticate()` so MCP clients (Claude,
Claude Code, Cursor) find the metadata, self-register (RFC 7591), and run the code + PKCE flow.

## The server implements

```go
type Sessions interface {
	User(r *http.Request) (userID, displayName string, ok bool) // the dashboard session cookie
	LoginURL(next string) string                                 // login page that returns to next
}

type KeyMinter interface {
	// Mint a scoped API key: Actions are api.APIKeyScope.Actions, Sandboxes/Environments ["*"],
	// expiry now+TTL. Name "OAuth: <app>"; tag it with ClientID. Secret is the access token.
	Mint(ctx context.Context, userID string, req oauth.MintRequest) (oauth.MintedKey, error)
	Revoke(ctx context.Context, keyID string) error
}

type Store interface { // oauth.NewMemStore() in tests
	PutClient(ctx context.Context, c *oauth.Client) error
	GetClient(ctx context.Context, clientID string) (*oauth.Client, error) // oauth.ErrNotFound
	ListClients(ctx context.Context, ownerID string) ([]*oauth.Client, error)
	DeleteClient(ctx context.Context, clientID string) error
	PutCode(ctx context.Context, c *oauth.Code) error
	GetCode(ctx context.Context, hash string) (*oauth.Code, error)
	PutGrant(ctx context.Context, g *oauth.Grant) error
	GetGrant(ctx context.Context, id string) (*oauth.Grant, error)
	FindGrant(ctx context.Context, tokenHash string) (*oauth.Grant, error) // by refreshHash, prevRefreshHash or accessHash
	ListGrants(ctx context.Context, userID, clientID string) ([]*oauth.Grant, error)
	DeleteGrant(ctx context.Context, id string) error
}
```

Only hashes of codes, refresh tokens, access tokens and client secrets are stored.

## Management endpoints (browser session, the signed-in user is ownerID/userID)

| Endpoint | Call |
| - | - |
| GET /oauth-apps | `srv.ListApps(ctx, ownerID) (api.OAuthAppList, error)` |
| POST /oauth-apps | `srv.CreateApp(ctx, ownerID, api.CreateOAuthAppRequest) (api.OAuthAppResponse, error)` (secret shown once; `noSecret` for native apps) |
| PUT /oauth-apps/{id} | `srv.UpdateApp(ctx, ownerID, id, api.UpdateOAuthAppRequest)` |
| POST /oauth-apps/{id}/secret | `srv.RotateSecret(ctx, ownerID, id)` |
| DELETE /oauth-apps/{id} | `srv.DeleteApp(ctx, ownerID, id) error` (disconnects every user) |
| GET /oauth-connections | `srv.Connections(ctx, userID) (api.OAuthConnectionList, error)` |
| DELETE /oauth-connections/{clientId} | `srv.Disconnect(ctx, userID, clientID) error` (its tokens stop at once) |

## Protocol behaviour

* PKCE S256 required. Codes are single use; a replayed code revokes what it produced.
* Redirect URIs: https, http on loopback (any port matches, RFC 8252), private-use schemes. An
  unknown client or redirect URI gets an error page, never a redirect.
* Responses carry `iss` (RFC 9207). Consent page: scope checkboxes, CSRF bound to the user and
  request, `X-Frame-Options: DENY` and a strict CSP.
* Refresh rotates both tokens and revokes the old access key. The previous refresh token
  within 1 minute gets `invalid_grant` but keeps the connection; after that it ends the connection.
* Scopes (`oauth.Scopes`): the pkg/api action names minus `keys.manage`, `credentials.write` and `*`.
  With no `scope` asked, the consent page offers all and pre-checks a useful set.
* Token errors are `{"error","error_description"}` (invalid_client 401, invalid_grant, invalid_scope,
  unsupported_grant_type). Revoke (RFC 7009) takes an access or a refresh token and ends the connection.
