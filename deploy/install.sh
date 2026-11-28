#!/bin/bash
# install.sh: turns a fresh Ubuntu 24.04 bare-metal server into a Ship host
# (cloudhypervisor driver). Run as root. Safe to re-run; existing config is kept.
#
#   sudo ./deploy/install.sh --domain ship.example.com --zfs-device /dev/nvme1n1
#
# Options:
#   --domain D            API domain is api.D, dashboard too (required)
#   --host-domain H       parent of public port URLs <sub>-<port>.H (default sb.D)
#   --email E             ACME account email
#   --tls dns01|ondemand  wildcard cert via DNS-01 (default) or on-demand TLS per name
#   --dns-provider P      caddy-dns provider for dns01 (default cloudflare); its token is
#                         read from the environment variable named by --dns-env
#   --dns-env VAR         env var holding the DNS API token (default CF_API_TOKEN)
#   --zfs-device DEV      create pool "tank" on DEV (whole disk or partition; DESTROYS DATA)
#   --zfs-file SIZE       file-backed pool for testing (e.g. 50G, sparse)
#   --pool NAME           pool name (default tank)
#   --ipv6-prefix P       public /64 for sandboxes (e.g. 2a01:4f8:1:2::/64)
#   --shipd-url URL       download shipd from URL (tar.gz with shipd, or the binary)
#   --shipd-bin PATH      install a local shipd binary
#   --agent-bin PATH      ship-agent binary for image builds (default bin/ship-agent-linux-<arch>)
#   --build-image         also build and import the base VM image (takes a while)
#   --skip-firewall       do not install the host nftables baseline
set -euo pipefail

CH_VERSION="v55.0"
EDK2_VERSION="ch-97eeb7b09"
CADDY_VERSION="2.11.9"

DOMAIN=""
HOST_DOMAIN=""
EMAIL=""
TLS=dns01
DNS_PROVIDER=cloudflare
DNS_ENV=CF_API_TOKEN
ZFS_DEVICE=""
ZFS_FILE=""
POOL=tank
IPV6_PREFIX=""
SHIPD_URL=""
SHIPD_BIN=""
AGENT_BIN=""
BUILD_IMAGE=0
FIREWALL=1

while [ $# -gt 0 ]; do
  case "$1" in
  --domain) DOMAIN="$2"; shift ;;
  --host-domain) HOST_DOMAIN="$2"; shift ;;
  --email) EMAIL="$2"; shift ;;
  --tls) TLS="$2"; shift ;;
  --dns-provider) DNS_PROVIDER="$2"; shift ;;
  --dns-env) DNS_ENV="$2"; shift ;;
  --zfs-device) ZFS_DEVICE="$2"; shift ;;
  --zfs-file) ZFS_FILE="$2"; shift ;;
  --pool) POOL="$2"; shift ;;
  --ipv6-prefix) IPV6_PREFIX="$2"; shift ;;
  --shipd-url) SHIPD_URL="$2"; shift ;;
  --shipd-bin) SHIPD_BIN="$2"; shift ;;
  --agent-bin) AGENT_BIN="$2"; shift ;;
  --build-image) BUILD_IMAGE=1 ;;
  --skip-firewall) FIREWALL=0 ;;
  -h | --help) sed -n '2,27p' "$0"; exit 0 ;;
  *) echo "unknown option $1" >&2; exit 2 ;;
  esac
  shift
done

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/.." && pwd)"
log() { echo "==> [install] $*"; }
die() { echo "ERROR: [install] $*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die "run as root"
[ -n "$DOMAIN" ] || die "--domain is required"
HOST_DOMAIN="${HOST_DOMAIN:-sb.$DOMAIN}"
case "$TLS" in dns01 | ondemand) ;; *) die "--tls must be dns01 or ondemand" ;; esac
. /etc/os-release
[ "${VERSION_ID:-}" = "24.04" ] || log "warning: tested on Ubuntu 24.04, this is ${PRETTY_NAME:-unknown}"
ARCH="$(dpkg --print-architecture)"
case "$ARCH" in
amd64) CH_ASSET=cloud-hypervisor-static; FW=CLOUDHV.fd ;;
arm64) CH_ASSET=cloud-hypervisor-static-aarch64; FW=CLOUDHV_EFI.fd ;;
*) die "unsupported architecture $ARCH" ;;
esac
[ -e /dev/kvm ] || die "/dev/kvm missing: enable virtualization (VT-x/AMD-V) in the BIOS"

