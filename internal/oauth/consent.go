package oauth

import (
	"html/template"
	"net/http"
	"net/url"
	"slices"
)

type consentData struct {
	Product, App, ClientID, User, Redirect, CSRF, Action string
	Dynamic                                              bool
	Scopes, Checked                                      []string
	Query                                                url.Values
}

type scopeRow struct {
	Name, Description string
	Checked           bool
}

var page = template.Must(template.New("consent").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>
body{font:15px/1.5 system-ui,-apple-system,sans-serif;background:#f4f5f7;color:#111;margin:0;display:flex;justify-content:center;padding:48px 16px}
main{background:#fff;max-width:460px;width:100%;border:1px solid #ddd;border-radius:10px;padding:28px}
h1{font-size:20px;margin:0 0 4px}p{margin:8px 0;color:#444}.who{font-size:13px;color:#666}
.warn{background:#fff7e0;border:1px solid #f0d58a;border-radius:6px;padding:8px 10px;font-size:13px}
label{display:flex;gap:10px;align-items:flex-start;padding:8px 0;border-top:1px solid #eee}
label code{font-size:12px;color:#666}.btns{display:flex;gap:10px;margin-top:20px}
button{flex:1;font:inherit;padding:10px;border-radius:6px;border:1px solid #bbb;background:#fff;cursor:pointer}
button.allow{background:#1f3fa8;border-color:#1f3fa8;color:#fff}
</style></head><body><main>
{{if .Error}}<h1>Can not continue</h1><p>{{.Error}}</p>{{else}}
<h1>{{.D.App}} wants to use your {{.D.Product}} account</h1>
<p class="who">Signed in as {{.D.User}}. After you allow, you go back to {{.D.Redirect}}.</p>
{{if .D.Dynamic}}<p class="warn">This app registered itself. Allow only if you started this from an app you trust.</p>{{end}}
<form method="post" action="{{.D.Action}}">
{{range $k, $vs := .D.Query}}{{range $vs}}<input type="hidden" name="{{$k}}" value="{{.}}">{{end}}{{end}}
<input type="hidden" name="csrf" value="{{.D.CSRF}}">
<p>Select what it gets:</p>
{{range .Rows}}<label><input type="checkbox" name="grant" value="{{.Name}}"{{if .Checked}} checked{{end}}>
<span>{{.Description}}<br><code>{{.Name}}</code></span></label>{{end}}
<p class="who">It can never create API keys, change how you sign in, or delete your account.</p>
<div class="btns"><button type="submit" name="decision" value="deny">Cancel</button>
<button class="allow" type="submit" name="decision" value="allow">Allow</button></div>
</form>{{end}}
</main></body></html>`))

func secureHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY") // no clickjacking of the Allow button
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	h.Set("Referrer-Policy", "no-referrer")
}

func (s *Server) consentPage(w http.ResponseWriter, d consentData) {
	var rows []scopeRow
	for _, sc := range Scopes {
		if slices.Contains(d.Scopes, sc.Name) {
			rows = append(rows, scopeRow{sc.Name, sc.Description, slices.Contains(d.Checked, sc.Name)})
		}
	}
	q := url.Values{}
	for k, v := range d.Query {
		if k != "csrf" && k != "grant" && k != "decision" {
			q[k] = v
		}
	}
	d.Query = q
	secureHeaders(w)
	_ = page.Execute(w, map[string]any{"Title": "Allow " + d.App, "D": d, "Rows": rows})
}

func (s *Server) errorPage(w http.ResponseWriter, msg string) {
	secureHeaders(w)
	w.WriteHeader(http.StatusBadRequest)
	_ = page.Execute(w, map[string]any{"Title": s.cfg.ProductName + " sign-in", "Error": msg})
}
