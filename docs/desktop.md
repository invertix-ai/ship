# Desktop streaming

Every sandbox has a graphical desktop (Xvfb `:1`, xfce, Chrome). `ship desktop <id>` (or
`POST /api/v1/sandboxes/{id}/desktop`, or "Open desktop" in the dashboard) starts it and
returns a URL that opens it in a normal browser tab. No client install is needed.

## Streams

| Stream | Port in the sandbox | What it is |
| - | - | - |
| `selkies` (default) | 6100 | [Selkies](https://github.com/selkies-project/selkies) 2.2: H.264 encoded by x264, sent over one WebSocket, decoded by the browser. 1920x1080 at up to 60 fps. The pointer is drawn by the browser, so it moves without a round trip. Keyboard, mouse, scroll, clipboard, desktop audio (Opus). The desktop keeps a fixed size (1920x1080 by default, `--width`/`--height`) and the page scales it to the window; `--resize` (`"resize": true`) makes the desktop follow the browser window instead. |
| `vnc` (fallback) | 6080 | noVNC (x11vnc + websockify). Always runs next to Selkies. |

Pick one with `ship desktop <id> --stream vnc`, `{"stream":"vnc"}` in the request body, or
`?stream=vnc`. `webrtc`, `h264`, `fast` and `low-latency` are accepted as names for
`selkies`. The answer has `stream` (what is served) and, for Selkies, `novncUrl` (the
fallback page). An image without Selkies falls back to `vnc` automatically.

Both streams go through the edge proxy on the sandbox's HTTPS URL
(`https://<sub>-<port>.<hostDomain>/`), so they work anywhere HTTPS works: no UDP, no
TURN server, no extra firewall ports.

## Access

A stream URL carries two tokens:

* `_token`: the edge port token, as for any hosted port (left out with `--public`).
* `token`: the Selkies session token. It sets the role: the control token drives the
  keyboard and mouse; the view-only token (`--view-only`, `viewOnly: true`) only watches,
  and Selkies refuses its input on the server. Both are derived from the host key and
  the sandbox id, so they stay the same for the life of the sandbox. A view-only link is
  safe to share with someone who should only watch.

## Tuning and cost

Selkies runs with software x264 (sandboxes have no GPU), CRF 25, threaded encoding, and
codes changed regions only, with a sharper paint-over once the screen is still. With no
viewer connected it captures nothing. With `--resize` the browser sends its window size in
CSS pixels (`--use-css-scaling`), so a HiDPI laptop does not multiply the pixels to encode.
The fixed size is the default because agents rely on stable screen coordinates and
because a hidden tab or collapsed frame reports a 0x0 window, which would otherwise
shrink everyone's desktop to 1024x768. X key auto-repeat is off in the session: Selkies
repeats held keys itself, so a key-up delayed by the network cannot turn into a burst.

Measured on a default sandbox (4 vCPU, nested VM on an EC2 host in us-west-2), headless
client on a laptop about 30 ms away, desktop at 1920x1080:

| Scene | Frames received | Bandwidth | Selkies CPU | Whole sandbox busy |
| - | - | - | - | - |
| full-screen Chrome canvas animation | 60.0 fps | 5.7 Mbit/s | 42% of one core | about 21% of 4 vCPU |
| Chrome scrolling a Wikipedia article | 60.0 fps | 3.7 Mbit/s | 37% of one core | about 21% of 4 vCPU |
| still desktop, viewer connected | 60 fps (empty frames) | 0.04 Mbit/s | 27% of one core | about 8% of 4 vCPU |

Frames go out as soon as they are encoded (no buffering beyond the WebSocket), so input
latency is the network round trip plus a frame or two. A browser-side measurement of
input latency (Selkies' stats panel in a visible tab) is still to be taken.

The settings live in `images/sandbox/desktop-stream.sh`.

## WebRTC

Selkies can also stream over WebRTC (`--mode=webrtc`), which needs UDP or a TURN relay.
Ship uses the WebSocket transport because it rides the existing HTTPS edge with no extra
moving parts, and over a TCP path it performs like WebRTC over TURN/TCP. To try WebRTC,
run a TURN server (for example coturn) on the host (the EC2 security group already allows
UDP 3478 and 49152-65535) and pass `--mode=webrtc --turn-host ... --turn-shared-secret ...`
in `desktop-stream.sh`.