# ---------------------------------------------------------------- packages
log "packages"
export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get install -y -q --no-install-recommends \
  zfsutils-linux nftables iproute2 conntrack qemu-utils e2fsprogs cloud-guest-utils gdisk \
  curl ca-certificates jq kmod util-linux
# Docker would install its own iptables FORWARD policy (drop) and break sandbox NAT.
if command -v docker >/dev/null; then log "warning: docker is installed; its FORWARD drop policy can block sandbox traffic"; fi

# ---------------------------------------------------------------- nested KVM
log "nested virtualization"
if grep -q -w vmx /proc/cpuinfo; then MOD=kvm_intel; elif grep -q -w svm /proc/cpuinfo; then MOD=kvm_amd; else MOD=""; fi
if [ -n "$MOD" ]; then
  echo "options $MOD nested=1" >/etc/modprobe.d/ship-kvm.conf
  if [ "$(cat /sys/module/$MOD/parameters/nested 2>/dev/null)" != "Y" ] && [ "$(cat /sys/module/$MOD/parameters/nested 2>/dev/null)" != "1" ]; then
    modprobe -r "$MOD" 2>/dev/null && modprobe "$MOD" || log "reboot to enable nested=1 for $MOD"
  fi
fi
modprobe tun
modprobe vhost_vsock 2>/dev/null || true
printf 'tun\nzfs\n' >/etc/modules-load.d/ship.conf

# ---------------------------------------------------------------- cloud hypervisor + firmware
log "cloud-hypervisor $CH_VERSION and firmware $EDK2_VERSION"
install -d /opt/ship/bin /opt/ship/firmware
fetch() { curl -fL --retry 3 -o "$2.part" "$1" && mv "$2.part" "$2"; }
if ! /opt/ship/bin/cloud-hypervisor --version 2>/dev/null | grep -q "${CH_VERSION#v}"; then
  fetch "https://github.com/cloud-hypervisor/cloud-hypervisor/releases/download/$CH_VERSION/$CH_ASSET" /opt/ship/bin/cloud-hypervisor
  chmod 0755 /opt/ship/bin/cloud-hypervisor
fi
if [ ! -s "/opt/ship/firmware/$FW" ] || [ "$(cat /opt/ship/firmware/.version 2>/dev/null)" != "$EDK2_VERSION" ]; then
  fetch "https://github.com/cloud-hypervisor/edk2/releases/download/$EDK2_VERSION/$FW" "/opt/ship/firmware/$FW"
  echo "$EDK2_VERSION" >/opt/ship/firmware/.version
fi

# ---------------------------------------------------------------- zfs
log "zfs pool $POOL"
if ! zpool list -H "$POOL" >/dev/null 2>&1; then
  if zpool import "$POOL" >/dev/null 2>&1 || zpool import -d /var/lib/ship "$POOL" >/dev/null 2>&1; then
    log "imported existing pool $POOL"
  elif [ -n "$ZFS_DEVICE" ]; then
    [ -b "$ZFS_DEVICE" ] || die "$ZFS_DEVICE is not a block device"
    zpool create -f -o ashift=12 -o autotrim=on -O compression=lz4 -O atime=off "$POOL" "$ZFS_DEVICE"
  elif [ -n "$ZFS_FILE" ]; then
    install -d /var/lib/ship
    truncate -s "$ZFS_FILE" "/var/lib/ship/$POOL.img"
    zpool create -o ashift=12 -o autotrim=on -O compression=lz4 -O atime=off "$POOL" "/var/lib/ship/$POOL.img"
    # File-backed pools are not imported automatically at boot.
    cat >/etc/systemd/system/ship-zpool-import.service <<EOF
[Unit]
Description=Import the file-backed Ship zpool
DefaultDependencies=no
Before=zfs-mount.service shipd.service
After=local-fs.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c 'zpool list $POOL >/dev/null 2>&1 || zpool import -d /var/lib/ship $POOL'

