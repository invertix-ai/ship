package cli

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/VishiATChoudhary/ship/pkg/api"
	"github.com/VishiATChoudhary/ship/pkg/client"
)

// envID resolves an environment name or id.
func envID(ctx context.Context, c *client.Client, nameOrID string) (string, error) {
	env, err := c.GetEnvironment(ctx, nameOrID)
	if err != nil {
		return "", err
	}
	return env.ID, nil
}

func (a *App) cmdEnv() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "env",
		Short: "Manage environments (variables, secret files, repos, setup, network for new sandboxes)",
		Long: `An environment is what a new sandbox starts with: variables, secret files, GitHub repos to
clone, a setup script, credentials and a network policy. Every change saves a new version;
running sandboxes keep their version until "ship env upgrade".`,
		Example: example("ship env list", "ship env new staging", "ship env set-var staging DATABASE_URL=postgres://...",
			"ship env set-file staging backend/.env --from ./local.env", "ship env add-repo staging octocat/hello-world --branch main",
			"ship env set staging --network allow --allow github.com", "ship new --environment staging"),
	}
	withEnv := func(use, short, ex string, n int, run func(ctx context.Context, c *client.Client, id string, args []string) (any, func(), error)) *cobra.Command {
		return &cobra.Command{
			Use: use, Short: short, Example: example(ex), Args: cobra.ExactArgs(n),
			RunE: func(cmd *cobra.Command, args []string) error {
				c, err := a.client()
				if err != nil {
					return err
				}
				id, err := envID(cmd.Context(), c, args[0])
				if err != nil {
					return err
				}
				v, human, err := run(cmd.Context(), c, id, args[1:])
				if err != nil {
					return err
				}
				a.out(v, human)
				return nil
			},
		}
	}
	updated := func(r *api.EnvironmentResponse, what string) func() {
		return func() {
			a.printf("%s: %s (version %d)\n", r.Environment.Name, what, r.Environment.LatestVersionNumber)
		}
	}

	list := &cobra.Command{
		Use: "list", Aliases: []string{"ls"}, Short: "List environments", Example: example("ship env list"), Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			l, err := c.ListEnvironments(cmd.Context())
			if err != nil {
				return err
			}
			a.out(l, func() {
				rows := [][]string{}
				for _, e := range l.Environments {
					def := ""
					if e.IsDefault {
						def = "default"
					}
					rows = append(rows, []string{e.Name, e.ID, def, strconv.Itoa(e.LatestVersionNumber), strconv.Itoa(len(e.Vars)), strconv.Itoa(len(e.Repositories)), ago(e.UpdatedAt)})
				}
				a.table([]string{"NAME", "ID", "", "VERSION", "VARS", "REPOS", "UPDATED"}, rows)
			})
			return nil
		},
	}
	show := withEnv("show <env>", "Show one environment in full", "ship env show staging", 1, func(ctx context.Context, c *client.Client, id string, _ []string) (any, func(), error) {
		env, err := c.GetEnvironment(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		return api.EnvironmentResponse{Envelope: api.Envelope{OK: true, Type: "environment.info"}, Success: true, Environment: *env}, func() { a.printEnv(env) }, nil
	})
	show.Aliases = []string{"info"}
	newCmd := &cobra.Command{
		Use: "new <name>", Short: "Create an environment", Example: example("ship env new staging"), Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			r, err := c.CreateEnvironment(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			a.out(r, func() { a.printf("created environment %s (%s)\n", r.Environment.Name, r.Environment.ID) })
			return nil
		},
	}
	rm := withEnv("rm <env>", "Delete an environment (running sandboxes keep their version)", "ship env rm staging", 1, func(ctx context.Context, c *client.Client, id string, _ []string) (any, func(), error) {
		if err := c.DeleteEnvironment(ctx, id); err != nil {
			return nil, nil, err
		}
		return map[string]any{"event": "deleted", "id": id}, func() { a.printf("deleted %s\n", id) }, nil
	})
	rename := withEnv("rename <env> <new-name>", "Rename an environment", "ship env rename staging prod", 2, func(ctx context.Context, c *client.Client, id string, args []string) (any, func(), error) {
		r, err := c.UpdateEnvironment(ctx, id, &api.UpdateEnvironmentRequest{Name: &args[0]})
		if err != nil {
			return nil, nil, err
		}
		return r, updated(r, "renamed"), nil
	})
	def := withEnv("default <env>", "Make it the environment new sandboxes use", "ship env default prod", 1, func(ctx context.Context, c *client.Client, id string, _ []string) (any, func(), error) {
		t := true
		r, err := c.UpdateEnvironment(ctx, id, &api.UpdateEnvironmentRequest{IsDefault: &t})
		if err != nil {
			return nil, nil, err
		}
		return r, updated(r, "is the default"), nil
	})
	var sandboxes []string
	upgrade := withEnv("upgrade <env>", "Move sandboxes to the latest version of the environment", "ship env upgrade staging --sandbox sb_f7k2q9hd", 1, func(ctx context.Context, c *client.Client, id string, _ []string) (any, func(), error) {
		r, err := c.UpgradeEnvironment(ctx, id, sandboxes)
		if err != nil {
			return nil, nil, err
		}
		return r, func() {
			a.printf("upgraded %d (%d live, %d stopped), %d failed\n", r.Upgraded, r.UpgradedLive, r.UpgradedStopped, r.Failed)
		}, nil
	})
	rm.Flags().BoolP("yes", "y", false, "accepted for scripts; this command does not ask")
	upgrade.Flags().StringArrayVar(&sandboxes, "sandbox", nil, "only this sandbox (repeatable); default: all")
	setVar := withEnv("set-var <env> KEY=VALUE", "Set a variable", "ship env set-var staging STRIPE_KEY=sk_test_123", 2, func(ctx context.Context, c *client.Client, id string, args []string) (any, func(), error) {
		k, v, ok := strings.Cut(args[0], "=")
		if !ok {
			return nil, nil, usagef("want KEY=VALUE")
		}
		r, err := c.SetEnvVar(ctx, id, k, v)
		if err != nil {
			return nil, nil, err
		}
		return r, updated(r, "set "+k), nil
	})
	rmVar := withEnv("rm-var <env> KEY", "Remove a variable", "ship env rm-var staging STRIPE_KEY", 2, func(ctx context.Context, c *client.Client, id string, args []string) (any, func(), error) {
		r, err := c.DeleteEnvVar(ctx, id, args[0])
		if err != nil {
			return nil, nil, err
		}
		return r, updated(r, "removed "+args[0]), nil
	})
	var fromFile string
	setFile := withEnv("set-file <env> <path>", "Write a secret file into every sandbox (path absolute or under /home/user)", "ship env set-file staging backend/.env --from ./local.env", 2, func(ctx context.Context, c *client.Client, id string, args []string) (any, func(), error) {
		var b []byte
		var err error
		if fromFile == "" || fromFile == "-" {
			b, err = readAll(a.Stdin)
		} else {
			b, err = os.ReadFile(fromFile)
		}
		if err != nil {
			return nil, nil, err
		}
		r, err := c.SetSecretFile(ctx, id, &api.SecretFile{Path: args[0], Contents: string(b)})
		if err != nil {
			return nil, nil, err
		}
		return r, updated(r, "set file "+args[0]), nil
	})
	setFile.Flags().StringVar(&fromFile, "from", "", "local file with the contents (default: stdin)")
	rmFile := withEnv("rm-file <env> <path>", "Remove a secret file", "ship env rm-file staging backend/.env", 2, func(ctx context.Context, c *client.Client, id string, args []string) (any, func(), error) {
		r, err := c.DeleteSecretFile(ctx, id, args[0])
		if err != nil {
			return nil, nil, err
		}
		return r, updated(r, "removed file "+args[0]), nil
	})
	var branch, repoSetup, repoPath string
	var blocking bool
	addRepo := withEnv("add-repo <env> <owner/repo>", "Clone a GitHub repository into every sandbox", "ship env add-repo staging octocat/hello-world --branch develop --setup ./bootstrap.sh", 2, func(ctx context.Context, c *client.Client, id string, args []string) (any, func(), error) {
		repo := &api.EnvRepository{RepositoryID: args[0], FullName: args[0], BaseBranch: branch, SetupBlocking: blocking, Path: repoPath}
		if repoSetup != "" {
			b, err := os.ReadFile(repoSetup)
			if err != nil {
				return nil, nil, err
			}
			repo.SetupScript = string(b)
		}
		r, err := c.AddEnvRepo(ctx, id, repo)
		if err != nil {
			return nil, nil, err
		}
		return r, updated(r, "added "+args[0]), nil
	})
	addRepo.Flags().StringVar(&branch, "branch", "", "branch to check out")
	addRepo.Flags().StringVar(&repoSetup, "setup", "", "local script run in the clone after it")
	addRepo.Flags().BoolVar(&blocking, "blocking", false, "fail the sandbox start when the setup fails")
	addRepo.Flags().StringVar(&repoPath, "path", "", "clone path (default /home/user/<repo>)")
	rmRepo := withEnv("rm-repo <env> <owner/repo>", "Stop cloning a repository", "ship env rm-repo staging octocat/hello-world", 2, func(ctx context.Context, c *client.Client, id string, args []string) (any, func(), error) {
		r, err := c.RemoveEnvRepo(ctx, id, args[0])
		if err != nil {
			return nil, nil, err
		}
		return r, updated(r, "removed "+args[0]), nil
	})
	cmd.AddCommand(list, show, newCmd, rm, rename, def, upgrade, a.cmdEnvSet(), setVar, rmVar, setFile, rmFile, addRepo, rmRepo)
	return cmd
}

