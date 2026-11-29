# Ship CLI

`ship` drives Ship sandboxes from a terminal, a script, CI or an AI agent. Every command
mirrors a REST call in `pkg/api`, and every command's `--help` has examples.

## Install

```bash
go install github.com/invertix-ai/ship/cmd/ship@latest
# or from a checkout
go build -o ~/.local/bin/ship ./cmd/ship
```

Set the version at build time with `-ldflags "-X main.version=v1.2.3"`.

## Sign in

```bash
ship --api-url https://api.ship.example login --key-stdin <<< "$SHIP_API_KEY"   # a key you have
ship login ship_abc123...                                                       # same, as an argument
ship login --user alice                                                         # login + password
ship login                                                                      # agent sign-in (below)
ship status                                                                     # who am I, where
ship status --check || ship login                                               # exit 1 when signed out
ship logout
```

**Agent sign-in** (no key to paste): `ship login` asks the server for a claim code
(`POST /agent-auth/start`), prints a claim URL for a human to open and approve, polls until
the claim is approved, and saves the key. An agent without a terminal can split the two halves:

```bash
ship login --no-wait --json   # {"event":"claim","claimUrl":"...","claimCode":"...","expiresAt":"..."}
# ...show claimUrl to the human...
ship login --wait --json      # {"event":"logged_in",...}
ship login --new              # discard a pending claim and start another
```

### Configuration

| Setting | Flag | Environment | Config file key |
| - | - | - | - |
| API URL | `--api-url` | `SHIP_API_URL` | `apiUrl` |
| Token | | `SHIP_API_KEY` (overrides the file) | `token` |
| Organization for one command | `--org` | `SHIP_ORG` | |
| Config folder | | `SHIP_CONFIG_DIR` (default `~/.config/ship`) | |

The config file is `~/.config/ship/config.json`, written with mode 0600. It also keeps the
`current` sandbox, the last agent conversation per sandbox, a pending agent sign-in, and
`known_hosts` (SSH host keys pinned per sandbox) next to it.

## Output contract

* With `--json`, or whenever stdout is not a terminal, commands print JSON. `--json=false` forces text.
* Most commands print one JSON object (the API response). These print JSON Lines, one object per line:
  `new`, `fork`, `snapshot restore` (`created`, then `ready` or `error`, per sandbox),
  `prompt` (`queued`, `agent` events, `result`), `events`, `conversations`,
  and streamed `exec` / `run` (`stdout`, `stderr`, then `exit`).
* On failure in JSON mode the last line is
  `{"event":"error","error":"...","code":"...","status":404}` and the exit code is 1.
* Argument mistakes exit 2 with a message on stderr.
* `exec`, `run` and `ssh` exit with the remote command's exit code. 124 means the timeout hit,
  130 means you pressed Ctrl-C (the remote command is stopped too).
* Progress messages go to stderr, so stdout stays parseable.
* Human output uses compact aligned tables.

### Sandbox id aliases

| Alias | Meaning |
| - | - |
| `current` | The last sandbox you created or forked on this computer (saved in the config). Commands whose id is optional use it when you omit the id. |
| `self` | The sandbox the CLI runs inside (`SHIP_SANDBOX_ID`). |

For `exec`, `ssh` and `prompt`, the first word is read as the id when it looks like one
(`sb_xxxx`, `current`, `self`) or when `--` follows it; otherwise the whole line is the command
and `current` is used: `ship exec "npm test"`.

## Scripts and CI

```bash
ship login --key-stdin --json <<< "$SHIP_API_KEY"
id=$(ship new --type large --json | jq -r 'select(.event=="ready") | .id')
trap 'ship delete "$id" --yes' EXIT
ship push "$id" . --exclude node_modules
ship exec "$id" --cwd "$(basename "$PWD")" --timeout 0 -- make test   # exits with make's code
```

Or in one command: `ship run --push . --timeout 1800 -- make test`.

## Commands

### Sandboxes

