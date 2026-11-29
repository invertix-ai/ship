// Package mcp exposes Ship to agents as a Model Context Protocol server.
//
// `ship mcp` serves NewServer over stdio with the CLI's credentials. shipd mounts
// NewHTTPHandler at /mcp (streamable HTTP, bearer auth), where each request acts with the
// caller's own API key.
package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/invertix-ai/ship/pkg/api"
	"github.com/invertix-ai/ship/pkg/client"
)

// Version is reported to MCP clients.
var Version = "dev"

const instructions = `Ship gives you disposable cloud Linux machines ("sandboxes": Ubuntu, root via sudo, Docker, network, a desktop) to run code safely away from the user's computer.

Typical workflow:
1. sandbox_create (waits until ready, returns its id). Reuse a sandbox for related work instead of creating many.
2. exec to run shell commands (bash -lc, cwd /home/user). Use exec_background + command_output for servers or jobs longer than a few minutes.
3. write_file / read_file / list_files / find_in_files / replace_in_files to edit code. upload_url / download_url move large files.
4. expose_port to get a URL for a web server running in the sandbox; desktop_url and desktop_screenshot for GUI work.
5. sandbox_fork to try several approaches or run tests in parallel from the same state.
6. sandbox_delete when done (or sandbox_stop to keep the disk and resume later).

Sandboxes auto-stop 1 hour after create or resume unless extended (sandbox_extend) or created with noAutoStop. A stopped sandbox keeps its disk; sandbox_resume starts it again. Errors come back as tool results with a code and HTTP status: read them and adjust. Use docs_search / docs_read for anything about Ship itself.`

// NewServer returns an MCP server with every Ship tool, acting through c.
func NewServer(c *client.Client) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "ship", Title: "Ship sandboxes", Version: Version}, &sdk.ServerOptions{Instructions: instructions})
	t := &tools{c: c}
	t.addSandboxTools(s)
	t.addExecTools(s)
	t.addFileTools(s)
	t.addAccessTools(s)
	t.addMiscTools(s)
	t.addDocsTools(s)
	return s
}

// NewDocsServer returns an MCP server with only the documentation tools.
func NewDocsServer(c *client.Client) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "ship-docs", Title: "Ship documentation", Version: Version},
		&sdk.ServerOptions{Instructions: "Search and read the Ship documentation (CLI, API, SDKs, MCP). Start with docs_search, then docs_read the best page."})
	(&tools{c: c}).addDocsTools(s)
	return s
}

// ServeStdio runs s over stdin/stdout until ctx ends or the client disconnects.
func ServeStdio(ctx context.Context, s *sdk.Server) error {
	return s.Run(ctx, &sdk.StdioTransport{})
}

// HTTPOptions configures NewHTTPHandler.
type HTTPOptions struct {
	// HTTPClient is used for the calls the tools make to the Ship API (for example an
	// in-process round tripper). Default: a plain http.Client.
	HTTPClient *http.Client
	// Docs serves only the documentation tools.
	Docs bool
}

// NewHTTPHandler returns a streamable HTTP MCP handler. Each request must carry
// "Authorization: Bearer <ship api key>"; tools then call the API at apiBaseURL with that
// key (and the X-Ship-Org header, when present). The handler is stateless, so every request
// is authorized on its own.
func NewHTTPHandler(apiBaseURL string, opts *HTTPOptions) http.Handler {
	if opts == nil {
		opts = &HTTPOptions{}
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{}
	}
	stream := sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		token := bearer(r)
		copts := []client.Option{client.WithHTTPClient(hc), client.WithUserAgent("ship-mcp/" + Version)}
		if org := r.Header.Get(api.HeaderOrg); org != "" {
			copts = append(copts, client.WithOrg(org))
		}
		c := client.New(apiBaseURL, token, copts...)
		if opts.Docs {
			return NewDocsServer(c)
		}
		return NewServer(c)
	}, &sdk.StreamableHTTPOptions{
		Stateless: true,
		// shipd listens on loopback behind the edge proxy, so the SDK's DNS rebinding check
		// (loopback listener + non-loopback Host) would refuse every request made at the
		// public URL. Rebinding cannot reach this handler anyway: each request needs a bearer
		// API key, which a rebinding page has no way to send.
		DisableLocalhostProtection: true,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) == "" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("WWW-Authenticate", `Bearer realm="ship"`)
			w.WriteHeader(http.StatusUnauthorized)
			msg := "missing bearer token: send Authorization: Bearer <ship api key>"
			_ = json.NewEncoder(w).Encode(api.ErrorBody{
				OK: false, Type: "error", Status: 401, Code: "unauthorized", Message: msg,
				Error: api.ErrorDetail{Code: "unauthorized", Message: msg, Status: 401},
			})
			return
		}
		stream.ServeHTTP(w, r)
	})
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// tools holds the client shared by the handlers.
type tools struct{ c *client.Client }

func ptr[T any](v T) *T { return &v }
