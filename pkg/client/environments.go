package client

import (
	"context"

	"github.com/VishiATChoudhary/ship/pkg/api"
)

// ListEnvironments lists your environments.
func (c *Client) ListEnvironments(ctx context.Context) (*api.EnvironmentList, error) {
	var out api.EnvironmentList
	return &out, c.get(ctx, "/environments", nil, &out)
}

// GetEnvironment returns one environment by id or name. It uses GET /environments/{id} and
// falls back to searching the list when the server has no such route.
func (c *Client) GetEnvironment(ctx context.Context, idOrName string) (*api.Environment, error) {
	var out api.EnvironmentResponse
	err := c.get(ctx, "/environments/"+esc(idOrName), nil, &out)
	if err == nil {
		return &out.Environment, nil
	}
	if e, ok := AsError(err); !ok || (e.Status != 404 && e.Status != 405) {
		return nil, err
	}
	list, lerr := c.ListEnvironments(ctx)
	if lerr != nil {
		return nil, lerr
	}
	for i := range list.Environments {
		if env := &list.Environments[i]; env.ID == idOrName || env.Name == idOrName {
			return env, nil
		}
	}
	return nil, err
}

// CreateEnvironment creates an environment.
func (c *Client) CreateEnvironment(ctx context.Context, name string) (*api.EnvironmentResponse, error) {
	var out api.EnvironmentResponse
	return &out, c.post(ctx, "/environments", &api.CreateEnvironmentRequest{Name: name}, &out)
}

// UpdateEnvironment saves a new version of an environment.
func (c *Client) UpdateEnvironment(ctx context.Context, id string, req *api.UpdateEnvironmentRequest) (*api.EnvironmentResponse, error) {
	var out api.EnvironmentResponse
	return &out, c.put(ctx, "/environments/"+esc(id), req, &out)
}

// DeleteEnvironment soft-deletes an environment.
func (c *Client) DeleteEnvironment(ctx context.Context, id string) error {
	return c.del(ctx, "/environments/"+esc(id), nil, nil)
}

// UpgradeEnvironment moves sandboxes (all when ids is empty) to the latest version.
func (c *Client) UpgradeEnvironment(ctx context.Context, id string, sandboxIDs []string) (*api.UpgradeResponse, error) {
	var out api.UpgradeResponse
	return &out, c.post(ctx, "/environments/"+esc(id)+"/upgrade", &api.UpgradeRequest{SandboxIDs: sandboxIDs}, &out)
}

// SetEnvVar sets one variable.
func (c *Client) SetEnvVar(ctx context.Context, id, key, value string) (*api.EnvironmentResponse, error) {
	var out api.EnvironmentResponse
	return &out, c.put(ctx, "/environments/"+esc(id)+"/vars/"+esc(key), &api.ValueRequest{Value: value}, &out)
}

// DeleteEnvVar removes one variable.
func (c *Client) DeleteEnvVar(ctx context.Context, id, key string) (*api.EnvironmentResponse, error) {
	var out api.EnvironmentResponse
	return &out, c.del(ctx, "/environments/"+esc(id)+"/vars/"+esc(key), nil, &out)
}

// SetSecretFile writes a secret file into every sandbox of the environment.
func (c *Client) SetSecretFile(ctx context.Context, id string, f *api.SecretFile) (*api.EnvironmentResponse, error) {
	var out api.EnvironmentResponse
	return &out, c.put(ctx, "/environments/"+esc(id)+"/secret-files", f, &out)
}

// DeleteSecretFile removes a secret file.
func (c *Client) DeleteSecretFile(ctx context.Context, id, path string) (*api.EnvironmentResponse, error) {
	var out api.EnvironmentResponse
	return &out, c.del(ctx, "/environments/"+esc(id)+"/secret-files", query("path", path), &out)
}

// AddEnvRepo adds a GitHub repository cloned into every sandbox.
func (c *Client) AddEnvRepo(ctx context.Context, id string, repo *api.EnvRepository) (*api.EnvironmentResponse, error) {
	var out api.EnvironmentResponse
	return &out, c.post(ctx, "/environments/"+esc(id)+"/repos", repo, &out)
}

// RemoveEnvRepo removes a repository ("owner/repo" or id).
func (c *Client) RemoveEnvRepo(ctx context.Context, id, repositoryID string) (*api.EnvironmentResponse, error) {
	var out api.EnvironmentResponse
	return &out, c.del(ctx, "/environments/"+esc(id)+"/repos/"+esc(repositoryID), nil, &out)
}

// ListRepos lists GitHub repositories the account can clone.
func (c *Client) ListRepos(ctx context.Context, q string) (*api.RepoList, error) {
	var out api.RepoList
	return &out, c.get(ctx, "/repos", query("q", q), &out)
}

// SetGitHubToken stores a GitHub token used for repository clones.
func (c *Client) SetGitHubToken(ctx context.Context, token string) error {
	return c.put(ctx, "/github", map[string]string{"token": token}, nil)
}
