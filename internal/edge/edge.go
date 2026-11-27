// Package edge serves public port URLs: https://<subdomain>-<port>.<hostDomain>/ is proxied
// to 127.0.0.1:<port> inside the sandbox through the guest agent's /v1/forward, so apps bound
// to localhost work too. Non-public ports need a token: ?_token= (which sets a cookie and
// redirects to the URL without it), the X-Ship-Token header, or a Ship API key with access
// to the sandbox. WebSockets and streaming responses pass through.
package edge

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"time"

	"github.com/VishiATChoudhary/ship/internal/core"
	"github.com/VishiATChoudhary/ship/internal/store"
)

const (
	TokenParam  = "_token"
	TokenHeader = "X-Ship-Token"
	TokenCookie = "ship_edge"
)

type Proxy struct {
	c   *core.Core
	log *slog.Logger
	rp  *httputil.ReverseProxy
}

type targetKey struct{}

type target struct {
	sb   *store.Sandbox
	port int
}

func New(c *core.Core, log *slog.Logger) *Proxy {
	p := &Proxy{c: c, log: log}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			id, portStr, ok := strings.Cut(strings.TrimSuffix(host, ".edge.internal"), ".p")
			port, err := strconv.Atoi(portStr)
			if !ok || err != nil {
				return nil, fmt.Errorf("edge: bad target %q", addr)
			}
			return c.ForwardConn(ctx, id, port)
		},
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       60 * time.Second,
		ResponseHeaderTimeout: 10 * time.Minute,
		DisableCompression:    true,
	}
	p.rp = &httputil.ReverseProxy{
		Transport:     tr,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			t := pr.In.Context().Value(targetKey{}).(target)
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = t.sb.ID + ".p" + strconv.Itoa(t.port) + ".edge.internal"
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			q := pr.Out.URL.Query()
			if q.Has(TokenParam) {
				q.Del(TokenParam)
				pr.Out.URL.RawQuery = q.Encode()
			}
			pr.Out.Header.Del(TokenHeader)
			if a := pr.Out.Header.Get("Authorization"); strings.HasPrefix(a, "Bearer "+core.KeyPrefix) {
				pr.Out.Header.Del("Authorization")
			}
			stripCookies(pr.Out, TokenCookie, "ship_session")
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			status, msg := http.StatusBadGateway, "the app in the sandbox did not answer on this port"
			if ce := core.AsError(err); ce != nil {
				status, msg = ce.Status, ce.Message
				if ce.Code == "agent_unreachable" || ce.Status == 502 {
					status = http.StatusBadGateway
				}
			} else if errors.Is(err, context.Canceled) {
				return
			} else {
				msg = msg + ": " + err.Error()
			}
			page(w, status, "Unavailable", msg)
		},
	}
	return p
}

func stripCookies(r *http.Request, names ...string) {
	cs := r.Cookies()
	if len(cs) == 0 {
		return
	}
	var keep []string
	for _, c := range cs {
		drop := false
		for _, n := range names {
			if c.Name == n {
				drop = true
			}
		}
		if !drop {
			keep = append(keep, c.Name+"="+c.Value)
		}
	}
	r.Header.Del("Cookie")
	if len(keep) > 0 {
		r.Header.Set("Cookie", strings.Join(keep, "; "))
	}
}

// Parse splits "<sub>-<port>.<hostDomain>" into subdomain and port.
func (p *Proxy) Parse(host string) (string, int, bool) {
	host = strings.ToLower(host)
	dom := strings.ToLower(p.c.Config().HostDomain)
	if dom == "" {
		return "", 0, false
	}
	label, ok := strings.CutSuffix(host, "."+dom)
	if !ok {
		h, _, err := net.SplitHostPort(host)
		d, _, derr := net.SplitHostPort(dom)
		if err != nil || derr != nil {
			if err == nil {
				label, ok = strings.CutSuffix(h, "."+dom)
			}
		} else {
			label, ok = strings.CutSuffix(h, "."+d)
		}
		if !ok {
			return "", 0, false
		}
	}
	if label == "" || strings.Contains(label, ".") {
		return "", 0, false
	}
	i := strings.LastIndexByte(label, '-')
	if i <= 0 {
		return "", 0, false
	}
	port, err := strconv.Atoi(label[i+1:])
	if err != nil || port < 1 || port > 65535 {
		return "", 0, false
	}
	return label[:i], port, true
}

