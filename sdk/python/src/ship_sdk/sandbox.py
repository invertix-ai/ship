"""Sandbox handles: one object per sandbox with commands, files, ports, agents and lifecycle."""

from __future__ import annotations

import base64
import io
import os
import tarfile
import time
from dataclasses import dataclass
from pathlib import Path
from typing import TYPE_CHECKING, Any, Callable, Dict, List, Optional, Union

from . import _ops, errors, models
from ._core import CloseStream, Emit, OpenStream, ReadLine, Req, Sleep, clean, esc, op, query, stream_op

if TYPE_CHECKING:  # pragma: no cover
    from .client import _ShipBase

# Writes larger than this go as raw bytes (PUT /artifacts) instead of a base64 JSON body.
RAW_UPLOAD_THRESHOLD = 4 * 1024 * 1024
NDJSON = "application/x-ndjson"


@dataclass
class CommandOutput:
    """Result of run_command: the collected output of a detached command once it exited."""

    command_id: str
    process_id: int
    exit_code: Optional[int]
    stdout: str
    stderr: str
    signal: Optional[str] = None
    timed_out: bool = False

    @property
    def success(self) -> bool:
        return self.exit_code == 0


def _check(result: Any, check: bool) -> Any:
    if check and getattr(result, "exit_code", 0) != 0:
        raise errors.CommandError(result)
    return result


def _command_body(command: str, cwd=None, env=None, user=None, timeout=None, stdin=None, **extra: Any) -> Dict[str, Any]:
    body = clean({"command": command, "cwd": cwd, "env": env, "user": user, "timeoutSeconds": timeout, "stdin": stdin})
    body.update({k: v for k, v in extra.items() if v})
    return body


class Command:
    """A detached command (from Sandbox.spawn)."""

    def __init__(self, sandbox: "Sandbox", process_id: int, command_id: str = "", info: Optional[models.DetachedCommand] = None) -> None:
        self.sandbox = sandbox
        self._ship = sandbox._ship
        self.process_id = process_id
        self.command_id = command_id
        self.info = info

    def __repr__(self) -> str:
        return f"Command(sandbox={self.sandbox.id!r}, process_id={self.process_id}, command_id={self.command_id!r})"

    def _path(self, *rest: str) -> str:
        return _ops.sb_path(self.sandbox.id, "commands", self.process_id, *rest)

    @op
    def status(self, *, tail_bytes: Optional[int] = None, stdout_offset: Optional[int] = None, stderr_offset: Optional[int] = None):
        """Current state and output (CommandStatus)."""
        body = yield Req("GET", self._path(), params=query(tailBytes=tail_bytes, stdoutOffset=stdout_offset, stderrOffset=stderr_offset))
        return models.CommandStatus.from_dict(body)

    @stream_op
    def stream(self, *, stdout_offset: int = 0, stderr_offset: int = 0):
        """Iterate CommandStreamEvent objects from the given offsets until the command exits."""
        yield from _attach(self, stdout_offset, stderr_offset, emit=True)

    @op
    def wait(self, *, on_stdout: Optional[Callable[[str], Any]] = None, on_stderr: Optional[Callable[[str], Any]] = None):
        """Attach until exit and return a CommandOutput with all output."""
        return (yield from _attach(self, 0, 0, emit=False, on_stdout=on_stdout, on_stderr=on_stderr))

    @op
    def kill(self):
        body = yield Req("DELETE", self._path())
        return models.CommandStopped.from_dict(body)

    @op
    def write(self, data: Union[str, bytes], *, close: bool = False):
        """Write to stdin (the command must have been spawned with keep_stdin=True)."""
        if isinstance(data, bytes):
            payload = {"data": base64.b64encode(data).decode(), "encoding": "base64", "close": close}
        else:
            payload = {"data": data, "close": close}
        yield Req("POST", self._path("stdin"), json=payload)

    @op
    def close_stdin(self):
        yield Req("POST", self._path("stdin"), json={"data": "", "close": True})


