#!/bin/bash
# build-vm-image.sh: builds the base disk of the cloudhypervisor driver from the official
# Ubuntu 24.04 cloud image and imports it into Ship storage.
#
#   sudo images/sandbox/vm/build-vm-image.sh [options]
#
# Options:
#   --arch amd64|arm64      target architecture (default: host)
#   --name NAME             image name (default ubuntu-24.04); sandboxes use Source.Image=NAME
#   --size SIZE             disk size of the base image (default 10G)
#   --minimal               skip provision.sh: only the user, SSH and ship-agent (quick tests)
#   --slim                  run provision.sh with SHIP_SLIM=1 (no desktop, no agent CLIs)
#   --agent PATH            ship-agent binary (default bin/ship-agent-linux-<arch>)
#   --storage zfs|reflink   where to import (default zfs)
#   --dataset DS            zfs parent dataset (default tank/ship) -> DS/images/NAME@base
#   --reflink-dir DIR       reflink store (default /var/lib/ship/disks) -> DIR/images/NAME.raw
#   --out PATH              also keep the finished raw image at PATH
#   --no-import             build only (requires --out)
#   --replace               replace an existing image of the same name (the old one is
#                           renamed, so sandboxes cloned from it keep working)
#   --cache DIR             download cache (default /var/cache/ship/images)
#
# Needs: qemu-img, losetup, sgdisk or growpart, e2fsprogs, curl, and zfs for --storage zfs.
# The ship-agent binary is built with: GOOS=linux GOARCH=<arch> go build -o bin/ship-agent-linux-<arch> ./cmd/ship-agent
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SANDBOX_DIR="$(cd "$HERE/.." && pwd)" # images/sandbox (provision.sh, units/)
REPO="$(cd "$SANDBOX_DIR/../.." && pwd)"

ARCH="$(dpkg --print-architecture 2>/dev/null || uname -m)"
case "$ARCH" in x86_64) ARCH=amd64 ;; aarch64) ARCH=arm64 ;; esac
NAME=ubuntu-24.04
SIZE=10G
MINIMAL=0
SLIM=0
AGENT=""
STORAGE=zfs
DATASET=tank/ship
REFLINK_DIR=/var/lib/ship/disks
OUT=""
IMPORT=1
REPLACE=0
CACHE=/var/cache/ship/images
UBUNTU_URL_BASE="https://cloud-images.ubuntu.com/noble/current"

while [ $# -gt 0 ]; do
  case "$1" in
  --arch) ARCH="$2"; shift ;;
  --name) NAME="$2"; shift ;;
  --size) SIZE="$2"; shift ;;
  --minimal) MINIMAL=1 ;;
  --slim) SLIM=1 ;;
  --agent) AGENT="$2"; shift ;;
  --storage) STORAGE="$2"; shift ;;
  --dataset) DATASET="$2"; shift ;;
  --reflink-dir) REFLINK_DIR="$2"; shift ;;
  --out) OUT="$2"; shift ;;
  --no-import) IMPORT=0 ;;
  --replace) REPLACE=1 ;;
  --cache) CACHE="$2"; shift ;;
  -h | --help) sed -n '2,25p' "$0"; exit 0 ;;
  *) echo "unknown option $1" >&2; exit 2 ;;
  esac
  shift
done

