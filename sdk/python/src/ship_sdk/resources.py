"""Account level resources: ship.sandboxes, ship.snapshots, ship.environments and the rest."""

from __future__ import annotations

from typing import TYPE_CHECKING, Any, Dict, List, Optional, Union

from . import _ops, errors, models
from ._core import Emit, Req, clean, esc, op, query, stream_op
from .sandbox import Sandbox

if TYPE_CHECKING:  # pragma: no cover
    from .client import _ShipBase


class _Resource:
    def __init__(self, ship: "_ShipBase") -> None:
        self._ship = ship


def _labels_query(labels: Optional[Dict[str, str]]) -> List[str]:
    return [f"{k}={v}" for k, v in (labels or {}).items()]


class Sandboxes(_Resource):
    """ship.sandboxes: create, list, get, update, stop, resume, fork, delete, usage."""

    def _create(self, *, wait: bool, timeout: Optional[float], idempotency_key: Optional[str], on_exit: Optional[str], **kw: Any):
        ttl = _ops.ttl_fields(kw.pop("ttl_seconds", None), kw.pop("no_auto_stop", None))
        network = kw.pop("network", None)
        if isinstance(network, str):
            network = {"mode": network}
        hosted = kw.pop("hosted_ports", None)
        if hosted:
            hosted = [{"port": h} if isinstance(h, int) else h for h in hosted]
        files = kw.pop("files", None)
        if isinstance(files, dict):
            files = [{"path": p, "content": c} for p, c in files.items()]
        payload = clean({
            "type": kw.pop("type", None), "name": kw.pop("name", None), "labels": kw.pop("labels", None),
            "env": kw.pop("env", None), "environment": kw.pop("environment", None), "noEnv": kw.pop("no_env", None) or None,
            "snapshots": kw.pop("snapshots", None), "monitoring": kw.pop("monitoring", None), "network": network,
            "failFast": kw.pop("fail_fast", None) or None, "count": kw.pop("count", None), "setupScript": kw.pop("setup_script", None),
            "visibility": kw.pop("visibility", None), "hostedPorts": hosted, "files": files, "org": kw.pop("org", None),
            "from": kw.pop("from_", None) or kw.pop("snapshot", None), "image": kw.pop("image", None),
        })
        payload.update(ttl)
        if kw:
            raise TypeError(f"unexpected arguments: {', '.join(sorted(kw))}")
        body = yield Req("POST", "/sandboxes", json=payload, headers={"Idempotency-Key": _ops.idem_key(idempotency_key)}, retry=True)
        sbs = _ops.sandboxes_from(body)
        handles = [Sandbox(self._ship, s, on_exit=on_exit) for s in sbs]
        if wait:
            for h in handles:
                if h.data is None or h.data.state not in _ops.LIVE_STATES:
                    h._set((yield from _ops.wait_state(h.id, _ops.LIVE_STATES, timeout, self._ship.poll_interval, "ready")))
        if payload.get("count", 1) > 1:
            return handles
        if not handles:
            raise errors.ShipError("create returned no sandbox")
        return handles[0]

    @op
    def create(self, *, type: Optional[str] = None, name: Optional[str] = None, wait: bool = True, timeout: Optional[float] = 600,
               idempotency_key: Optional[str] = None, on_exit: Optional[str] = "delete", **kwargs: Any) -> Any:
        """Create a sandbox and (by default) wait until it is ready. Returns a Sandbox handle.

        Keyword options mirror CreateSandboxRequest in snake_case: labels, env, environment, no_env,
        ttl_seconds, no_auto_stop, snapshots, monitoring, network ("deny" or a dict), fail_fast,
        count (returns a list), setup_script, visibility, hosted_ports, files ({path: content}
        or a list of FileSpec dicts), org, from_ (saved snapshot name or share code), image.
        An Idempotency-Key is always sent (generated when not given), so retries never create twice.
        """
        return (yield from self._create(type=type, name=name, wait=wait, timeout=timeout, idempotency_key=idempotency_key,
                                        on_exit=on_exit, **kwargs))

    @op
    def list(self, *, state: Optional[Union[str, List[str]]] = None, name: Optional[str] = None, name_prefix: Optional[str] = None,
             labels: Optional[Dict[str, str]] = None, limit: Optional[int] = None, all: bool = False) -> Any:
        """Every matching sandbox (follows pagination). Returns a list of Sandbox handles."""
        if isinstance(state, (list, tuple)):
            state = ",".join(state)
        cursor = None
        out: List[Sandbox] = []
        while True:
            body = yield Req("GET", "/sandboxes", params=query(state=state, name=name, namePrefix=name_prefix, label=_labels_query(labels),
                                                                limit=limit, cursor=cursor, all=all))
            page = models.SandboxListResponse.from_dict(body)
            out.extend(Sandbox(self._ship, s) for s in page.sandboxes)
            pi = page.page_info
            if limit is not None and len(out) >= limit:
                return out[:limit]
            if not pi or not pi.has_more or not pi.next_cursor:
                return out
            cursor = pi.next_cursor

    @stream_op
    def iter(self, *, state: Optional[str] = None, labels: Optional[Dict[str, str]] = None, page_size: Optional[int] = None):
        """Lazily iterate sandboxes page by page."""
        cursor = None
        while True:
            body = yield Req("GET", "/sandboxes", params=query(state=state, label=_labels_query(labels), limit=page_size, cursor=cursor))
            page = models.SandboxListResponse.from_dict(body)
            for s in page.sandboxes:
                yield Emit(Sandbox(self._ship, s))
            pi = page.page_info
            if not pi or not pi.has_more or not pi.next_cursor:
                return
            cursor = pi.next_cursor

    @op
    def get(self, sandbox_id: str) -> Any:
        """Fetch a sandbox. Returns a Sandbox handle."""
        sb = yield from _ops.get_sandbox(sandbox_id)
        return Sandbox(self._ship, sb)

    @op
    def update(self, sandbox_id: str, **kwargs: Any) -> Any:
        """Rename, relabel, change TTL or subdomain. Returns a Sandbox handle."""
        h = Sandbox(self._ship, sandbox_id)
        return (yield from Sandbox.update.__wrapped__(h, **kwargs))

    @op
    def stop(self, sandbox_id: str, *, wait: bool = True, force: bool = False, timeout: Optional[float] = 600) -> Any:
        h = Sandbox(self._ship, sandbox_id)
        return (yield from Sandbox.stop.__wrapped__(h, wait=wait, force=force, timeout=timeout))

    @op
    def resume(self, sandbox_id: str, *, wait: bool = True, timeout: Optional[float] = 600, **kwargs: Any) -> Any:
        h = Sandbox(self._ship, sandbox_id)
        return (yield from Sandbox.resume.__wrapped__(h, wait=wait, timeout=timeout, **kwargs))

    def _fork(self, sandbox_id: str, *, name=None, labels=None, wait=True, timeout=600, idempotency_key=None, **kw: Any):
        network = kw.pop("network", None)
        if isinstance(network, str):
            network = {"mode": network}
        payload = clean({
            "name": name, "labels": labels, "type": kw.pop("type", None), "env": kw.pop("env", None),
            "environment": kw.pop("environment", None), "noEnv": kw.pop("no_env", None) or None,
            "monitoring": kw.pop("monitoring", None), "network": network, "failFast": kw.pop("fail_fast", None) or None,
            "count": kw.pop("count", None),
        })
        payload.update(_ops.ttl_fields(kw.pop("ttl_seconds", None), kw.pop("no_auto_stop", None)))
        on_exit = kw.pop("on_exit", "delete")
        if kw:
            raise TypeError(f"unexpected arguments: {', '.join(sorted(kw))}")
        body = yield Req("POST", _ops.sb_path(sandbox_id, "fork"), json=payload,
                         headers={"Idempotency-Key": _ops.idem_key(idempotency_key)}, retry=True)
        handles = [Sandbox(self._ship, s, on_exit=on_exit) for s in _ops.sandboxes_from(body)]
        if wait:
            for h in handles:
                if h.data is None or h.data.state not in _ops.LIVE_STATES:
                    h._set((yield from _ops.wait_state(h.id, _ops.LIVE_STATES, timeout, self._ship.poll_interval, "ready")))
        if payload.get("count", 1) > 1:
            return handles
        if not handles:
            raise errors.ShipError("fork returned no sandbox")
        return handles[0]

    @op
    def fork(self, sandbox_id: str, **kwargs: Any) -> Any:
        """Fork a sandbox. Same options as Sandbox.fork. Returns the new Sandbox handle."""
        return (yield from self._fork(sandbox_id, **kwargs))

    def _delete(self, sandbox_id: str, *, wait: bool, timeout: Optional[float]):
        body = yield Req("DELETE", _ops.sb_path(sandbox_id), headers={"X-Ship-Confirm-Delete": sandbox_id})
        res = models.DeletionResponse.from_dict(body)
        if wait and res.operation and res.operation.status != "completed":
            yield from _ops.wait_deletion(res.operation.id, timeout, self._ship.poll_interval)
        return res

    @op
    def delete(self, sandbox_id: str, *, wait: bool = False, timeout: Optional[float] = 600) -> Any:
        """Delete a sandbox (sends X-Ship-Confirm-Delete for you). Returns DeletionResponse."""
        return (yield from self._delete(sandbox_id, wait=wait, timeout=timeout))

    @op
    def usage(self, sandbox_id: str, *, since: Optional[str] = None, until: Optional[str] = None) -> Any:
        body = yield Req("GET", _ops.sb_path(sandbox_id, "usage"), params=query(since=since, until=until))
        return models.SandboxUsageResponse.from_dict(body)

    @op
    def stop_status(self, sandbox_id: str, stop_id: str) -> Any:
        body = yield Req("GET", _ops.sb_path(sandbox_id, "stops", esc(stop_id)))
        return models.StopStatusResponse.from_dict(body)


