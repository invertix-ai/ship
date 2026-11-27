package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// NewRoot builds the command tree.
func (a *App) NewRoot() *cobra.Command {
	var apiURL, org string
	var jsonOut bool
	root := &cobra.Command{
		Use:   "ship",
		Short: "Ship: disposable Linux sandboxes for agents and CI",
		Long: `Ship runs full Ubuntu sandboxes (root, systemd, Docker, SSH, desktop) that you can
stop, resume and fork. Every command prints JSON when stdout is not a terminal (or with --json).

Sandbox ids accept two aliases: "current" (the last sandbox you created or forked on this
computer; also the default when a command's id is omitted) and "self" (the sandbox this CLI
runs inside, from SHIP_SANDBOX_ID).

Environment: SHIP_API_KEY (token, overrides the saved one), SHIP_API_URL, SHIP_ORG,
SHIP_CONFIG_DIR (default ~/.config/ship).`,
		Example: `  ship login --key-stdin <<< "$SHIP_API_KEY"
  id=$(ship new --json | jq -r 'select(.event=="ready") | .id')
  ship exec $id "uname -a"
  ship delete $id --yes`,
		SilenceErrors:     true,
		SilenceUsage:      true,
		Version:           a.Version,
		CompletionOptions: cobra.CompletionOptions{HiddenDefaultCmd: false},
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.loadConfig(); err != nil {
				return fmt.Errorf("read config %s: %w", a.configPath(), err)
			}
			if f := cmd.Flags().Lookup("json"); f != nil && f.Changed {
				a.json = jsonOut
			} else {
				a.json = !a.IsTTY
			}
			a.resolveAPIURL(apiURL)
			switch {
			case org != "":
				a.org = org
			case a.getenv("SHIP_ORG") != "":
				a.org = a.getenv("SHIP_ORG")
			}
			return nil
		},
	}
	root.SetVersionTemplate("ship {{.Version}}\n")
	pf := root.PersistentFlags()
	pf.StringVar(&apiURL, "api-url", "", "API endpoint (env SHIP_API_URL)")
	pf.StringVar(&org, "org", "", "act for this organization, id or name (env SHIP_ORG); does not change the active org")
	pf.BoolVar(&jsonOut, "json", false, "print JSON (automatic when stdout is not a terminal)")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return &usageError{err.Error()} })

	root.AddGroup(
		&cobra.Group{ID: "life", Title: "Sandboxes:"},
		&cobra.Group{ID: "run", Title: "Run code and move files:"},
		&cobra.Group{ID: "access", Title: "Access (SSH, URLs, desktop, network):"},
		&cobra.Group{ID: "snap", Title: "Snapshots and environments:"},
		&cobra.Group{ID: "agent", Title: "Integrated coding agents:"},
		&cobra.Group{ID: "account", Title: "Account:"},
	)
	add := func(group string, cmds ...*cobra.Command) {
		for _, c := range cmds {
			c.GroupID = group
			root.AddCommand(c)
		}
	}
	add("life", a.cmdNew(), a.cmdList(), a.cmdInfo(), a.cmdRename(), a.cmdExtend(), a.cmdStop(),
		a.cmdResume(), a.cmdFork(), a.cmdDelete(), a.cmdRecover(), a.cmdShare(true), a.cmdShare(false))
	add("run", a.cmdExec(), a.cmdRun(), a.cmdPush(), a.cmdScp(), a.cmdHistory(), a.cmdPs())
	add("access", a.cmdSSH(), a.cmdSSHConfig(), a.cmdHost(), a.cmdDesktop(), a.cmdNetwork(), a.cmdForward())
	add("snap", a.cmdSnapshot(), a.cmdSnapshots(), a.cmdEnv())
	add("agent", a.cmdPrompt(), a.cmdSteer(), a.cmdInterrupt(), a.cmdEvents(), a.cmdConversations(), a.cmdModels(), a.cmdAI())
	add("account", a.cmdLogin(), a.cmdLogout(), a.cmdStatus(), a.cmdAPIKey(), a.cmdWebhook(), a.cmdTelemetry(),
		a.cmdOrg(), a.cmdLimits(), a.cmdUsage(), a.cmdDataRetention(), a.cmdDeletion())
	root.AddCommand(a.cmdSSHProxy(), a.cmdMCP(), a.cmdDocs(), a.cmdVersion())
	return root
}

// example formats an Example block (indents every line by two spaces).
func example(lines ...string) string {
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return strings.Join(lines, "\n")
}
