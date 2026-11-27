"""Webhook signature verification.

Ship signs each delivery with the webhook secret and sends

    Ship-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256>

where the HMAC is computed over ``"<t>." + raw_body``. During a secret rotation the header
may carry several v1 entries; any match is accepted.
"""

from __future__ import annotations

import hashlib
import hmac
import json
import time
from typing import Any, Dict, List, Optional, Tuple, Union

from .errors import ShipError

SIGNATURE_HEADER = "Ship-Signature"
DEFAULT_TOLERANCE = 300


class WebhookVerificationError(ShipError):
    """The signature header is missing, malformed, stale or does not match."""


def parse_signature_header(header: str) -> Tuple[Optional[int], List[str]]:
    ts: Optional[int] = None
    sigs: List[str] = []
    for part in (header or "").split(","):
        k, _, v = part.strip().partition("=")
        if k == "t":
            try:
                ts = int(v)
            except ValueError:
                ts = None
        elif k == "v1" and v:
            sigs.append(v.strip().lower())
    return ts, sigs


def sign(secret: str, body: Union[bytes, str], timestamp: Optional[int] = None) -> str:
    """Build a Ship-Signature header value (useful for tests)."""
    ts = int(time.time()) if timestamp is None else int(timestamp)
    raw = body.encode() if isinstance(body, str) else body
    mac = hmac.new(secret.encode(), f"{ts}.".encode() + raw, hashlib.sha256).hexdigest()
    return f"t={ts},v1={mac}"


def verify_webhook(secret: str, body: Union[bytes, str], signature_header: str, *, tolerance: int = DEFAULT_TOLERANCE,
                   now: Optional[float] = None) -> Dict[str, Any]:
    """Check a delivery and return the decoded JSON payload.

    Pass the raw request body (bytes as received, before any JSON parsing) and the value of
    the Ship-Signature header. Raises WebhookVerificationError when the signature does not
    match or the timestamp is more than `tolerance` seconds away from now.
    """
    raw = body.encode() if isinstance(body, str) else bytes(body)
    ts, sigs = parse_signature_header(signature_header)
    if ts is None or not sigs:
        raise WebhookVerificationError("malformed Ship-Signature header")
    current = time.time() if now is None else now
    if tolerance and abs(current - ts) > tolerance:
        raise WebhookVerificationError("webhook timestamp outside the tolerance window")
    expected = hmac.new(secret.encode(), f"{ts}.".encode() + raw, hashlib.sha256).hexdigest()
    if not any(hmac.compare_digest(expected, s) for s in sigs):
        raise WebhookVerificationError("webhook signature does not match")
    try:
        return json.loads(raw.decode() or "{}")
    except ValueError as e:
        raise WebhookVerificationError("webhook body is not JSON") from e