func (a *App) cmdEnvSet() *cobra.Command {
	var safe, github, secrets, shipCreds, agentCreds, proxyAI, profile, setup, rules, envFile string
	var nf netFlags
	cmd := &cobra.Command{
		Use:   "set <env>",
		Short: "Change settings of an environment (saves a new version)",
		Example: example("ship env set base --safe-for-third-parties true", "ship env set base --github true --secrets false",
			"ship env set base --network allow --allow github.com --allow pypi.org", "ship env set base --network none",
			"ship env set base --setup ./setup.sh --rules ./AGENTS.md", "ship env set base --env-file ./.env"),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			id, err := envID(ctx, c, args[0])
			if err != nil {
				return err
			}
			req := &api.UpdateEnvironmentRequest{}
			bools := []struct {
				val string
				dst **bool
				fl  string
			}{
				{safe, &req.SafeForThirdParties, "safe-for-third-parties"}, {github, &req.PassGithub, "github"},
				{secrets, &req.PassSecrets, "secrets"}, {shipCreds, &req.PassSandboxCredentials, "ship-credentials"},
				{agentCreds, &req.PassAgentsCredentials, "agents-credentials"}, {proxyAI, &req.ProxyAICredentials, "proxy-ai-credentials"},
			}
			for _, b := range bools {
				if b.val == "" {
					continue
				}
				v, err := strconv.ParseBool(b.val)
				if err != nil {
					return usagef("--%s wants true or false", b.fl)
				}
				*b.dst = &v
			}
			if profile != "" {
				req.CredentialProfileID = &profile
			}
			for _, f := range []struct {
				path string
				dst  **string
			}{{setup, &req.SetupScript}, {envFile, &req.EnvContents}} {
				if f.path == "" {
					continue
				}
				b, err := os.ReadFile(f.path)
				if err != nil {
					return err
				}
				s := string(b)
				*f.dst = &s
			}
			if rules != "" {
				b, err := os.ReadFile(rules)
				if err != nil {
					return err
				}
				req.Harness = &api.HarnessCustomization{Rules: string(b)}
			}
			if nf.mode == "none" {
				req.Network = &api.NetworkPolicyRequest{Mode: "environment"}
			} else if req.Network, err = nf.request(ctx, c); err != nil {
				return err
			}
			r, err := c.UpdateEnvironment(ctx, id, req)
			if err != nil {
				return err
			}
			a.out(r, func() { a.printf("%s saved (version %d)\n", r.Environment.Name, r.Environment.LatestVersionNumber) })
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&safe, "safe-for-third-parties", "", "true withholds every secret (vars, files, GitHub, AI credentials)")
	f.StringVar(&github, "github", "", "pass your GitHub token and clone repos: true|false")
	f.StringVar(&secrets, "secrets", "", "pass variables and secret files: true|false")
	f.StringVar(&shipCreds, "ship-credentials", "", "give sandboxes a key to manage themselves: true|false")
	f.StringVar(&agentCreds, "agents-credentials", "", "pass AI credentials to the coding agents: true|false")
	f.StringVar(&proxyAI, "proxy-ai-credentials", "", "pass AI credentials as proxy placeholders: true|false")
	f.StringVar(&profile, "credential-profile", "", "credential profile id or name (default = owner's default)")
	f.StringVar(&setup, "setup", "", "local script run as root when a sandbox starts")
	f.StringVar(&rules, "rules", "", "local AGENTS.md / CLAUDE.md written for the coding agents")
	f.StringVar(&envFile, "env-file", "", "replace all variables with this dotenv file")
	f.StringVar(&nf.mode, "network", "", "open, deny, allow, or none (remove the policy)")
	addNetFlags(cmd, &nf, true)
	return cmd
}

