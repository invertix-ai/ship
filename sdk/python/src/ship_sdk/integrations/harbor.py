"""Harbor environment adapter: run Harbor trials and evals in Ship sandboxes.

Harbor (https://pypi.org/project/harbor/) runs agent trials in "environments". This module
implements Harbor's ``BaseEnvironment`` (checked against harbor 0.27) on top of Ship::

    pip install 'ship-sdk[harbor]'
    export SHIP_API_KEY=ship_...
    harbor run -p path/to/task -a claude-code -m anthropic/claude-sonnet-4-5 \\
        -e ship_sdk.integrations.harbor:ShipEnvironment -n 4

Each trial gets its own sandbox. What the adapter does with a task:

* ``environment/Dockerfile``: only the WORKDIR of the last stage is used (Ship does not build
  images). Install dependencies from your agent, or start from a saved snapshot
  (``--ek from_snapshot=my-stack``) that already has them.
* other files in ``environment/`` are uploaded to the work directory at start.
* ``docker_image`` and Docker Compose tasks are refused.
* network policies map to the sandbox network policy (no-network -> deny, allowlist -> allow)
  and can change between phases.
* sandboxes are no-env by default (none of your secrets or credentials); pass no_env=False to
  use your default environment.

Requires Python 3.12+ (a Harbor requirement).
"""

from __future__ import annotations

import re
import shlex
from pathlib import Path, PurePosixPath
from typing import Any, Dict, Optional, Union

try:
    from harbor.environments.base import BaseEnvironment, ExecResult
    from harbor.environments.capabilities import EnvironmentCapabilities
    from harbor.models.task.config import NetworkMode, NetworkPolicy
except ImportError as e:  # pragma: no cover - exercised only without harbor installed
    raise ImportError("ship_sdk.integrations.harbor needs Harbor: pip install 'ship-sdk[harbor]' (Python 3.12+)") from e

from ..client import AsyncShip
from ..errors import NotFoundError
from ..sandbox import Sandbox

DEFAULT_WORKDIR = "/workspace"


def dockerfile_workdir(path: Path) -> Optional[str]:
    """WORKDIR of the last stage of a Dockerfile, or None."""
    workdir: Optional[str] = None
    for line in path.read_text(errors="replace").splitlines():
        s = line.strip()
        if re.match(r"(?i)^FROM\s", s):
            workdir = None
        m = re.match(r"(?i)^WORKDIR\s+(.+)$", s)
        if m:
            value = m.group(1).strip().strip('"').strip("'")
            if workdir and not value.startswith("/"):
                value = str(PurePosixPath(workdir) / value)
            workdir = value
    return workdir


def network_for(policy: Optional["NetworkPolicy"]) -> Optional[Dict[str, Any]]:
    """Ship network policy body for a Harbor NetworkPolicy."""
    if policy is None or policy.network_mode == NetworkMode.PUBLIC:
        return None
    if policy.network_mode == NetworkMode.NO_NETWORK:
        return {"mode": "deny"}
    return {"mode": "allow", "allow": list(policy.allowed_hosts)}


def _user(user: Union[str, int, None]) -> Optional[str]:
    if user is None:
        return None
    if user == 0 or user == "0":
        return "root"
    return str(user)


