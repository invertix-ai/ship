#!/bin/bash
# Builds ship-agent for linux and the ship-sandbox docker image.
# Usage: images/sandbox/build.sh [--slim] [--arch amd64|arm64] [--tag ship-sandbox:latest]
#        [--stub-agent]   use the drivertest stub agent instead of cmd/ship-agent
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$REPO"

ARCH="$(docker version --format '{{.Server.Arch}}' 2>/dev/null || uname -m)"
case "$ARCH" in x86_64) ARCH=amd64 ;; aarch64) ARCH=arm64 ;; esac
TAG="ship-sandbox:latest"
SLIM=0
AGENT_PKG=./cmd/ship-agent

while [ $# -gt 0 ]; do
  case "$1" in
  --slim) SLIM=1 ;;
  --arch) ARCH="$2"; shift ;;
  --tag) TAG="$2"; shift ;;
  --stub-agent) AGENT_PKG=./internal/runtime/drivertest/stubagent ;;
  *) echo "unknown flag $1" >&2; exit 2 ;;
  esac
  shift
done

mkdir -p bin
echo "==> building $AGENT_PKG for linux/$ARCH"
GOOS=linux GOARCH="$ARCH" CGO_ENABLED=0 go build -trimpath -o "bin/ship-agent-linux-$ARCH" "$AGENT_PKG"

VERSION="$(date -u +%Y%m%d)-$(git rev-parse --short HEAD 2>/dev/null || echo dev)"
echo "==> docker build $TAG (slim=$SLIM, version=$VERSION)"
DOCKER_BUILDKIT=1 docker build \
  --platform "linux/$ARCH" \
  -f images/sandbox/Dockerfile \
  --build-arg SHIP_SLIM="$SLIM" \
  --build-arg SHIP_IMAGE_VERSION="$VERSION" \
  -t "$TAG" .