class Snapshots(_Resource):
    """ship.snapshots: automatic snapshots taken while sandboxes run and at stop."""

    @op
    def list(self, sandbox_id: Optional[str] = None) -> Any:
        path = _ops.sb_path(sandbox_id, "snapshots") if sandbox_id else "/snapshots"
        body = yield Req("GET", path)
        return models.SnapshotList.from_dict(body).snapshots

    @op
    def latest(self, sandbox_id: str) -> Any:
        body = yield Req("GET", _ops.sb_path(sandbox_id, "snapshots", "latest"))
        return models.SnapshotResponse.from_dict(body).snapshot

    @op
    def delete(self, snapshot_id: str) -> Any:
        body = yield Req("DELETE", "/snapshots/" + esc(snapshot_id), headers={"X-Ship-Confirm-Delete": snapshot_id})
        return models.DeletionResponse.from_dict(body)

    @op
    def delete_all(self, sandbox_id: str) -> Any:
        """Delete every snapshot of a sandbox."""
        body = yield Req("DELETE", _ops.sb_path(sandbox_id, "snapshots"), headers={"X-Ship-Confirm-Delete": sandbox_id})
        return models.DeletionResponse.from_dict(body)

    @op
    def tree(self, snapshot_id: str, *, path: Optional[str] = None, limit: Optional[int] = None) -> Any:
        body = yield Req("GET", f"/snapshots/{esc(snapshot_id)}/tree", params=query(path=path, limit=limit))
        return models.SnapshotTree.from_dict(body)

    @op
    def download(self, snapshot_id: str, *, whole: bool = False) -> Any:
        """tar.gz bytes of /home/user in the snapshot (whole=True: the whole filesystem)."""
        return (yield Req("GET", f"/snapshots/{esc(snapshot_id)}/download", params=query(whole=whole), raw=True, accept="*/*",
                          timeout=3600))

    @op
    def restore(self, snapshot_id: str, *, wait: bool = True, timeout: Optional[float] = 600) -> Any:
        """Start a new sandbox from this (older) snapshot. Returns its Sandbox handle."""
        body = yield Req("POST", f"/snapshots/{esc(snapshot_id)}/restore", json={})
        sbs = _ops.sandboxes_from(body)
        if not sbs:
            raise errors.ShipError("restore returned no sandbox")
        h = Sandbox(self._ship, sbs[0])
        if wait and sbs[0].state not in _ops.LIVE_STATES:
            h._set((yield from _ops.wait_state(h.id, _ops.LIVE_STATES, timeout, self._ship.poll_interval, "ready")))
        return h

    @op
    def file(self, snapshot_id: str, path: str) -> Any:
        """Bytes of one file inside a snapshot."""
        return (yield Req("GET", f"/snapshots/{esc(snapshot_id)}/files", params=query(path=path), raw=True, accept="*/*"))


