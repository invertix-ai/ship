#!/usr/bin/env bash
# update-agent.sh: put a new ship-agent into the imported VM image without rebuilding it.
#
#   sudo images/sandbox/vm/update-agent.sh bin/ship-agent-linux-amd64 [dataset] [image]
#
# zfs only. Clones DATASET/images/IMAGE@base, replaces /usr/local/bin/ship-agent on its
# root filesystem, snapshots the clone as the new @base and renames the previous image to
# IMAGE-old-<stamp> (existing sandboxes keep using it). New sandboxes get the new agent.
set -euo pipefail

AGENT=${1:?usage: update-agent.sh <ship-agent binary> [dataset] [image]}
DATASET=${2:-tank/ship}
NAME=${3:-ubuntu-24.04}
[ -x "$AGENT" ] || { echo "not executable: $AGENT" >&2; exit 1; }
[ "$(id -u)" = 0 ] || { echo "run as root" >&2; exit 1; }

DS="$DATASET/images/$NAME"
STAMP=$(date +%Y%m%d%H%M%S)
NEW="$DS-new-$STAMP"
LOOP="" MNT=""

cleanup() {
  [ -n "$MNT" ] && { mountpoint -q "$MNT" && umount "$MNT"; rmdir "$MNT"; } 2>/dev/null || true
  [ -n "$LOOP" ] && losetup -d "$LOOP" 2>/dev/null || true
}
trap cleanup EXIT

zfs clone -o volmode=dev "$DS@base" "$NEW"
udevadm settle
LOOP=$(losetup -fP --show "/dev/zvol/$NEW")
udevadm settle

ROOT=""
for p in "$LOOP"p*; do
  if [ "$(blkid -o value -s TYPE "$p" 2>/dev/null)" = ext4 ] && [ "$(blkid -o value -s LABEL "$p" 2>/dev/null)" != SHIPCFG ]; then
    ROOT=$p
    [ "$(blkid -o value -s LABEL "$p")" = cloudimg-rootfs ] && break
  fi
done
[ -n "$ROOT" ] || { echo "no ext4 root partition in $NEW" >&2; zfs destroy "$NEW"; exit 1; }

MNT=$(mktemp -d)
mount "$ROOT" "$MNT"
install -m 0755 "$AGENT" "$MNT/usr/local/bin/ship-agent"
# Guest tuning shipped next to this script (BBR, socket buffers, inotify limits).
SYSCTL="$(cd "$(dirname "$0")/.." && pwd)/sysctl-perf.conf"
[ -f "$SYSCTL" ] && install -m 0644 "$SYSCTL" "$MNT/etc/sysctl.d/90-ship-perf.conf"
sync
umount "$MNT"
rmdir "$MNT"; MNT=""
losetup -d "$LOOP"; LOOP=""

zfs snapshot "$NEW@base"
zfs rename "$DS" "$DS-old-$STAMP"
zfs rename "$NEW" "$DS"
echo "updated $DS@base (previous image: $DS-old-$STAMP)"
