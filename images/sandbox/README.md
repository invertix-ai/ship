# images/sandbox

The Ship sandbox OS: Ubuntu 24.04 (amd64 or arm64) with systemd, SSH, Docker, language
toolchains, coding agent CLIs and a desktop. One script, `provision.sh`, builds it for every
runtime driver:

| File | Purpose |
| - | - |
| `provision.sh` | idempotent root provisioning. `SHIP_IMAGE_TARGET=docker\|vm`, `SHIP_SLIM=1` skips desktop and agent CLIs, `SHIP_IMAGE_VERSION`, optional `SHIP_AGENT_BINARY`. Optional pieces (agent CLIs, browser) only warn on failure. |
| `units/` | `ship-agent.service` (enabled), `ship-desktop`, `ship-vnc`, `ship-novnc`, `ship-stream` (installed, disabled; the agent starts them on demand) |
| `desktop-session.sh` | Xvfb :1 (1920x1080 by default, 4K framebuffer so the stream can resize it) + xfce session + PulseAudio null sink, run by `ship-desktop.service` as `user` |
| `desktop-stream.sh` | Selkies (pinned .deb, sha256 checked) on 127.0.0.1:6100: H.264 (x264) over WebSocket, the default desktop stream; run by `ship-stream.service` as `user` |
| `Dockerfile` | docker driver image: provision.sh with target docker, systemd as PID 1, `STOPSIGNAL SIGRTMIN+3` |
| `build.sh` | builds `cmd/ship-agent` for linux and the docker image. `--slim`, `--arch`, `--tag`, `--stub-agent` |
| `wine.sh` | optional add-on: WineHQ stable + winetricks (amd64 only) |
| `vm/` | VM image builder (owned by the cloud-hypervisor builder; reuses provision.sh) |

```sh
images/sandbox/build.sh                                 # ship-sandbox:latest, full
images/sandbox/build.sh --slim --tag ship-sandbox:slim  # fast test image (about 2 minutes)
```

What is installed: user `user` (uid 1000, passwordless sudo, bash), openssh-server (keys only,
host keys generated on first boot), git, curl, wget, jq, ripgrep, fd, build-essential,
python3 + pip + venv + pipx + uv, Node.js 22 + npm + bun, Go (latest), Docker Engine with the
compose and buildx plugins (`user` is in the `docker` group). Full images add the agent CLIs
(claude-code, codex, opencode, pi, kimi-cli, mistral-vibe) and the desktop stack (Xvfb, xfce4,
x11vnc, noVNC + websockify, Selkies + PulseAudio, xdotool, imagemagick, scrot, ffmpeg, Chrome on amd64, Chromium
from the xtradeb PPA on arm64). `/etc/ship/image-version` and `/etc/ship/image-target` record
the build.

Notes for the docker target:

* Nested Docker uses the `vfs` storage driver: overlay2 cannot stack on the container's
  overlay root and fuse-overlayfs fails to exec binaries on Docker Desktop. vfs is slower
  and uses more disk but keeps `/var/lib/docker` in the container filesystem, so snapshots
  (`docker commit`) include inner images.
* Units that cannot work in a container (udev, getty, kernel mounts, timesyncd, apt timers)
  are masked.
