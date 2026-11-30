# Ship

Open-source sandboxes for AI agents, on your own bare metal.

Each sandbox is a full Ubuntu 24.04 machine (a KVM microVM): root, systemd, Docker, SSH, a
desktop, nested virtualization, its own network policy. You stop it to stop paying, resume it with
memory intact within 10 minutes, fork it into many copies, and save it as a template. Drive it from
the `ship` CLI, the Python or TypeScript SDK, the REST API, or MCP tools.

The API follows boat.dev's v1 API shape (same paths, field names and envelope), so existing
integrations can switch by changing the base URL.

## Features

| Area | What you get |
| - | - |
| Sandboxes | create, list, info, rename, labels, sizes small/default/large/xlarge, auto-stop with extend, stop/resume (warm resume keeps memory for 10 min), fork (N copies), recover, delete with deletion operations, per-second usage and cost |
| Snapshots | automatic snapshot every minute and at stop, saved snapshots as templates, share codes across accounts, file tree, file and folder download, restore an older snapshot |
| Run code | sync, streamed and detached commands, attach from offsets, stdin, kill, command history and logs (also while stopped), process list, web terminal (PTY) |
| Files | read, write, list, info, search, find, replace, mkdir, move, chmod, raw upload/download, signed URLs |
| Access | public HTTPS URLs per port (token gated or public, rename subdomain), raw TCP ports, SSH over a WebSocket tunnel (works everywhere) or direct, VS Code / Cursor config, desktop streaming (noVNC) with view-only and public links, browser-only view, screen recording |
| Integrated agents | Claude Code, Codex, OpenCode, pi, Prime, Kimi, Mistral Vibe inside every sandbox: prompt, live events, conversations with memory, steer a running turn, interrupt, computer-use tools for the desktop, house rules, MCP servers and skills |
| AI credentials | credential profiles, several accounts per provider with switch and failover, custom APIs, an AI proxy that keeps real keys out of sandboxes, AI usage per sandbox, block AI access |
| Environments | repositories, env vars, secret files, setup scripts, network policy defaults, versions and upgrades |
| Network policy | outbound open / deny / allow-list of domains and CIDRs, inbound ship-only and allow-from lists, enforced on the host with nftables and a DNS proxy |
| Teams and keys | organizations, members, invites, shared or private sandboxes, scoped and expiring API keys, sandbox-bound keys, rotation, usage |
| Events | signed webhooks (ready, error, archived, hydrated, degraded, recovered), OpenTelemetry export |
| Abuse protection | SMTP and mining ports blocked, per-sandbox new-connection rate limit, allow-list egress and a CPU guard on the free plan, account suspension, terms, acceptable use and abuse pages ([docs/abuse.md](docs/abuse.md)) |
| Data | data retention policy, zero data retention, snapshots off, monitoring off, account close |
| Agent native | agent self-signup with a human claim, `--json` everywhere, `--help` with examples, MCP server (`ship mcp`, and `/mcp` over HTTP), `/llms.txt`, a skill, a copy-paste [agent prompt](docs/agent-prompt.md) |
| Evals | Harbor environment adapter, Eve sandbox provider, episode runner |

## Quickstart (local, for development)

```bash
# Docker driver: runs on macOS and Linux without KVM
images/sandbox/build.sh --slim                 # builds ship-sandbox:latest (slim)
go build -o bin/shipd ./cmd/shipd && go build -o bin/ship ./cmd/ship
bin/shipd serve --config deploy/shipd.dev.yaml # prints a one-time admin key
bin/ship --api-url http://127.0.0.1:8080 login --key-stdin < data/admin-key
id=$(bin/ship new --json | jq -r 'select(.event=="ready") | .id')
bin/ship exec "$id" -- uname -a
```

## Production: one cheap bare-metal server

Cheapest fit (Nov 2026): a Hetzner EX44 (EUR 59/month, 20 threads, 64 GB, 2x NVMe) holds about
8 to 10 fast sandboxes of 4 vCPU / 8 GB, roughly $0.012 to $0.017 per sandbox-hour. The default
`pro` plan is $10/month with 200 hours included, then $0.03/h. See [docs/pricing.md](docs/pricing.md),
[docs/research/bare-metal.md](docs/research/bare-metal.md) and
[deploy/README.md](deploy/README.md):

```bash
curl -fsSL https://raw.githubusercontent.com/invertix-ai/ship/main/deploy/install.sh | sudo bash -s -- \
  --domain ship.example.com --zfs-device /dev/nvme1n1 --build-image
```

## Scale out: more hosts

When one server is full, add hosts as nodes. Each runs `shipd node`; the control plane lists
them under `nodes:` and places sandboxes across them (`placement: spread` or `pack`). Clients
do not change. Nodes can be on-demand: the control plane powers an EC2 instance on when a
sandbox needs it and off when it is idle, so you pay for the big host only while sandboxes run.
See [docs/multi-node.md](docs/multi-node.md):

```bash
# on the new host
systemctl enable --now shipd-node
shipd node info --config /etc/ship/shipd-node.yaml --host 203.0.113.20   # paste into the control plane's nodes:
```

## Use it from an agent

Paste [docs/agent-prompt.md](docs/agent-prompt.md) into your coding agent, or:

```bash
claude mcp add ship -- ship mcp
```

## Layout

See [ARCHITECTURE.md](ARCHITECTURE.md). Binaries: `shipd` (control plane and node runtime),
`ship` (CLI and MCP server), `ship-agent` (inside every sandbox). Drivers: `cloudhypervisor`
(production, ZFS, nftables) and `docker` (development). SDKs in `sdk/`, OpenAPI in `api/openapi.yaml`.

## Status

Tested end to end on real Cloud Hypervisor microVMs (arm64, nested KVM): create, commands
(sync, stream, detached), files, public URL through the edge, stop, warm and cold resume, fork,
saved snapshots, delete. See [docs/status.md](docs/status.md) for what is and is not verified yet.

## License

Apache-2.0
