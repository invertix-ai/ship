#!/bin/bash
# provision.sh: turns a stock Ubuntu 24.04 (amd64 or arm64) root filesystem into the Ship
# sandbox OS. Used by images/sandbox/Dockerfile (SHIP_IMAGE_TARGET=docker) and by the VM
# image builder (SHIP_IMAGE_TARGET=vm). Runs as root, is idempotent, and never fails the
# build because an optional component (coding agent CLI, browser, ...) could not be installed.
#
# Environment:
#   SHIP_IMAGE_TARGET   docker | vm (default vm)
#   SHIP_SLIM           1 = skip the desktop stack and coding agent CLIs (fast test images)
#   SHIP_IMAGE_VERSION  written to /etc/ship/image-version (default: date stamp)
#   SHIP_AGENT_BINARY   optional path of a ship-agent binary to install to /usr/local/bin
#
# The script expects its sibling files (units/, desktop-session.sh, desktop-stream.sh) next to it.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TARGET="${SHIP_IMAGE_TARGET:-vm}"
SLIM="${SHIP_SLIM:-0}"
VERSION="${SHIP_IMAGE_VERSION:-$(date -u +%Y%m%d.%H%M%S)}"
ARCH="$(dpkg --print-architecture)" # amd64 | arm64
export DEBIAN_FRONTEND=noninteractive
export PATH="/usr/local/go/bin:/usr/local/bin:$PATH"

log() { echo "==> [provision] $*"; }
warn() { echo "WARNING: [provision] $*" >&2; }
# try runs a command and only warns on failure (optional components).
try() { "$@" || warn "optional step failed: $*"; }

case "$TARGET" in docker | vm) ;; *)
  echo "SHIP_IMAGE_TARGET must be docker or vm (got $TARGET)" >&2
  exit 2
  ;;
esac
log "target=$TARGET slim=$SLIM arch=$ARCH version=$VERSION"

apt_install() { apt-get install -y --no-install-recommends "$@"; }

# ---------------------------------------------------------------- base system
base_packages() {
  log "base packages"
  # The ubuntu docker image is minimized; keep docs out but make sure tools exist.
  apt-get update
  apt_install ca-certificates curl wget gnupg lsb-release apt-transport-https \
    software-properties-common sudo bash bash-completion locales tzdata \
    systemd systemd-sysv dbus dbus-user-session udev kmod iproute2 iputils-ping \
    iptables nftables dnsutils net-tools procps psmisc less vim-tiny nano \
    openssh-server git git-lfs jq ripgrep fd-find unzip zip xz-utils zstd bzip2 \
    file tree htop rsync tmux build-essential pkg-config make cmake \
    python3 python3-pip python3-venv python3-dev pipx fuse3 \
    cron logrotate
  locale-gen en_US.UTF-8 >/dev/null 2>&1 || true
  update-locale LANG=en_US.UTF-8 >/dev/null 2>&1 || true
  ln -sf /usr/bin/fdfind /usr/local/bin/fd
}

# ---------------------------------------------------------------- user
setup_user() {
  log "user"
  # Ubuntu 24.04 images ship a default "ubuntu" user with uid 1000; replace it.
  if id ubuntu >/dev/null 2>&1 && [ "$(id -u ubuntu)" = 1000 ]; then
    userdel -r ubuntu >/dev/null 2>&1 || userdel ubuntu || true
  fi
  if ! id user >/dev/null 2>&1; then
    groupadd -g 1000 user 2>/dev/null || true
    useradd -m -u 1000 -g 1000 -s /bin/bash user
  fi
  usermod -s /bin/bash user
  passwd -d user >/dev/null 2>&1 || true
  usermod -aG sudo user
  echo "user ALL=(ALL) NOPASSWD:ALL" >/etc/sudoers.d/90-ship-user
  chmod 0440 /etc/sudoers.d/90-ship-user
  install -d -o user -g user -m 0755 /home/user/.local/bin /home/user/.config
  install -d -o user -g user -m 0700 /home/user/.ssh
  grep -q '.local/bin' /home/user/.bashrc 2>/dev/null ||
    echo 'export PATH="$HOME/.local/bin:/usr/local/go/bin:$HOME/go/bin:$PATH"' >>/home/user/.bashrc
}

