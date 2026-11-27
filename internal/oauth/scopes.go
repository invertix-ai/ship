package oauth

import (
	"slices"
	"strings"
)

// Scope is one API key action an OAuth app may ask for (names from pkg/api APIKeyScope).
type Scope struct {
	Name        string
	Description string
	Default     bool // checked on the consent page when the app asked for no scope
}

// Scopes lists what OAuth apps may ask for. keys.manage, credentials.write and "*" are never
// available to apps: an app can not mint keys or read real provider secrets for itself.
var Scopes = []Scope{
	{"account.read", "See your profile, plan, usage, organizations and CI logs", true},
	{"sandbox.read", "See your sandboxes", true},
	{"sandbox.create", "Create sandboxes (you pay for them)", true},
	{"sandbox.lifecycle", "Stop, resume and fork sandboxes", true},
	{"sandbox.delete", "Delete sandboxes", false},
	{"sandbox.exec", "Run commands, read and write files, SSH, open the desktop and publish ports in sandboxes", true},
	{"agent.prompt", "Prompt coding agents in sandboxes", true},
	{"network.write", "Change sandbox network rules", false},
	{"snapshot.read", "See and download snapshots", false},
	{"snapshot.write", "Create and delete snapshots", false},
	{"environment.read", "See environments", false},
	{"environment.write", "Change environments", false},
	{"credentials.read", "See which AI credentials are connected (never their values)", false},
	{"webhooks.manage", "Manage webhooks", false},
}

func scopeKnown(s string) bool {
	return slices.ContainsFunc(Scopes, func(x Scope) bool { return x.Name == s })
}

// ScopeNames returns every OAuth scope name.
func ScopeNames() []string {
	out := make([]string, len(Scopes))
	for i, s := range Scopes {
		out[i] = s.Name
	}
	return out
}

func defaultScopes() []string {
	var out []string
	for _, s := range Scopes {
		if s.Default {
			out = append(out, s.Name)
		}
	}
	return out
}

// parseScopes splits a space separated scope string; unknown scopes return ok=false.
func parseScopes(s string) (out []string, ok bool) {
	for _, f := range strings.Fields(s) {
		if !scopeKnown(f) {
			return nil, false
		}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out, true
}

// subset keeps the scopes of picked that are also in allowed, in catalog order.
func subset(picked, allowed []string) []string {
	var out []string
	for _, s := range Scopes {
		if slices.Contains(picked, s.Name) && slices.Contains(allowed, s.Name) {
			out = append(out, s.Name)
		}
	}
	return out
}