def _attach(cmd: Command, so: int, se: int, *, emit: bool, on_stdout=None, on_stderr=None):
    """Follow a detached command's NDJSON stream, reconnecting from offsets until it exits."""
    out: List[str] = []
    err: List[str] = []
    exit_ev: Optional[models.CommandStreamEvent] = None
    reconnects = 0
    while exit_ev is None:
        req = Req("GET", cmd._path("stream"), params=query(stdoutOffset=so, stderrOffset=se), accept=NDJSON, timeout=3600)
        stream = yield OpenStream(req)
        while True:
            line = yield ReadLine(stream)
            if line is None:
                break
            ev = models.CommandStreamEvent.from_dict(line)
            if ev.type in ("stdout", "stderr"):
                size = len(ev.data.encode())
                if ev.type == "stdout":
                    so = ev.next_offset or so + size
                    out.append(ev.data)
                    if on_stdout:
                        on_stdout(ev.data)
                else:
                    se = ev.next_offset or se + size
                    err.append(ev.data)
                    if on_stderr:
                        on_stderr(ev.data)
            elif ev.type == "attached":
                so = ev.stdout_offset or so
                se = ev.stderr_offset or se
            if emit:
                yield Emit(ev)
            if ev.type == "exit":
                exit_ev = ev
                break
            if ev.type == "error":
                raise errors.ShipError(f"command stream error: {ev.error or ev.message}")
            if ev.type == "reconnect":
                break
        yield CloseStream(stream)
        if exit_ev is not None:
            break
        # The stream ended without an exit event: ask for the status before reconnecting.
        st = yield from _status_gen(cmd, so, se)
        if not st.running:
            if st.stdout:
                out.append(st.stdout)
                if emit:
                    yield Emit(models.CommandStreamEvent.from_dict({"type": "stdout", "data": st.stdout, "processId": cmd.process_id}))
            if st.stderr:
                err.append(st.stderr)
                if emit:
                    yield Emit(models.CommandStreamEvent.from_dict({"type": "stderr", "data": st.stderr, "processId": cmd.process_id}))
            exit_ev = models.CommandStreamEvent.from_dict(
                {"type": "exit", "processId": cmd.process_id, "exitCode": st.exit_code, "signal": st.signal, "status": st.status}
            )
            if emit:
                yield Emit(exit_ev)
            break
        reconnects += 1
        yield Sleep(min(2.0, 0.2 * reconnects))
    return CommandOutput(
        command_id=cmd.command_id,
        process_id=cmd.process_id,
        exit_code=exit_ev.exit_code,
        stdout="".join(out),
        stderr="".join(err),
        signal=exit_ev.signal,
        timed_out=exit_ev.timed_out,
    )


def _status_gen(cmd: Command, so: int, se: int):
    body = yield Req("GET", cmd._path(), params=query(stdoutOffset=so, stderrOffset=se))
    return models.CommandStatus.from_dict(body)


