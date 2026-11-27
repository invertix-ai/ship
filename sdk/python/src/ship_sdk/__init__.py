"""Python SDK for Ship, the open-source agent sandbox platform.

    from ship_sdk import Ship

    ship = Ship()  # reads SHIP_API_KEY and SHIP_API_URL
    with ship.create(type="default") as sb:
        print(sb.exec("npm test").stdout)
"""

from . import models
from ._version import __version__
from .client import AsyncShip, Ship
from .errors import (
    APIConnectionError,
    APIError,
    AuthenticationError,
    BadRequestError,
    CommandError,
    ConfigError,
    ConflictError,
    NotFoundError,
    PermissionDeniedError,
    RateLimitError,
    ServerError,
    ShipError,
    UnavailableError,
    WaitTimeoutError,
)
from .sandbox import Command, CommandOutput, Files, Network, Sandbox
from .webhooks import WebhookVerificationError, verify_webhook

__all__ = [
    "Ship",
    "AsyncShip",
    "Sandbox",
    "Command",
    "CommandOutput",
    "Files",
    "Network",
    "models",
    "verify_webhook",
    "WebhookVerificationError",
    "ShipError",
    "ConfigError",
    "APIError",
    "APIConnectionError",
    "WaitTimeoutError",
    "BadRequestError",
    "AuthenticationError",
    "PermissionDeniedError",
    "NotFoundError",
    "ConflictError",
    "RateLimitError",
    "ServerError",
    "UnavailableError",
    "CommandError",
    "__version__",
]
