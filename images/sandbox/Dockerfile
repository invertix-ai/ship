# syntax=docker/dockerfile:1
# Ship sandbox image for the docker runtime driver: Ubuntu 24.04 with systemd as PID 1.
# Build from the repo root (see build.sh):
#   docker build -f images/sandbox/Dockerfile -t ship-sandbox:latest .
# Build args: SHIP_SLIM=1 skips the desktop stack and coding agent CLIs.
FROM ubuntu:24.04

ARG TARGETARCH
ARG SHIP_SLIM=0
ARG SHIP_IMAGE_VERSION=dev

ENV container=docker

COPY images/sandbox/provision.sh images/sandbox/desktop-session.sh images/sandbox/desktop-stream.sh images/sandbox/sysctl-perf.conf /tmp/ship-provision/
COPY images/sandbox/units/ /tmp/ship-provision/units/
RUN SHIP_IMAGE_TARGET=docker SHIP_SLIM=${SHIP_SLIM} SHIP_IMAGE_VERSION=${SHIP_IMAGE_VERSION} \
      bash /tmp/ship-provision/provision.sh \
    && rm -rf /tmp/ship-provision

ENV LANG=en_US.UTF-8

COPY --chmod=0755 bin/ship-agent-linux-${TARGETARCH} /usr/local/bin/ship-agent

LABEL dev.ship.kind=base dev.ship.image=ship-sandbox

EXPOSE 22 7070
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
