# MCP server

Ship speaks the [Model Context Protocol](https://modelcontextprotocol.io), so any MCP client
(Claude Code, Codex, Cursor, Claude Desktop, your own agent) can create sandboxes, run
commands, edit files, expose previews and prompt in-sandbox agents as tools.

There are two ways to connect:

| Transport | Command or URL | Credentials |
| - | - | - |
| stdio (local) | `ship mcp` | the CLI's: `ship login`, or `SHIP_API_KEY` |
| streamable HTTP (remote) | `https://<api host>/mcp` | `Authorization: Bearer ship_...` header |

`ship mcp --docs` (or `/mcp` with docs mode on the server) serves only the documentation tools,
for an agent that should read about Ship without touching sandboxes.

## Setup

### Claude Code

```bash
claude mcp add ship -- ship mcp
# with an explicit key instead of the CLI login
claude mcp add ship --env SHIP_API_KEY=ship_... -- ship mcp
# a self-hosted server
claude mcp add ship --env SHIP_API_URL=https://api.ship.example -- ship mcp
# documentation only
claude mcp add ship-docs -- ship mcp --docs
# remote, no local binary needed
claude mcp add --transport http ship https://api.ship.example/mcp --header "Authorization: Bearer ship_..."
```

### Codex

`~/.codex/config.toml`:

```toml
[mcp_servers.ship]
command = "ship"
args = ["mcp"]

# optional
[mcp_servers.ship.env]
SHIP_API_KEY = "ship_..."
SHIP_API_URL = "https://api.ship.example"
```

### Cursor

`~/.cursor/mcp.json` (or `.cursor/mcp.json` in a project):

```json
{
  "mcpServers": {
    "ship": {
      "command": "ship",
      "args": ["mcp"],
      "env": { "SHIP_API_KEY": "ship_..." }
    }
  }
}
```

Remote variant:

```json
{
  "mcpServers": {
    "ship": {
      "url": "https://api.ship.example/mcp",
      "headers": { "Authorization": "Bearer ship_..." }
    }
  }
}
```

Give an agent a scoped key (`ship api-key create agent --preset agent --ttl 7d`) rather than
your full key. Send `X-Ship-Org: <org>` on the HTTP transport (or run `ship --org <org> mcp`)
to act for an organization.

## Tools

Every tool returns structured JSON. API failures come back as tool errors whose text names the
error code and HTTP status, so the model can correct itself (for example resume a stopped
sandbox after a 409).

### Sandboxes

| Tool | What it does |
| - | - |
| `sandbox_create` | Create a sandbox (type, name, labels, env, environment, from snapshot, ttl, network). Waits until ready by default. |
| `sandbox_list` | List sandboxes, filtered by state or labels. |
| `sandbox_get` | One sandbox: state, IP, exposed ports, auto-stop time, cost. |
| `sandbox_stop` | Stop a sandbox, keeping its disk. |
| `sandbox_resume` | Start a stopped sandbox again. Waits until ready by default. |
| `sandbox_fork` | Copy a sandbox into one or more new ones (count). Waits until ready by default. |
| `sandbox_delete` | Delete a sandbox and its disk. |
| `sandbox_extend` | Move the auto-stop to hours/minutes from now, or turn it off. |

### Commands

| Tool | What it does |
| - | - |
| `exec` | Run a command and wait (default timeout 120 s; above 600 s it runs detached and is followed). Returns exit code, stdout, stderr (last 32 KB each). |
| `exec_background` | Start a command in the background, returns a processId. |
| `command_status` | Is a background command running, and its exit code. |
| `command_output` | Output of a background command, as a tail or from byte offsets. |
| `command_kill` | Stop a background command and its children. |

### Files

| Tool | What it does |
| - | - |
| `read_file` | Read a file (utf8 or base64, cut at 200 KB). |
| `write_file` | Create or overwrite a file. |
| `list_files` | List a folder. |
| `search_files` | Find files by name glob. |
| `find_in_files` | Grep file contents. |
| `replace_in_files` | Replace literal text in files. |
| `upload_url` | Signed PUT URL to upload a file of any size. |
| `download_url` | Signed GET URL to download a file. |

### Access and network

| Tool | What it does |
| - | - |
| `expose_port` | Publish a port on a URL (http) or a raw endpoint (tcp, udp). |
| `desktop_url` | Start the desktop (or browser-only session) and return its URL. |
| `desktop_screenshot` | PNG screenshot of the desktop, returned as an image. |
| `network_set` | Set the outbound (open, deny, allow list) and inbound policy. |

### Snapshots

| Tool | What it does |
| - | - |
| `snapshot_save` | Save a sandbox's disk under a name to start new sandboxes from. |
| `snapshot_list` | Automatic snapshots of one sandbox. |
| `saved_snapshot_list` | Saved (named) snapshots. |

### Integrated agents

| Tool | What it does |
| - | - |
| `agent_prompt` | Give a task to the coding agent inside the sandbox (provider, model, effort, conversation). Waits for the final answer by default. |
| `agent_events` | Messages, tool calls and turn ends of the agent; poll with `after`. |
| `agent_steer` | Add guidance to the running turn. |
| `agent_interrupt` | Stop the running turn. |

### Account and docs

| Tool | What it does |
| - | - |
| `environment_list` | Saved environments (variables, secret files, repos, setup script). |
| `limits` | Whether a sandbox can start now, quotas, machine types and prices. |
| `docs_search` | Search the documentation index (`/llms.txt`). |
| `docs_read` | Read one documentation page as markdown (`/docs/<page>.md`). |

## Embedding (Go)

```go
import shipmcp "github.com/VishiATChoudhary/ship/internal/mcp"

s := shipmcp.NewServer(client.New(apiURL, apiKey)) // *mcp.Server with every tool
_ = shipmcp.ServeStdio(ctx, s)

// shipd: per-request bearer auth, stateless streamable HTTP
mux.Handle("/mcp", shipmcp.NewHTTPHandler("http://127.0.0.1:8080", nil))
```
