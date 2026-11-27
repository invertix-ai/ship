"""A framework-free eval episode runner.

One episode: start a sandbox from a saved snapshot, upload inputs, run commands, collect
files, tear down. Episodes run in parallel with a concurrency limit::

    from ship_sdk import AsyncShip
    from ship_sdk.integrations.episodes import Episode, run_episodes

    eps = [Episode(snapshot="my-stack", commands=["pytest -q"], collect=["/workspace/report.xml"]) for _ in range(8)]
    results = asyncio.run(run_episodes(AsyncShip(), eps, concurrency=4))
"""

from __future__ import annotations

import asyncio
import time
from dataclasses import dataclass, field
from typing import Any, Dict, List, Optional

from ..client import AsyncShip
from ..sandbox import CommandOutput


@dataclass
class Episode:
    snapshot: Optional[str] = None  # saved snapshot name or share code; None = base image
    commands: List[str] = field(default_factory=list)
    files: Dict[str, str] = field(default_factory=dict)  # remote path -> content, written before the commands
    collect: List[str] = field(default_factory=list)  # remote files to read after the commands
    env: Dict[str, str] = field(default_factory=dict)
    cwd: Optional[str] = None
    timeout: Optional[int] = None  # per command, seconds
    stop_on_failure: bool = True
    teardown: str = "delete"  # delete | stop | keep
    type: Optional[str] = None
    no_env: bool = True
    labels: Dict[str, str] = field(default_factory=dict)


@dataclass
class EpisodeResult:
    episode: Episode
    sandbox_id: Optional[str] = None
    outputs: List[CommandOutput] = field(default_factory=list)
    files: Dict[str, bytes] = field(default_factory=dict)
    error: Optional[BaseException] = None
    seconds: float = 0.0

    @property
    def success(self) -> bool:
        return self.error is None and all(o.exit_code == 0 for o in self.outputs)


async def run_episode(ship: AsyncShip, ep: Episode) -> EpisodeResult:
    res = EpisodeResult(ep)
    t0 = time.monotonic()
    sb = None
    try:
        create: Dict[str, Any] = {"no_env": ep.no_env, "labels": {"ship-episode": "1", **ep.labels}, "on_exit": None}
        if ep.snapshot:
            create["from_"] = ep.snapshot
        if ep.type:
            create["type"] = ep.type
        if ep.env:
            create["env"] = ep.env
        sb = await ship.sandboxes.create(**create)
        res.sandbox_id = sb.id
        for path, content in ep.files.items():
            await sb.files.write(path, content)
        for cmd in ep.commands:
            out = await sb.run_command(cmd, cwd=ep.cwd, timeout=ep.timeout)
            res.outputs.append(out)
            if ep.stop_on_failure and out.exit_code != 0:
                break
        for path in ep.collect:
            try:
                res.files[path] = await sb.files.read_bytes(path)
            except Exception as e:  # a missing artifact should not lose the rest
                res.files[path] = b""
                res.error = res.error or e
    except Exception as e:
        res.error = e
    finally:
        if sb is not None and ep.teardown != "keep":
            try:
                if ep.teardown == "stop":
                    await sb.stop(wait=False)
                else:
                    await sb.delete()
            except Exception:
                pass
        res.seconds = time.monotonic() - t0
    return res


async def run_episodes(ship: AsyncShip, episodes: List[Episode], *, concurrency: int = 4) -> List[EpisodeResult]:
    """Run episodes with at most `concurrency` sandboxes at once. Results keep the input order."""
    sem = asyncio.Semaphore(max(1, concurrency))

    async def one(ep: Episode) -> EpisodeResult:
        async with sem:
            return await run_episode(ship, ep)

    return list(await asyncio.gather(*(one(e) for e in episodes)))