class SnapshotShares(_Resource):
    @op
    def list(self, name: str) -> Any:
        body = yield Req("GET", f"/saved-snapshots/{esc(name)}/shares")
        return models.SnapshotShareList.from_dict(body).shares

    @op
    def create(self, name: str) -> Any:
        """Create a share code. The code (shc_...) is only in this response: SnapshotShareResponse.share_code."""
        body = yield Req("POST", f"/saved-snapshots/{esc(name)}/shares", json={})
        return models.SnapshotShareResponse.from_dict(body)

    @op
    def revoke(self, name: str, share_id: str) -> Any:
        body = yield Req("DELETE", f"/saved-snapshots/{esc(name)}/shares/{esc(share_id)}")
        return models.SnapshotShareResponse.from_dict(body)


class SavedSnapshots(_Resource):
    """ship.saved_snapshots: named snapshots that new sandboxes start from (create(from_=name))."""

    def __init__(self, ship: "_ShipBase") -> None:
        super().__init__(ship)
        self.shares = SnapshotShares(ship)

    @op
    def list(self, *, name_prefix: Optional[str] = None) -> Any:
        body = yield Req("GET", "/saved-snapshots", params=query(namePrefix=name_prefix))
        return models.SavedSnapshotList.from_dict(body).snapshots

    @op
    def create(self, sandbox_id: str, name: str, *, wait: bool = True, timeout: Optional[float] = 1800) -> Any:
        body = yield Req("POST", "/saved-snapshots", json={"sandboxId": sandbox_id, "name": name})
        snap = models.SavedSnapshotResponse.from_dict(body).snapshot
        if wait and (snap is None or snap.status != "ready"):
            snap = yield from _ops.wait_saved_snapshot(name, timeout, self._ship.poll_interval)
        return snap

    @op
    def get(self, name: str) -> Any:
        body = yield Req("GET", "/saved-snapshots/" + esc(name))
        return models.SavedSnapshotResponse.from_dict(body).snapshot

    @op
    def wait(self, name: str, *, timeout: Optional[float] = 1800) -> Any:
        return (yield from _ops.wait_saved_snapshot(name, timeout, self._ship.poll_interval))

    @op
    def delete(self, name: str) -> Any:
        body = yield Req("DELETE", "/saved-snapshots/" + esc(name), headers={"X-Ship-Confirm-Delete": name})
        return models.SavedSnapshotResponse.from_dict(body)


