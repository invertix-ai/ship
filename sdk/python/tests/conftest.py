"""A tiny fake Ship API on httpx.MockTransport."""

from __future__ import annotations

import json
import re
from typing import Any, Callable, Dict, List, Optional, Tuple

import httpx
import pytest

import ship_sdk._core as core
from ship_sdk import AsyncShip, Ship

Handler = Callable[[httpx.Request, Dict[str, str]], Any]


def sandbox_json(id: str = "sb_1", state: str = "ready", **extra: Any) -> Dict[str, Any]:
    d = {
        "id": id, "name": "test", "state": state, "labels": {}, "type": "default", "vcpu": 2, "memoryGB": 4,
        "createdAt": "2026-11-27T10:00:00.123456789Z", "updatedAt": "2026-11-27T10:00:00Z",
        "network": {"mode": "open", "allow": [], "status": "none"}, "cost": {"since": "2026-11-27T10:00:00Z", "seconds": 1, "dollars": 0.01},
    }
    d.update(extra)
    return d


def ndjson(*events: Dict[str, Any]) -> bytes:
    return b"".join(json.dumps(e).encode() + b"\n" for e in events)


class FakeAPI:
    def __init__(self) -> None:
        self.routes: List[Tuple[str, re.Pattern, Handler]] = []
        self.requests: List[httpx.Request] = []

    def on(self, method: str, path: str, handler: Any) -> "FakeAPI":
        """Register a handler. `path` is relative to /api/v1 and may contain {name} parts.

        handler may be a callable(request, params) returning a dict, an httpx.Response, or a list
        of those consumed one per call (the last one repeats).
        """
        rx = re.compile("^/api/v1" + re.sub(r"\{(\w+)\}", r"(?P<\1>[^/]+)", path) + "$")
        if isinstance(handler, list):
            queue = list(handler)

            def from_queue(req: httpx.Request, params: Dict[str, str]) -> Any:
                item = queue.pop(0) if len(queue) > 1 else queue[0]
                return item(req, params) if callable(item) else item

            self.routes.insert(0, (method, rx, from_queue))
        elif callable(handler):
            self.routes.insert(0, (method, rx, handler))
        else:
            self.routes.insert(0, (method, rx, lambda req, params: handler))
        return self

    def __call__(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        for method, rx, handler in self.routes:
            m = rx.match(request.url.path)
            if method == request.method and m:
                out = handler(request, m.groupdict())
                if isinstance(out, httpx.Response):
                    return out
                return httpx.Response(200, json=out)
        return httpx.Response(404, json={"ok": False, "type": "error", "status": 404, "code": "not_found",
                                         "message": f"no route {request.method} {request.url.path}"})

    def calls(self, method: str, path: str) -> List[httpx.Request]:
        return [r for r in self.requests if r.method == method and r.url.path == "/api/v1" + path]


def body(req: httpx.Request) -> Any:
    return json.loads(req.content or b"{}")


@pytest.fixture(autouse=True)
def no_backoff(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setattr(core, "backoff", lambda attempt, retry_after: 0.0)


@pytest.fixture
def api() -> FakeAPI:
    return FakeAPI()


@pytest.fixture
def ship(api: FakeAPI) -> Ship:
    return Ship(api_key="ship_test", base_url="http://ship.test", transport=httpx.MockTransport(api), poll_interval=0.001)


@pytest.fixture
def aship(api: FakeAPI) -> AsyncShip:
    return AsyncShip(api_key="ship_test", base_url="http://ship.test", transport=httpx.MockTransport(api), poll_interval=0.001)
