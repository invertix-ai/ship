#!/bin/bash
# Runs the low-latency desktop streamer (Selkies, H.264 over WebSocket) for display :1.
# Started by ship-stream.service as `user`, after ship-desktop.service.
#
# Selkies serves its web client and the stream WebSocket on one TCP port, bound to
# loopback only: the Ship edge proxy reaches it through ship-agent's port forward, so it
# works through plain HTTPS (no UDP, no TURN). Access is checked twice: the edge checks
# the port token, then Selkies checks its session token (?token=), which carries the role
# (controller, or viewer for view-only links). The token table is written by ship-agent
# to /etc/ship/stream-tokens.json and re-read by Selkies whenever it changes.
#
# Settings (from /etc/ship/desktop.env, written by ship-agent):
#   SHIP_STREAM_PORT       listen port (default 6100)
#   SHIP_STREAM_FPS        max frame rate (default 60)
#   SHIP_STREAM_ANCESTORS  origins allowed to embed the client in a frame (the dashboard)
#   SHIP_STREAM_AUDIO      1 = stream desktop audio (needs the session's PulseAudio)
#   SHIP_STREAM_RESIZE     1 = the browser resizes the desktop to its window (default 0)
set -u
export DISPLAY=:1
PORT="${SHIP_STREAM_PORT:-6100}"
FPS="${SHIP_STREAM_FPS:-60}"
TOKENS=/etc/ship/stream-tokens.json
SECRET=/etc/ship/stream-master-token

for _ in $(seq 1 100); do
  [ -S /tmp/.X11-unix/X1 ] && break
  sleep 0.1
done

# The master token guards Selkies' control API (POST /api/tokens). Nothing outside this
# machine needs it: ship-agent writes a random one (mode 0600, owned by user); without
# it a fresh one is made for this run.
MASTER=$(cat "$SECRET" 2>/dev/null || true)
[ -n "$MASTER" ] || MASTER=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')

AUDIO=false
if [ "${SHIP_STREAM_AUDIO:-0}" = 1 ] && [ -S /run/ship-pulse/native ]; then
  AUDIO=true
  export PULSE_SERVER=unix:/run/ship-pulse/native
fi

ARGS=(
  --port="$PORT"
  --enable-basic-auth=false
  --master-token="$MASTER"
  --tokens-file="$TOKENS"
  --mode=websockets
  --enable-dual-mode=false
  # Software x264 (no GPU in a sandbox), each frame coded in slices across the cores,
  # changed regions only. Nothing is captured while no viewer is connected.
  --encoder=h264enc
  --use-cpu=true
  --framerate="$FPS,8-$FPS"
  --rate-control-mode=crf
  --video-crf=25
  # Window sizes are taken in CSS pixels (a HiDPI laptop does not quadruple the pixels
  # to encode); the desktop stays at 96 DPI.
  --use-css-scaling=true
  --scaling-dpi=96
  # The pointer is drawn by the browser (CSS cursor), so it moves with no round trip.
  --enable-cursors=true
  --use-browser-cursors=true
  --enable-clipboard=true
  --audio-enabled="$AUDIO"
  --microphone-enabled=false
  --webcam-enabled=false
  --gamepad-enabled=false
  --printing-enabled=false
  --enable-sharing=true
  --enable-shared=true
  --enable-collab=false
  --enable-player2=false --enable-player3=false --enable-player4=false
  --ui-title="Ship desktop"
  --ui-show-logo=false
  --ui-sidebar-show-apps=false
  --ui-sidebar-show-gamepads=false
  --ui-sidebar-show-webcam=false
  --ui-sidebar-show-sharing=false
)
# By default the desktop keeps its size (stable coordinates for agents, and a hidden tab
# reporting a 0x0 window cannot shrink it) and the page scales the picture to fit.
# SHIP_STREAM_RESIZE=1 lets the browser resize the desktop to its window instead.
if [ "${SHIP_STREAM_RESIZE:-0}" = 1 ]; then
  ARGS+=(--enable-resize=true)
else
  ARGS+=(--enable-resize=false --manual-width="${SHIP_DESKTOP_WIDTH:-1920}" --manual-height="${SHIP_DESKTOP_HEIGHT:-1080}")
fi
if [ -n "${SHIP_STREAM_ANCESTORS:-}" ]; then
  ARGS+=(--frame-ancestors="'self',${SHIP_STREAM_ANCESTORS}")
fi

exec selkies "${ARGS[@]}"
