from __future__ import annotations

import asyncio
import base64
import json
from datetime import timezone

import httpx
import pytest

from conftest import FakeAPI, body, ndjson, sandbox_json
from ship_sdk import (
    AsyncShip,
    CommandError,
    ConfigError,
    NotFoundError,
    RateLimitError,
    Ship,
    WaitTimeoutError,
    models,
)


def test_config_from_env(monkeypatch):
    monkeypatch.setenv("SHIP_API_KEY", "ship_env")
    monkeypatch.setenv("SHIP_API_URL", "https://ship.example.com/")
    s = Ship()
    assert s.api_key == "ship_env"
    assert s.base_url == "https://ship.example.com/api/v1"


def test_missing_key(monkeypatch):
    monkeypatch.delenv("SHIP_API_KEY", raising=False)
    with pytest.raises(ConfigError):
        Ship()


def test_create_waits_and_sends_idempotency_key(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes", {"ok": True, "type": "sandbox.created", "sandbox": sandbox_json(state="provisioning")})
    api.on("GET", "/sandboxes/{id}", [
        {"ok": True, "type": "sandbox.info", "sandbox": sandbox_json(state="provisioning")},
        {"ok": True, "type": "sandbox.info", "sandbox": sandbox_json(state="ready")},
    ])
    sb = ship.create(type="small", labels={"a": "b"}, ttl_seconds=600, from_="my-stack", network="deny")
    assert sb.id == "sb_1" and sb.state == "ready"
    req = api.calls("POST", "/sandboxes")[0]
    assert req.headers["Idempotency-Key"]
    assert req.headers["Authorization"] == "Bearer ship_test"
    assert body(req) == {"type": "small", "labels": {"a": "b"}, "ttlSeconds": 600, "from": "my-stack", "network": {"mode": "deny"}}
    assert len(api.calls("GET", "/sandboxes/sb_1")) == 2
    # snake_case attributes and nanosecond timestamps
    assert sb.memory_gb == 4
    assert sb.created_at.tzinfo == timezone.utc and sb.created_at.microsecond == 123456
    assert sb.data["memoryGB"] == 4


def test_create_no_auto_stop_and_error_state(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes", {"ok": True, "sandbox": sandbox_json(state="provisioning")})
    api.on("GET", "/sandboxes/{id}", {"ok": True, "sandbox": sandbox_json(state="error", error="disk full")})
    with pytest.raises(Exception, match="disk full"):
        ship.create(no_auto_stop=True)
    assert body(api.calls("POST", "/sandboxes")[0]) == {"noAutoStop": True}


def test_create_is_retried_with_same_key(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes", [
        httpx.Response(503, json={"ok": False, "type": "error", "code": "no_capacity", "message": "busy"}, headers={"Retry-After": "0"}),
        {"ok": True, "sandbox": sandbox_json()},
    ])
    sb = ship.create(idempotency_key="k1")
    assert sb.id == "sb_1"
    keys = [r.headers["Idempotency-Key"] for r in api.calls("POST", "/sandboxes")]
    assert keys == ["k1", "k1"]


def test_get_retries_429_then_raises(ship: Ship, api: FakeAPI):
    api.on("GET", "/sandboxes/{id}", httpx.Response(429, json={"ok": False, "type": "error", "status": 429, "code": "rate_limited",
                                                               "message": "slow down", "retryAfterSeconds": 7}))
    with pytest.raises(RateLimitError) as ei:
        ship.get("sb_1")
    assert ei.value.retry_after == 7 and ei.value.code == "rate_limited" and ei.value.status == 429
    assert len(api.calls("GET", "/sandboxes/sb_1")) == 4  # 1 + 3 retries


def test_exec_post_is_not_retried(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes/{id}/commands", httpx.Response(503, json={"ok": False, "code": "busy"}))
    with pytest.raises(Exception):
        ship.sandbox("sb_1").exec("true")
    assert len(api.calls("POST", "/sandboxes/sb_1/commands")) == 1


def test_not_found(ship: Ship, api: FakeAPI):
    with pytest.raises(NotFoundError) as ei:
        ship.get("nope")
    assert ei.value.code == "not_found"


def test_exec_and_check(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes/{id}/commands", lambda req, p: {
        "ok": True, "type": "command.result", "success": body(req)["command"] == "ok", "exitCode": 0 if body(req)["command"] == "ok" else 2,
        "stdout": "hi\n", "stderr": "boom", "commandId": "cmd_1", "startedAt": "2026-11-27T10:00:00Z"})
    sb = ship.sandbox("sb_1")
    r = sb.exec("ok", cwd="/tmp", env={"A": "1"}, timeout=5)
    assert r.exit_code == 0 and r.stdout == "hi\n"
    assert body(api.requests[-1]) == {"command": "ok", "cwd": "/tmp", "env": {"A": "1"}, "timeoutSeconds": 5}
    with pytest.raises(CommandError, match="code 2: boom"):
        sb.exec("bad", check=True)


def test_stream(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes/{id}/commands", httpx.Response(200, content=ndjson(
        {"type": "stdout", "data": "a"}, {"type": "heartbeat"}, {"type": "stderr", "data": "b"}, {"type": "exit", "exitCode": 3}),
        headers={"Content-Type": "application/x-ndjson"}))
    events = list(ship.sandbox("sb_1").stream("make"))
    assert [e.type for e in events] == ["stdout", "heartbeat", "stderr", "exit"]
    assert events[-1].exit_code == 3
    req = api.requests[-1]
    assert body(req)["stream"] is True and req.headers["Accept"] == "application/x-ndjson"


