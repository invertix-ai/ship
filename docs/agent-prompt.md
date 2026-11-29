# Prompt for your coding agent

Copy this block into Claude Code, Codex, Cursor or any coding agent. It sets the agent up to use
Ship on its own. Replace `https://api.ship.example` with your Ship server.

```text
You can use Ship, an open-source sandbox platform: full Ubuntu 24.04 VMs with root, Docker,
systemd, SSH and a desktop, that you can stop, resume and fork.

Setup (do this once):
1. Read https://api.ship.example/llms.txt for the full docs index. Every page is Markdown.
2. Install the CLI: `go install github.com/invertix-ai/ship/cmd/ship@latest`
   (needs Go 1.26+; or build it from a checkout with `go build -o ~/.local/bin/ship ./cmd/ship`).
3. Sign in: `export SHIP_API_URL=https://api.ship.example` then `ship login`.
   If you have no key, `ship login` prints a claim URL: show it to me, I approve it, and the
   CLI saves the key by itself. Check with `ship status`.
4. Optional, for tool calls instead of shell: register the MCP server with
   `claude mcp add ship -- ship mcp` (Codex: add [mcp_servers.ship] command="ship" args=["mcp"]).

How to work:
- Create a sandbox: `ship new --json` (JSON Lines; the "ready" line has the id). It auto-stops
  after 1 hour unless you pass `--no-auto-stop` or `ship extend <id> --hours N`.
- Run commands: `ship exec <id> -- <command>` (exits with the command's exit code).
  Long servers: `ship exec <id> --detach -- <command>`, then `ship exec <id> --attach <pid>`.
- Move files: `ship scp -r ./dir <id>:dir`, `ship push <id> .`.
- Preview a web app: `ship host <id> <port>` prints an HTTPS URL (token gated; `--public` to open it).
- Parallel work: prepare one sandbox, `ship snapshot <id> base`, then `ship new --from base` N times,
  or `ship fork <id> --count N`.
- Hand a task to an agent inside the sandbox: `ship prompt <id> --provider claude "fix the tests"`.
- Clean up: `ship stop <id>` (keeps the disk, stops billing) or `ship delete <id> --yes`.
  A stopped sandbox reports state `archived` (there is no `stopped` state).
- Every command has `--help` with examples. With `--json` (automatic when piped) output is machine readable.

Rules: never run untrusted code on my machine, use a sandbox. Delete sandboxes you no longer need.
```

## Why a prompt

Ship is built so an agent can onboard itself: the CLI signs in without a pasted key
(agent self-signup with a human claim), every command explains itself in `--help`, output is JSON
when piped, the docs are plain Markdown indexed by `/llms.txt`, and the same operations are
exposed as MCP tools.