class Files:
    """File operations inside a sandbox (sandbox.files)."""

    def __init__(self, sandbox: "Sandbox") -> None:
        self.sandbox = sandbox
        self._ship = sandbox._ship

    def _p(self, *rest: str) -> str:
        return _ops.sb_path(self.sandbox.id, "files", *rest)

    @op
    def read(self, path: str) -> Any:
        """Read a text file (UTF-8)."""
        body = yield Req("GET", self._p(), params=query(path=path))
        fc = models.FileContent.from_dict(body)
        if fc.encoding == "base64":
            return base64.b64decode(fc.content).decode("utf-8", errors="replace")
        return fc.content

    @op
    def read_bytes(self, path: str) -> Any:
        body = yield Req("GET", self._p(), params=query(path=path, encoding="base64"))
        fc = models.FileContent.from_dict(body)
        return base64.b64decode(fc.content) if fc.encoding == "base64" else fc.content.encode()

    @op
    def write(self, path: str, content: Union[str, bytes], *, mode: Optional[str] = None) -> Any:
        """Write a file, creating parent directories. Bytes are sent base64 encoded."""
        return (yield from self._write(path, content, mode))

    def _write(self, path: str, content: Union[str, bytes], mode: Optional[str]):
        if isinstance(content, bytes) and len(content) > RAW_UPLOAD_THRESHOLD:
            return (yield from self._put_raw(path, content, mode))
        if isinstance(content, bytes):
            payload = {"path": path, "content": base64.b64encode(content).decode(), "encoding": "base64"}
        else:
            payload = {"path": path, "content": content}
        if mode:
            payload["mode"] = mode
        body = yield Req("PUT", self._p(), json=payload)
        return models.FileWritten.from_dict(body)

    def _put_raw(self, path: str, data: bytes, mode: Optional[str], extract: bool = False):
        """PUT raw bytes to /artifacts (no size limit). extract=True unpacks a tar into path."""
        yield Req("PUT", _ops.sb_path(self.sandbox.id, "artifacts"), params=query(path=path, extract=extract), content=data,
                  headers={"Content-Type": "application/x-tar" if extract else "application/octet-stream"}, timeout=3600)
        if mode:
            yield Req("POST", self._p("permissions"), json={"path": path, "mode": mode})
        return models.FileWritten.from_dict({"path": path, "size": len(data), "encoding": "base64", "success": True})

    @op
    def list(self, path: str = ".") -> Any:
        """List a directory: a list of FileInfo."""
        body = yield Req("GET", self._p("list"), params=query(path=path))
        return models.FileList.from_dict(body).files

    @op
    def info(self, path: str) -> Any:
        body = yield Req("GET", self._p("info"), params=query(path=path))
        return models.FileInfo.from_dict(body)

    @op
    def exists(self, path: str) -> Any:
        try:
            yield Req("GET", self._p("info"), params=query(path=path))
        except errors.NotFoundError:
            return False
        return True

    @op
    def search(self, pattern: str, path: str = ".") -> Any:
        """Find files whose names match a glob. Returns a list of paths."""
        body = yield Req("GET", self._p("search"), params=query(path=path, pattern=pattern))
        return models.FileSearch.from_dict(body).files

    @op
    def find(self, pattern: str, path: str = ".", *, regex: bool = False) -> Any:
        """Find text in files. Returns a list of FindMatch."""
        body = yield Req("GET", self._p("find"), params=query(path=path, pattern=pattern, regex=regex))
        return models.FileFind.from_dict(body).matches

    @op
    def mkdir(self, path: str, *, mode: Optional[str] = None) -> Any:
        body = yield Req("POST", self._p("folder"), json=clean({"path": path, "mode": mode}))
        return models.FileInfo.from_dict(body)

    @op
    def move(self, source: str, destination: str, *, overwrite: bool = False) -> Any:
        body = yield Req("POST", self._p("move"), json={"source": source, "destination": destination, "overwrite": overwrite})
        return models.MoveResponse.from_dict(body)

    @op
    def chmod(self, path: str, mode: str) -> Any:
        body = yield Req("POST", self._p("permissions"), json={"path": path, "mode": mode})
        return models.FileInfo.from_dict(body)

    @op
    def replace(self, paths: Union[str, List[str]], pattern: str, new_value: str) -> Any:
        """Replace literal text in files. Returns a list of ReplaceResult."""
        if isinstance(paths, str):
            paths = [paths]
        body = yield Req("POST", self._p("replace"), json={"paths": paths, "pattern": pattern, "newValue": new_value})
        return models.ReplaceResponse.from_dict(body).results

    @op
    def delete(self, path: str, *, recursive: bool = False) -> Any:
        yield Req("DELETE", self._p(), params=query(path=path, recursive=recursive))

    @op
    def download_url(self, path: str, *, ttl_seconds: Optional[int] = None) -> Any:
        body = yield Req("POST", self._p("download-url"), json=clean({"path": path, "ttlSeconds": ttl_seconds}))
        return models.SignedURL.from_dict(body)

    @op
    def upload_url(self, path: str, *, ttl_seconds: Optional[int] = None) -> Any:
        body = yield Req("POST", self._p("upload-url"), json=clean({"path": path, "ttlSeconds": ttl_seconds}))
        return models.SignedURL.from_dict(body)

    @op
    def upload(self, local_path: Union[str, os.PathLike], remote_path: str, *, mode: Optional[str] = None) -> Any:
        """Copy a local file into the sandbox (raw bytes, no size limit)."""
        data = Path(local_path).read_bytes()
        return (yield from self._put_raw(remote_path, data, mode))

    @op
    def upload_dir(self, local_dir: Union[str, os.PathLike], remote_dir: str) -> Any:
        """Copy a local directory tree into the sandbox in one request (a tar unpacked there). Returns the file count."""
        data, count = _tar_dir(Path(local_dir))
        yield from self._put_raw(remote_dir, data, None, extract=True)
        return count

    @op
    def download(self, remote_path: str, local_path: Union[str, os.PathLike, None] = None) -> Any:
        """Read a file as bytes (raw, no size limit); also write it to local_path when given."""
        data = yield from self._raw(remote_path)
        if local_path is not None:
            Path(local_path).parent.mkdir(parents=True, exist_ok=True)
            Path(local_path).write_bytes(data)
        return data

    def _raw(self, path: str):
        return (yield Req("GET", _ops.sb_path(self.sandbox.id, "artifacts"), params=query(path=path), raw=True, accept="*/*", timeout=3600))

    @op
    def download_dir(self, remote_dir: str, local_dir: Union[str, os.PathLike]) -> Any:
        """Copy a sandbox directory tree to a local directory (one tar download). Returns the file count."""
        data = yield from self._raw(remote_dir)
        return _untar(data, Path(local_dir))


