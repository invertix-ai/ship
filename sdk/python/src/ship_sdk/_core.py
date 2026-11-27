"""Transport core shared by the sync and async clients.

Every API operation is written once, as a generator that yields instructions (send a
request, sleep, open an NDJSON stream, read a line, emit an item) and receives their
results. The sync client runs those generators with blocking httpx calls, the async client
with awaits. This keeps a single implementation of all the waiting, polling and paging logic.
"""

from __future__ import annotations

import functools
import json
import random
import time
from dataclasses import dataclass, field
from typing import Any, AsyncIterator, Callable, Dict, Generator, Iterator, List, Optional, Tuple, Union
from urllib.parse import quote

import httpx

from . import errors

Params = Union[Dict[str, Any], List[Tuple[str, Any]], None]

IDEMPOTENT_METHODS = {"GET", "HEAD", "PUT", "DELETE", "OPTIONS"}
RETRY_STATUSES = {429, 503}


@dataclass
class Req:
    method: str
    path: str  # relative to the API base, or an absolute URL when absolute=True
    params: Params = None
    json: Any = None
    content: Optional[bytes] = None
    headers: Dict[str, str] = field(default_factory=dict)
    retry: Optional[bool] = None  # None: retry only idempotent methods
    raw: bool = False  # return the body bytes instead of decoded JSON
    accept: Optional[str] = None
    timeout: Optional[float] = None
    absolute: bool = False  # signed URLs: no auth header, path is a full URL


@dataclass
class Sleep:
    seconds: float


@dataclass
class OpenStream:
    req: Req


@dataclass
class ReadLine:
    stream: Any  # handle returned by OpenStream


@dataclass
class CloseStream:
    stream: Any


@dataclass
class Emit:
    value: Any


Op = Generator[Any, Any, Any]


def esc(segment: Any) -> str:
    return quote(str(segment), safe="")


def clean(d: Dict[str, Any]) -> Dict[str, Any]:
    """Drop None values (so the server applies its defaults)."""
    return {k: v for k, v in d.items() if v is not None}


def query(**kw: Any) -> List[Tuple[str, Any]]:
    out: List[Tuple[str, Any]] = []
    for k, v in kw.items():
        if v is None or v is False:  # unset: let the server default apply
            continue
        if isinstance(v, bool):
            out.append((k, "true" if v else "false"))
        elif isinstance(v, (list, tuple)):
            out.extend((k, str(x)) for x in v)
        else:
            out.append((k, str(v)))
    return out


def op(fn: Callable[..., Op]) -> Callable[..., Any]:
    """Run a generator method through the owning client (sync value or async awaitable)."""

    @functools.wraps(fn)
    def wrapper(self: Any, *args: Any, **kwargs: Any) -> Any:
        return self._ship._run(fn(self, *args, **kwargs))

    return wrapper


def stream_op(fn: Callable[..., Op]) -> Callable[..., Any]:
    """Like op, for generators that Emit items: returns an iterator or async iterator."""

    @functools.wraps(fn)
    def wrapper(self: Any, *args: Any, **kwargs: Any) -> Any:
        return self._ship._iterate(fn(self, *args, **kwargs))

    return wrapper


def backoff(attempt: int, retry_after: Optional[float]) -> float:
    """Delay before retry number `attempt` (0 based): Retry-After if given, else exponential, with jitter."""
    if retry_after is not None and retry_after >= 0:
        return min(retry_after, 60.0) + random.uniform(0, 0.25)
    base = min(8.0, 0.5 * (2 ** attempt))
    return random.uniform(base / 2, base)


def in_progress(resp: httpx.Response) -> bool:
    try:
        body = resp.json()
    except ValueError:
        return False
    return isinstance(body, dict) and (body.get("code") or (body.get("error") or {}).get("code")) == "idempotency_in_progress"


def decode(resp: httpx.Response, raw: bool) -> Any:
    if resp.status_code >= 400:
        try:
            body: Any = resp.json()
        except ValueError:
            body = resp.text
        raise errors.from_response(resp.status_code, body, dict(resp.headers))
    if raw:
        return resp.content
    if not resp.content:
        return {}
    try:
        body = resp.json()
    except ValueError as e:
        raise errors.APIError(resp.status_code, "invalid_json", f"response is not JSON: {resp.text[:200]}") from e
    if isinstance(body, dict) and body.get("ok") is False:
        raise errors.from_response(resp.status_code if resp.status_code >= 400 else 500, body, dict(resp.headers))
    return body


