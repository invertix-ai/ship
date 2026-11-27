package core

import (
	"context"
	"encoding/base64"
	"net/url"
	"path"
	"strings"

	"github.com/VishiATChoudhary/ship/internal/store"
	"github.com/VishiATChoudhary/ship/pkg/agentapi"
	"github.com/VishiATChoudhary/ship/pkg/api"
)

// guestConfig builds the agentapi.Config pushed after every boot. blocking reports whether
// the caller must wait for the setup script.
func (c *Core) guestConfig(ctx context.Context, sb *store.Sandbox) (agentapi.Config, bool, error) {
	var env *store.Environment
	if sb.EnvironmentID != nil {
		e, err := c.st.GetEnvironment(ctx, *sb.EnvironmentID)
		if err == nil {
			// Use the version the sandbox is pinned to (upgrade moves it forward).
			if v, verr := c.st.GetEnvVersion(ctx, e.ID, sb.EnvironmentVersion); verr == nil {
				snap := v.Snapshot
				e = &snap
			}
			env = e
		}
	}
	cfg := agentapi.Config{
		Generation: sb.ConfigGeneration, SandboxID: sb.ID, Hostname: hostname(sb),
		Env: map[string]string{}, Files: []agentapi.GuestFile{}, SSHAuthorizedKeys: append([]string{}, sb.SSHKeys...),
		Repos: []agentapi.GuestRepo{}, RunSetup: true, Hosts: map[string]string{},
	}
	var scripts []string
	blocking := false
	if env != nil {
		vars, _ := c.envVars(env)
		for k, v := range vars {
			cfg.Env[k] = v
		}
		files, _ := c.envSecretFiles(env)
		for _, f := range files {
			cfg.Files = append(cfg.Files, agentapi.GuestFile{Path: guestPath(f.Path), Content: base64.StdEncoding.EncodeToString([]byte(f.Contents)), Mode: "0600", Owner: "user"})
		}
		token := ""
		if env.PassGithub {
			token, _ = c.creds.GitHubToken(ctx, sb.OrgID, sb.CreatedByID)
		}
		for _, r := range env.Repositories {
			gr := agentapi.GuestRepo{CloneURL: cloneURL(r, token), Path: r.Path, Branch: r.BaseBranch, SetupScript: r.SetupScript, SetupBlocking: r.SetupBlocking}
			if gr.Path == "" {
				gr.Path = path.Join(agentapi.HomeDir, repoName(r))
			}
			if r.SetupBlocking {
				blocking = true
			}
			cfg.Repos = append(cfg.Repos, gr)
		}
		if env.SetupScript != "" {
			scripts = append(scripts, env.SetupScript)
		}
	}
	var reqEnv map[string]string
	_ = c.keys.OpenJSON(sb.EnvSealed, &reqEnv)
	for k, v := range reqEnv {
		cfg.Env[k] = v
	}
	var files []api.FileSpec
	_ = c.keys.OpenJSON(sb.FilesSealed, &files)
	for _, f := range files {
		content := f.Content
		if f.Encoding != "base64" {
			content = base64.StdEncoding.EncodeToString([]byte(f.Content))
		}
		mode := f.Mode
		if mode == "" {
			mode = "0644"
		}
		cfg.Files = append(cfg.Files, agentapi.GuestFile{Path: guestPath(f.Path), Content: content, Mode: mode, Owner: "user"})
	}
	if sb.SetupScript != "" {
		scripts = append(scripts, sb.SetupScript)
	}
	cfg.SetupScript = strings.Join(scripts, "\n")
	cfg.SetupBlocking = blocking

	// SHIP_* variables.
	cfg.Env["SHIP_SANDBOX_ID"] = sb.ID
	cfg.Env["SHIP_SANDBOX_NAME"] = sb.Name
	cfg.Env["SHIP_API_URL"] = c.cfg.SandboxAPIURL + api.BasePath
	cfg.Env["SHIP_PUBLIC_URL_TEMPLATE"] = c.cfg.PublicScheme + "://" + sb.Subdomain + "-{port}." + c.cfg.HostDomain
	if env == nil || env.PassSandboxCredentials {
		key, err := c.ensureBoundKey(ctx, sb)
		if err != nil {
			return cfg, false, err
		}
		cfg.Env["SHIP_API_KEY"] = key
	}
	// VM drivers: static guest network and a ship.internal hosts entry for the host side.
	if d, err := c.driverFor(sb); err == nil {
		if gn, ok := d.(GuestNetworker); ok {
			if n, ok := gn.GuestNetwork(sb.ID); ok {
				cfg.Network = &n
			}
		}
		if ha, ok := d.(HostAddresser); ok {
			if addr, ok := ha.HostAddress(sb.ID); ok && addr != "" {
				cfg.Hosts["ship.internal"] = addr
			}
		}
	}
	extras, err := c.agents.GuestConfig(ctx, sb, env)
	if err != nil {
		c.log.Warn("agent guest config", "sandbox", sb.ID, "err", err)
	}
	for k, v := range extras.Env {
		cfg.Env[k] = v
	}
	cfg.Files = append(cfg.Files, extras.Files...)
	return cfg, blocking, nil
}

// ensureBoundKey returns the sandbox-bound API key, creating it on first use.
func (c *Core) ensureBoundKey(ctx context.Context, sb *store.Sandbox) (string, error) {
	if sb.BoundKeySealed != "" {
		if s := c.keys.OpenString(sb.BoundKeySealed); s != "" {
			return s, nil
		}
	}
	u, err := c.st.GetUser(ctx, sb.CreatedByID)
	if err != nil {
		return "", err
	}
	id := sb.ID
	k, secret, err := c.createKey(ctx, u, sb.OrgID, "sandbox "+sb.ID, boundActions, []string{sb.ID}, nil, nil, &id)
	if err != nil {
		return "", err
	}
	sealed, err := c.keys.Seal([]byte(secret))
	if err != nil {
		return "", err
	}
	_, err = c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
		cur.BoundKeyID, cur.BoundKeySealed = k.ID, sealed
		return nil
	})
	sb.BoundKeyID, sb.BoundKeySealed = k.ID, sealed
	return secret, err
}

func guestPath(p string) string {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~/") {
		return p
	}
	return path.Join(agentapi.HomeDir, p)
}

func repoName(r api.EnvRepository) string {
	n := r.FullName
	if n == "" {
		n = r.RepositoryID
	}
	if i := strings.LastIndex(n, "/"); i >= 0 {
		n = n[i+1:]
	}
	return strings.TrimSuffix(n, ".git")
}

// cloneURL builds an https clone URL, embedding the GitHub token when there is one.
func cloneURL(r api.EnvRepository, token string) string {
	n := r.FullName
	if n == "" {
		n = r.RepositoryID
	}
	if strings.HasPrefix(n, "https://") || strings.HasPrefix(n, "git@") {
		return n
	}
	u := url.URL{Scheme: "https", Host: "github.com", Path: "/" + strings.TrimSuffix(n, ".git") + ".git"}
	if token != "" {
		u.User = url.UserPassword("x-access-token", token)
	}
	return u.String()
}

// GuestNetworker is implemented by drivers that need the guest to configure a static network
// (cloudhypervisor); the result goes into agentapi.Config.Network.
type GuestNetworker interface {
	GuestNetwork(sandboxID string) (agentapi.GuestNetwork, bool)
}

// HostAddresser is implemented by drivers whose guests reach the host at a per-sandbox
// address; it becomes the "ship.internal" hosts entry.
type HostAddresser interface {
	HostAddress(sandboxID string) (string, bool)
}