# ---------------------------------------------------------------- ssh
setup_ssh() {
  log "ssh"
  install -d /etc/ssh/sshd_config.d
  cat >/etc/ssh/sshd_config.d/10-ship.conf <<'EOF'
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin prohibit-password
PubkeyAuthentication yes
UsePAM yes
X11Forwarding no
AllowAgentForwarding yes
AllowTcpForwarding yes
ClientAliveInterval 30
EOF
  # Host keys are generated per machine on first boot, never baked into the image.
  rm -f /etc/ssh/ssh_host_*
  install -d /etc/systemd/system/ssh.service.d
  cat >/etc/systemd/system/ssh.service.d/10-ship-keygen.conf <<'EOF'
[Service]
ExecStartPre=
ExecStartPre=/usr/bin/ssh-keygen -A
ExecStartPre=/usr/sbin/sshd -t
EOF
  # Run sshd as a normal service (not socket activated) so port 22 is always bound.
  systemctl disable ssh.socket >/dev/null 2>&1 || true
  systemctl enable ssh.service >/dev/null 2>&1 || true
}

# ---------------------------------------------------------------- languages
install_uv() {
  log "uv"
  if ! command -v uv >/dev/null 2>&1; then
    curl -LsSf https://astral.sh/uv/install.sh | env UV_INSTALL_DIR=/usr/local/bin UV_NO_MODIFY_PATH=1 sh
  fi
}

install_node() {
  log "node 22"
  if ! command -v node >/dev/null 2>&1 || ! node --version | grep -q '^v22\.'; then
    curl -fsSL https://deb.nodesource.com/setup_22.x | bash -
    apt_install nodejs
  fi
  npm config set --global fund false >/dev/null 2>&1 || true
  npm config set --global update-notifier false >/dev/null 2>&1 || true
}

install_bun() {
  log "bun"
  if [ ! -x /usr/local/bin/bun ]; then
    try bash -c 'curl -fsSL https://bun.sh/install | BUN_INSTALL=/usr/local/bun bash && ln -sf /usr/local/bun/bin/bun /usr/local/bin/bun && ln -sf /usr/local/bun/bin/bun /usr/local/bin/bunx'
  fi
}

install_go() {
  log "go"
  local ver
  ver="$(curl -fsSL 'https://go.dev/VERSION?m=text' | head -n1)"
  if [ -x /usr/local/go/bin/go ] && /usr/local/go/bin/go version | grep -q "$ver "; then
    return
  fi
  rm -rf /usr/local/go
  curl -fsSL "https://go.dev/dl/${ver}.linux-${ARCH}.tar.gz" | tar -C /usr/local -xz
  ln -sf /usr/local/go/bin/go /usr/local/bin/go
  ln -sf /usr/local/go/bin/gofmt /usr/local/bin/gofmt
}

# ---------------------------------------------------------------- docker engine
install_docker() {
  log "docker engine"
  install -m 0755 -d /etc/apt/keyrings
  if [ ! -f /etc/apt/keyrings/docker.asc ]; then
    curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
    chmod a+r /etc/apt/keyrings/docker.asc
  fi
  echo "deb [arch=${ARCH} signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" \
    >/etc/apt/sources.list.d/docker.list
  apt-get update
  apt_install docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
  usermod -aG docker user
  install -d /etc/docker
  if [ "$TARGET" = docker ]; then
    # Nested in a container the root filesystem is already overlayfs: overlay2 on overlay
    # fails, and fuse-overlayfs mounts but exec inside it fails with EINVAL on Docker
    # Desktop (linuxkit 6.10). vfs is slow and uses more disk, but it works everywhere and
    # keeps /var/lib/docker inside the container filesystem, so `docker commit` snapshots
    # include the inner images.
    echo '{"storage-driver":"vfs","features":{"containerd-snapshotter":false}}' >/etc/docker/daemon.json
  else
    [ -f /etc/docker/daemon.json ] || echo '{}' >/etc/docker/daemon.json
  fi
  systemctl enable docker.service containerd.service >/dev/null 2>&1 || true
}