def parse_line(line: str) -> Optional[Dict[str, Any]]:
    line = line.strip()
    if not line:
        return None
    try:
        v = json.loads(line)
    except ValueError:
        return {"type": "error", "error": "invalid_json", "message": line[:200]}
    return v if isinstance(v, dict) else {"type": "data", "data": v}


class _Transport:
    """Request building and retry policy shared by both drivers."""

    def __init__(self, base_url: str, api_key: Optional[str], *, max_retries: int, org: Optional[str], user_agent: str) -> None:
        self.base_url = base_url
        self.api_key = api_key
        self.max_retries = max_retries
        self.org = org
        self.user_agent = user_agent

    def build(self, http: Any, r: Req) -> httpx.Request:
        headers = {"User-Agent": self.user_agent, "Accept": r.accept or "application/json"}
        if not r.absolute:
            if self.api_key:
                headers["Authorization"] = f"Bearer {self.api_key}"
            if self.org:
                headers["X-Ship-Org"] = self.org
        headers.update(r.headers)
        url = r.path if r.absolute else self.base_url + r.path
        kwargs: Dict[str, Any] = {"params": r.params, "headers": headers}
        if r.json is not None:
            kwargs["json"] = r.json
        elif r.content is not None:
            kwargs["content"] = r.content
        if r.timeout is not None:
            kwargs["timeout"] = r.timeout
        return http.build_request(r.method, url, **kwargs)

    def retryable(self, r: Req) -> bool:
        if r.retry is not None:
            return r.retry
        return r.method.upper() in IDEMPOTENT_METHODS


class SyncDriver(_Transport):
    def __init__(self, http: httpx.Client, **kw: Any) -> None:
        super().__init__(**kw)
        self.http = http

    def request(self, r: Req, stream: bool = False) -> httpx.Response:
        can_retry = self.retryable(r)
        attempt = 0
        while True:
            try:
                resp = self.http.send(self.build(self.http, r), stream=stream)
            except httpx.TransportError as e:
                if can_retry and attempt < self.max_retries and not isinstance(e, httpx.ReadTimeout):
                    time.sleep(backoff(attempt, None))
                    attempt += 1
                    continue
                raise errors.APIConnectionError(str(e) or type(e).__name__) from e
            if resp.status_code == 409 and "Idempotency-Key" in r.headers and attempt < self.max_retries:
                resp.read()
                if in_progress(resp):  # the first attempt with this key is still running
                    time.sleep(backoff(attempt, None))
                    attempt += 1
                    continue
            if resp.status_code in RETRY_STATUSES and can_retry and attempt < self.max_retries:
                ra = resp.headers.get("retry-after")
                if stream:
                    resp.close()
                time.sleep(backoff(attempt, float(ra) if ra and ra.replace(".", "", 1).isdigit() else None))
                attempt += 1
                continue
            return resp

    def _exec(self, instr: Any, streams: List[Any]) -> Any:
        if isinstance(instr, Req):
            return decode(self.request(instr), instr.raw)
        if isinstance(instr, Sleep):
            time.sleep(instr.seconds)
            return None
        if isinstance(instr, OpenStream):
            resp = self.request(instr.req, stream=True)
            if resp.status_code >= 400:
                resp.read()
                decode(resp, False)
            handle = _SyncStream(resp)
            streams.append(handle)
            return handle
        if isinstance(instr, ReadLine):
            return instr.stream.next()
        if isinstance(instr, CloseStream):
            instr.stream.close()
            return None
        raise TypeError(f"unknown instruction {instr!r}")

    def run(self, gen: Op) -> Any:
        streams: List[Any] = []
        try:
            instr = next(gen)
            while True:
                if isinstance(instr, Emit):
                    raise TypeError("Emit used outside a stream operation")
                try:
                    res = self._exec(instr, streams)
                except Exception as e:  # hand API errors to the generator so it can react
                    instr = gen.throw(e)
                    continue
                instr = gen.send(res)
        except StopIteration as stop:
            return stop.value
        finally:
            gen.close()
            for s in streams:
                s.close()

    def iterate(self, gen: Op) -> Iterator[Any]:
        streams: List[Any] = []
        try:
            instr = next(gen)
            while True:
                if isinstance(instr, Emit):
                    yield instr.value
                    instr = gen.send(None)
                    continue
                try:
                    res = self._exec(instr, streams)
                except Exception as e:
                    instr = gen.throw(e)
                    continue
                instr = gen.send(res)
        except StopIteration:
            return
        finally:
            gen.close()
            for s in streams:
                s.close()


