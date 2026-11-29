package core

import (
	"context"
	"errors"
	"strings"

	"github.com/invertix-ai/ship/internal/store"
	"github.com/invertix-ai/ship/pkg/api"
)

func (c *Core) envContents(e *store.Environment) string {
	return c.keys.OpenString(e.EnvContentsSealed)
}

func (c *Core) envVars(e *store.Environment) (map[string]string, error) {
	return ParseDotenv(c.envContents(e))
}

func (c *Core) envSecretFiles(e *store.Environment) ([]api.SecretFile, error) {
	var f []api.SecretFile
	err := c.keys.OpenJSON(e.SecretFilesSealed, &f)
	return f, err
}

// EnvironmentView converts to the API shape (secrets included: callers need environment.read).
func (c *Core) EnvironmentView(e *store.Environment) api.Environment {
	vars, _ := c.envVars(e)
	if vars == nil {
		vars = map[string]string{}
	}
	files, _ := c.envSecretFiles(e)
	if files == nil {
		files = []api.SecretFile{}
	}
	repos := e.Repositories
	if repos == nil {
		repos = []api.EnvRepository{}
	}
	return api.Environment{ID: e.ID, Name: e.Name, IsDefault: e.IsDefault, LatestVersionID: e.LatestVersionID,
		LatestVersionNumber: e.LatestVersionNumber, SafeForThirdParties: e.SafeForThirdParties, PassGithub: e.PassGithub,
		PassSecrets: e.PassSecrets, PassSandboxCredentials: e.PassSandboxCredentials, PassAgentsCredentials: e.PassAgentsCredentials,
		CredentialProfileID: e.CredentialProfileID, ProxyAICredentials: e.ProxyAICredentials, Network: e.Network,
		EnvContents: c.envContents(e), Vars: vars, SecretFiles: files, Repositories: repos, SetupScript: e.SetupScript,
		Harness: e.Harness, CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt}
}

// resolveEnv returns the environment for a new sandbox: explicit ref, else the org default,
// nil with noEnv.
func (c *Core) resolveEnv(ctx context.Context, p *Principal, ref string, noEnv bool) (*store.Environment, error) {
	if noEnv {
		return nil, nil
	}
	if ref == "" {
		envs, err := c.st.ListEnvironments(ctx, p.OrgID())
		if err != nil {
			return nil, err
		}
		for i := range envs {
			if envs[i].IsDefault && p.envInScope(envs[i].ID) {
				return &envs[i], nil
			}
		}
		return nil, nil
	}
	e, err := c.EnvironmentFor(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	return e, nil
}

// EnvironmentFor loads an environment of p's org by id or name.
func (c *Core) EnvironmentFor(ctx context.Context, p *Principal, ref string) (*store.Environment, error) {
	e, err := c.st.GetEnvironment(ctx, ref)
	if err != nil || e.OrgID != p.OrgID() {
		e, err = c.st.GetEnvironmentByName(ctx, p.OrgID(), ref)
		if err != nil {
			return nil, NotFound("environment " + ref)
		}
	}
	if !p.envInScope(e.ID) {
		return nil, Forbidden("insufficient_scope", "this API key cannot use environment %s", e.ID)
	}
	return e, nil
}

func (c *Core) ListEnvironments(ctx context.Context, p *Principal) ([]api.Environment, error) {
	if err := p.Require(ActEnvRead); err != nil {
		return nil, err
	}
	envs, err := c.st.ListEnvironments(ctx, p.OrgID())
	if err != nil {
		return nil, err
	}
	out := []api.Environment{}
	for i := range envs {
		if p.envInScope(envs[i].ID) {
			out = append(out, c.EnvironmentView(&envs[i]))
		}
	}
	return out, nil
}

func (c *Core) GetEnvironment(ctx context.Context, p *Principal, ref string) (*store.Environment, error) {
	if err := p.Require(ActEnvRead); err != nil {
		return nil, err
	}
	return c.EnvironmentFor(ctx, p, ref)
}

func (c *Core) CreateEnvironment(ctx context.Context, p *Principal, name string) (*store.Environment, error) {
	if err := p.Require(ActEnvWrite); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, BadRequest("name is required")
	}
	envs, _ := c.st.ListEnvironments(ctx, p.OrgID())
	now := c.now()
	e := &store.Environment{ID: NewID("env"), OrgID: p.OrgID(), Name: name, IsDefault: len(envs) == 0,
		PassSandboxCredentials: true, PassSecrets: true, CreatedAt: now, UpdatedAt: now}
	if err := c.saveVersion(ctx, e, true); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, Conflict("name_taken", "an environment named %q exists", name)
		}
		return nil, err
	}
	return e, nil
}

// saveVersion stores e and records a new version.
func (c *Core) saveVersion(ctx context.Context, e *store.Environment, create bool) error {
	e.LatestVersionNumber++
	e.LatestVersionID = NewID("envv")
	e.UpdatedAt = c.now()
	if err := c.st.PutEnvironment(ctx, e); err != nil {
		return err
	}
	return c.st.PutEnvVersion(ctx, &store.EnvVersion{ID: e.LatestVersionID, EnvID: e.ID, Number: e.LatestVersionNumber, CreatedAt: e.UpdatedAt, Snapshot: *e})
}