log() { echo "==> [vm-image] $*"; }
die() { echo "ERROR: [vm-image] $*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die "run as root"
case "$ARCH" in amd64 | arm64) ;; *) die "unsupported arch $ARCH" ;; esac
[[ "$NAME" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || die "bad image name $NAME"
[ "$IMPORT" = 1 ] || [ -n "$OUT" ] || die "--no-import needs --out"
HOST_ARCH="$(dpkg --print-architecture)"
[ "$HOST_ARCH" = "$ARCH" ] || die "cross-arch builds need qemu-user-static binfmt; build on a $ARCH host"
AGENT="${AGENT:-$REPO/bin/ship-agent-linux-$ARCH}"
[ -x "$AGENT" ] || die "ship-agent binary not found at $AGENT (build it first, see header)"
for t in qemu-img losetup mount curl sha256sum e2fsck resize2fs; do
  command -v "$t" >/dev/null || die "missing $t"
done
[ "$STORAGE" != zfs ] || [ "$IMPORT" = 0 ] || command -v zfs >/dev/null || die "missing zfs"
if [ "$ARCH" = arm64 ]; then CONSOLE=ttyAMA0; else CONSOLE=ttyS0; fi

# ---------------------------------------------------------------- download
mkdir -p "$CACHE"
IMG_FILE="noble-server-cloudimg-$ARCH.img"
log "fetching $IMG_FILE"
curl -fsSL -o "$CACHE/SHA256SUMS.new" "$UBUNTU_URL_BASE/SHA256SUMS" && mv "$CACHE/SHA256SUMS.new" "$CACHE/SHA256SUMS"
want="$(grep " \*\?$IMG_FILE\$" "$CACHE/SHA256SUMS" | awk '{print $1}')"
[ -n "$want" ] || die "no checksum for $IMG_FILE"
if [ ! -f "$CACHE/$IMG_FILE" ] || [ "$(sha256sum "$CACHE/$IMG_FILE" | awk '{print $1}')" != "$want" ]; then
  curl -fL --retry 3 -o "$CACHE/$IMG_FILE.part" "$UBUNTU_URL_BASE/$IMG_FILE"
  mv "$CACHE/$IMG_FILE.part" "$CACHE/$IMG_FILE"
  [ "$(sha256sum "$CACHE/$IMG_FILE" | awk '{print $1}')" = "$want" ] || die "checksum mismatch for $IMG_FILE"
fi

# ---------------------------------------------------------------- raw image
WORK="$(mktemp -d /var/tmp/ship-vm-image.XXXXXX)"
RAW="$WORK/disk.raw"
MNT="$WORK/root"
LOOP=""
cleanup() {
  set +e
  # Stop anything still running inside the chroot (an interrupted apt, ...).
  for p in /proc/[0-9]*; do
    [ "$(readlink "$p/root" 2>/dev/null)" = "$MNT" ] && kill -9 "${p#/proc/}" 2>/dev/null
  done
  if [ -n "$MNT" ] && mountpoint -q "$MNT"; then
    for m in dev/pts dev proc sys run boot/efi boot; do
      mountpoint -q "$MNT/$m" && umount -l "$MNT/$m"
    done
    umount -l "$MNT"
  fi
  [ -n "$LOOP" ] && losetup -d "$LOOP"
  rm -rf --one-file-system "$WORK"
}
trap cleanup EXIT
trap 'exit 130' INT TERM HUP

log "converting to raw ($SIZE)"
qemu-img convert -O raw "$CACHE/$IMG_FILE" "$RAW"
qemu-img resize -f raw "$RAW" "$SIZE" >/dev/null

LOOP="$(losetup -P -f --show "$RAW")"
udevadm settle 2>/dev/null || sleep 1
# Move the backup GPT to the new end of the disk and grow partition 1 (root).
if command -v sgdisk >/dev/null; then sgdisk -e "$LOOP" >/dev/null; fi
if command -v growpart >/dev/null; then
  growpart "$LOOP" 1 >/dev/null || true
else
  die "missing growpart (cloud-guest-utils)"
fi
partx -u "$LOOP" 2>/dev/null || true
udevadm settle 2>/dev/null || sleep 1
ROOTP="${LOOP}p1"
e2fsck -pf "$ROOTP" >/dev/null || true
resize2fs "$ROOTP" >/dev/null

mkdir -p "$MNT"
mount "$ROOTP" "$MNT"
# Mount /boot (amd64 images have a separate BOOT partition) and the EFI partition.
for p in "$LOOP"p*; do
  label="$(blkid -o value -s LABEL "$p" 2>/dev/null || true)"
  case "$label" in
  BOOT) mount "$p" "$MNT/boot" ;;
  esac
done
for p in "$LOOP"p*; do
  label="$(blkid -o value -s LABEL "$p" 2>/dev/null || true)"
  case "$label" in
  UEFI) mkdir -p "$MNT/boot/efi" && mount "$p" "$MNT/boot/efi" ;;
  esac
done
for m in dev dev/pts proc sys; do
  mkdir -p "$MNT/$m"
  case "$m" in
  proc) mount -t proc proc "$MNT/proc" ;;
  sys) mount -t sysfs sys "$MNT/sys" ;;
  *) mount --bind "/$m" "$MNT/$m" ;;
  esac