def _tar_dir(root: Path) -> "tuple[bytes, int]":
    buf = io.BytesIO()
    count = 0
    with tarfile.open(fileobj=buf, mode="w") as tf:
        for p in sorted(root.rglob("*")):
            if p.is_symlink() or not (p.is_file() or p.is_dir()):
                continue
            tf.add(str(p), arcname=p.relative_to(root).as_posix(), recursive=False)
            count += p.is_file()
    return buf.getvalue(), count


def _untar(data: bytes, dest: Path) -> int:
    """Extract a tar safely: regular files and directories only, nothing outside dest."""
    dest.mkdir(parents=True, exist_ok=True)
    root = dest.resolve()
    count = 0
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:*") as tf:
        for m in tf.getmembers():
            target = (root / m.name).resolve()
            if target != root and root not in target.parents:
                raise errors.ShipError(f"refusing tar entry outside the target directory: {m.name}")
            if m.isdir():
                target.mkdir(parents=True, exist_ok=True)
            elif m.isfile():
                target.parent.mkdir(parents=True, exist_ok=True)
                src = tf.extractfile(m)
                target.write_bytes(src.read() if src else b"")
                count += 1
    return count


class Network:
    """Network policy of a sandbox (sandbox.network)."""

    def __init__(self, sandbox: "Sandbox") -> None:
        self.sandbox = sandbox
        self._ship = sandbox._ship

    @op
    def get(self) -> Any:
        body = yield Req("GET", _ops.sb_path(self.sandbox.id, "network"))
        return models.NetworkResponse.from_dict(body)

    @op
    def set(self, mode: Optional[str] = None, *, allow: Optional[List[str]] = None, inbound: Optional[str] = None,
            inbound_allow: Optional[List[str]] = None, inbound_allow_add: Optional[List[str]] = None) -> Any:
        """Change the policy: mode open | deny | allow (allow = only the allow list)."""
        payload = _ops.network_body(mode, allow, inbound, inbound_allow, inbound_allow_add) or {}
        body = yield Req("PUT", _ops.sb_path(self.sandbox.id, "network"), json=payload)
        return models.NetworkResponse.from_dict(body)