// UpdateEnvironment applies a partial update and saves a new version.
func (c *Core) UpdateEnvironment(ctx context.Context, p *Principal, ref string, req api.UpdateEnvironmentRequest) (*store.Environment, error) {
	if err := p.Require(ActEnvWrite); err != nil {
		return nil, err
	}
	e, err := c.EnvironmentFor(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	unlock := c.locks.Lock(e.ID)
	defer unlock()
	if e, err = c.st.GetEnvironment(ctx, e.ID); err != nil {
		return nil, err
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		e.Name = strings.TrimSpace(*req.Name)
	}
	setb := func(dst *bool, v *bool) {
		if v != nil {
			*dst = *v
		}
	}
	setb(&e.SafeForThirdParties, req.SafeForThirdParties)
	setb(&e.PassGithub, req.PassGithub)
	setb(&e.PassSecrets, req.PassSecrets)
	setb(&e.PassSandboxCredentials, req.PassSandboxCredentials)
	setb(&e.PassAgentsCredentials, req.PassAgentsCredentials)
	setb(&e.ProxyAICredentials, req.ProxyAICredentials)
	if req.CredentialProfileID != nil {
		if *req.CredentialProfileID == "" {
			e.CredentialProfileID = nil
		} else {
			v := *req.CredentialProfileID
			e.CredentialProfileID = &v
		}
	}
	if req.Network != nil {
		if req.Network.Mode == "" && len(req.Network.Allow) == 0 && req.Network.Inbound == "" {
			e.Network = nil
		} else {
			if err := validateNetwork(req.Network); err != nil {
				return nil, err
			}
			if err := c.checkEgress(p.Org, req.Network); err != nil {
				return nil, err
			}
			n := *req.Network
			e.Network = &n
		}
	}
	if req.EnvContents != nil {
		if _, err := ParseDotenv(*req.EnvContents); err != nil {
			return nil, BadRequest("envContents: %v", err)
		}
		if e.EnvContentsSealed, err = c.keys.Seal([]byte(*req.EnvContents)); err != nil {
			return nil, err
		}
		if *req.EnvContents == "" {
			e.EnvContentsSealed = ""
		}
	}
	if req.SecretFiles != nil {
		for _, f := range req.SecretFiles {
			if f.Path == "" {
				return nil, BadRequest("secret file path is required")
			}
		}
		if e.SecretFilesSealed, err = c.keys.SealJSON(req.SecretFiles); err != nil {
			return nil, err
		}
	}
	if req.Repositories != nil {
		e.Repositories = req.Repositories
	}
	if req.SetupScript != nil {
		e.SetupScript = *req.SetupScript
	}
	if req.Harness != nil {
		e.Harness = req.Harness
	}
	if req.IsDefault != nil {
		if *req.IsDefault {
			if err := c.clearDefault(ctx, p.OrgID(), e.ID); err != nil {
				return nil, err
			}
		}
		e.IsDefault = *req.IsDefault
	}
	if err := c.saveVersion(ctx, e, false); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, Conflict("name_taken", "an environment with that name exists")
		}
		return nil, err
	}
	return e, nil
}

