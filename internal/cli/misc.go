package cli

import (
	"github.com/spf13/cobra"

	shipmcp "github.com/VishiATChoudhary/ship/internal/mcp"
)

func (a *App) cmdMCP() *cobra.Command {
	var docs bool
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run the Ship MCP server over stdio (for Claude Code, Codex, Cursor)",
		Long: `Serve Ship as Model Context Protocol tools over stdio, using this CLI's credentials.
--docs serves only the documentation tools (docs_search, docs_read).`,
		Example: example("claude mcp add ship -- ship mcp", "claude mcp add ship-docs -- ship mcp --docs",
			"codex: [mcp_servers.ship] command = \"ship\" args = [\"mcp\"]"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				if !docs {
					return err
				}
				c = a.newClient("")
			}
			s := shipmcp.NewServer(c)
			if docs {
				s = shipmcp.NewDocsServer(c)
			}
			return shipmcp.ServeStdio(cmd.Context(), s)
		},
	}
	cmd.Flags().BoolVar(&docs, "docs", false, "only the documentation tools")
	return cmd
}

func (a *App) cmdDocs() *cobra.Command {
	return &cobra.Command{
		Use:   "docs [page]",
		Short: "Print the documentation served by the server (llms.txt, or one page)",
		Example: example("ship docs              # the index (llms.txt)", "ship docs cli          # /docs/cli.md",
			"ship docs mcp | less"),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				c = a.newClient("")
			}
			var text string
			if len(args) == 0 {
				text, err = c.DocsIndex(cmd.Context())
			} else {
				text, err = c.DocsPage(cmd.Context(), args[0])
			}
			if err != nil {
				return err
			}
			a.out(map[string]any{"page": first(args), "markdown": text}, func() { a.printf("%s", text) })
			return nil
		},
	}
}

func (a *App) cmdVersion() *cobra.Command {
	return &cobra.Command{
		Use:     "version",
		Short:   "Print the CLI version (and the server's, when reachable)",
		Example: example("ship version", "ship version --json"),
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := map[string]any{"cli": a.Version, "apiUrl": a.apiURL}
			if h, err := a.newClient("").Health(cmd.Context()); err == nil {
				out["server"] = h.Version
				out["driver"] = h.Driver
			}
			a.out(out, func() {
				a.printf("ship %s\n", a.Version)
				if v, ok := out["server"]; ok {
					a.printf("server %v (%v) at %s\n", v, out["driver"], a.apiURL)
				}
			})
			return nil
		},
	}
}