done
mount -t tmpfs tmpfs "$MNT/run"
# Name resolution inside the chroot.
mkdir -p "$MNT/run/systemd/resolve"
cp -L /etc/resolv.conf "$MNT/run/systemd/resolve/stub-resolv.conf"
cp -L /etc/resolv.conf "$MNT/run/systemd/resolve/resolv.conf"

in_root() { chroot "$MNT" /usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root LANG=C.UTF-8 DEBIAN_FRONTEND=noninteractive "$@"; }

# Never start services inside the chroot.
printf '#!/bin/sh\nexit 101\n' >"$MNT/usr/sbin/policy-rc.d"
chmod +x "$MNT/usr/sbin/policy-rc.d"

STAGE="$MNT/tmp/ship-provision"
mkdir -p "$STAGE"
cp -a "$SANDBOX_DIR/provision.sh" "$SANDBOX_DIR/units" "$STAGE/" 2>/dev/null || true
for f in desktop-session.sh desktop-stream.sh sysctl-perf.conf; do
  if [ -f "$SANDBOX_DIR/$f" ]; then cp -a "$SANDBOX_DIR/$f" "$STAGE/"; fi
done
install -m 0755 "$AGENT" "$STAGE/ship-agent"

if [ "$MINIMAL" = 0 ]; then
  [ -f "$STAGE/provision.sh" ] || die "images/sandbox/provision.sh missing"
  log "running provision.sh (SHIP_IMAGE_TARGET=vm SHIP_SLIM=$SLIM)"
  in_root env SHIP_IMAGE_TARGET=vm SHIP_SLIM="$SLIM" SHIP_AGENT_BINARY=/tmp/ship-provision/ship-agent \
    bash /tmp/ship-provision/provision.sh
else
  log "minimal image: user, ssh, agent"
  in_root bash -euxc '
    if id ubuntu >/dev/null 2>&1; then userdel -r ubuntu 2>/dev/null || userdel ubuntu; fi
    getent group user >/dev/null || groupadd -g 1000 user
    id user >/dev/null 2>&1 || useradd -m -u 1000 -g 1000 -s /bin/bash -G sudo user
    passwd -d user >/dev/null
    echo "user ALL=(ALL) NOPASSWD:ALL" >/etc/sudoers.d/90-ship-user
    chmod 0440 /etc/sudoers.d/90-ship-user
    install -d -m 0700 -o user -g user /home/user/.ssh
    install -d -m 0755 /etc/ship /var/lib/ship-agent
  '
  install -m 0755 "$AGENT" "$MNT/usr/local/bin/ship-agent"
fi

log "ship VM integration"
# Agent binary and unit (provision.sh may have installed them already: same result).
install -m 0755 "$AGENT" "$MNT/usr/local/bin/ship-agent"
[ -f "$MNT/etc/systemd/system/ship-agent.service" ] || install -m 0644 "$SANDBOX_DIR/units/ship-agent.service" "$MNT/etc/systemd/system/ship-agent.service"
# Per-boot config from the host's config disk.
install -d "$MNT/usr/local/lib/ship"
install -m 0755 "$HERE/ship-config.sh" "$MNT/usr/local/lib/ship/ship-config.sh"
install -m 0644 "$HERE/ship-config.service" "$MNT/etc/systemd/system/ship-config.service"
# ship-agent must not start before its token is in place.
install -d "$MNT/etc/systemd/system/ship-agent.service.d"
cat >"$MNT/etc/systemd/system/ship-agent.service.d/10-vm.conf" <<'EOF'
[Unit]
After=ship-config.service
Wants=ship-config.service

