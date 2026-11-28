#!/bin/bash
# Starts Xvfb on :1 and a desktop session on it. Run by ship-desktop.service as `user`.
# Exits (and is restarted by systemd) when Xvfb dies.
#
# Settings come from /etc/ship/desktop.env (written by ship-agent, loaded by the unit):
#   SHIP_DESKTOP_WIDTH, SHIP_DESKTOP_HEIGHT  screen size (default 1280x800)
#   SHIP_DESKTOP_MODE    desktop (default): xfce session | browser: X with a bare window
#                        manager only; ship-agent launches Chrome in kiosk mode itself
# The screen is streamed by ship-stream.service (Selkies) and ship-vnc/ship-novnc (fallback).
set -u
export DISPLAY=:1
W="${SHIP_DESKTOP_WIDTH:-1280}"
H="${SHIP_DESKTOP_HEIGHT:-800}"
MODE="${SHIP_DESKTOP_MODE:-desktop}"

# With the low-latency streamer (Selkies) installed, the browser resizes the desktop to its
# window through RandR. Xvfb cannot grow past the framebuffer it starts with, so it starts
# at 4K (or the requested size if larger) and is set to WxH right away.
FB_W=$W FB_H=$H
if command -v selkies >/dev/null 2>&1; then
  FB_W=$((W > 3840 ? W : 3840))
  FB_H=$((H > 2160 ? H : 2160))
fi

rm -f /tmp/.X1-lock /tmp/.X11-unix/X1 2>/dev/null || true
Xvfb :1 -screen 0 "${FB_W}x${FB_H}x24" -nolisten tcp -ac +extension RANDR &
XVFB_PID=$!

for _ in $(seq 1 50); do
  [ -S /tmp/.X11-unix/X1 ] && break
  sleep 0.1
done
if [ "$FB_W" != "$W" ] || [ "$FB_H" != "$H" ]; then
  selkies resize "${W}x${H}" >/dev/null 2>&1 || echo "desktop-session: resize to ${W}x${H} failed" >&2
fi

# Desktop audio: a PulseAudio server with a null sink named "output" whose monitor the
# streamer captures. Clients find it through /etc/pulse/client.conf.d/ship.conf.
# /run/ship-pulse is the unit's RuntimeDirectory.
if command -v pulseaudio >/dev/null 2>&1 && [ -d /run/ship-pulse ]; then
  pulseaudio -n --daemonize=no --exit-idle-time=-1 --disable-shm=yes \
    -L "module-native-protocol-unix socket=/run/ship-pulse/native auth-anonymous=1" \
    -L "module-null-sink sink_name=output sink_properties=device.description=Ship" \
    -L "module-always-sink" >/dev/null 2>&1 &
  export PULSE_SERVER=unix:/run/ship-pulse/native
fi

if [ "$MODE" = browser ]; then
  if command -v openbox >/dev/null 2>&1; then openbox & fi
elif command -v startxfce4 >/dev/null 2>&1; then
  dbus-launch --exit-with-session startxfce4 &
elif command -v openbox-session >/dev/null 2>&1; then
  openbox-session &
fi

# Key repeat comes from the viewer's own keyboard (Selkies repeats held keys itself). X
# server auto-repeat on top of that turns a key-up that arrives late over the network into
# a burst of repeated characters, so it is off. The xfce settings daemon applies its own
# keyboard settings at login, so this runs again once it is up.
xset r off 2>/dev/null || true
(sleep 4 && xset r off; sleep 8 && xset r off) >/dev/null 2>&1 &

wait "$XVFB_PID"
