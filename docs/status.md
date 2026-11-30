# Status: what is verified

Last updated 2026-11-28.

## Verified on real machines

* **Warm templates and the Boat benchmark** (2026-11-28, EC2 `c8a.metal-24xl`, bare metal Zen 5):
  creates are ready in 0.26 to 0.29 s (3 at once in 0.34 s); on nested EC2 `m8i.2xlarge` in 0.65
  to 0.8 s (was 10 s). With Ship in Frankfurt and a neutral client in Paris (Boat is at OVH in France), Ship led every
  metric of `bench/sandbox_bench.py` run at the same time except the CDN download and `git clone`,
  which tie within noise (both limited by the third-party server). Boat's CPU varies by host
  (0.74 to 1.67 s on one-thread Python against Ship's steady 0.82 to 0.86 s). See [benchmarks.md](benchmarks.md).

* **Live fork on EC2** (m8i.2xlarge, nested KVM, Cloud Hypervisor v55.0, full image): forking a
  running sandbox pauses it for about 2 s and the fork is ready in about 3.7 s end to end. The
  fork keeps running processes (a counter loop kept counting), RAM-only files in `/dev/shm`
  and the running desktop session (Xvfb, XFCE, Selkies); it gets its own hostname, sandbox id,
  IPv4, machine-id, SSH host keys and kernel random state, the clock is correct and outbound
  network works. Its own resident memory was 239 MB (the rest is shared copy-on-write with
  the capture). A guest with an older agent falls back to a normal boot from the same disk.
  KSM, the balloon with free page reporting and `cpuOvercommit: 2` are on: 3 GB freed in a
  guest returned to the host within 30 s.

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

* Abuse protection (2026-11-29): the nftables rules for blocked ports, the new-connection rate
  limit and the sandbox comments load into real nftables as root (`nft -c` and the real manager
  test, run in a privileged Ubuntu 24.04 container). Restricted egress on the free plan, the CPU
  guard (sustained load stops, 50% load and the unlimited plan do not), suspension and set-plan
  are tested in core with the fake driver; the CH CPU reader is tested on a synthetic
  `/proc/<pid>/stat`. Not yet run against real traffic or a real miner on a host.

* Multi-node (2026-11-29): `shipd node` and `internal/runtime/remote`, tested with fake
  drivers behind real TLS servers (`go test ./internal/runtime/remote`, with `-race`) and with
  real binaries (a `driver: none` control plane and two `shipd node` processes driven by the
  `ship` CLI): placement across nodes (spread and pack), exec through the agent tunnel,
  stop and resume and forks on the node holding the disk, deletes cleaning up on the node,
  the guest proxy to the control plane, new sandboxes going to the remaining node when one
  dies, certificate pin and token rejection. Not yet run with Cloud Hypervisor on two real
  hosts.

* On-demand nodes (2026-11-29): `core.OnDemandNode` and `internal/power` (EC2 Query API with
  SigV4, or shell commands). Tested with a remote node behind real TLS that is powered off and
  on at the same address (`TestOnDemandNode`): a create wakes it, it powers off when idle and
  not while busy, a resume wakes it and finds its disk, a delete wakes it to remove the data.
  The EC2 state handling (start after a stop in progress, terminated, API errors, signing) is
  tested against a fake EC2 endpoint. Not yet run against a real EC2 instance.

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
