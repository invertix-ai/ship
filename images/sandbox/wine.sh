#!/bin/bash
# wine.sh: installs Wine (WineHQ stable) and winetricks so Windows apps can run on the
# sandbox desktop. amd64 only: WineHQ publishes no arm64 builds that run x86 Windows
# binaries (that would need an x86 emulator such as box64, not supported here).
# Optional add-on, not run by provision.sh. Run as root:  bash images/sandbox/wine.sh
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive

ARCH="$(dpkg --print-architecture)"
if [ "$ARCH" != amd64 ]; then
  echo "wine.sh: skipping, WineHQ packages need amd64 (this is $ARCH)" >&2
  exit 0
fi

CODENAME="$(. /etc/os-release && echo "$VERSION_CODENAME")"
dpkg --add-architecture i386
install -d -m 0755 /etc/apt/keyrings
curl -fsSL https://dl.winehq.org/wine-builds/winehq.key -o /etc/apt/keyrings/winehq-archive.key
curl -fsSL "https://dl.winehq.org/wine-builds/ubuntu/dists/${CODENAME}/winehq-${CODENAME}.sources" \
  -o "/etc/apt/sources.list.d/winehq-${CODENAME}.sources"
apt-get update
apt-get install -y --install-recommends winehq-stable
apt-get install -y --no-install-recommends cabextract unzip p7zip-full

# winetricks from upstream (the Ubuntu package lags behind).
curl -fsSL https://raw.githubusercontent.com/Winetricks/winetricks/master/src/winetricks \
  -o /usr/local/bin/winetricks
chmod 0755 /usr/local/bin/winetricks

apt-get clean
rm -rf /var/lib/apt/lists/*
echo "wine.sh: $(wine --version) installed; run Windows apps as user on DISPLAY=:1"
