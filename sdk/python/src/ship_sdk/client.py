"""The Ship and AsyncShip clients."""

from __future__ import annotations

import os
from typing import Any, Optional, Union

import httpx

from . import errors, models, resources
from ._core import AsyncDriver, Op, Req, SyncDriver, op, query
from ._version import __version__
from .sandbox import Sandbox

DEFAULT_BASE_URL = "http://localhost:8080"


def _normalize_base(url: str) -> str:
    url = url.strip().rstrip("/")
    if not url.endswith("/api/v1"):
        url += "/api/v1"
    return url


class _ShipBase:
    """Configuration and resources shared by Ship and AsyncShip."""

    def __init__(self, api_key: Optional[str], base_url: Optional[str], *, poll_interval: float, org: Optional[str]) -> None:
        key = api_key if api_key is not None else os.environ.get("SHIP_API_KEY")
        if not key:
            raise errors.ConfigError("no API key: pass api_key=... or set SHIP_API_KEY")
        self.api_key = key
        self.base_url = _normalize_base(base_url or os.environ.get("SHIP_API_URL") or DEFAULT_BASE_URL)
        self.poll_interval = poll_interval
        self.org = org
        self.sandboxes = resources.Sandboxes(self)
        self.snapshots = resources.Snapshots(self)
        self.saved_snapshots = resources.SavedSnapshots(self)
        self.environments = resources.Environments(self)
        self.credentials = resources.Credentials(self)
        self.ai = resources.AI(self)
        self.api_keys = resources.APIKeys(self)
        self.webhooks = resources.Webhooks(self)
        self.telemetry = resources.Telemetry(self)
        self.orgs = resources.Orgs(self)
        self.data_retention = resources.DataRetentionResource(self)
        self.deletions = resources.Deletions(self)
        self._ship = self  # lets @op methods on the client itself find the driver

    def _driver_kwargs(self, max_retries: int, user_agent: Optional[str]) -> dict:
        return {
            "base_url": self.base_url,
            "api_key": self.api_key,
            "max_retries": max_retries,
            "org": self.org,
            "user_agent": user_agent or f"ship-sdk-python/{__version__}",
        }

    # Shortcuts ---------------------------------------------------------------

    def create(self, **kwargs: Any) -> Any:
        """Create a sandbox and wait until it is ready (see Sandboxes.create)."""
        return self.sandboxes.create(**kwargs)

    def get(self, sandbox_id: str) -> Any:
        return self.sandboxes.get(sandbox_id)

    def list(self, **kwargs: Any) -> Any:
        return self.sandboxes.list(**kwargs)

    def sandbox(self, sandbox_id: str, *, on_exit: Optional[str] = None) -> Sandbox:
        """A handle on an existing sandbox, without fetching it."""
        return Sandbox(self, sandbox_id, on_exit=on_exit)

    @op
    def me(self) -> Any:
        body = yield Req("GET", "/me")
        return models.MeResponse.from_dict(body)

    @op
    def limits(self) -> Any:
        body = yield Req("GET", "/limits")
        return models.LimitsResponse.from_dict(body)

    @op
    def usage(self, *, since: Optional[str] = None, until: Optional[str] = None) -> Any:
        body = yield Req("GET", "/usage", params=query(since=since, until=until))
        return models.UsageResponse.from_dict(body)

    @op
    def health(self) -> Any:
        body = yield Req("GET", "/health")
        return models.Health.from_dict(body)

    @op
    def caller_address(self) -> Any:
        body = yield Req("GET", "/caller-address")
        return models.CallerAddress.from_dict(body).address

    @op
    def request(self, method: str, path: str, *, json: Any = None, params: Any = None) -> Any:
        """Call any endpoint (path relative to /api/v1). Returns the decoded JSON body."""
        return (yield Req(method.upper(), path if path.startswith("/") else "/" + path, json=json, params=params))


class Ship(_ShipBase):
    """Synchronous Ship client.

    >>> ship = Ship()                       # SHIP_API_KEY / SHIP_API_URL from the environment
    >>> with ship.create(type="default") as sb:
    ...     print(sb.exec("uname -a").stdout)
    """

    def __init__(self, api_key: Optional[str] = None, base_url: Optional[str] = None, *, timeout: float = 60.0,
                 max_retries: int = 3, poll_interval: float = 1.0, org: Optional[str] = None,
                 http_client: Optional[httpx.Client] = None, transport: Optional[httpx.BaseTransport] = None,
                 user_agent: Optional[str] = None) -> None:
        super().__init__(api_key, base_url, poll_interval=poll_interval, org=org)
        self._owns_http = http_client is None
        self._http = http_client or httpx.Client(timeout=timeout, transport=transport)
        self._driver = SyncDriver(self._http, **self._driver_kwargs(max_retries, user_agent))

    def _run(self, gen: Op) -> Any:
        return self._driver.run(gen)

    def _iterate(self, gen: Op) -> Any:
        return self._driver.iterate(gen)

    def close(self) -> None:
        if self._owns_http:
            self._http.close()

    def __enter__(self) -> "Ship":
        return self

    def __exit__(self, *exc: Any) -> None:
        self.close()


class _AsyncOp:
    """Awaitable result of an async operation that can also be used with `async with`.

    ``sb = await ship.create()`` and ``async with ship.create() as sb:`` both work.
    """

    def __init__(self, coro: Any) -> None:
        self._coro = coro
        self._value: Any = None

    def __await__(self):  # type: ignore[no-untyped-def]
        return self._coro.__await__()

    async def __aenter__(self) -> Any:
        self._value = await self._coro
        if hasattr(self._value, "__aenter__"):
            return await self._value.__aenter__()
        return self._value

    async def __aexit__(self, *exc: Any) -> Any:
        if hasattr(self._value, "__aexit__"):
            return await self._value.__aexit__(*exc)
        return None


class AsyncShip(_ShipBase):
    """Asynchronous Ship client: the same API as Ship, with awaitables and async iterators.

    >>> ship = AsyncShip()
    >>> async with ship.create() as sb:
    ...     r = await sb.exec("echo hi")
    ...     async for ev in sb.stream("npm test"):
    ...         print(ev.data, end="")
    """

    def __init__(self, api_key: Optional[str] = None, base_url: Optional[str] = None, *, timeout: float = 60.0,
                 max_retries: int = 3, poll_interval: float = 1.0, org: Optional[str] = None,
                 http_client: Optional[httpx.AsyncClient] = None, transport: Optional[httpx.AsyncBaseTransport] = None,
                 user_agent: Optional[str] = None) -> None:
        super().__init__(api_key, base_url, poll_interval=poll_interval, org=org)
        self._owns_http = http_client is None
        self._http = http_client or httpx.AsyncClient(timeout=timeout, transport=transport)
        self._driver = AsyncDriver(self._http, **self._driver_kwargs(max_retries, user_agent))

    def _run(self, gen: Op) -> Any:
        return _AsyncOp(self._driver.run(gen))

    def _iterate(self, gen: Op) -> Any:
        return self._driver.iterate(gen)

    async def close(self) -> None:
        if self._owns_http:
            await self._http.aclose()

    async def __aenter__(self) -> "AsyncShip":
        return self

    async def __aexit__(self, *exc: Any) -> None:
        await self.close()


AnyShip = Union[Ship, AsyncShip]
