#!/bin/bash
# Starts Xvfb on :1 and a desktop session on it. Run by ship-desktop.service as `user`.
# Exits (and is restarted by systemd) when Xvfb dies.
#
# Settings come from /etc/ship/desktop.env (written by ship-agent, loaded by the unit):
#   SHIP_DESKTOP_WIDTH, SHIP_DESKTOP_HEIGHT  screen size (default 1280x800)
#   SHIP_DESKTOP_MODE    desktop (default): xfce session | browser: X with a bare window
#                        manager only; ship-agent launches Chrome in kiosk mode itself
set -u
export DISPLAY=:1
W="${SHIP_DESKTOP_WIDTH:-1280}"
H="${SHIP_DESKTOP_HEIGHT:-800}"
MODE="${SHIP_DESKTOP_MODE:-desktop}"

rm -f /tmp/.X1-lock /tmp/.X11-unix/X1 2>/dev/null || true
Xvfb :1 -screen 0 "${W}x${H}x24" -nolisten tcp -ac +extension RANDR &
XVFB_PID=$!

for _ in $(seq 1 50); do
  [ -S /tmp/.X11-unix/X1 ] && break
  sleep 0.1
done

if [ "$MODE" = browser ]; then
  if command -v openbox >/dev/null 2>&1; then openbox & fi
elif command -v startxfce4 >/dev/null 2>&1; then
  dbus-launch --exit-with-session startxfce4 &
elif command -v openbox-session >/dev/null 2>&1; then
  openbox-session &
fi

wait "$XVFB_PID"