| Command | What it does |
| - | - |
| `ship new` | Create and wait. `--type small\|default\|large\|xlarge`, `--from <saved snapshot or shc_ code>`, `--name`, `--label k=v`, `-e/--env K=V`, `--environment <env>`, `--no-env`, `--ttl 3600\|90m\|2h\|7d`, `--no-auto-stop`, `--network open\|deny\|allow\|environment`, `--allow <domain\|ip\|cidr>`, `--inbound open\|ship-only`, `--allow-from <ip\|cidr\|me>`, `--setup ./script.sh`, `--file /remote/path=./local`, `--host 3000[:public]`, `--count N`, `--fail-fast`, `--no-snapshots`, `--no-monitoring`, `--visibility`, `--image`, `--wait` (default) / `--no-wait`. |
| `ship list` | `--all`, `--state ready,idle` (stopped sandboxes are `archived`), `--label k=v`. The current sandbox is marked `*`. |
| `ship info [id]` | Everything about one sandbox. |
| `ship rename <id> <name>` | |
| `ship extend [id]` | `--hours`, `--minutes`, `--ttl`, `--no-auto-stop`. Default: one hour from now. |
| `ship stop [id...]` | `--wait`, `--force`, `--status <stop-id>`. The disk is kept. |
| `ship resume [id]` | `--type`, `-e`, `--environment`, `--no-env`, `--ttl`, `--no-auto-stop`, `--fail-fast`, `--no-wait`. |
| `ship fork [id]` | `--cold` (disk only; default copies memory of a running source), `--count`, `--type`, `--name`, `--label`, `-e`, `--environment`, `--no-env`, `--ttl`, `--no-auto-stop`, `--fail-fast`, network flags, `--no-wait`. Same JSON Lines as `new`. |
| `ship delete <id...>` | `--yes` (required without a terminal). |
| `ship recover [id]` | Restart the machine of a degraded or failed sandbox from its disk. |
| `ship share [id]` / `ship unshare [id]` | Org visibility. |

### Run code and move files

| Command | What it does |
| - | - |
| `ship exec [id] [--] <cmd...>` | `--timeout 30` (0 = no limit, streams live), `--stream`, `--cwd`, `-e`, `--root`, `--stdin`, `--detach`, `--attach <pid>`, `--status <pid>`, `--kill <pid>`. |
| `ship run [flags] -- <cmd...>` | Create, `--push <dir>`, run, print cost, delete. `--from`, `--type`, `--cwd`, `--timeout`, `-e`, `--environment`, `--no-env`, `--keep`, `--exclude`. |
| `ship push [id] <dir>` | Upload a folder (tar stream) to `/home/user/<dir name>` or `--to`. `--exclude <glob>`. |
| `ship scp <src> <dst>` | `id:path` on one side. `-r` for folders. |
| `ship history [id] [command-id]` | List commands (`--limit`, `--mode`), or print one's output (`--stderr`, `--follow`). Works on stopped sandboxes. |
| `ship ps [id]` | Processes. |

### Access

| Command | What it does |
| - | - |
| `ship ssh [id] [-- cmd]` | System ssh through the API tunnel. Accepts `-L`, `-R`, `-D`, `-o`, `-t`, `-T`, `-A`. Resumes a stopped sandbox first. |
| `ship ssh-config [id]` | Prints a `Host ship-<id>` block for `~/.ssh/config` (VS Code, Cursor, scp, rsync). `--alias`. |
| `ship host [id] <port>` | URL for a port. `--public`, `--localhost`, `--title`, `--protocol tcp\|udp`, `--list`, `--hide <port>`. |
| `ship desktop [id]` | Desktop URL (Selkies H.264 stream by default; `--stream vnc` for noVNC). `--open`, `--browser-only`, `--public`, `--vnc`, `--view-only`, `--width`, `--height`, `--stream`, `--resize`. |
| `ship forward [id] --remote <port>` | Local listener tunneled to a sandbox port. `--local`, `--bind`. |
| `ship network get [id]` | |
| `ship network set [id] [open\|deny\|allow\|environment]` | `--allow`, `--inbound`, `--allow-from`, `--add-allow-from`, `--wait`, `--timeout`. |

How `ship ssh` works: it uploads `~/.ssh/id_ed25519.pub` (`POST /sandboxes/{id}/sshkey`;
the key pair is created with `ssh-keygen` if missing; override the folder with
`SHIP_SSH_DIR`), writes the returned host key to `~/.config/ship/known_hosts` under the alias
`<id>`, and runs

```
ssh -i ~/.ssh/id_ed25519 -o HostKeyAlias=<id> -o UserKnownHostsFile=~/.config/ship/known_hosts \
    -o StrictHostKeyChecking=yes -o ProxyCommand="ship ssh-proxy <id>" user@<id> [command]
```

`ship ssh-proxy <id>` (hidden) bridges stdin/stdout to the websocket
`GET /sandboxes/{id}/ssh/tunnel`, so SSH works through any proxy or firewall that allows HTTPS.

### Snapshots and environments

