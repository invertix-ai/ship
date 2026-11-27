#!/bin/sh
# ship-config.sh: runs on every boot of a Ship VM (ship-config.service), before
# systemd-networkd and ship-agent. It copies the per-boot data the host put on the config
# disk (ext4, label SHIPCFG, read only) into place:
#   agent-token      -> /etc/ship/agent-token
#   hostname         -> /etc/hostname, /etc/hosts
#   10-ship.network  -> /etc/systemd/network/10-ship.network (static IPv4/IPv6, DNS)
#   network.json     -> /etc/ship/network.json
#   sandbox-id       -> /etc/ship/sandbox-id
# Then it makes sure SSH host keys exist and grows the root filesystem to the disk size.
set -u
FAILED=0

log() { echo "ship-config: $*"; }

# Find the config disk by label. blkid probes the devices itself, so this does not depend
# on udev having created /dev/disk/by-label yet (this unit runs early in boot).
DEV=""
i=0
while [ $i -lt 150 ]; do
  DEV=$(blkid -L SHIPCFG 2>/dev/null || true)
  [ -z "$DEV" ] && [ -e /dev/disk/by-label/SHIPCFG ] && DEV=/dev/disk/by-label/SHIPCFG
  [ -n "$DEV" ] && break
  sleep 0.2
  i=$((i + 1))
done
if [ -z "$DEV" ]; then
  log "ERROR: no config disk (label SHIPCFG) found; keeping previous token and network"
  FAILED=1
else
  # /run is a fresh tmpfs on every boot. /tmp is not safe here: systemd-tmpfiles purges it
  # early in boot, which races with us on disks restored from a live snapshot.
  MNT=$(mktemp -d /run/ship-config.XXXXXX)
  ok=0
  for _ in 1 2 3; do
    [ -d "$MNT" ] || mkdir -p "$MNT"
    if mount -o ro,nosuid,nodev,noexec "$DEV" "$MNT"; then
      ok=1
      break
    fi
    sleep 0.5
  done
  if [ "$ok" = 1 ]; then
    install -d -m 0755 /etc/ship /etc/systemd/network
    [ -f "$MNT/agent-token" ] && install -m 0600 -o root -g root "$MNT/agent-token" /etc/ship/agent-token
    [ -f "$MNT/sandbox-id" ] && install -m 0644 "$MNT/sandbox-id" /etc/ship/sandbox-id
    [ -f "$MNT/network.json" ] && install -m 0644 "$MNT/network.json" /etc/ship/network.json
    if [ -f "$MNT/10-ship.network" ]; then
      # Drop leftovers that would also match the interface (netplan, cloud-init).
      rm -f /run/systemd/network/*netplan* /etc/netplan/*.yaml 2>/dev/null
      install -m 0644 "$MNT/10-ship.network" /etc/systemd/network/10-ship.network
    fi
    if [ -s "$MNT/hostname" ]; then
      h=$(head -n1 "$MNT/hostname" | tr -cd 'A-Za-z0-9.-' | cut -c1-63)
      if [ -n "$h" ]; then
        echo "$h" >/etc/hostname
        hostname "$h" 2>/dev/null || true
        if grep -q '^127\.0\.1\.1' /etc/hosts; then
          sed -i "s/^127\.0\.1\.1.*/127.0.1.1 $h/" /etc/hosts
        else
          echo "127.0.1.1 $h" >>/etc/hosts
        fi
      fi
    fi
    umount "$MNT"
    log "applied config disk"
  else
    log "ERROR: cannot mount config disk $DEV on $MNT; agent token and network are NOT updated"
    echo "ship-config: ERROR: config disk not applied" >/dev/console 2>/dev/null || true
    FAILED=1
  fi
  rmdir "$MNT" 2>/dev/null
fi

# SSH host keys (removed from the base image so they are not shared by every sandbox).
ssh-keygen -A >/dev/null 2>&1 || true

# Grow the root partition and filesystem when the disk was enlarged.
ROOT=$(findmnt -no SOURCE / 2>/dev/null)
if [ -n "$ROOT" ] && [ -e "$ROOT" ] && command -v growpart >/dev/null 2>&1; then
  NAME=$(basename "$(readlink -f "$ROOT")")
  PART=$(cat "/sys/class/block/$NAME/partition" 2>/dev/null)
  PARENT=$(lsblk -no PKNAME "$ROOT" 2>/dev/null | head -n1)
  if [ -n "$PART" ] && [ -n "$PARENT" ]; then
    if growpart "/dev/$PARENT" "$PART" >/dev/null 2>&1; then
      resize2fs "$ROOT" >/dev/null 2>&1 && log "grew root filesystem"
    fi
  fi
fi
exit "$FAILED"