class Sandbox:
    """A handle on one sandbox.

    Attribute reads fall through to the last fetched models.Sandbox (``sb.state``, ``sb.name``,
    ``sb.url`` ...). Call ``refresh()`` to fetch it again. Used as a context manager the
    sandbox is deleted on exit (set ``on_exit="stop"`` to stop it instead, or ``None`` to keep it).
    """

    def __init__(self, ship: "_ShipBase", data: Union[models.Sandbox, str], *, on_exit: Optional[str] = "delete") -> None:
        self._ship = ship
        if isinstance(data, str):
            self.id = data
            self.data: Optional[models.Sandbox] = None
        else:
            self.id = data.id
            self.data = data
        self.on_exit = on_exit
        self.files = Files(self)
        self.network = Network(self)

    def __getattr__(self, name: str) -> Any:
        data = self.__dict__.get("data")
        if data is not None and not name.startswith("_") and hasattr(data, name):
            return getattr(data, name)
        raise AttributeError(f"Sandbox has no attribute {name!r}" + (" (call refresh() first)" if data is None else ""))

    def __repr__(self) -> str:
        state = self.data.state if self.data else "?"
        return f"Sandbox(id={self.id!r}, state={state!r})"

    def _p(self, *rest: Any) -> str:
        return _ops.sb_path(self.id, *rest)

    def _set(self, sb: Optional[models.Sandbox]) -> "Sandbox":
        if sb is not None and sb.id:
            self.data = sb
        return self

    # ------------------------------------------------------------ lifecycle

    @op
    def refresh(self) -> Any:
        """Fetch the sandbox again. Returns self."""
        sb = yield from _ops.get_sandbox(self.id)
        return self._set(sb)

    @op
    def wait_ready(self, timeout: Optional[float] = 600) -> Any:
        """Wait until the sandbox is ready (state ready, idle or running). Returns self."""
        sb = yield from _ops.wait_state(self.id, _ops.LIVE_STATES, timeout, self._ship.poll_interval, "ready")
        return self._set(sb)

    @op
    def update(self, *, name: Optional[str] = None, labels: Optional[Dict[str, str]] = None, ttl_seconds: Optional[int] = None,
               no_auto_stop: Optional[bool] = None, subdomain: Optional[str] = None) -> Any:
        payload = clean({"name": name, "labels": labels, "subdomain": subdomain})
        payload.update(_ops.ttl_fields(ttl_seconds, no_auto_stop))
        body = yield Req("PATCH", self._p(), json=payload)
        return self._set(models.Sandbox.from_dict(body.get("sandbox") or {}))

    @op
    def stop(self, *, wait: bool = True, force: bool = False, timeout: Optional[float] = 600) -> Any:
        """Stop the sandbox (the disk is kept). With wait, return once it is archived. Returns self."""
        body = yield Req("POST", self._p("stop"), json={"force": force} if force else {})
        res = models.LifecycleResponse.from_dict(body)
        if res.sandbox:
            self._set(res.sandbox)
        if wait:
            sb = yield from _ops.wait_state(self.id, _ops.STOPPED_STATES, timeout, self._ship.poll_interval, "stopped")
            self._set(sb)
        return self

    @op
    def resume(self, *, wait: bool = True, timeout: Optional[float] = 600, type: Optional[str] = None,
               env: Optional[Dict[str, str]] = None, environment: Optional[str] = None, no_env: bool = False,
               ttl_seconds: Optional[int] = None, no_auto_stop: Optional[bool] = None, fail_fast: bool = False) -> Any:
        payload = clean({"type": type, "env": env, "environment": environment, "noEnv": no_env or None, "failFast": fail_fast or None})
        payload.update(_ops.ttl_fields(ttl_seconds, no_auto_stop))
        body = yield Req("POST", self._p("resume"), json=payload)
        res = models.LifecycleResponse.from_dict(body)
        if res.sandbox:
            self._set(res.sandbox)
        if wait:
            sb = yield from _ops.wait_state(self.id, _ops.LIVE_STATES, timeout, self._ship.poll_interval, "ready")
            self._set(sb)
        return self

    @op
    def fork(self, *, name: Optional[str] = None, labels: Optional[Dict[str, str]] = None, wait: bool = True,
             timeout: Optional[float] = 600, idempotency_key: Optional[str] = None, **kwargs: Any) -> Any:
        """Fork this sandbox (from its newest snapshot). Returns the new Sandbox handle."""
        return (yield from self._ship.sandboxes._fork(self.id, name=name, labels=labels, wait=wait, timeout=timeout,
                                                       idempotency_key=idempotency_key, **kwargs))

    @op
    def delete(self, *, wait: bool = False, timeout: Optional[float] = 600) -> Any:
        """Delete the sandbox and its data. Returns the DeletionResponse."""
        return (yield from self._ship.sandboxes._delete(self.id, wait=wait, timeout=timeout))

    @op
    def usage(self, *, since: Optional[str] = None, until: Optional[str] = None) -> Any:
        body = yield Req("GET", self._p("usage"), params=query(since=since, until=until))
        return models.SandboxUsageResponse.from_dict(body)

    @op
    def share(self) -> Any:
        """Make the sandbox visible to your org (visibility shared). Returns self."""
        body = yield Req("POST", self._p("share"), json={})
        return self._set(models.Sandbox.from_dict(body.get("sandbox") or {}))

    @op
    def unshare(self) -> Any:
        body = yield Req("POST", self._p("unshare"), json={})
        return self._set(models.Sandbox.from_dict(body.get("sandbox") or {}))

    @op
    def recover(self) -> Any:
        body = yield Req("POST", self._p("recover"), json={})
        return models.SimpleResponse.from_dict(body)

    # ------------------------------------------------------------ commands

    @op
    def exec(self, command: str, *, cwd: Optional[str] = None, env: Optional[Dict[str, str]] = None, user: Optional[str] = None,
             timeout: Optional[int] = None, stdin: Optional[str] = None, check: bool = False) -> Any:
        """Run a command with bash -lc and wait for it. Returns CommandResult (exit_code, stdout, stderr).

        With check=True a non-zero exit raises CommandError.
        """
        body = yield Req("POST", self._p("commands"), json=_command_body(command, cwd, env, user, timeout, stdin),
                         timeout=(timeout or 3600) + 30)
        return _check(models.CommandResult.from_dict(body), check)

    @op
    def spawn(self, command: str, *, cwd: Optional[str] = None, env: Optional[Dict[str, str]] = None, user: Optional[str] = None,
              timeout: Optional[int] = None, stdin: Optional[str] = None, keep_stdin: bool = False) -> Any:
        """Start a detached command and return a Command handle at once."""
        body = yield Req("POST", self._p("commands"),
                         json=_command_body(command, cwd, env, user, timeout, stdin, detached=True, keepStdin=keep_stdin))
        info = models.DetachedCommand.from_dict(body)
        return Command(self, info.process_id, info.command_id, info)

    @op
    def run_command(self, command: str, *, cwd: Optional[str] = None, env: Optional[Dict[str, str]] = None,
                    user: Optional[str] = None, timeout: Optional[int] = None, stdin: Optional[str] = None,
                    on_stdout: Optional[Callable[[str], Any]] = None, on_stderr: Optional[Callable[[str], Any]] = None,
                    check: bool = False) -> Any:
        """Start a detached command and stay attached until it exits (survives dropped connections).

        Returns CommandOutput. Use this for long commands; use exec for short ones.
        """
        body = yield Req("POST", self._p("commands"), json=_command_body(command, cwd, env, user, timeout, stdin, detached=True))
        info = models.DetachedCommand.from_dict(body)
        cmd = Command(self, info.process_id, info.command_id, info)
        result = yield from _attach(cmd, 0, 0, emit=False, on_stdout=on_stdout, on_stderr=on_stderr)
        return _check(result, check)

    @stream_op
    def stream(self, command: str, *, cwd: Optional[str] = None, env: Optional[Dict[str, str]] = None, user: Optional[str] = None,
               timeout: Optional[int] = None, stdin: Optional[str] = None):
        """Run a command and iterate its CommandStreamEvent objects (stdout, stderr, heartbeat, exit)."""
        req = Req("POST", self._p("commands"), json=_command_body(command, cwd, env, user, timeout, stdin, stream=True),
                  accept=NDJSON, timeout=(timeout or 3600) + 30, retry=False)
        stream = yield OpenStream(req)
        while True:
            line = yield ReadLine(stream)
            if line is None:
                return
            ev = models.CommandStreamEvent.from_dict(line)
            yield Emit(ev)
            if ev.type in ("exit", "error"):
                return

    def command(self, process_id: int) -> Command:
        """A handle on an existing detached command."""
        return Command(self, process_id)

    @op
    def history(self, *, mode: Optional[str] = None, q: Optional[str] = None, limit: Optional[int] = None,
                cursor: Optional[str] = None) -> Any:
        """Command history, newest first: a list of CommandRecord."""
        body = yield Req("GET", self._p("command-history"), params=query(mode=mode, q=q, limit=limit, cursor=cursor))
        return models.CommandHistoryResponse.from_dict(body).commands

    @op
    def command_record(self, command_id: str) -> Any:
        body = yield Req("GET", self._p("command-history", esc(command_id)))
        return models.CommandRecordResponse.from_dict(body).command

    @op
    def command_logs(self, command_id: str, *, stream: str = "stdout", offset: Optional[int] = None, limit: Optional[int] = None) -> Any:
        body = yield Req("GET", self._p("command-history", esc(command_id), "logs"),
                         params=query(stream=stream, offset=offset, limit=limit))
        return models.CommandLogs.from_dict(body)

    @op
    def processes(self) -> Any:
        """Running processes: a list of Process."""
        body = yield Req("GET", self._p("processes"))
        return models.ProcessList.from_dict(body).processes

    # ------------------------------------------------------------ access

    @op
    def host(self, port: int, *, public: bool = False, localhost: bool = False, title: Optional[str] = None,
             protocol: Optional[str] = None) -> Any:
        """Expose a port on a URL. Private URLs carry a ?_token=; public ones need none."""
        payload = clean({"port": port, "public": public or None, "localhost": localhost or None, "title": title, "protocol": protocol})
        body = yield Req("POST", self._p("host"), json=payload)
        return models.HostResponse.from_dict(body)

    @op
    def hosts(self) -> Any:
        body = yield Req("GET", self._p("host"))
        return models.HostListResponse.from_dict(body).ports

    @op
    def unhost(self, port: int) -> Any:
        yield Req("DELETE", self._p("host", int(port)))

    @op
    def desktop(self, *, public_access: bool = False, browser_only: bool = False, chrome_profile: Optional[str] = None,
                width: Optional[int] = None, height: Optional[int] = None, view_only: bool = False, vnc: bool = False,
                stream: Optional[str] = None, resize: bool = False) -> Any:
        """Start the desktop and return its URL (DesktopStreamResponse).

        stream: "selkies" (default: H.264 over WebSocket, low latency) or "vnc" (noVNC).
        The answer's ``stream`` says which one is served and ``novnc_url`` is the fallback.
        resize: let the browser resize the desktop to its window (default: fixed size, scaled).
        """
        payload = clean({"publicAccess": public_access or None, "browserOnly": browser_only or None, "chromeProfile": chrome_profile,
                         "width": width, "height": height, "viewOnly": view_only or None, "stream": stream,
                         "resize": resize or None})
        body = yield Req("POST", self._p("desktop"), json=payload, params=query(vnc=vnc))
        return models.DesktopStreamResponse.from_dict(body)

    @op
    def screenshot(self) -> Any:
        """PNG bytes of the desktop."""
        return (yield Req("GET", self._p("desktop", "screenshot"), raw=True, accept="image/png"))

    @op
    def ssh_key(self, public_key: str, *, user: Optional[str] = None) -> Any:
        """Authorize an SSH public key. Returns how to connect (SSHKeyResponse)."""
        body = yield Req("POST", self._p("sshkey"), json=clean({"key": public_key, "user": user}))
        return models.SSHKeyResponse.from_dict(body)

    # ------------------------------------------------------------ agents

    @op
    def prompt(self, text: str, *, provider: Optional[str] = None, model: Optional[str] = None,
               reasoning_effort: Optional[str] = None, fast: Optional[bool] = None, speed: Optional[str] = None,
               new: bool = False, conversation_id: Optional[str] = None, cwd: Optional[str] = None,
               wait: bool = True, timeout: Optional[float] = None) -> Any:
        """Send a prompt to an integrated coding agent (claude-code, codex, ...).

        With wait=True (default) poll until the run is done and return the final PromptRun
        (``run.result`` is the final assistant text). With wait=False return the queued PromptRun.
        """
        payload = clean({"prompt": text, "provider": provider, "model": model, "reasoningEffort": reasoning_effort,
                         "fast": fast, "speed": speed, "new": new or None, "conversationId": conversation_id, "cwd": cwd})
        body = yield Req("POST", self._p("prompt"), json=payload)
        res = models.PromptResponse.from_dict(body)
        run = res.prompt_run or models.PromptRun.from_dict({"promptId": res.prompt_id, "status": res.status})
        prompt_id = run.prompt_id or res.prompt_id
        if not wait or run.done:
            return run
        deadline = None if timeout is None else time.monotonic() + timeout
        delays = _ops.poll_delays(max(self._ship.poll_interval, 1.0))
        while True:
            yield Sleep(next(delays))
            body = yield Req("GET", self._p("prompts", esc(prompt_id)))
            r = models.PromptResponse.from_dict(body)
            run = r.prompt_run or run
            if run.done or run.status in ("finished", "failed", "interrupted"):
                return run
            if deadline is not None and time.monotonic() >= deadline:
                raise errors.WaitTimeoutError(f"prompt {prompt_id} not done after {timeout}s (status {run.status})")

    @op
    def prompt_status(self, prompt_id: str) -> Any:
        body = yield Req("GET", self._p("prompts", esc(prompt_id)))
        return models.PromptResponse.from_dict(body).prompt_run

    @stream_op
    def events(self, *, follow: bool = False, type: Optional[str] = None, conversation: Optional[str] = None,
               prompt: Optional[str] = None, after: Optional[str] = None, limit: Optional[int] = None):
        """Iterate agent and lifecycle events (Event), oldest first.

        With follow=True the server streams new events as they happen and the iterator never
        ends on its own: break out of the loop when you are done. Heartbeats are skipped.
        """
        if follow:
            # The stream never ends on its own: an EOF is a dropped connection, so reconnect after the last event.
            drops = 0
            while True:
                req = Req("GET", self._p("events"), params=query(follow=1, type=type, conversation=conversation, prompt=prompt, after=after),
                          accept=NDJSON, timeout=24 * 3600)
                stream = yield OpenStream(req)
                while True:
                    line = yield ReadLine(stream)
                    if line is None:
                        break
                    if line.get("type") == "heartbeat":
                        continue
                    ev = models.Event.from_dict(line)
                    after = ev.id or (str(ev.seq) if ev.seq else after)
                    drops = 0
                    yield Emit(ev)
                yield CloseStream(stream)
                drops += 1
                yield Sleep(min(5.0, 0.2 * drops))
        while True:
            body = yield Req("GET", self._p("events"), params=query(type=type, conversation=conversation, prompt=prompt, after=after, limit=limit))
            page = models.EventList.from_dict(body)
            for ev in page.events:
                yield Emit(ev)
            pi = page.page_info
            if not page.events or not pi or not pi.has_more:
                return
            after = pi.next_cursor or page.events[-1].id

    @op
    def conversations(self) -> Any:
        body = yield Req("GET", self._p("conversations"))
        return models.ConversationList.from_dict(body).conversations

    @op
    def steer(self, message: str, *, conversation: Optional[str] = None) -> Any:
        """Add a message to the running prompt."""
        body = yield Req("POST", self._p("steer"), json=clean({"message": message, "conversation": conversation}))
        return models.SteerResponse.from_dict(body)

    @op
    def interrupt(self, *, conversation: Optional[str] = None) -> Any:
        body = yield Req("POST", self._p("interrupt"), params=query(conversation=conversation), json={})
        return models.LifecycleResponse.from_dict(body)

    @op
    def ai_usage(self, *, days: Optional[int] = None) -> Any:
        body = yield Req("GET", self._p("ai-usage"), params=query(days=days))
        return models.SandboxAIUsage.from_dict(body)

    @op
    def set_ai_access(self, *, blocked: bool) -> Any:
        yield Req("PUT", self._p("ai-access"), json={"blocked": blocked})

    # ------------------------------------------------------------ snapshots

    @op
    def snapshot(self, name: str, *, wait: bool = True, timeout: Optional[float] = 1800) -> Any:
        """Save this sandbox as a named snapshot that new sandboxes can start from (create(from_=name))."""
        body = yield Req("POST", "/saved-snapshots", json={"sandboxId": self.id, "name": name})
        snap = models.SavedSnapshotResponse.from_dict(body).snapshot
        if wait and (snap is None or snap.status != "ready"):
            snap = yield from _ops.wait_saved_snapshot(name, timeout, self._ship.poll_interval)
        return snap

    @op
    def snapshots(self) -> Any:
        """Automatic snapshots of this sandbox: a list of Snapshot."""
        body = yield Req("GET", self._p("snapshots"))
        return models.SnapshotList.from_dict(body).snapshots

    @op
    def latest_snapshot(self) -> Any:
        body = yield Req("GET", self._p("snapshots", "latest"))
        return models.SnapshotResponse.from_dict(body).snapshot

    # ------------------------------------------------------------ context manager

    def _exit_op(self):
        try:
            if self.on_exit == "delete":
                yield from self._ship.sandboxes._delete(self.id, wait=False, timeout=None)
            elif self.on_exit == "stop":
                yield Req("POST", self._p("stop"), json={})
        except errors.NotFoundError:
            pass

    def __enter__(self) -> "Sandbox":
        return self

    def __exit__(self, *exc: Any) -> None:
        self._ship._run(self._exit_op())

    async def __aenter__(self) -> "Sandbox":
        return self

    async def __aexit__(self, *exc: Any) -> None:
        await self._ship._run(self._exit_op())