func (c *Core) clearDefault(ctx context.Context, orgID, except string) error {
	envs, err := c.st.ListEnvironments(ctx, orgID)
	if err != nil {
		return err
	}
	for i := range envs {
		if envs[i].IsDefault && envs[i].ID != except {
			envs[i].IsDefault = false
			if err := c.st.PutEnvironment(ctx, &envs[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Core) DeleteEnvironment(ctx context.Context, p *Principal, ref string) error {
	if err := p.Require(ActEnvWrite); err != nil {
		return err
	}
	e, err := c.EnvironmentFor(ctx, p, ref)
	if err != nil {
		return err
	}
	return c.st.DeleteEnvironment(ctx, e.ID)
}

// SetVar sets (value != nil) or deletes one variable.
func (c *Core) SetVar(ctx context.Context, p *Principal, ref, key string, value *string) (*store.Environment, error) {
	if !validEnvKey(key) {
		return nil, BadRequest("invalid variable name %q", key)
	}
	e, err := c.GetEnvironment(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	vars, err := c.envVars(e)
	if err != nil {
		return nil, err
	}
	if value == nil {
		if _, ok := vars[key]; !ok {
			return nil, NotFound("variable " + key)
		}
		delete(vars, key)
	} else {
		vars[key] = *value
	}
	text := FormatDotenv(vars)
	return c.UpdateEnvironment(ctx, p, e.ID, api.UpdateEnvironmentRequest{EnvContents: &text})
}

// SetSecretFile adds/replaces (contents != nil) or removes one secret file.
func (c *Core) SetSecretFile(ctx context.Context, p *Principal, ref, path string, contents *string) (*store.Environment, error) {
	if path == "" {
		return nil, BadRequest("path is required")
	}
	e, err := c.GetEnvironment(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	files, _ := c.envSecretFiles(e)
	out := []api.SecretFile{}
	found := false
	for _, f := range files {
		if f.Path == path {
			found = true
			if contents != nil {
				out = append(out, api.SecretFile{Path: path, Contents: *contents})
			}
			continue
		}
		out = append(out, f)
	}
	if !found {
		if contents == nil {
			return nil, NotFound("secret file " + path)
		}
		out = append(out, api.SecretFile{Path: path, Contents: *contents})
	}
	return c.UpdateEnvironment(ctx, p, e.ID, api.UpdateEnvironmentRequest{SecretFiles: out})
}

func (c *Core) AddRepo(ctx context.Context, p *Principal, ref string, r api.EnvRepository) (*store.Environment, error) {
	if r.RepositoryID == "" {
		return nil, BadRequest("repositoryId is required")
	}
	if r.FullName == "" && strings.Contains(r.RepositoryID, "/") {
		r.FullName = r.RepositoryID
	}
	e, err := c.GetEnvironment(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	repos := []api.EnvRepository{}
	for _, x := range e.Repositories {
		if x.RepositoryID != r.RepositoryID {
			repos = append(repos, x)
		}
	}
	repos = append(repos, r)
	return c.UpdateEnvironment(ctx, p, e.ID, api.UpdateEnvironmentRequest{Repositories: repos})
}

func (c *Core) RemoveRepo(ctx context.Context, p *Principal, ref, repoID string) (*store.Environment, error) {
	e, err := c.GetEnvironment(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	repos := []api.EnvRepository{}
	found := false
	for _, x := range e.Repositories {
		if x.RepositoryID == repoID || x.FullName == repoID {
			found = true
			continue
		}
		repos = append(repos, x)
	}
	if !found {
		return nil, NotFound("repository " + repoID)
	}
	return c.UpdateEnvironment(ctx, p, e.ID, api.UpdateEnvironmentRequest{Repositories: repos})
}

// DefaultEnvironment returns (creating it when needed) the org default environment, used by
// GET/POST /secrets.
func (c *Core) DefaultEnvironment(ctx context.Context, p *Principal, create bool) (*store.Environment, error) {
	envs, err := c.st.ListEnvironments(ctx, p.OrgID())
	if err != nil {
		return nil, err
	}
	for i := range envs {
		if envs[i].IsDefault {
			return &envs[i], nil
		}
	}
	if !create {
		return nil, NotFound("default environment")
	}
	return c.CreateEnvironment(ctx, p, "default")
}

// Upgrade moves sandboxes of an environment to its latest version. Live sandboxes get the
// new config pushed at once; stopped ones on their next start.
func (c *Core) UpgradeEnvironment(ctx context.Context, p *Principal, ref string, ids []string) (*api.UpgradeResponse, error) {
	if err := p.Require(ActEnvWrite); err != nil {
		return nil, err
	}
	e, err := c.EnvironmentFor(ctx, p, ref)
	if err != nil {
		return nil, err
	}
	out := &api.UpgradeResponse{Envelope: api.Envelope{OK: true, Type: "environment.upgraded"}, Success: true, LatestVersionID: e.LatestVersionID}
	sbs, _, err := c.st.ListSandboxes(ctx, store.SandboxFilter{OrgID: p.OrgID()})
	if err != nil {
		return nil, err
	}
	for i := range sbs {
		sb := &sbs[i]
		if sb.EnvironmentID == nil || *sb.EnvironmentID != e.ID || sb.EnvironmentVersion == e.LatestVersionNumber {
			continue
		}
		if len(ids) > 0 && !contains(ids, sb.ID) {
			continue
		}
		upd, err := c.mutate(ctx, sb.ID, func(cur *store.Sandbox) error {
			cur.EnvironmentVersion = e.LatestVersionNumber
			cur.ConfigGeneration++
			cur.Network = c.effectiveNetwork(cur, e)
			return nil
		})
		if err != nil {
			out.Failed++
			continue
		}
		out.Upgraded++
		if upd.State.Live() {
			if err := c.pushConfig(ctx, upd); err != nil {
				c.log.Warn("push upgraded config", "sandbox", upd.ID, "err", err)
				out.Failed++
				continue
			}
			if d, err := c.driverFor(upd); err == nil {
				_, _ = d.SetNetworkPolicy(ctx, upd.ID, upd.Network)
			}
			out.UpgradedLive++
		} else {
			out.UpgradedStopped++
		}
	}
	return out, nil
}

// pushConfig re-sends the guest config to a live sandbox.
func (c *Core) pushConfig(ctx context.Context, sb *store.Sandbox) error {
	cl, err := c.rawClient(sb)
	if err != nil {
		return err
	}
	cfg, _, err := c.guestConfig(ctx, sb)
	if err != nil {
		return err
	}
	_, err = cl.Configure(ctx, cfg)
	return err
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