class _SyncStream:
    def __init__(self, resp: httpx.Response) -> None:
        self.resp = resp
        self.lines = resp.iter_lines()

    def next(self) -> Optional[Dict[str, Any]]:
        for line in self.lines:
            v = parse_line(line)
            if v is not None:
                return v
        return None

    def close(self) -> None:
        self.resp.close()


class AsyncDriver(_Transport):
    def __init__(self, http: httpx.AsyncClient, **kw: Any) -> None:
        super().__init__(**kw)
        self.http = http

    async def request(self, r: Req, stream: bool = False) -> httpx.Response:
        import asyncio

        can_retry = self.retryable(r)
        attempt = 0
        while True:
            try:
                resp = await self.http.send(self.build(self.http, r), stream=stream)
            except httpx.TransportError as e:
                if can_retry and attempt < self.max_retries and not isinstance(e, httpx.ReadTimeout):
                    await asyncio.sleep(backoff(attempt, None))
                    attempt += 1
                    continue
                raise errors.APIConnectionError(str(e) or type(e).__name__) from e
            if resp.status_code == 409 and "Idempotency-Key" in r.headers and attempt < self.max_retries:
                await resp.aread()
                if in_progress(resp):
                    await asyncio.sleep(backoff(attempt, None))
                    attempt += 1
                    continue
            if resp.status_code in RETRY_STATUSES and can_retry and attempt < self.max_retries:
                ra = resp.headers.get("retry-after")
                if stream:
                    await resp.aclose()
                await asyncio.sleep(backoff(attempt, float(ra) if ra and ra.replace(".", "", 1).isdigit() else None))
                attempt += 1
                continue
            return resp

    async def _exec(self, instr: Any, streams: List[Any]) -> Any:
        import asyncio

        if isinstance(instr, Req):
            resp = await self.request(instr)
            return decode(resp, instr.raw)
        if isinstance(instr, Sleep):
            await asyncio.sleep(instr.seconds)
            return None
        if isinstance(instr, OpenStream):
            resp = await self.request(instr.req, stream=True)
            if resp.status_code >= 400:
                await resp.aread()
                decode(resp, False)
            handle = _AsyncStream(resp)
            streams.append(handle)
            return handle
        if isinstance(instr, ReadLine):
            return await instr.stream.next()
        if isinstance(instr, CloseStream):
            await instr.stream.close()
            return None
        raise TypeError(f"unknown instruction {instr!r}")

    async def run(self, gen: Op) -> Any:
        streams: List[Any] = []
        try:
            instr = next(gen)
            while True:
                if isinstance(instr, Emit):
                    raise TypeError("Emit used outside a stream operation")
                try:
                    res = await self._exec(instr, streams)
                except Exception as e:
                    instr = gen.throw(e)
                    continue
                instr = gen.send(res)
        except StopIteration as stop:
            return stop.value
        finally:
            gen.close()
            for s in streams:
                await s.close()

    async def iterate(self, gen: Op) -> AsyncIterator[Any]:
        streams: List[Any] = []
        try:
            instr = next(gen)
            while True:
                if isinstance(instr, Emit):
                    yield instr.value
                    instr = gen.send(None)
                    continue
                try:
                    res = await self._exec(instr, streams)
                except Exception as e:
                    instr = gen.throw(e)
                    continue
                instr = gen.send(res)
        except StopIteration:
            return
        finally:
            gen.close()
            for s in streams:
                await s.close()


class _AsyncStream:
    def __init__(self, resp: httpx.Response) -> None:
        self.resp = resp
        self.lines = resp.aiter_lines()

    async def next(self) -> Optional[Dict[str, Any]]:
        async for line in self.lines:
            v = parse_line(line)
            if v is not None:
                return v
        return None

    async def close(self) -> None:
        await self.resp.aclose()