def _env_body(kw: Dict[str, Any]) -> Dict[str, Any]:
    names = {
        "name": "name", "is_default": "isDefault", "safe_for_third_parties": "safeForThirdParties", "pass_github": "passGithub",
        "pass_secrets": "passSecrets", "pass_sandbox_credentials": "passSandboxCredentials",
        "pass_agents_credentials": "passAgentsCredentials", "credential_profile_id": "credentialProfileId",
        "proxy_ai_credentials": "proxyAiCredentials", "network": "network", "env_contents": "envContents",
        "secret_files": "secretFiles", "repositories": "repositories", "setup_script": "setupScript", "harness": "harness",
    }
    unknown = set(kw) - set(names)
    if unknown:
        raise TypeError(f"unexpected arguments: {', '.join(sorted(unknown))}")
    body = {names[k]: v for k, v in kw.items() if v is not None}
    if isinstance(body.get("network"), str):
        body["network"] = {"mode": body["network"]}
    return body


class EnvironmentVars(_Resource):
    @op
    def set(self, environment_id: str, key: str, value: str) -> Any:
        body = yield Req("PUT", f"/environments/{esc(environment_id)}/vars/{esc(key)}", json={"value": value})
        return models.EnvironmentResponse.from_dict(body)

    @op
    def delete(self, environment_id: str, key: str) -> Any:
        body = yield Req("DELETE", f"/environments/{esc(environment_id)}/vars/{esc(key)}")
        return models.EnvironmentResponse.from_dict(body)