# ---------------------------------------------------------------- coding agents
install_agents() {
  log "coding agent CLIs"
  local pkg
  # pi moved to @earendil-works; Kimi Code is the npm package (binary `kimi`).
  for pkg in @anthropic-ai/claude-code @openai/codex opencode-ai @earendil-works/pi-coding-agent @moonshot-ai/kimi-code; do
    try npm install -g --no-audit --no-fund "$pkg"
  done
  # uv tools installed system wide so every user has them on PATH.
  export UV_TOOL_DIR=/opt/uv-tools UV_TOOL_BIN_DIR=/usr/local/bin UV_PYTHON_INSTALL_DIR=/opt/uv-python
  for pkg in mistral-vibe; do
    try uv tool install --python 3.13 "$pkg"
  done
  chmod -R a+rX /opt/uv-tools /opt/uv-python 2>/dev/null || true
  # Prime Agent ships as a release tarball (binary plus bundled model and MCP catalogs).
  local parch=x64; [ "$ARCH" = arm64 ] && parch=arm64
  try bash -c "set -euo pipefail; url=\$(curl -fsSL https://api.github.com/repos/PrimeIntellect-ai/prime-agent/releases/latest \
    | jq -r '.assets[].browser_download_url | select(test(\"linux-${parch}\\\\.tar\\\\.gz\$\"))' | head -1); \
    [ -n \"\$url\" ]; rm -rf /opt/prime-agent; mkdir -p /opt/prime-agent; \
    curl -fsSL \"\$url\" | tar -xz -C /opt/prime-agent; ln -sf /opt/prime-agent/prime-agent /usr/local/bin/prime-agent"
}

# ---------------------------------------------------------------- desktop
install_browser() {
  if [ "$ARCH" = amd64 ]; then
    log "google chrome"
    if ! command -v google-chrome >/dev/null 2>&1; then
      try bash -c 'curl -fsSL -o /tmp/chrome.deb https://dl.google.com/linux/direct/google-chrome-stable_current_amd64.deb && apt-get install -y /tmp/chrome.deb; rm -f /tmp/chrome.deb'
    fi
  else
    # arm64: Ubuntu's chromium is a snap (no snapd in sandboxes). The xtradeb PPA ships a
    # real deb of chromium for noble arm64.
    log "chromium (xtradeb PPA)"
    if ! command -v chromium >/dev/null 2>&1; then
      try add-apt-repository -y ppa:xtradeb/apps
      cat >/etc/apt/preferences.d/ship-chromium <<'EOF'
Package: *
Pin: release o=LP-PPA-xtradeb-apps
Pin-Priority: 100

Package: chromium*
Pin: release o=LP-PPA-xtradeb-apps
Pin-Priority: 700
EOF
      try apt-get update
      try apt_install chromium
    fi
  fi
  # A stable name for tools that look for "chromium" or "google-chrome".
  if command -v google-chrome >/dev/null 2>&1; then
    ln -sf "$(command -v google-chrome)" /usr/local/bin/chromium
  elif command -v chromium >/dev/null 2>&1; then
    ln -sf "$(command -v chromium)" /usr/local/bin/google-chrome
  fi
}

install_desktop() {
  log "desktop stack"
  apt_install xvfb x11vnc novnc websockify xdotool x11-utils x11-xserver-utils \
    imagemagick scrot ffmpeg xfce4 xfce4-terminal openbox dbus-x11 fonts-dejavu fonts-liberation \
    fonts-noto-color-emoji fonts-noto-cjk xauth
  # xfce pulls in power and screensaver daemons that are useless headless.
  apt-get purge -y xfce4-power-manager xfce4-screensaver light-locker >/dev/null 2>&1 || true
  install_browser
  install_streamer
}