func (p *Proxy) Match(host string) bool {
	_, _, ok := p.Parse(host)
	return ok
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sub, port, ok := p.Parse(r.Host)
	if !ok {
		page(w, 404, "Not found", "unknown host")
		return
	}
	sb, err := p.c.Store().GetSandboxBySubdomain(r.Context(), sub)
	if err != nil {
		page(w, 404, "Not found", "no sandbox at this address")
		return
	}
	if !core.InboundAllowed(sb.Network, clientIP(r, p.c.Config().TrustProxy)) {
		page(w, 403, "Forbidden", "your address is not allowed by this sandbox's inbound policy")
		return
	}
	hp := core.FindHostedPort(sb, port)
	public := hp != nil && hp.Public
	if !public {
		ok, redirect := p.authorize(w, r, sb, port)
		if !ok {
			page(w, 401, "Protected", "this URL needs its access token (?_token=...); get it from GET /api/v1/sandboxes/"+sb.ID+"/host")
			return
		}
		if redirect {
			q := r.URL.Query()
			q.Del(TokenParam)
			u := *r.URL
			u.RawQuery = q.Encode()
			http.Redirect(w, r, u.RequestURI(), http.StatusFound)
			return
		}
	}
	switch {
	case sb.State.Live():
	case sb.State == "archived" || sb.State == "archiving":
		page(w, 503, "Sandbox stopped", "this sandbox is stopped; resume it to reach port "+strconv.Itoa(port))
		return
	case sb.State == "error":
		page(w, 503, "Sandbox error", "this sandbox is in an error state")
		return
	}
	ctx := context.WithValue(r.Context(), targetKey{}, target{sb: sb, port: port})
	p.rp.ServeHTTP(w, r.WithContext(ctx))
}

// authorize checks the port token or an API key. redirect is true when the token came in the
// query of a plain GET: a cookie was set and the client should reload without it.
func (p *Proxy) authorize(w http.ResponseWriter, r *http.Request, sb *store.Sandbox, port int) (ok, redirect bool) {
	if tok := r.URL.Query().Get(TokenParam); tok != "" {
		if !p.c.CheckPortToken(sb, port, tok) {
			return false, false
		}
		http.SetCookie(w, &http.Cookie{Name: TokenCookie, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
			Secure: p.c.Config().PublicScheme == "https", MaxAge: 7 * 24 * 3600})
		upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
		return true, r.Method == http.MethodGet && !upgrade
	}
	if tok := r.Header.Get(TokenHeader); tok != "" {
		return p.c.CheckPortToken(sb, port, tok), false
	}
	if ck, err := r.Cookie(TokenCookie); err == nil && p.c.CheckPortToken(sb, port, ck.Value) {
		return true, false
	}
	if a := r.Header.Get("Authorization"); strings.HasPrefix(a, "Bearer "+core.KeyPrefix) {
		pr, err := p.c.AuthenticateKey(r.Context(), strings.TrimPrefix(a, "Bearer "))
		if err == nil {
			if _, err := p.c.SandboxFor(r.Context(), pr, sb.ID, core.ActSandboxExec); err == nil {
				return true, false
			}
		}
	}
	return false, false
}

func clientIP(r *http.Request, trust bool) string {
	if trust {
		if xf := r.Header.Get("X-Forwarded-For"); xf != "" {
			ip, _, _ := strings.Cut(xf, ",")
			return strings.TrimSpace(ip)
		}
	}
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func page(w http.ResponseWriter, status int, title, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>%s</title><body style="font-family:system-ui;max-width:40em;margin:4em auto;color:#222"><h1>%s</h1><p>%s</p><p style="color:#888">Ship</p></body>`,
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(msg))
}
