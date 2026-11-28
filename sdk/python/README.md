# ship-sdk (Python)

Python SDK for [Ship](../../ARCHITECTURE.md), the open-source agent sandbox platform. Each
sandbox is a full Ubuntu machine you can run commands in, stop, resume, fork and snapshot.

* Python 3.9+, one dependency (`httpx`)
* `Ship` (sync) and `AsyncShip` (async) with the same API
* typed models (dataclasses with snake_case fields; `model.raw` keeps the JSON)
* retries with jitter for 429 and 503 on idempotent requests; create and fork always send an
  `Idempotency-Key`, so their retries never create twice
* integrations: a [Harbor](#harbor) environment and a framework-free [episode runner](#eval-episodes)

## Install

```bash
pip install ship-sdk            # or: uv add ship-sdk
export SHIP_API_KEY=ship_...
export SHIP_API_URL=https://ship.example.com   # default http://localhost:8080
```

## Quickstart

```python
from ship_sdk import Ship

ship = Ship()  # or Ship(api_key="ship_...", base_url="https://ship.example.com")

with ship.create(type="default", labels={"job": "ci"}) as sb:   # deleted when the block ends
    print(sb.id, sb.state)                                     # attributes of the Sandbox model
    r = sb.exec("uname -a")
    print(r.exit_code, r.stdout)

    sb.files.write("/home/user/app/main.py", "print('hi')\n")
    print(sb.exec("python3 app/main.py", check=True).stdout)   # check=True raises CommandError
```

`ship.create()` waits until the sandbox is ready (pass `wait=False` to return at once and call
`sb.wait_ready()` later). Use `on_exit="stop"` to stop instead of delete at the end of a `with`
block, or `on_exit=None` to keep it. Every option of the REST create request is a keyword in
snake_case: `ttl_seconds`, `no_auto_stop`, `env`, `environment`, `no_env`, `network="deny"`,
`from_="my-snapshot"`, `files={"path": "content"}`, `count=3` (returns a list), and so on.

## Commands

```python
r = sb.exec("npm test", cwd="/home/user/app", env={"CI": "1"}, timeout=300)  # sync, up to 600 s

# Long commands: start detached and stay attached until exit. Survives dropped connections.
out = sb.run_command("npm run build", on_stdout=lambda s: print(s, end=""))
print(out.exit_code, len(out.stdout))

# Stream events as they happen
for ev in sb.stream("pytest -q"):
    if ev.type in ("stdout", "stderr"):
        print(ev.data, end="")
    elif ev.type == "exit":
        print("exit", ev.exit_code)

# Background processes
cmd = sb.spawn("python3 -m http.server 8000", keep_stdin=False)
print(cmd.status().running)
cmd.kill()

sb.history(limit=20)      # command history (also works when stopped)
sb.processes()            # live processes
```

## Files

```python
sb.files.write("notes.txt", "hello")             # relative to /home/user
sb.files.write("blob.bin", b"\x00\x01")          # bytes go base64 (raw upload above 4 MiB)
sb.files.read("notes.txt"); sb.files.read_bytes("blob.bin")
sb.files.list("."); sb.files.info("notes.txt"); sb.files.exists("x")
sb.files.search("*.py", "app"); sb.files.find("TODO", "app", regex=False)
sb.files.mkdir("out"); sb.files.move("a", "b"); sb.files.chmod("run.sh", "0755")
sb.files.replace(["app/config.py"], "DEBUG = True", "DEBUG = False")
sb.files.upload("local.tar.gz", "/home/user/local.tar.gz")     # raw bytes, no size limit
sb.files.upload_dir("./fixtures", "/home/user/fixtures")      # one tar request
sb.files.download("/home/user/report.xml", "report.xml")
sb.files.download_dir("/home/user/out", "./out")
```

## Ports, desktop, SSH, network

```python
sb.exec("python3 -m http.server 3000 >/dev/null 2>&1 &")
port = sb.host(3000)                 # private URL with ?_token=; host(3000, public=True) for open
print(port.url)
print(sb.desktop().desktop_url)      # browser desktop (Selkies H.264 stream; novnc_url is the fallback)
print(sb.desktop(view_only=True).desktop_url)  # watch-only link; stream="vnc" opens noVNC
info = sb.ssh_key((Path.home() / ".ssh/id_ed25519.pub").read_text())
sb.network.set("allow", allow=["pypi.org", "*.github.com"])
```

## Lifecycle, forks and snapshots

```python
sb.stop()                 # waits until archived; the disk is kept
sb.resume()               # waits until ready
child = sb.fork(name="try-2")
snap = sb.snapshot("my-stack")               # saved snapshot, waits until ready
fresh = ship.create(from_="my-stack")        # start new sandboxes from it
share = ship.saved_snapshots.shares.create("my-stack")
print(share.share_code)                      # shc_..., shown once
sb.delete()                                  # sends X-Ship-Confirm-Delete for you
```

## Integrated coding agents

```python
run = sb.prompt("Make the failing test pass", provider="claude-code")   # waits for the result
print(run.status, run.result, run.usage)

run = sb.prompt("Refactor utils.py", provider="codex", wait=False)
for ev in sb.events(follow=True, prompt=run.prompt_id):    # streams until you break
    print(ev.type, ev.data)
    if ev.type in ("turn.completed", "turn.failed", "turn.interrupted"):
        break
sb.steer("Also add type hints")
sb.interrupt()
sb.conversations()
```

## Account resources

```python
ship.sandboxes.list(labels={"job": "ci"}, state=["ready", "idle"])
ship.environments.create("web", env_contents="API_URL=https://example.com\n")
ship.environments.vars.set(env_id, "TOKEN", "secret")
ship.credentials.keys.set("default", "anthropic-api-key", "sk-ant-...")
ship.api_keys.create("ci", preset="ci").secret
ship.webhooks.create("https://example.com/hook", ["sandbox.ready", "sandbox.error"]).secret
ship.telemetry.set("https://otlp.example.com", headers={"Authorization": "Bearer x"})
ship.limits(); ship.me(); ship.usage(); ship.orgs.list(); ship.data_retention.get()
ship.ai.models(); ship.ai.usage(days=7)
```

## Async

```python
import asyncio
from ship_sdk import AsyncShip

async def main():
    async with AsyncShip() as ship:
        async with ship.create() as sb:            # await ship.create() also works
            print((await sb.exec("echo hi")).stdout)
            async for ev in sb.stream("ls -la"):
                print(ev.type, ev.data)

asyncio.run(main())
```

## Errors

All errors derive from `ShipError`. API errors are `APIError` subclasses with `status`, `code`,
`message`, `retry_after` and `request_id`: `NotFoundError` (404), `ConflictError` (409),
`RateLimitError` (429), `UnavailableError` (503), `AuthenticationError`, `PermissionDeniedError`,
`BadRequestError`, `ServerError`. Waits raise `WaitTimeoutError`; `check=True` raises `CommandError`.

## Webhooks

```python
from ship_sdk import verify_webhook, WebhookVerificationError

def handle(request):  # any framework: pass the raw body bytes
    try:
        event = verify_webhook(WEBHOOK_SECRET, request.body, request.headers["Ship-Signature"])
    except WebhookVerificationError:
        return 400
    print(event["type"], event["sandbox"]["id"])
```

The header is `Ship-Signature: t=<unix>,v1=<hex>` with an HMAC-SHA256 over `"<t>.<raw body>"`.
Timestamps older than 300 s are rejected (`tolerance=`).

## Harbor

`ship_sdk.integrations.harbor.ShipEnvironment` implements Harbor's `BaseEnvironment` (tested
against harbor 0.27, Python 3.12+), one sandbox per trial:

```bash
pip install 'ship-sdk[harbor]'
harbor run -p path/to/task -a claude-code -m anthropic/claude-sonnet-4-5 \
  -e ship_sdk.integrations.harbor:ShipEnvironment -n 4 \
  --ek from_snapshot=my-stack --ek sandbox_type=large
```

It reads the `WORKDIR` of the task Dockerfile (it does not build images), uploads the other
files in `environment/`, maps Harbor network policies to Ship's (no-network to deny, allowlist
to allow, changeable between phases), creates no-env sandboxes by default and deletes them when
Harbor stops the trial with `delete=True`. Tasks with `docker_image` or Docker Compose are refused.

## Eval episodes

A framework-free runner: start from a saved snapshot, upload inputs, run commands, collect files,
tear down, with a concurrency limit.

```python
import asyncio
from ship_sdk import AsyncShip
from ship_sdk.integrations.episodes import Episode, run_episodes

eps = [Episode(snapshot="my-stack", commands=["pytest -q --junitxml=r.xml"], collect=["/home/user/r.xml"])
       for _ in range(16)]
results = asyncio.run(run_episodes(AsyncShip(), eps, concurrency=4))
print(sum(r.success for r in results), "passed")
```

## Development

```bash
PYTHONPATH=src uv run --no-project --with pytest --with httpx pytest   # tests (httpx MockTransport, no server)
python3 ../tools/gen.py                            # regenerate models.py from pkg/api
```
