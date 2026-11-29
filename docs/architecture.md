# Ship architecture

Ship is an open-source, self-hostable agent sandbox platform. Each sandbox is a full
Ubuntu machine (root, systemd, Docker, SSH, desktop) that you can stop, resume and fork,
driven from a CLI, SDKs, a REST API, or MCP. It is designed to run on one cheap bare-metal
server and scale out to more.

The public API is shape-compatible with boat.dev's v1 API where practical (same paths,
same camelCase field names, same `{ok, type, ...}` envelope), so existing integrations can
switch by changing the base URL.

## Binaries

| Binary | Where it runs | Job |
| - | - | - |
| `shipd` | the host (bare metal or a dev laptop) | control plane: REST API, auth, scheduler, lifecycle, snapshots, edge proxy for public URLs and desktop, SSH tunnel, integrated agents, AI proxy, webhooks, OTel, dashboard. Also the node runtime (drives VMs or containers). |
| `ship` | your laptop, CI, or an agent | CLI that mirrors the API. `ship mcp` is a stdio MCP server. |
| `shipd node` | each extra sandbox host | serves that host's driver to the control plane over HTTPS (internal/runtime/remote), and forwards its sandboxes' ship.internal calls to the control plane. See docs/multi-node.md. |
| `ship-agent` | inside every sandbox | guest agent: exec, PTY, files, processes, command history, port forwarding, desktop and computer-use helpers. |

## Layout

```
cmd/shipd        cmd/ship        cmd/ship-agent
pkg/api          public REST types (shared by server, Go client, CLI, MCP)
pkg/client       Go client for the public API
pkg/agentapi     guest agent protocol types
internal/server  HTTP handlers, middleware (auth, rate limit, idempotency, envelope)
internal/store   SQLite persistence
internal/core    domain services (sandboxes, snapshots, envs, keys, orgs, limits, usage)
internal/agents  integrated coding-agent harnesses (prompt, steer, interrupt, events)
internal/aiproxy AI credentials proxy (real keys never enter a sandbox)
internal/edge    public URL reverse proxy, desktop, raw TCP ports, SSH tunnel
internal/runtime Driver interface; runtime/docker (dev, macOS) and runtime/cloudhypervisor (prod);
                 runtime/remote (a driver on another host, served by `shipd node`)
internal/storage zfs and reflink disk backends for cloudhypervisor
internal/netpol  nftables + DNS allow-list proxy for cloudhypervisor
internal/agentclient  Go client for the guest agent
internal/guest   guest agent implementation
internal/cli     CLI commands        internal/mcp  MCP tools (stdio + HTTP)
sdk/python  sdk/typescript   images/sandbox   deploy/   docs/   web/   skills/
```

## Request path

```
client --HTTPS--> Caddy (TLS) --> shipd :8080
   api.<domain>/api/v1/...        -> internal/server
   <sub>-<port>.<hostDomain>      -> internal/edge -> agent /v1/forward -> 127.0.0.1:<port> in sandbox
shipd --(vsock | TCP)--> ship-agent  (HTTP/1.1, bearer agent token)
```

Every call that touches the inside of a sandbox (exec, files, processes, forward, PTY)
goes through the guest agent. Drivers only provide a way to dial the agent
(`Driver.DialAgent`), so the edge proxy, SSH tunnel and exec code are driver independent.

## Runtime drivers

`runtime.Driver` (internal/runtime/driver.go) owns machines, disks, snapshots, network.

* **cloudhypervisor** (production, Linux + /dev/kvm). One Cloud Hypervisor process per
  sandbox, booting the Ubuntu image with EFI firmware. Disk = ZFS zvol cloned from the base
  image (or reflink raw file on XFS/Btrfs). Snapshot every minute (`zfs snapshot`, crash
  consistent) and at stop (after guest `sync` + `vm.pause`). Fork of a running sandbox is
  live: `vm.pause`, `vm.snapshot` of memory to tmpfs, `zfs snapshot`, `vm.resume` (about 2 s
  pause for 8 GB), then each copy is a `zfs clone` restored with
  `memory_restore_mode=copyonwrite` (copies share unwritten pages) and re-identified through
  the agent (`/v1/reidentify`: token, hostname, address, machine-id, SSH host keys, clock,
  kernel RNG reseed). A stopped sandbox (or `--cold`) forks with `zfs clone` and boots. Creates
  use the same machinery: per image and size the driver boots one hidden warm template
  (`tpl-*`), lets it settle, captures it live into a huge-page tmpfs (`liveDir`) and stops it;
  a new sandbox is a `zfs clone` of the template snapshot restored copy-on-write and
  re-identified (about 0.25 s on bare metal instead of an 8 to 10 s boot). Templates are rebuilt
  when the image changes (ZFS guid of `@base`). Stop keeps
  the paused VM for 10 minutes so a quick resume keeps memory and processes. Networking:
  one TAP per VM with a /30, NAT out, per-sandbox nftables chains, DNS allow-list proxy,
  optional public IPv6 from the host /64. Nested virtualization is passed through.
* **docker** (development, CI, macOS). One privileged systemd container per sandbox from the
  `ship-sandbox` image. Snapshot = `docker commit`. Network policy is best effort.

## Nodes and placement

`core.Scheduler` holds one `Node` per host: the local driver (unless `driver: none`) and a
`remote.Client` for each entry in `nodes:`. `remote.Client` implements `runtime.Driver` by
calling `shipd node` over HTTPS (TLS 1.3, pinned self-signed certificate, bearer node
token); `DialAgent` is an HTTP Upgrade tunnel through the node to the guest agent, so the
edge proxy, exec, files and PTY work unchanged. Each sandbox records its node; resume,
recover, forks and saved snapshots stay on the node that holds the disk. Placement is
`spread` (most free memory) or `pack` (fullest node that fits). Node capacity comes from a
5 s heartbeat; a dead node fails capacity checks at once and is skipped.

## Lifecycle

States (API names): `provisioning` -> `ready`/`idle` (`running` while an agent prompt runs) ->
`archiving` -> `archived` (stopped) ; `error`; deleted. Auto-stop defaults to 1 h after create
or resume (`ttlSeconds`, `null` = never). Stopped disks are kept 14 days by default.

## Security model

* Sandboxes are VMs (KVM). Network policy is enforced on the host, outside the guest.
* API keys are hashed (sha256) at rest. Credentials (AI keys, GitHub tokens, secret files)
  are encrypted with a master key (AES-256-GCM).
* Sandboxes receive a sandbox-bound API key (can only act on their own sandbox) and an AI
  proxy token instead of real provider keys.
* Public URLs are token gated unless made public. Webhooks are HMAC-SHA256 signed.
