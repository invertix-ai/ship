# Status: what is verified

Last updated 2026-11-27.

## Verified on real machines

* **Cloud Hypervisor driver** (Lima Ubuntu 24.04 arm64 VM with nested KVM, Cloud Hypervisor
  v55.0, ZFS file-backed pool, minimal base image): the full driver conformance suite (start,
  snapshot, pause/unpause, snapshot tree and file read, stop/resume with disk reuse, destroy and
  start from snapshot, restart, saved snapshot surviving disk deletion, network open/deny/allow
  through NAT), fork from an auto snapshot, restart recovery of a running shipd, DNS allow-list
  with `*.github.com` (allowed resolves and connects, others refused).
* **shipd end to end on that driver, over HTTP** (`test/e2e`, 4 real VMs, about 108 s):
  create and ready in about 20 s, sync/stream/detached commands, env injection, files, the edge
  proxy to an app bound to 127.0.0.1 with token gating and cookie, stop, command history while
  stopped, warm resume in about 40 ms with memory kept, in-sandbox API access with the
  sandbox-bound key through `ship.internal`, cold resume from the stop snapshot, fork,
  saved snapshot and start from it, lifecycle events, delete with deletion operations.
* **Clients against real VMs** (`test/e2e/clients_test.go`): the PTY WebSocket (resize, exit
  code), a real OpenSSH client through `ship ssh-proxy` and the SSH tunnel, the `ship` CLI
  (login, new, exec, scp, host, snapshot, fork, list, delete), `ship mcp` over stdio
  (tools/list, sandbox_list, exec), and the Python SDK (create, exec, files, stream, stop,
  resume, fork, delete). The TypeScript SDK passes the same script against real Docker sandboxes.
* **Docker driver** against Docker Desktop with the slim image and the real agent: the full
  conformance suite (start, snapshot, pause, tree/read, resume reusing the container, start from
  snapshot, restart, network deny/allow/open, saved snapshot after disk delete), also with forced
  layer flattening. Network policy there is best effort (outbound only, inside the container).
* **shipd end to end on the Docker driver** (Docker 29 in the Lima VM, slim image): the same
  sandbox and clients e2e as above (CLI, PTY, SSH, MCP, Python SDK), all passing.
* **Guest agent** inside a privileged Ubuntu 24.04 container: every endpoint, user switching,
  PTY, forward, agent restart with process adoption, desktop start, input and screenshot.

## Verified with tests only (fakes, no real machines)

* Control plane: every route, limits and 429s, idempotency, scoped and sandbox-bound keys,
  environments and upgrades, webhooks signing and retries, OpenTelemetry export, agent
  self-signup, sessions, data retention.
* Integrated agents (parsers, steering, interrupts, restarts) and the AI proxy (streaming,
  usage metering, key swap, failover). No real coding-agent prompt has run (it spends credits).
* Go client, CLI, MCP server, Python SDK (also with Harbor 0.27), TypeScript SDK (also with Eve 1.5).

## Not verified yet

* The full sandbox image (desktop, Docker, Node, coding agents): needs about 15 GB free; it is
  built and tested by `.github/workflows/vm-image.yml` on GitHub runners.
* x86_64 nested virtualization, public IPv6 from a real /64, the reflink storage backend on
  XFS/Btrfs, `deploy/install.sh` on a real bare-metal server.
* Desktop streaming against a real VM (needs the full image).
* Real model output from claude, codex and opencode (their flags are checked against the installed CLIs; pi, prime, kimi and mistral ran full turns against a local fake model).