class SecretFiles(_Resource):
    @op
    def set(self, environment_id: str, path: str, contents: str) -> Any:
        body = yield Req("PUT", f"/environments/{esc(environment_id)}/secret-files", json={"path": path, "contents": contents})
        return models.EnvironmentResponse.from_dict(body)

    @op
    def delete(self, environment_id: str, path: str) -> Any:
        body = yield Req("DELETE", f"/environments/{esc(environment_id)}/secret-files", params=query(path=path))
        return models.EnvironmentResponse.from_dict(body)


class EnvironmentRepos(_Resource):
    @op
    def add(self, environment_id: str, repository_id: str, *, base_branch: Optional[str] = None, setup_script: Optional[str] = None,
            setup_blocking: Optional[bool] = None, path: Optional[str] = None) -> Any:
        payload = clean({"repositoryId": repository_id, "baseBranch": base_branch, "setupScript": setup_script,
                         "setupBlocking": setup_blocking, "path": path})
        body = yield Req("POST", f"/environments/{esc(environment_id)}/repos", json=payload)
        return models.EnvironmentResponse.from_dict(body)

    @op
    def remove(self, environment_id: str, repository_id: str) -> Any:
        body = yield Req("DELETE", f"/environments/{esc(environment_id)}/repos/{esc(repository_id)}")
        return models.EnvironmentResponse.from_dict(body)

    @op
    def available(self, *, q: Optional[str] = None, sync: bool = False) -> Any:
        """GitHub repositories you can add."""
        body = yield Req("GET", "/repos", params=query(q=q, sync=sync))
        return models.RepoList.from_dict(body).repositories


class Environments(_Resource):
    """ship.environments: env vars, secret files, repos, setup script and harness config for new sandboxes."""

    def __init__(self, ship: "_ShipBase") -> None:
        super().__init__(ship)
        self.vars = EnvironmentVars(ship)
        self.secret_files = SecretFiles(ship)
        self.repos = EnvironmentRepos(ship)

    @op
    def list(self) -> Any:
        body = yield Req("GET", "/environments")
        return models.EnvironmentList.from_dict(body).environments

    @op
    def create(self, name: str, **kwargs: Any) -> Any:
        """Create an environment; extra keyword arguments are applied with update()."""
        body = yield Req("POST", "/environments", json={"name": name})
        env = models.EnvironmentResponse.from_dict(body).environment
        if kwargs and env is not None:
            body = yield Req("PUT", "/environments/" + esc(env.id), json=_env_body(kwargs))
            env = models.EnvironmentResponse.from_dict(body).environment
        return env

    @op
    def get(self, environment_id: str) -> Any:
        body = yield Req("GET", "/environments/" + esc(environment_id))
        return models.EnvironmentResponse.from_dict(body).environment

    @op
    def update(self, environment_id: str, **kwargs: Any) -> Any:
        """Update fields (snake_case of UpdateEnvironmentRequest). Creates a new version."""
        body = yield Req("PUT", "/environments/" + esc(environment_id), json=_env_body(kwargs))
        return models.EnvironmentResponse.from_dict(body)

    @op
    def delete(self, environment_id: str) -> Any:
        body = yield Req("DELETE", "/environments/" + esc(environment_id))
        return models.EnvironmentResponse.from_dict(body)

    @op
    def upgrade(self, environment_id: str, sandbox_ids: Optional[List[str]] = None) -> Any:
        """Move sandboxes (all, or the given ids) to the latest environment version."""
        body = yield Req("POST", f"/environments/{esc(environment_id)}/upgrade", json=clean({"sandboxIds": sandbox_ids}))
        return models.UpgradeResponse.from_dict(body)