[Install]
WantedBy=zfs.target
EOF
    systemctl enable ship-zpool-import.service
  else
    die "no pool $POOL: pass --zfs-device DEV or --zfs-file SIZE"
  fi
fi
for ds in "$POOL/ship" "$POOL/ship/images" "$POOL/ship/sb" "$POOL/ship/saved" "$POOL/ship/trash"; do
  zfs list -H "$ds" >/dev/null 2>&1 || zfs create -o volmode=dev "$ds"
done
zfs list -H "$POOL/ship/browse" >/dev/null 2>&1 || zfs create -o volmode=full "$POOL/ship/browse"

# ---------------------------------------------------------------- sysctls
log "sysctls"
cat >/etc/sysctl.d/90-ship.conf <<EOF
net.ipv4.ip_forward = 1
net.ipv6.conf.all.forwarding = 1
net.ipv6.conf.all.proxy_ndp = 1
# Keep the kernel's outgoing ports away from the sandbox SSH (22000+) and raw (40000-49999) DNAT ranges.
net.ipv4.ip_local_port_range = 50000 65000
net.netfilter.nf_conntrack_max = 1048576
fs.inotify.max_user_instances = 8192
vm.overcommit_memory = 0
EOF
UPLINK="$(ip -j route show default | jq -r '.[0].dev')"
[ -n "$UPLINK" ] && [ "$UPLINK" != null ] || die "cannot find the uplink interface (no default route)"
# Forwarding disables router advertisements on the uplink unless accept_ra=2.
echo "net.ipv6.conf.$UPLINK.accept_ra = 2" >>/etc/sysctl.d/90-ship.conf
sysctl -q --system

# ---------------------------------------------------------------- live captures
# Warm templates and live forks keep guest memory here. tmpfs with huge pages: copies map
# it copy-on-write, and 2 MB pages make their first touches about 30% cheaper.
log "live capture tmpfs"
mkdir -p /var/lib/ship/live
if ! grep -q " /var/lib/ship/live " /etc/fstab; then
  LIVE_GB=$(( $(awk '/MemTotal/{print $2}' /proc/meminfo) / 1024 / 1024 / 3 ))
  echo "ship-live /var/lib/ship/live tmpfs huge=always,size=${LIVE_GB}g,mode=0700 0 0" >>/etc/fstab
fi
mountpoint -q /var/lib/ship/live || mount /var/lib/ship/live

# ---------------------------------------------------------------- firewall baseline
if [ "$FIREWALL" = 1 ]; then
  log "host firewall (nftables)"
  install -m 0644 "$HERE/nftables.conf" /etc/nftables.conf
  systemctl enable nftables.service
  nft -f /etc/nftables.conf
fi

# ---------------------------------------------------------------- shipd
log "shipd"
install -d -m 0700 /etc/ship /var/lib/ship /var/lib/ship/vms
if [ -n "$SHIPD_BIN" ]; then
  install -m 0755 "$SHIPD_BIN" /usr/local/bin/shipd
elif [ -n "$SHIPD_URL" ]; then
  tmp="$(mktemp -d)"
  curl -fL --retry 3 -o "$tmp/dl" "$SHIPD_URL"
  if tar -tzf "$tmp/dl" >/dev/null 2>&1; then
    tar -xzf "$tmp/dl" -C "$tmp"
    install -m 0755 "$(find "$tmp" -type f -name shipd | head -n1)" /usr/local/bin/shipd
  else
    install -m 0755 "$tmp/dl" /usr/local/bin/shipd
  fi
  rm -rf "$tmp"
elif [ -x "$REPO/bin/shipd-linux-$ARCH" ]; then
  install -m 0755 "$REPO/bin/shipd-linux-$ARCH" /usr/local/bin/shipd
elif ! command -v shipd >/dev/null; then
  log "warning: no shipd binary given (--shipd-bin or --shipd-url); install it to /usr/local/bin/shipd"