class ShipEnvironment(BaseEnvironment):
    """A Harbor environment backed by one Ship sandbox per trial.

    Options (Harbor passes ``--ek key=value`` through as keyword arguments):
        api_key, base_url: default SHIP_API_KEY / SHIP_API_URL.
        sandbox_type: small | default | large | xlarge.
        from_snapshot: saved snapshot name (or share code) to start each trial from.
        ttl_seconds: auto-stop timer (default 86400; None disables it).
        no_env: default True (no account secrets in trial sandboxes).
        delete_on_stop: delete the sandbox when Harbor stops it with delete=True (default True).
        request_timeout_seconds: HTTP timeout per request (default 60).
    """

    def __init__(self, environment_dir: Path, environment_name: str, session_id: str, trial_paths: Any, task_env_config: Any,
                 *args: Any, api_key: Optional[str] = None, base_url: Optional[str] = None, sandbox_type: Optional[str] = None,
                 from_snapshot: Optional[str] = None, ttl_seconds: Optional[int] = 86400, no_env: Union[bool, str] = True,
                 request_timeout_seconds: float = 60, ship: Optional[AsyncShip] = None, **kwargs: Any) -> None:
        self._ship_client = ship or AsyncShip(api_key=api_key, base_url=base_url, timeout=float(request_timeout_seconds))
        self._sandbox_type = sandbox_type
        self._from_snapshot = from_snapshot
        self._ttl_seconds = None if ttl_seconds in (None, "None", "none", "") else int(ttl_seconds)
        self._no_env = no_env if isinstance(no_env, bool) else str(no_env).lower() not in ("0", "false", "no")
        self.sandbox: Optional[Sandbox] = None
        self.workdir = DEFAULT_WORKDIR
        super().__init__(environment_dir, environment_name, session_id, trial_paths, task_env_config, *args, **kwargs)

    # Harbor interface --------------------------------------------------------------------

    @staticmethod
    def type() -> str:
        return "ship"

    @property
    def capabilities(self) -> EnvironmentCapabilities:
        return EnvironmentCapabilities(
            disable_internet=True,
            network_allowlist=True,
            network_allowlist_hostnames=True,
            network_allowlist_wildcard_hostnames=True,
            network_allowlist_ipv4_addresses=True,
            network_allowlist_ipv6_addresses=True,
            network_allowlist_ipv4_cidrs=True,
            network_allowlist_ipv6_cidrs=True,
            dynamic_network_policy=True,
        )

    def _validate_definition(self) -> None:
        if getattr(self.task_env_config, "docker_image", None):
            raise ValueError("Ship does not run prebuilt Docker images (docker_image); start from a saved snapshot instead")
        if (Path(self.environment_dir) / "docker-compose.yaml").exists() or (Path(self.environment_dir) / "docker-compose.yml").exists():
            raise ValueError("Ship does not run Docker Compose task environments")

    async def start(self, force_build: bool) -> None:
        env_dir = Path(self.environment_dir)
        dockerfile = env_dir / "Dockerfile"
        workdir = getattr(self.task_env_config, "workdir", None)
        if not workdir and dockerfile.exists():
            workdir = dockerfile_workdir(dockerfile)
        self.workdir = workdir or DEFAULT_WORKDIR
        create: Dict[str, Any] = {
            "name": _safe_name(f"harbor-{self.session_id}"),
            "labels": {"harbor-session": _safe_label(self.session_id), "harbor-environment": _safe_label(self.environment_name)},
            "no_env": self._no_env,
            "env": dict(self._persistent_env) or None,
            "network": network_for(self._network_policy),
            "on_exit": None,
        }
        if self._ttl_seconds is None:
            create["no_auto_stop"] = True
        else:
            create["ttl_seconds"] = self._ttl_seconds
        if self._sandbox_type:
            create["type"] = self._sandbox_type
        if self._from_snapshot:
            create["from_"] = self._from_snapshot
        self.sandbox = await self._ship_client.sandboxes.create(**create)
        await self.sandbox.exec(f"mkdir -p {shlex.quote(self.workdir)} && chown user:user {shlex.quote(self.workdir)} || true", user="root")
        if env_dir.is_dir():
            for p in sorted(env_dir.rglob("*")):
                if p.is_file() and p.name != "Dockerfile":
                    rel = p.relative_to(env_dir).as_posix()
                    await self.sandbox.files.upload(p, f"{self.workdir.rstrip('/')}/{rel}")

    async def stop(self, delete: bool) -> None:
        if self.sandbox is None:
            return
        try:
            if delete:
                await self.sandbox.delete()
            else:
                await self.sandbox.stop(wait=False)
        except NotFoundError:
            pass

    async def upload_file(self, source_path: Union[Path, str], target_path: str) -> None:
        await self._sb().files.upload(source_path, target_path)

    async def upload_dir(self, source_dir: Union[Path, str], target_dir: str) -> None:
        await self._sb().files.upload_dir(source_dir, target_dir)

    async def download_file(self, source_path: str, target_path: Union[Path, str]) -> None:
        await self._sb().files.download(source_path, target_path)

    async def download_dir(self, source_dir: str, target_dir: Union[Path, str]) -> None:
        await self._sb().files.download_dir(source_dir, target_dir)

    async def exec(self, command: str, cwd: Optional[str] = None, env: Optional[Dict[str, str]] = None,
                   timeout_sec: Optional[int] = None, user: Union[str, int, None] = None) -> "ExecResult":
        merged = self._merge_env(env)
        out = await self._sb().run_command(
            command,
            cwd=cwd or self.workdir,
            env=merged,
            user=_user(user if user is not None else self.default_user),
            timeout=int(timeout_sec) if timeout_sec else None,
        )
        code = out.exit_code if out.exit_code is not None else (124 if out.timed_out else 1)
        return ExecResult(stdout=out.stdout, stderr=out.stderr, return_code=code)

    async def is_file(self, path: str, user: Union[str, int, None] = None) -> bool:
        try:
            info = await self._sb().files.info(path)
        except NotFoundError:
            return False
        return not info.is_dir

    async def is_dir(self, path: str, user: Union[str, int, None] = None) -> bool:
        try:
            info = await self._sb().files.info(path)
        except NotFoundError:
            return False
        return info.is_dir

    async def _apply_network_policy(self, network_policy: "NetworkPolicy") -> None:
        body = network_for(network_policy) or {"mode": "open"}
        await self._sb().network.set(body["mode"], allow=body.get("allow"))

    # helpers --------------------------------------------------------------------------

    def _sb(self) -> Sandbox:
        if self.sandbox is None:
            raise RuntimeError("the Ship environment is not started")
        return self.sandbox


def _safe_name(s: str) -> str:
    return re.sub(r"[^a-zA-Z0-9._-]+", "-", s)[:63].strip("-") or "harbor"


def _safe_label(s: str) -> str:
    return re.sub(r"[^a-zA-Z0-9._-]+", "-", str(s))[:63]


__all__ = ["ShipEnvironment", "dockerfile_workdir", "network_for"]
