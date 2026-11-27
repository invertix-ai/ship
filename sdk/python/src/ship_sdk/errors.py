"""Exceptions raised by the Ship SDK."""

from __future__ import annotations

from typing import Any, Dict, Optional


class ShipError(Exception):
    """Base class of every Ship SDK error."""


class ConfigError(ShipError):
    """The client is missing configuration, such as an API key."""


class APIConnectionError(ShipError):
    """The server could not be reached."""


class WaitTimeoutError(ShipError):
    """A wait (for example wait_ready or prompt(wait=True)) ran out of time."""


class APIError(ShipError):
    """The API answered with an error.

    Attributes:
        status: HTTP status code.
        code: machine readable error code, for example ``not_found``.
        message: human readable message.
        retry_after: seconds to wait before retrying (429 and 503), if the server said.
        request_id: request id for support.
        details: extra error details.
        body: the decoded error body.
    """

    def __init__(
        self,
        status: int,
        code: str = "",
        message: str = "",
        *,
        retry_after: Optional[float] = None,
        request_id: Optional[str] = None,
        details: Optional[Dict[str, Any]] = None,
        body: Any = None,
    ) -> None:
        self.status = status
        self.code = code
        self.message = message or code or f"HTTP {status}"
        self.retry_after = retry_after
        self.request_id = request_id
        self.details = details or {}
        self.body = body
        super().__init__(f"{status} {code}: {self.message}" if code else f"{status}: {self.message}")


class BadRequestError(APIError):
    """400: the request is invalid."""


class AuthenticationError(APIError):
    """401: the API key is missing or invalid."""


class PermissionDeniedError(APIError):
    """403: the key may not do this."""


class NotFoundError(APIError):
    """404: the resource does not exist."""


class ConflictError(APIError):
    """409: the resource is in the wrong state (or a delete confirmation did not match)."""


class RateLimitError(APIError):
    """429: too many requests or starts. See retry_after."""


class ServerError(APIError):
    """5xx: the server failed."""


class UnavailableError(ServerError):
    """503: no capacity or the server is busy. See retry_after."""


class CommandError(ShipError):
    """A command exited with a non-zero code and check=True was set."""

    def __init__(self, result: Any) -> None:
        self.result = result
        code = getattr(result, "exit_code", None)
        stderr = (getattr(result, "stderr", "") or "").strip()
        msg = f"command exited with code {code}"
        if stderr:
            msg += f": {stderr[-500:]}"
        super().__init__(msg)


_BY_STATUS = {
    400: BadRequestError,
    401: AuthenticationError,
    403: PermissionDeniedError,
    404: NotFoundError,
    409: ConflictError,
    429: RateLimitError,
    503: UnavailableError,
}


def from_response(status: int, body: Any, headers: Optional[Dict[str, str]] = None) -> APIError:
    """Build the right APIError subclass from an error response."""
    headers = {k.lower(): v for k, v in (headers or {}).items()}
    code = message = ""
    request_id = None
    details: Dict[str, Any] = {}
    retry_after: Optional[float] = None
    if isinstance(body, dict):
        err = body.get("error") if isinstance(body.get("error"), dict) else {}
        code = body.get("code") or err.get("code") or ""
        message = body.get("message") or err.get("message") or ""
        request_id = body.get("requestId")
        details = err.get("details") or {}
        if body.get("retryAfterSeconds"):
            retry_after = float(body["retryAfterSeconds"])
    elif isinstance(body, str):
        message = body.strip()[:500]
    if retry_after is None and headers.get("retry-after"):
        try:
            retry_after = float(headers["retry-after"])
        except ValueError:
            pass
    request_id = request_id or headers.get("x-request-id")
    cls = _BY_STATUS.get(status) or (ServerError if status >= 500 else APIError)
    return cls(status, code, message, retry_after=retry_after, request_id=request_id, details=details, body=body)
