from __future__ import annotations

import asyncio
import base64
import sys

import httpx
import pytest

from conftest import FakeAPI, body, ndjson, sandbox_json
from ship_sdk import AsyncShip
from ship_sdk.integrations.episodes import Episode, run_episodes


def _sandbox_routes(api: FakeAPI, exit_code: int = 0) -> None:
    api.on("POST", "/sandboxes", {"ok": True, "sandbox": sandbox_json(id="sb_e")})
    api.on("POST", "/sandboxes/{id}/commands", {"ok": True, "processId": 1, "commandId": "c1"})
    api.on("GET", "/sandboxes/{id}/commands/{pid}/stream", httpx.Response(200, content=ndjson(
        {"type": "stdout", "data": "done\n"}, {"type": "exit", "exitCode": exit_code})))
    api.on("PUT", "/sandboxes/{id}/files", lambda req, p: {"ok": True, "path": body(req)["path"]})
    api.on("PUT", "/sandboxes/{id}/artifacts", {"ok": True})
    api.on("GET", "/sandboxes/{id}/files", {"ok": True, "encoding": "base64", "content": base64.b64encode(b"<xml/>").decode()})
    api.on("DELETE", "/sandboxes/{id}", {"ok": True, "operation": {"id": "d1", "status": "pending"}})


def test_episodes(aship: AsyncShip, api: FakeAPI):
    _sandbox_routes(api)
    eps = [Episode(snapshot="stack", commands=["pytest"], files={"/w/in.txt": "x"}, collect=["/w/report.xml"]) for _ in range(3)]
    results = asyncio.run(run_episodes(aship, eps, concurrency=2))
    assert all(r.success for r in results), [r.error for r in results]
    assert results[0].files["/w/report.xml"] == b"<xml/>"
    assert results[0].outputs[0].stdout == "done\n"
    assert body(api.calls("POST", "/sandboxes")[0])["from"] == "stack"
    assert len(api.calls("DELETE", "/sandboxes/sb_e")) == 3


@pytest.mark.skipif(sys.version_info < (3, 12), reason="Harbor needs Python 3.12+")
def test_harbor_environment(aship: AsyncShip, api: FakeAPI, tmp_path):
    pytest.importorskip("harbor")
    from harbor.models.task.config import EnvironmentConfig
    from harbor.models.trial.paths import TrialPaths

    from ship_sdk.integrations.harbor import ShipEnvironment, dockerfile_workdir

    _sandbox_routes(api, exit_code=3)
    api.on("GET", "/sandboxes/{id}/files/info", lambda req, p: {"ok": True, "path": req.url.params["path"], "isDir": True})
    api.on("PUT", "/sandboxes/{id}/network", {"ok": True, "network": {"mode": "deny"}})
    env_dir = tmp_path / "environment"
    env_dir.mkdir()
    (env_dir / "Dockerfile").write_text("FROM ubuntu:24.04 AS build\nWORKDIR /tmp\nFROM ubuntu:24.04\nWORKDIR /app\nWORKDIR src\n")
    (env_dir / "data.txt").write_text("payload")
    assert dockerfile_workdir(env_dir / "Dockerfile") == "/app/src"
    trial_paths = TrialPaths(tmp_path / "trial")
    trial_paths.mkdir()

    env = ShipEnvironment(environment_dir=env_dir, environment_name="hello", session_id="hello__abc__env",
                          trial_paths=trial_paths, task_env_config=EnvironmentConfig(), ship=aship, persistent_env={"K": "V"})

    async def main():
        await env.start(force_build=False)
        r = await env.exec("make test", env={"X": "1"}, timeout_sec=30, user="root")
        assert r.return_code == 3 and r.stdout == "done\n"
        assert await env.is_dir("/app")
        from harbor.models.task.config import NetworkMode, NetworkPolicy
        await env.set_network_policy(NetworkPolicy(network_mode=NetworkMode.NO_NETWORK))
        await env.stop(delete=True)

    asyncio.run(main())
    create = body(api.calls("POST", "/sandboxes")[0])
    assert create["noEnv"] is True and create["env"] == {"K": "V"} and create["ttlSeconds"] == 86400
    assert create["labels"]["harbor-session"] == "hello__abc__env"
    cmds = [body(r) for r in api.calls("POST", "/sandboxes/sb_e/commands")]
    assert "mkdir -p /app/src" in cmds[0]["command"]
    assert cmds[1]["command"] == "make test" and cmds[1]["cwd"] == "/app/src" and cmds[1]["user"] == "root"
    assert cmds[1]["env"] == {"K": "V", "X": "1"} and cmds[1]["timeoutSeconds"] == 30
    uploads = [(r.url.params["path"], r.content) for r in api.calls("PUT", "/sandboxes/sb_e/artifacts")]
    assert uploads == [("/app/src/data.txt", b"payload")]
    assert body(api.calls("PUT", "/sandboxes/sb_e/network")[0]) == {"mode": "deny"}
    assert api.calls("DELETE", "/sandboxes/sb_e")[0].headers["X-Ship-Confirm-Delete"] == "sb_e"