[Service]
KillMode=process
Restart=always
EOF
# Networking: systemd-networkd with the unit from the config disk; no netplan, no DHCP
# wait, no cloud-init (it adds boot time and would try a metadata service).
in_root apt-get purge -y cloud-init >/dev/null 2>&1 || true
rm -rf "$MNT/etc/cloud" "$MNT/var/lib/cloud"
rm -f "$MNT"/etc/netplan/*.yaml
install -d "$MNT/etc/systemd/system/systemd-networkd-wait-online.service.d"
cat >"$MNT/etc/systemd/system/systemd-networkd-wait-online.service.d/10-ship.conf" <<'EOF'
[Service]
ExecStart=
ExecStart=/usr/lib/systemd/systemd-networkd-wait-online --any --timeout=15
EOF
# Kernel modules for virtio and vsock (the agent listens on vsock port 1024).
cat >"$MNT/etc/modules-load.d/ship.conf" <<'EOF'
virtio_net
virtio_blk
virtio_rng
vsock
vmw_vsock_virtio_transport
EOF
# Serial console on the hypervisor's serial port, short grub timeout.
install -d "$MNT/etc/default/grub.d"
cat >"$MNT/etc/default/grub.d/90-ship.cfg" <<EOF
GRUB_CMDLINE_LINUX_DEFAULT="console=tty1 console=$CONSOLE,115200n8 systemd.show_status=auto"
GRUB_TIMEOUT=0
GRUB_TIMEOUT_STYLE=hidden
GRUB_TERMINAL="console serial"
GRUB_SERIAL_COMMAND="serial --unit=0 --speed=115200"
EOF
in_root update-grub >/dev/null 2>&1 || log "update-grub failed (keeping the cloud image boot config)"
in_root systemctl enable systemd-networkd.service systemd-resolved.service ship-config.service ship-agent.service >/dev/null 2>&1
in_root systemctl enable ssh.service >/dev/null 2>&1 || in_root systemctl enable ssh.socket >/dev/null 2>&1 || true
ln -sf ../run/systemd/resolve/stub-resolv.conf "$MNT/etc/resolv.conf"
echo "vm" >"$MNT/etc/ship/image-target"

# Per-sandbox identity is created at first boot.
rm -f "$MNT"/etc/ssh/ssh_host_*
: >"$MNT/etc/machine-id"
rm -f "$MNT/var/lib/dbus/machine-id"
rm -f "$MNT/usr/sbin/policy-rc.d"
in_root apt-get clean >/dev/null 2>&1 || true
rm -rf "$MNT/tmp/ship-provision" "$MNT"/var/lib/apt/lists/* "$MNT"/var/log/*.log
fstrim -v "$MNT" >/dev/null 2>&1 || true

# Package scripts can leave daemons running in the chroot (and mount cgroups under
# /sys); stop them, then unmount recursively, lazily as a last resort.
for p in /proc/[0-9]*; do
  [ "$(readlink "$p/root" 2>/dev/null)" = "$MNT" ] && kill -9 "${p#/proc/}" 2>/dev/null || true
done
sleep 1
for m in dev/pts dev proc sys run boot/efi boot; do
  if mountpoint -q "$MNT/$m"; then
    umount -R "$MNT/$m" 2>/dev/null || umount -R -l "$MNT/$m"
  fi
done
sync
umount -R "$MNT" 2>/dev/null || { sleep 2; umount -R "$MNT"; }
losetup -d "$LOOP"
LOOP=""

if [ -n "$OUT" ]; then
  log "writing $OUT"
  cp --sparse=always "$RAW" "$OUT"
fi

# ---------------------------------------------------------------- import
[ "$IMPORT" = 1 ] || { log "done (not imported)"; exit 0; }
STAMP="$(date -u +%Y%m%d%H%M%S)"
if [ "$STORAGE" = zfs ]; then
  DS="$DATASET/images/$NAME"
  zfs list -H -o name "$DATASET/images" >/dev/null 2>&1 || zfs create -p -o volmode=dev "$DATASET/images"
  if zfs list -H -o name "$DS" >/dev/null 2>&1; then
    [ "$REPLACE" = 1 ] || die "$DS exists (use --replace)"
    log "renaming old $DS to $DS-old-$STAMP"
    zfs rename "$DS" "$DS-old-$STAMP"
  fi
  BYTES="$(stat -c %s "$RAW")"
  zfs create -s -V "$BYTES" -o volblocksize=16k -o volmode=dev "$DS"
  for _ in $(seq 1 100); do [ -e "/dev/zvol/$DS" ] && break; sleep 0.1; done
  log "copying into zvol $DS"
  dd if="$RAW" of="/dev/zvol/$DS" bs=4M conv=sparse,fsync status=none
  zfs snapshot "$DS@base"
  log "imported $DS@base"
else
  DST="$REFLINK_DIR/images/$NAME.raw"
  mkdir -p "$REFLINK_DIR/images"
  if [ -e "$DST" ]; then
    [ "$REPLACE" = 1 ] || die "$DST exists (use --replace)"
    mv "$DST" "$REFLINK_DIR/images/$NAME-old-$STAMP.raw"
  fi
  cp --sparse=always "$RAW" "$DST.tmp" && mv "$DST.tmp" "$DST"
  log "imported $DST"
fi