class CredentialProfiles(_Resource):
    @op
    def list(self) -> Any:
        body = yield Req("GET", "/credential-profiles")
        return models.CredentialProfileList.from_dict(body).profiles

    @op
    def create(self, name: str, *, copy_from: Optional[str] = None) -> Any:
        body = yield Req("POST", "/credential-profiles", json=clean({"name": name, "copyFrom": copy_from}))
        return models.CredentialProfileResponse.from_dict(body).profile

    @op
    def update(self, profile: str, *, name: Optional[str] = None, is_default: Optional[bool] = None) -> Any:
        body = yield Req("PUT", "/credential-profiles/" + esc(profile), json=clean({"name": name, "isDefault": is_default}))
        return models.CredentialProfileResponse.from_dict(body).profile

    @op
    def delete(self, profile: str) -> Any:
        yield Req("DELETE", "/credential-profiles/" + esc(profile))


class CredentialKeys(_Resource):
    @op
    def set(self, profile: str, credential: str, value: str, *, keep_current: bool = False) -> Any:
        """Set a credential such as anthropic-api-key or openai-api-key."""
        body = yield Req("PUT", f"/credential-profiles/{esc(profile)}/keys/{esc(credential)}",
                         json=clean({"value": value, "keepCurrent": keep_current or None}))
        return models.CredentialProfileResponse.from_dict(body).profile

    @op
    def delete(self, profile: str, credential: str) -> Any:
        body = yield Req("DELETE", f"/credential-profiles/{esc(profile)}/keys/{esc(credential)}")
        return models.CredentialProfileResponse.from_dict(body).profile


class CredentialAccounts(_Resource):
    @op
    def list(self, profile: str, credential: str) -> Any:
        body = yield Req("GET", f"/credential-profiles/{esc(profile)}/accounts/{esc(credential)}")
        return models.CredentialAccountsResponse.from_dict(body).accounts

    @op
    def add(self, profile: str, credential: str, value: str, *, keep_current: bool = False) -> Any:
        body = yield Req("POST", f"/credential-profiles/{esc(profile)}/accounts/{esc(credential)}",
                         json=clean({"value": value, "keepCurrent": keep_current or None}))
        return models.CredentialAccountsResponse.from_dict(body).accounts

    @op
    def activate(self, profile: str, credential: str, account_id: str) -> Any:
        body = yield Req("PUT", f"/credential-profiles/{esc(profile)}/accounts/{esc(credential)}/{esc(account_id)}/active", json={})
        return models.CredentialAccountsResponse.from_dict(body).accounts

    @op
    def remove(self, profile: str, credential: str, account_id: str) -> Any:
        body = yield Req("DELETE", f"/credential-profiles/{esc(profile)}/accounts/{esc(credential)}/{esc(account_id)}")
        return models.CredentialAccountsResponse.from_dict(body).accounts


class CustomAPIs(_Resource):
    @op
    def set(self, profile: str, name: str, value: str, *, base_url: str) -> Any:
        """Add an OpenAI-compatible API (key + base URL) under a name."""
        body = yield Req("PUT", f"/credential-profiles/{esc(profile)}/custom-apis/{esc(name)}", json={"value": value, "baseUrl": base_url})
        return models.CredentialProfileResponse.from_dict(body).profile

    @op
    def delete(self, profile: str, name: str) -> Any:
        body = yield Req("DELETE", f"/credential-profiles/{esc(profile)}/custom-apis/{esc(name)}")
        return models.CredentialProfileResponse.from_dict(body).profile


class Credentials(_Resource):
    """ship.credentials: AI credentials for integrated agents and the AI proxy."""

    def __init__(self, ship: "_ShipBase") -> None:
        super().__init__(ship)
        self.profiles = CredentialProfiles(ship)
        self.keys = CredentialKeys(ship)
        self.accounts = CredentialAccounts(ship)
        self.custom_apis = CustomAPIs(ship)


class AIProxy(_Resource):
    @op
    def get(self) -> Any:
        body = yield Req("GET", "/ai-proxy")
        return models.AIProxyInfo.from_dict(body)

    @op
    def set(self, enabled: bool) -> Any:
        body = yield Req("PUT", "/ai-proxy", json={"enabled": enabled})
        return models.AIProxyInfo.from_dict(body)


