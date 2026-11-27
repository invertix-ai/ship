"""Operation generators shared by resources and sandbox handles."""

from __future__ import annotations

import time
import uuid
from typing import Any, Dict, Iterable, List, Optional

from . import errors, models
from ._core import Req, Sleep, clean, esc

LIVE_STATES = {"ready", "idle", "running"}
STOPPED_STATES = {"archived"}


def sb_path(sandbox_id: str, *rest: Any) -> str:
    p = "/sandboxes/" + esc(sandbox_id)
    for r in rest:
        p += "/" + str(r)
    return p


def idem_key(key: Optional[str]) -> str:
    return key or str(uuid.uuid4())


def get_sandbox(sandbox_id: str):
    body = yield Req("GET", sb_path(sandbox_id))
    return models.Sandbox.from_dict(body.get("sandbox") or {})


def poll_delays(interval: float):
    """Polling delays that start short and settle at `interval`."""
    d = min(0.25, interval)
    while True:
        yield d
        d = min(interval, d * 2)


def wait_state(sandbox_id: str, want: Iterable[str], timeout: Optional[float], interval: float, what: str):
    """Poll a sandbox until its state is in `want`. Raises on error state or timeout."""
    want = set(want)
    deadline = None if timeout is None else time.monotonic() + timeout
    delays = poll_delays(interval)
    while True:
        sb = yield from get_sandbox(sandbox_id)
        if sb.state in want:
            return sb
        if sb.state == "error":
            raise errors.ShipError(f"sandbox {sandbox_id} is in state error: {sb.error or 'unknown error'}")
        if deadline is not None and time.monotonic() >= deadline:
            raise errors.WaitTimeoutError(f"sandbox {sandbox_id} not {what} after {timeout}s (state {sb.state})")
        yield Sleep(next(delays))


def wait_saved_snapshot(name: str, timeout: Optional[float], interval: float):
    deadline = None if timeout is None else time.monotonic() + timeout
    delays = poll_delays(interval)
    while True:
        body = yield Req("GET", "/saved-snapshots/" + esc(name))
        snap = models.SavedSnapshot.from_dict(body.get("snapshot") or {})
        if snap.status == "ready":
            return snap
        if snap.status == "failed":
            raise errors.ShipError(f"saved snapshot {name} failed: {snap.error or 'unknown error'}")
        if deadline is not None and time.monotonic() >= deadline:
            raise errors.WaitTimeoutError(f"saved snapshot {name} not ready after {timeout}s")
        yield Sleep(next(delays))


def wait_deletion(operation_id: str, timeout: Optional[float], interval: float):
    deadline = None if timeout is None else time.monotonic() + timeout
    delays = poll_delays(interval)
    while True:
        body = yield Req("GET", "/deletion-operations/" + esc(operation_id))
        op = models.DeletionOperation.from_dict(body.get("operation") or {})
        if op.status == "completed":
            return op
        if op.status == "blocked":
            raise errors.ShipError(f"deletion {operation_id} is blocked (stage {op.stage or 'unknown'})")
        if deadline is not None and time.monotonic() >= deadline:
            raise errors.WaitTimeoutError(f"deletion {operation_id} not completed after {timeout}s")
        yield Sleep(next(delays))


def network_body(mode=None, allow=None, inbound=None, inbound_allow=None, inbound_allow_add=None) -> Optional[Dict[str, Any]]:
    body = clean({"mode": mode, "allow": allow, "inbound": inbound, "inboundAllow": inbound_allow, "inboundAllowAdd": inbound_allow_add})
    return body or None


def ttl_fields(ttl_seconds: Any, no_auto_stop: Optional[bool]) -> Dict[str, Any]:
    """ttl_seconds=None keeps the default; pass no_auto_stop=True (or ttl_seconds=0) to never auto-stop."""
    out: Dict[str, Any] = {}
    if no_auto_stop or ttl_seconds == 0:
        out["noAutoStop"] = True
    elif ttl_seconds is not None:
        out["ttlSeconds"] = int(ttl_seconds)
    return out


def sandboxes_from(body: Dict[str, Any]) -> List[models.Sandbox]:
    many = body.get("sandboxes") or []
    if many:
        return [models.Sandbox.from_dict(x) for x in many]
    one = body.get("sandbox")
    return [models.Sandbox.from_dict(one)] if one else []