func (a *App) printEnv(e *api.Environment) {
	keys := make([]string, 0, len(e.Vars))
	for k := range e.Vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var files, repos []string
	for _, f := range e.SecretFiles {
		files = append(files, f.Path)
	}
	for _, r := range e.Repositories {
		repos = append(repos, firstNonEmpty(r.FullName, r.RepositoryID)+branchSuffix(r.BaseBranch))
	}
	net := ""
	if e.Network != nil {
		net = e.Network.Mode + " " + strings.Join(e.Network.Allow, ",")
	}
	a.kv("name", e.Name, "id", e.ID, "default", yesno(e.IsDefault), "version", strconv.Itoa(e.LatestVersionNumber),
		"safe for 3rd parties", yesno(e.SafeForThirdParties), "github", yesno(e.PassGithub), "secrets", yesno(e.PassSecrets),
		"ship credentials", yesno(e.PassSandboxCredentials), "agent credentials", yesno(e.PassAgentsCredentials),
		"credential profile", str(e.CredentialProfileID), "variables", strings.Join(keys, " "),
		"secret files", strings.Join(files, " "), "repos", strings.Join(repos, " "), "network", net,
		"setup", fmt.Sprintf("%d bytes", len(e.SetupScript)))
}

func branchSuffix(b string) string {
	if b == "" {
		return ""
	}
	return "@" + b
}