class AI(_Resource):
    """ship.ai: AI proxy settings, usage, per-sandbox access and the model catalog."""

    def __init__(self, ship: "_ShipBase") -> None:
        super().__init__(ship)
        self.proxy = AIProxy(ship)

    @op
    def usage(self, *, days: Optional[int] = None, profile: Optional[str] = None, sandbox_id: Optional[str] = None) -> Any:
        if sandbox_id:
            body = yield Req("GET", _ops.sb_path(sandbox_id, "ai-usage"), params=query(days=days))
            return models.SandboxAIUsage.from_dict(body)
        body = yield Req("GET", "/ai-usage", params=query(days=days, profile=profile))
        return models.AIUsage.from_dict(body)

    @op
    def set_access(self, sandbox_id: str, *, blocked: bool) -> Any:
        yield Req("PUT", _ops.sb_path(sandbox_id, "ai-access"), json={"blocked": blocked})

    @op
    def models(self) -> Any:
        """Integrated agent providers and their models (ProviderModels)."""
        body = yield Req("GET", "/provider-models")
        return models.ProviderModels.from_dict(body)


class APIKeys(_Resource):
    """ship.api_keys: scoped API keys."""

    @op
    def list(self) -> Any:
        body = yield Req("GET", "/api-keys")
        return models.APIKeyList.from_dict(body)

    @op
    def create(self, name: str, *, preset: Optional[str] = None, actions: Optional[List[str]] = None,
               sandbox_ids: Optional[List[str]] = None, environment_ids: Optional[List[str]] = None, ttl: Optional[str] = None) -> Any:
        """Create a key. The secret (ship_...) is only in this response: APIKeyResponse.secret."""
        payload = clean({"name": name, "preset": preset, "actions": actions, "sandboxIds": sandbox_ids,
                         "environmentIds": environment_ids, "ttl": ttl})
        body = yield Req("POST", "/api-keys/scoped", json=payload)
        return models.APIKeyResponse.from_dict(body)

    @op
    def delete(self, api_key_id: str) -> Any:
        body = yield Req("DELETE", "/api-keys/" + esc(api_key_id))
        return models.APIKeyResponse.from_dict(body)

    @op
    def rotate(self, api_key_id: str) -> Any:
        body = yield Req("POST", f"/api-keys/{esc(api_key_id)}/rotate", json={})
        return models.APIKeyResponse.from_dict(body)

    @op
    def usage(self, api_key_id: str) -> Any:
        body = yield Req("GET", f"/api-keys/{esc(api_key_id)}/usage")
        return models.APIKeyUsage.from_dict(body)


class Webhooks(_Resource):
    """ship.webhooks. Verify deliveries with ship_sdk.verify_webhook."""

    @op
    def list(self) -> Any:
        body = yield Req("GET", "/webhooks")
        return models.WebhookList.from_dict(body).webhooks

    @op
    def create(self, url: str, events: List[str], *, name: Optional[str] = None) -> Any:
        """Create a webhook. The signing secret (whsec_...) is only in this response: WebhookResponse.secret."""
        body = yield Req("POST", "/webhooks", json=clean({"url": url, "events": events, "name": name}))
        return models.WebhookResponse.from_dict(body)

    @op
    def get(self, webhook_id: str) -> Any:
        body = yield Req("GET", "/webhooks/" + esc(webhook_id))
        return models.WebhookResponse.from_dict(body).webhook

    @op
    def update(self, webhook_id: str, *, url: Optional[str] = None, events: Optional[List[str]] = None, name: Optional[str] = None) -> Any:
        body = yield Req("PATCH", "/webhooks/" + esc(webhook_id), json=clean({"url": url, "events": events, "name": name}))
        return models.WebhookResponse.from_dict(body).webhook

    @op
    def delete(self, webhook_id: str) -> Any:
        yield Req("DELETE", "/webhooks/" + esc(webhook_id))

    @op
    def rotate(self, webhook_id: str) -> Any:
        body = yield Req("POST", f"/webhooks/{esc(webhook_id)}/rotate", json={})
        return models.WebhookResponse.from_dict(body)


