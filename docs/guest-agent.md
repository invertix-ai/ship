# ship-agent (guest agent)

`ship-agent` runs as root inside every sandbox (systemd unit `ship-agent.service`) and
serves the protocol documented in `pkg/agentapi/agentapi.go`. shipd talks to it with
`internal/agentclient`.

## Build

```sh
# production guest binaries (static, no cgo)
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags "-X github.com/VishiATChoudhary/ship/internal/guest.Version=$(git describe --always --dirty)" -o bin/ship-agent-linux-arm64 ./cmd/ship-agent
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "-X github.com/VishiATChoudhary/ship/internal/guest.Version=$(git describe --always --dirty)" -o bin/ship-agent-linux-amd64 ./cmd/ship-agent
```

Install it as `/usr/local/bin/ship-agent`.

## Run

```
ship-agent [serve] [--listen auto|vsock|tcp|vsock,tcp] [--tcp-addr :7070] [--vsock-port 1024]
ship-agent version
ship-agent mcp-computer          # stdio MCP server: screenshot, click, type, key, scroll, ... on DISPLAY :1
ship-agent host <port> [--public] [--localhost] [--title T] [--protocol http|tcp|udp]
ship-agent self                  # print this sandbox (GET /api/v1/sandboxes/{id})
```

* `--listen auto` (default, env `SHIP_AGENT_LISTEN`) listens on vsock port 1024 when
  `/dev/vsock` exists, and on TCP `:7070` (env `SHIP_AGENT_TCP_ADDR`).
* Token: `SHIP_AGENT_TOKEN`, else `/etc/ship/agent-token` (re-read on every request, so the
  driver can rotate it). Requests without the token get 401.
* `host` and `self` use `SHIP_API_URL`, `SHIP_API_KEY` (sandbox-bound key) and
  `SHIP_SANDBOX_ID`, falling back to `/etc/ship/env` (written by `/v1/configure`).

Suggested unit (the image builder owns the real one):

```ini
[Unit]
Description=Ship guest agent
After=network-pre.target
[Service]
ExecStart=/usr/local/bin/ship-agent serve
Restart=always
RestartSec=1
# Detached commands must survive an agent restart: only kill the agent itself.
KillMode=process
[Install]
WantedBy=multi-user.target
```

## Files and state

| Path | What |
| - | - |
| `/etc/ship/config.json` | last applied `agentapi.Config` (0600) |
| `/etc/ship/env` | config env, `KEY="value"` (systemd `EnvironmentFile` compatible) |
| `/etc/profile.d/ship.sh` | the same env as `export KEY='value'` for login shells |
| `/etc/ship/desktop.env` | size / mode / stream settings of the last `/v1/desktop/start` (read by the desktop units) |
| `/etc/ship/stream-tokens.json`, `/etc/ship/stream-master-token` | Selkies session tokens and control token (0600, owned by `user`) |
| `/etc/ship/desktop-background.png` | `desktopBackgroundPng` from the config |
| `/var/lib/ship-agent/history/<commandId>.json` | one record per command (all modes) |
| `/var/lib/ship-agent/processes/<commandId>/{stdout,stderr}.log` | command output |
| `/var/lib/ship-agent/setup.log`, `setup.json` | setup output and state |

## Behaviour notes

* **Exec**: `bash -lc <command>` as `user` (default) or any existing user, with HOME, USER,
  LOGNAME, SHELL, PATH, config env, then request env. cwd defaults to `/home/user`; relative
  cwd and file paths resolve against it, `~/` too.
  * sync: timeout 30 s default, 600 s max; the process group gets SIGKILL on timeout or
    when the client disconnects. Output per stream is capped at 1 MiB in the response
    (truncation flags) and 64 MiB in the log. `oomKilled` is set when the process died by
    SIGKILL that we did not send and the kernel `oom_kill` counter moved.
  * stream: NDJSON `attached`, `stdout`/`stderr` (with `nextOffset`), `heartbeat` after
    15 s of silence, `exit`. Optional `timeoutSeconds`; disconnecting kills the command.
  * detached: own session (setsid), output written straight to the log files by the child,
    so it survives client disconnects and agent restarts. `keepStdin` keeps a stdin pipe for
    `/v1/processes/{pid}/stdin`. `processId == pid == pgid`.
* **Attach** (`/v1/processes/{pid}/stream`) follows the log files from the given offsets
  and ends with `exit`; after 10 minutes it sends `reconnect` with offsets. Chunks never
  split a UTF-8 character. Status without offsets returns the last `tailBytes` (16 KiB
  default); with offsets it returns up to 1 MiB after them and `more`.