| Command | What it does |
| - | - |
| `ship snapshot <id> <name>` | Save a sandbox as a named snapshot (`ship new --from <name>`). |
| `ship snapshot list` / `rm <name> --yes` | Saved snapshots (`rm` asks on a terminal; needs `--yes` otherwise). |
| `ship snapshot share <name>` / `shares <name>` / `unshare <name> <share-id>` | Share codes (`shc_...`, shown once). |
| `ship snapshot latest [id]` / `tree <snapshot-id>` / `pull <snapshot-id> -o dir [--path p]` | Automatic snapshots: newest, file list, download. |
| `ship snapshot delete <snapshot-id...> --yes` | `--all` to delete every snapshot of the given sandboxes. |
| `ship snapshot restore <snapshot-id>` | New sandbox from an older snapshot. |
| `ship snapshots [id]` | List automatic snapshots. `--limit`, `--all`. |
| `ship env list` / `show <env>` / `new <name>` / `rm` / `rename` / `default` | Environments. |
| `ship env set <env>` | `--safe-for-third-parties`, `--github`, `--secrets`, `--ship-credentials`, `--agents-credentials`, `--proxy-ai-credentials` (each `true\|false`), `--credential-profile`, `--setup <file>`, `--rules <file>`, `--env-file <dotenv>`, `--network open\|deny\|allow\|none`, `--allow`, `--inbound`, `--allow-from`. |
| `ship env set-var <env> K=V` / `rm-var <env> K` | Variables. |
| `ship env set-file <env> <path> --from <local>` / `rm-file` | Secret files (stdin without `--from`). |
| `ship env add-repo <env> owner/repo` / `rm-repo` | `--branch`, `--setup`, `--blocking`, `--path`. |
| `ship env upgrade <env>` | Move sandboxes to the latest version. `--sandbox`. |

### Integrated coding agents

| Command | What it does |
| - | - |
| `ship prompt [id] <text>` | `--provider claude\|codex\|pi\|opencode\|prime\|kimi\|mistral`, `--model`, `--effort`, `--fast`, `--ultrafast`, `--new`, `--conversation <id\|current>`, `--cwd`, `--no-follow`. Prints the agent's messages and tool calls live, then the result. Text `-` reads stdin. |
| `ship steer [id] <message>` | Add to the running turn. `--conversation`. |
| `ship interrupt [id]` | Stop the running turn. `--conversation`. |
| `ship events [id]` | `--follow/-f`, `--type`, `--conversation`, `--after`, `--limit`. |
| `ship conversations [id]` | JSON Lines with `--json`. |
| `ship models` | Harnesses and models. `--provider`. |
| `ship ai ...` | `profiles`, `profile new\|rm\|default\|rename\|set-key\|rm-key\|set-api\|rm-api`, `accounts <cred>`, `add-account`, `switch <cred> <n>`, `forget-account`, `proxy [on\|off]`, `usage [id] --days`, `block <id>`, `unblock <id>`. Secrets are read from stdin when the value is omitted or `-`. `--profile` picks a profile (default: your default). |

### Account

| Command | What it does |
| - | - |
| `ship api-key create <name>` | `--preset full\|ci\|readonly\|agent` or `--action <a>` (repeatable), `--sandbox`, `--env`, `--ttl 90d\|never`. The secret prints once. |
| `ship api-key list` / `rotate <id>` / `revoke <id>` / `usage <id>` | |
| `ship webhook create <url>` / `list` / `remove <id>` / `rotate <id>` | `--event ready,error,...`, `--name`. |
| `ship telemetry` / `get` / `set <endpoint> -H k=v` / `unset` | OTLP export. |
| `ship org` / `list` / `new` / `switch <org\|personal>` / `members` / `invite <login>` / `join <code>` / `default-visibility [private\|shared]` | |
| `ship limits` | Plan, start windows, machine types, free capacity. |
| `ship usage [id]` | `--since`, `--until`. |
| `ship data-retention status\|enable\|snapshots-off\|monitoring-off` | Changes need `--yes`. |
| `ship deletion status <operation-id>` | |

### Other

| Command | What it does |
| - | - |
| `ship mcp` | MCP server over stdio with this CLI's credentials (see [mcp.md](mcp.md)). `--docs` for the docs tools only. |
| `ship docs [page]` | Print `/llms.txt`, or `/docs/<page>.md`, from the server. |
| `ship completion bash\|zsh\|fish\|powershell` | Shell completion script. |
| `ship version` | CLI and server versions. |
