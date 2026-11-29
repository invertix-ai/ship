package server

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
	"strings"
)

//go:embed legal/*.html
var legalFS embed.FS

var legalTpl = template.Must(template.ParseFS(legalFS, "legal/*.html"))

type legalPage struct {
	Title        string
	Operator     string
	Contact      string
	AbuseEmail   string
	Jurisdiction string
	Effective    string
	PublicURL    string
	HostDomain   string
}

// legalHandler serves /terms, /acceptable-use and /abuse, filled from config.Legal.
func (s *Server) legalHandler(page, title string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := s.c.Config()
		l := cfg.Legal
		host := cfg.HostDomain
		if i := strings.LastIndexByte(host, ':'); i > 0 && !strings.Contains(host[i:], "]") {
			host = host[:i]
		}
		d := legalPage{Title: title, Operator: l.Operator, Contact: l.Contact, AbuseEmail: l.AbuseEmail,
			Jurisdiction: l.Jurisdiction, Effective: l.Effective, PublicURL: cfg.PublicURL, HostDomain: host}
		var b bytes.Buffer
		if err := legalTpl.ExecuteTemplate(&b, page+".html", d); err != nil {
			http.Error(w, "page unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(b.Bytes())
	}
}