* **Signals** go to the process group. `DELETE /v1/processes/{pid}` sends TERM, then KILL
  after 5 s. Record statuses: running, exited, timed_out, killed, failed (could not start),
  lost (the agent restarted and the process was gone, or it was adopted and exited later,
  so its exit code is unknown). Adoption checks pid, boot id and `/proc` start time.
* **History**: newest first, `mode` filter (`commands` = everything but `process`), `q`
  case-insensitive substring, `cursor` = last commandId of the previous page, `limit` max
  500. Keeps the newest 5000 records.
* **Files**: read max 5 MiB (else 413 `file_too_large`; use `/v1/files/raw`). Default read
  encoding is utf8, or base64 when the content is not valid UTF-8. Writes are atomic, keep
  the previous owner and mode of an existing file, and new files or directories inside
  `/home/user` belong to `user`. Search: glob on names (`*.go` at any depth, `**` for
  segments), find: literal or Go regexp; both skip `.git` and `node_modules`, cap results
  (1000) and set `truncated`. Raw GET of a directory streams a tar with paths relative to
  it; raw PUT with `extract=1` extracts a tar (no entries or symlinks outside the target).
* **Forward**: `Upgrade: ship-tcp`; the target is dialed before the 101, so a closed port is
  a 502 `connection_refused`. For 127.0.0.1 a refused connection is retried on the primary
  IPv4 and `::1`.
* **PTY**: `Upgrade: ship-pty`, frames as in `pkg/agentapi/x_guest.go`: resize payload is
  cols, rows (uint16 BE each); the exit frame carries an int32 BE exit code (128+n for a
  signal). Login shell of the user (or `bash -lc cmd`), `TERM=xterm-256color`.
* **Configure** is idempotent: hostname (`/etc/hostname`, `hostname`), timezone, a managed
  block in `/etc/hosts` (`127.0.1.1 <hostname>` plus `hosts`), env files, files (base64,
  mode, owner), authorized keys (deduplicated), guest network (only when `network` is set:
  `ip link/addr/route replace`, `/etc/resolv.conf`), desktop background, then a background
  job that clones repos (skips existing paths) and, when `runSetup` is set and the
  generation is new, runs each repo `setupScript` (in the repo) and the main `setupScript`
  (in home) with `bash -l` as `user`. With `setupBlocking` (or a blocking repo script) the
  call waits for the job. A job interrupted by an agent restart is reported as failed.
* **Desktop**: starts `ship-desktop.service`, `ship-vnc.service`, `ship-novnc.service` and,
  when Selkies is installed, `ship-stream.service` (restart when size or mode changed), else
  starts Xvfb `:1`, an xfce4 or openbox session, x11vnc on 5901, websockify/noVNC on 6080 and
  `desktop-stream.sh` directly. The default size is 1920x1080. The low-latency stream is
  Selkies on 127.0.0.1:6100 (H.264 by x264 over one WebSocket, browser drawn cursor,
  clipboard, audio from the session's PulseAudio; fixed size by default, `resize` lets
  the browser resize the desktop). The
  request (`agentapi.DesktopStartRequest`) carries the Selkies session tokens (control and
  view-only roles), which the agent writes to `/etc/ship/stream-tokens.json` (Selkies
  reloads it on change), and the dashboard origin for `frame-ancestors`. The reply
  (`agentapi.DesktopStreamInfo`) says whether the stream is served (`stream: selkies|vnc`). `browserOnly`
  launches Chrome or Chromium in kiosk mode with `--user-data-dir=~/.config/ship-chrome/<profile>`.
  Screenshots try ImageMagick `import`, then `scrot`, then `xwd` with a built-in converter.
  Recording uses ffmpeg x11grab (default `~/recordings/recording-<time>.mp4`), stopped
  with `q` so the mp4 is finalized.

## Tests

```sh
go test ./internal/guest/ ./internal/agentclient/ ./pkg/agentapi/
```

The unit and end-to-end tests run unprivileged on macOS and Linux: `guest.TestConfig`
roots home, state and /etc paths in a temp dir and turns off system actions (user
switching, chown, hostname, ip). The end-to-end tests drive a real agent over HTTP with
`agentclient` (exec modes, history and restart recovery, files, tar, forward, PTY,
configure and setup).

Linux integration (builds a linux binary, runs it as root in a privileged `ubuntu:24.04`
container with a real `user` account, restarts the agent mid-test):

```sh
SHIP_AGENT_IT=1 go test -run TestLinuxIntegration -v ./internal/guest/
SHIP_AGENT_IT_DESKTOP=1 go test -run TestLinuxDesktop -v ./internal/guest/   # installs Xvfb etc.
```