def test_run_command_reconnects(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes/{id}/commands", {"ok": True, "type": "command.started", "processId": 7, "commandId": "cmd_7"})
    api.on("GET", "/sandboxes/{id}/commands/{pid}/stream", [
        httpx.Response(200, content=ndjson({"type": "attached", "processId": 7}, {"type": "stdout", "data": "one\n", "nextOffset": 4})),
        httpx.Response(200, content=ndjson({"type": "stdout", "data": "two\n", "nextOffset": 8}, {"type": "exit", "exitCode": 0})),
    ])
    api.on("GET", "/sandboxes/{id}/commands/{pid}", {"ok": True, "status": "running", "running": True, "processId": 7})
    seen = []
    out = ship.sandbox("sb_1").run_command("long", on_stdout=seen.append)
    assert out.exit_code == 0 and out.stdout == "one\ntwo\n" and out.success
    assert seen == ["one\n", "two\n"]
    streams = api.calls("GET", "/sandboxes/sb_1/commands/7/stream")
    assert streams[1].url.params["stdoutOffset"] == "4"
    assert body(api.calls("POST", "/sandboxes/sb_1/commands")[0])["detached"] is True


def test_run_command_exit_seen_by_status(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes/{id}/commands", {"ok": True, "processId": 9, "commandId": "c9"})
    api.on("GET", "/sandboxes/{id}/commands/{pid}/stream", httpx.Response(200, content=ndjson({"type": "stdout", "data": "x"})))
    api.on("GET", "/sandboxes/{id}/commands/{pid}", {"ok": True, "status": "exited", "running": False, "exitCode": 1, "stdout": "y"})
    out = ship.sandbox("sb_1").run_command("c")
    assert out.exit_code == 1 and out.stdout == "xy"


def test_files(ship: Ship, api: FakeAPI, tmp_path):
    store = {}

    def write(req, p):
        b = body(req)
        store[b["path"]] = base64.b64decode(b["content"]) if b.get("encoding") == "base64" else b["content"].encode()
        return {"ok": True, "type": "file.written", "path": b["path"], "size": len(store[b["path"]])}

    def read(req, p):
        path = req.url.params["path"]
        if path not in store:
            return httpx.Response(404, json={"ok": False, "code": "not_found"})
        if req.url.params.get("encoding") == "base64":
            return {"ok": True, "path": path, "encoding": "base64", "content": base64.b64encode(store[path]).decode()}
        return {"ok": True, "path": path, "encoding": "utf8", "content": store[path].decode()}

    def artifacts_get(req, p):
        import io, tarfile
        buf = io.BytesIO()
        with tarfile.open(fileobj=buf, mode="w") as tf:
            for name, data in (("a.txt", b"hello"), ("sub/b.bin", b"\x00\x01")):
                ti = tarfile.TarInfo(name)
                ti.size = len(data)
                tf.addfile(ti, io.BytesIO(data))
        return httpx.Response(200, content=buf.getvalue())

    def artifacts_put(req, p):
        store[req.url.params["path"]] = req.content
        return {"ok": True}

    api.on("PUT", "/sandboxes/{id}/files", write)
    api.on("GET", "/sandboxes/{id}/files", read)
    api.on("GET", "/sandboxes/{id}/artifacts", artifacts_get)
    api.on("PUT", "/sandboxes/{id}/artifacts", artifacts_put)
    api.on("POST", "/sandboxes/{id}/files/permissions", {"ok": True, "path": "/w/up.txt", "mode": "0600"})
    api.on("GET", "/sandboxes/{id}/files/info", lambda req, p: read(req, p) if req.url.params["path"] not in store else
           {"ok": True, "name": "a", "path": req.url.params["path"], "size": 1})
    f = ship.sandbox("sb_1").files
    f.write("/w/a.txt", "hello")
    f.write("/w/sub/b.bin", b"\x00\x01")
    assert f.read("/w/a.txt") == "hello"
    assert f.read_bytes("/w/sub/b.bin") == b"\x00\x01"
    assert f.exists("/w/a.txt") and not f.exists("/nope")
    assert f.download_dir("/w", tmp_path / "out") == 2
    assert (tmp_path / "out" / "sub" / "b.bin").read_bytes() == b"\x00\x01"
    src = tmp_path / "src.txt"
    src.write_text("up")
    f.upload(src, "/w/up.txt", mode="0600")
    assert store["/w/up.txt"] == b"up"
    assert body(api.requests[-1]) == {"path": "/w/up.txt", "mode": "0600"}
    (tmp_path / "tree" / "d").mkdir(parents=True)
    (tmp_path / "tree" / "d" / "x.txt").write_text("x")
    assert f.upload_dir(tmp_path / "tree", "/w/tree") == 1
    put = api.calls("PUT", "/sandboxes/sb_1/artifacts")[-1]
    assert put.url.params["extract"] == "true" and put.url.params["path"] == "/w/tree"


def test_untar_refuses_traversal(tmp_path):
    import io, tarfile
    from ship_sdk.sandbox import _untar
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w") as tf:
        ti = tarfile.TarInfo("../evil")
        ti.size = 1
        tf.addfile(ti, io.BytesIO(b"x"))
    with pytest.raises(Exception, match="outside"):
        _untar(buf.getvalue(), tmp_path / "d")


def test_delete_confirm_header_and_context_manager(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes", {"ok": True, "sandbox": sandbox_json(id="sb_9")})
    api.on("DELETE", "/sandboxes/{id}", httpx.Response(202, json={"ok": True, "type": "sandbox.deleting",
                                                                  "operation": {"id": "del_1", "status": "pending"}}))
    with ship.create() as sb:
        assert sb.id == "sb_9"
    req = api.calls("DELETE", "/sandboxes/sb_9")[0]
    assert req.headers["X-Ship-Confirm-Delete"] == "sb_9"


def test_context_manager_stop(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes", {"ok": True, "sandbox": sandbox_json()})
    api.on("POST", "/sandboxes/{id}/stop", {"ok": True, "status": "pending"})
    with ship.create(on_exit="stop"):
        pass
    assert len(api.calls("POST", "/sandboxes/sb_1/stop")) == 1
    assert not api.calls("DELETE", "/sandboxes/sb_1")


def test_stop_waits(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes/{id}/stop", {"ok": True, "status": "pending", "operation": {"id": "stop_1", "status": "pending"}})
    api.on("GET", "/sandboxes/{id}", [{"ok": True, "sandbox": sandbox_json(state="archiving")}, {"ok": True, "sandbox": sandbox_json(state="archived")}])
    sb = ship.sandbox("sb_1").stop()
    assert sb.state == "archived"


def test_wait_ready_timeout(ship: Ship, api: FakeAPI):
    api.on("GET", "/sandboxes/{id}", {"ok": True, "sandbox": sandbox_json(state="provisioning")})
    with pytest.raises(WaitTimeoutError):
        ship.sandbox("sb_1").wait_ready(timeout=0.01)


def test_prompt_wait(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes/{id}/prompt", {"ok": True, "type": "prompt.queued", "promptId": "p1",
                                              "promptRun": {"promptId": "p1", "status": "queued", "done": False}})
    api.on("GET", "/sandboxes/{id}/prompts/{pid}", [
        {"ok": True, "promptRun": {"promptId": "p1", "status": "running", "done": False}},
        {"ok": True, "promptRun": {"promptId": "p1", "status": "finished", "done": True, "result": "All tests pass",
                                   "usage": {"inputTokens": 10, "outputTokens": 5}}},
    ])
    ship.poll_interval = 0.001
    import ship_sdk._ops as ops
    run = None
    orig = ops.poll_delays
    try:
        ops.poll_delays = lambda interval: iter([0.0] * 10)
        run = ship.sandbox("sb_1").prompt("fix the tests", provider="claude-code", model="sonnet")
    finally:
        ops.poll_delays = orig
    assert run.result == "All tests pass" and run.usage.output_tokens == 5
    assert body(api.calls("POST", "/sandboxes/sb_1/prompt")[0]) == {"prompt": "fix the tests", "provider": "claude-code", "model": "sonnet"}


def test_events_pagination_and_follow(ship: Ship, api: FakeAPI):
    def events(req, p):
        if req.url.params.get("follow") == "1":
            if req.url.params.get("after") == "evt_3":  # reconnect after a dropped stream
                return httpx.Response(200, content=ndjson({"id": "evt_4", "seq": 4, "type": "message"}))
            return httpx.Response(200, content=ndjson({"type": "heartbeat"}, {"id": "evt_3", "seq": 3, "type": "message"}))
        if req.url.params.get("after") == "evt_1":
            return {"ok": True, "events": [{"id": "evt_2", "seq": 2, "type": "turn.completed"}], "pageInfo": {"hasMore": False}}
        return {"ok": True, "events": [{"id": "evt_1", "seq": 1, "type": "message"}], "pageInfo": {"hasMore": True, "nextCursor": None}}

    api.on("GET", "/sandboxes/{id}/events", events)
    sb = ship.sandbox("sb_1")
    assert [e.seq for e in sb.events(prompt="p1")] == [1, 2]
    assert api.calls("GET", "/sandboxes/sb_1/events")[0].url.params["prompt"] == "p1"
    got = []
    for e in sb.events(follow=True):
        got.append(e.id)
        if len(got) == 2:
            break
    assert got == ["evt_3", "evt_4"]


def test_create_retries_idempotency_in_progress(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes", [
        httpx.Response(409, json={"ok": False, "type": "error", "code": "idempotency_in_progress"}),
        {"ok": True, "sandbox": sandbox_json()},
    ])
    assert ship.create().id == "sb_1"
    assert len(api.calls("POST", "/sandboxes")) == 2


def test_list_paginates(ship: Ship, api: FakeAPI):
    api.on("GET", "/sandboxes", lambda req, p: {
        "ok": True, "sandboxes": [sandbox_json(id="sb_b")], "pageInfo": {"hasMore": False, "nextCursor": None}
    } if req.url.params.get("cursor") == "n" else {
        "ok": True, "sandboxes": [sandbox_json(id="sb_a")], "pageInfo": {"hasMore": True, "nextCursor": "n"}})
    out = ship.sandboxes.list(labels={"team": "x"}, state=["ready", "idle"])
    assert [s.id for s in out] == ["sb_a", "sb_b"]
    first = api.calls("GET", "/sandboxes")[0]
    assert first.url.params["label"] == "team=x" and first.url.params["state"] == "ready,idle"


def test_saved_snapshot_and_fork(ship: Ship, api: FakeAPI):
    api.on("POST", "/saved-snapshots", httpx.Response(202, json={"ok": True, "snapshot": {"name": "base", "status": "saving"}}))
    api.on("GET", "/saved-snapshots/{name}", {"ok": True, "snapshot": {"name": "base", "status": "ready", "sizeBytes": 10}})
    api.on("POST", "/sandboxes/{id}/fork", {"ok": True, "sandbox": sandbox_json(id="sb_f", forkedFrom="sb_1")})
    snap = ship.sandbox("sb_1").snapshot("base")
    assert snap.status == "ready" and snap.size_bytes == 10
    f = ship.sandbox("sb_1").fork(name="child")
    assert f.id == "sb_f" and f.forked_from == "sb_1"
    assert api.calls("POST", "/sandboxes/sb_1/fork")[0].headers["Idempotency-Key"]


def test_misc_resources(ship: Ship, api: FakeAPI):
    api.on("GET", "/me", {"ok": True, "type": "user.info", "user": {"id": "u1", "login": "ada"}})
    api.on("POST", "/api-keys/scoped", {"ok": True, "apiKey": {"id": "k1", "name": "ci"}, "secret": "ship_abc"})
    api.on("PUT", "/environments/{id}/vars/{key}", {"ok": True, "success": True, "environment": {"id": "env_1"}})
    api.on("POST", "/sandboxes/{id}/host", {"ok": True, "port": 3000, "url": "https://x?_token=t", "access": "private"})
    assert ship.me().user.login == "ada"
    assert ship.api_keys.create("ci", preset="ci").secret == "ship_abc"
    ship.environments.vars.set("env_1", "FOO", "bar")
    assert body(api.requests[-1]) == {"value": "bar"}
    hp = ship.sandbox("sb_1").host(3000, public=True)
    assert hp.port == 3000 and body(api.requests[-1]) == {"port": 3000, "public": True}


def test_org_header(api: FakeAPI):
    s = Ship(api_key="k", base_url="http://ship.test", org="acme", transport=httpx.MockTransport(api))
    api.on("GET", "/limits", {"ok": True, "plan": "free"})
    assert s.limits().plan == "free"
    assert api.requests[-1].headers["X-Ship-Org"] == "acme"


def test_ok_false_is_error(ship: Ship, api: FakeAPI):
    api.on("GET", "/me", {"ok": False, "type": "error", "code": "weird", "message": "nope"})
    with pytest.raises(Exception, match="weird"):
        ship.me()


# ---------------------------------------------------------------- async


def test_async_client(aship: AsyncShip, api: FakeAPI):
    api.on("POST", "/sandboxes", {"ok": True, "sandbox": sandbox_json(state="provisioning")})
    api.on("GET", "/sandboxes/{id}", {"ok": True, "sandbox": sandbox_json(state="ready")})
    api.on("POST", "/sandboxes/{id}/commands", lambda req, p: httpx.Response(200, content=ndjson(
        {"type": "stdout", "data": "x"}, {"type": "exit", "exitCode": 0})) if body(req).get("stream") else
        {"ok": True, "exitCode": 0, "stdout": "hi"})
    api.on("DELETE", "/sandboxes/{id}", {"ok": True, "operation": {"id": "d", "status": "pending"}})

    async def main():
        async with aship.create() as sb:
            assert sb.state == "ready"
            r = await sb.exec("echo hi")
            assert r.stdout == "hi"
            types = [ev.type async for ev in sb.stream("x")]
            assert types == ["stdout", "exit"]
        sb2 = await aship.sandboxes.get("sb_1")
        assert isinstance(sb2.data, models.Sandbox)
        await aship.close()

    asyncio.run(main())
    assert api.calls("DELETE", "/sandboxes/sb_1")[0].headers["X-Ship-Confirm-Delete"] == "sb_1"


def test_async_run_command(aship: AsyncShip, api: FakeAPI):
    api.on("POST", "/sandboxes/{id}/commands", {"ok": True, "processId": 3, "commandId": "c3"})
    api.on("GET", "/sandboxes/{id}/commands/{pid}/stream", httpx.Response(200, content=ndjson(
        {"type": "stdout", "data": "ok"}, {"type": "exit", "exitCode": 0})))

    async def main():
        out = await aship.sandbox("sb_1").run_command("x")
        assert out.stdout == "ok" and out.exit_code == 0

    asyncio.run(main())


def test_desktop_stream(ship: Ship, api: FakeAPI):
    api.on("POST", "/sandboxes", {"ok": True, "sandbox": sandbox_json()})
    api.on("POST", "/sandboxes/{id}/desktop", {
        "ok": True, "type": "desktop.url", "success": True, "mode": "desktop", "provisioning": False,
        "desktopUrl": "https://sb-6100.example/?token=c", "stream": "selkies",
        "novncUrl": "https://sb-6080.example/vnc.html"})
    sb = ship.create()
    d = sb.desktop(view_only=True, resize=True)
    assert d.stream == "selkies"
    assert d.desktop_url == "https://sb-6100.example/?token=c"
    assert d.novnc_url == "https://sb-6080.example/vnc.html"
    body = json.loads(api.calls("POST", "/sandboxes/sb_1/desktop")[0].content)
    assert body == {"viewOnly": True, "resize": True}  # no stream: the server default (selkies)
    sb.desktop(stream="vnc")
    body = json.loads(api.calls("POST", "/sandboxes/sb_1/desktop")[1].content)
    assert body == {"stream": "vnc"}