fi
if [ ! -f /etc/ship/shipd.yaml ]; then
  sed -e "s|@DOMAIN@|$DOMAIN|g" -e "s|@HOST_DOMAIN@|$HOST_DOMAIN|g" -e "s|@POOL@|$POOL|g" \
    -e "s|@UPLINK@|$UPLINK|g" -e "s|@IPV6_PREFIX@|$IPV6_PREFIX|g" -e "s|@FIRMWARE@|/opt/ship/firmware/$FW|g" \
    "$HERE/shipd.yaml.example" >/etc/ship/shipd.yaml
  chmod 0600 /etc/ship/shipd.yaml
fi
[ -f /etc/ship/master.key ] || (umask 077 && head -c 32 /dev/urandom | base64 >/etc/ship/master.key)
install -m 0644 "$HERE/shipd.service" /etc/systemd/system/shipd.service
systemctl daemon-reload
systemctl enable shipd.service

# ---------------------------------------------------------------- caddy
log "caddy ($TLS)"
if ! command -v caddy >/dev/null || { [ "$TLS" = dns01 ] && ! caddy list-modules 2>/dev/null | grep -q "dns.providers.$DNS_PROVIDER"; }; then
  if [ "$TLS" = dns01 ]; then
    # Official build service with the DNS provider plugin compiled in.
    fetch "https://caddyserver.com/api/download?os=linux&arch=$ARCH&p=github.com/caddy-dns/$DNS_PROVIDER" /usr/local/bin/caddy
  else
    fetch "https://github.com/caddyserver/caddy/releases/download/v$CADDY_VERSION/caddy_${CADDY_VERSION}_linux_$ARCH.tar.gz" /tmp/caddy.tgz
    tar -xzf /tmp/caddy.tgz -C /usr/local/bin caddy && rm -f /tmp/caddy.tgz
  fi
  chmod 0755 /usr/local/bin/caddy
fi
id caddy >/dev/null 2>&1 || useradd --system --home /var/lib/caddy --create-home --shell /usr/sbin/nologin caddy
install -d /etc/caddy
if [ ! -f /etc/caddy/Caddyfile ]; then
  sed -e "s|@DOMAIN@|$DOMAIN|g" -e "s|@HOST_DOMAIN@|$HOST_DOMAIN|g" -e "s|@EMAIL@|${EMAIL:-admin@$DOMAIN}|g" \
    -e "s|@DNS_PROVIDER@|$DNS_PROVIDER|g" -e "s|@DNS_ENV@|$DNS_ENV|g" \
    "$HERE/Caddyfile.$TLS" >/etc/caddy/Caddyfile
fi
if [ "$TLS" = dns01 ]; then
  install -d -m 0700 /etc/systemd/system/caddy.service.d
  if [ -n "${!DNS_ENV:-}" ]; then
    printf '[Service]\nEnvironment=%s=%s\n' "$DNS_ENV" "${!DNS_ENV}" >/etc/systemd/system/caddy.service.d/dns.conf
    chmod 0600 /etc/systemd/system/caddy.service.d/dns.conf
  else
    log "warning: $DNS_ENV is not set; put it in /etc/systemd/system/caddy.service.d/dns.conf"
  fi
fi
install -m 0644 "$HERE/caddy.service" /etc/systemd/system/caddy.service
systemctl daemon-reload
systemctl enable caddy.service

# ---------------------------------------------------------------- base image
if [ "$BUILD_IMAGE" = 1 ]; then
  log "building the base VM image"
  args=(--storage zfs --dataset "$POOL/ship")
  [ -n "$AGENT_BIN" ] && args+=(--agent "$AGENT_BIN")
  "$REPO/images/sandbox/vm/build-vm-image.sh" "${args[@]}"
fi

systemctl restart caddy.service || log "caddy did not start: check journalctl -u caddy"
if command -v shipd >/dev/null; then
  systemctl restart shipd.service || log "shipd did not start: check journalctl -u shipd"
fi
log "done. API: https://api.$DOMAIN   ports: https://<sub>-<port>.$HOST_DOMAIN"
[ "$BUILD_IMAGE" = 1 ] || log "next: images/sandbox/vm/build-vm-image.sh --storage zfs --dataset $POOL/ship"