class Telemetry(_Resource):
    """ship.telemetry: OpenTelemetry (OTLP/HTTP) export of sandbox metrics and logs."""

    @op
    def get(self) -> Any:
        body = yield Req("GET", "/telemetry")
        return models.TelemetryResponse.from_dict(body)

    @op
    def set(self, endpoint: str, *, headers: Optional[Dict[str, str]] = None) -> Any:
        body = yield Req("PUT", "/telemetry", json=clean({"endpoint": endpoint, "headers": headers}))
        return models.TelemetryResponse.from_dict(body)

    @op
    def delete(self) -> Any:
        body = yield Req("DELETE", "/telemetry")
        return models.TelemetryResponse.from_dict(body)


class Orgs(_Resource):
    """ship.orgs: organizations, the active org, members and invites."""

    @op
    def list(self) -> Any:
        body = yield Req("GET", "/orgs")
        return models.OrgList.from_dict(body).orgs

    @op
    def create(self, name: str) -> Any:
        body = yield Req("POST", "/orgs", json={"name": name})
        return models.OrgResponse.from_dict(body).org

    @op
    def update(self, org: str, *, name: Optional[str] = None, new_sandboxes_private: Optional[bool] = None) -> Any:
        body = yield Req("PATCH", "/orgs/" + esc(org), json=clean({"name": name, "newSandboxesPrivate": new_sandboxes_private}))
        return models.OrgResponse.from_dict(body).org

    @op
    def set_active(self, org: Optional[str]) -> Any:
        """Select the sticky active org (None = your personal account)."""
        body = yield Req("PATCH", "/orgs/active", json={"org": org})
        return models.ActiveOrgResponse.from_dict(body).active

    @op
    def members(self, org: str) -> Any:
        body = yield Req("GET", f"/orgs/{esc(org)}/members")
        return models.OrgMembers.from_dict(body).members

    @op
    def invite(self, org: str, *, login: Optional[str] = None, email: Optional[str] = None, role: Optional[str] = None) -> Any:
        body = yield Req("POST", f"/orgs/{esc(org)}/invites", json=clean({"login": login, "email": email, "role": role}))
        return models.InviteResponse.from_dict(body)

    @op
    def join(self, invite_code: str) -> Any:
        body = yield Req("POST", "/orgs/join", json={"inviteCode": invite_code})
        return models.OrgResponse.from_dict(body).org

    @op
    def update_member(self, org: str, user_id: str, *, role: Optional[str] = None, usage_cap_dollars: Optional[float] = None) -> Any:
        yield Req("PUT", f"/orgs/{esc(org)}/members/{esc(user_id)}", json=clean({"role": role, "usageCapDollars": usage_cap_dollars}))

    @op
    def remove_member(self, org: str, user_id: str) -> Any:
        yield Req("DELETE", f"/orgs/{esc(org)}/members/{esc(user_id)}")


class DataRetentionResource(_Resource):
    """ship.data_retention: zero data retention and snapshot/monitoring switches."""

    @op
    def get(self) -> Any:
        body = yield Req("GET", "/account/data-retention")
        return models.DataRetention.from_dict(body)

    @op
    def update(self, *, enabled: Optional[bool] = None, snapshots_off: Optional[bool] = None, monitoring_off: Optional[bool] = None,
               confirmation: Optional[str] = None) -> Any:
        payload = clean({"enabled": enabled, "snapshotsOff": snapshots_off, "monitoringOff": monitoring_off, "confirmation": confirmation})
        body = yield Req("PATCH", "/account/data-retention", json=payload)
        return models.DataRetention.from_dict(body)


class Deletions(_Resource):
    @op
    def get(self, operation_id: str) -> Any:
        body = yield Req("GET", "/deletion-operations/" + esc(operation_id))
        return models.DeletionResponse.from_dict(body).operation

    @op
    def wait(self, operation_id: str, *, timeout: Optional[float] = 600) -> Any:
        return (yield from _ops.wait_deletion(operation_id, timeout, self._ship.poll_interval))