# Selkies: the low-latency desktop stream (H.264 via x264 over one WebSocket port, browser
# drawn cursor, clipboard, audio, resize). noVNC stays installed as the fallback.
SELKIES_VERSION=2.2.1
install_streamer() {
  log "selkies $SELKIES_VERSION (desktop stream)"
  try apt_install pulseaudio pulseaudio-utils
  install -d -m 0755 /etc/pulse/client.conf.d
  cat >/etc/pulse/client.conf.d/ship.conf <<'EOF'
# Desktop audio goes to the session's PulseAudio (started by desktop-session.sh), which the
# desktop stream captures.
default-server = unix:/run/ship-pulse/native
autospawn = no
EOF
  command -v selkies >/dev/null 2>&1 && return 0
  local sum
  case "$ARCH" in
  amd64) sum=4bc87969acf45951fbf6148b9d7e23717df58411e5a47d361b99b78842caaa8c ;;
  arm64) sum=dd9564100900cbbd2fe8cd7695c0a211a8c6abc32f2932c15dcfd631ac382dec ;;
  *)
    warn "no selkies package for $ARCH"
    return 0
    ;;
  esac
  local deb="/tmp/selkies-$SELKIES_VERSION-ubuntu24.04-$ARCH.deb"
  local url="https://github.com/selkies-project/selkies/releases/download/$SELKIES_VERSION/selkies-$SELKIES_VERSION-ubuntu24.04-$ARCH.deb"
  try bash -c "curl -fsSL -o '$deb' '$url' && echo '$sum  $deb' | sha256sum -c - && apt-get install -y '$deb'"
  rm -f "$deb"
}

# ---------------------------------------------------------------- ship files
install_ship_files() {
  log "ship units and files"
  install -d -m 0755 /etc/ship /usr/local/lib/ship /var/lib/ship-agent
  install -m 0755 "$SCRIPT_DIR/desktop-session.sh" /usr/local/lib/ship/desktop-session.sh
  install -m 0755 "$SCRIPT_DIR/desktop-stream.sh" /usr/local/lib/ship/desktop-stream.sh
  [ -f "$SCRIPT_DIR/sysctl-perf.conf" ] && install -m 0644 "$SCRIPT_DIR/sysctl-perf.conf" /etc/sysctl.d/90-ship-perf.conf
  local u
  for u in ship-agent ship-ssh-keygen ship-desktop ship-vnc ship-novnc ship-stream; do
    install -m 0644 "$SCRIPT_DIR/units/$u.service" "/etc/systemd/system/$u.service"
  done
  if [ -n "${SHIP_AGENT_BINARY:-}" ]; then
    install -m 0755 "$SHIP_AGENT_BINARY" /usr/local/bin/ship-agent
  fi
  systemctl enable ship-agent.service ship-ssh-keygen.service >/dev/null 2>&1 || true
  # Desktop units stay disabled; the agent starts them on demand.
  systemctl disable ship-desktop.service ship-vnc.service ship-novnc.service ship-stream.service >/dev/null 2>&1 || true
  echo "$VERSION" >/etc/ship/image-version
  echo "$TARGET" >/etc/ship/image-target
  # Machine identity is generated per machine on first boot.
  : >/etc/machine-id
  rm -f /var/lib/dbus/machine-id
}

container_tweaks() {
  [ "$TARGET" = docker ] || return 0
  log "container tweaks"
  # Units that cannot work (or only produce noise) inside a container.
  systemctl mask systemd-udevd.service systemd-udevd-control.socket systemd-udevd-kernel.socket \
    systemd-udev-trigger.service systemd-modules-load.service systemd-remount-fs.service \
    systemd-firstboot.service getty.target console-getty.service \
    sys-kernel-config.mount sys-kernel-debug.mount sys-kernel-tracing.mount \
    systemd-timesyncd.service systemd-networkd-wait-online.service \
    apt-daily.timer apt-daily-upgrade.timer motd-news.timer >/dev/null 2>&1 || true
}

cleanup() {
  log "cleanup"
  apt-get clean
  rm -rf /var/lib/apt/lists/* /tmp/* /root/.npm /root/.cache 2>/dev/null || true
  # Installers run as root can leave root-owned folders in the user's home
  # (~/.local, ~/.cache, ~/.config); the user must own everything there.
  chown -R user:user /home/user
}

base_packages
setup_user
setup_ssh
install_uv
install_node
install_go
install_docker
if [ "$SLIM" != 1 ]; then
  install_bun
  install_agents
  install_desktop
fi
install_ship_files
container_tweaks
cleanup
log "done"
