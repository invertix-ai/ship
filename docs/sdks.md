# SDKs

Ship has two official SDKs that wrap the REST API (`/api/v1`, described in
[api/openapi.yaml](../api/openapi.yaml)):

| SDK | Package | Source |
| - | - | - |
| Python 3.9+ | `ship-sdk` (import `ship_sdk`) | [sdk/python](../sdk/python) |
| TypeScript / JavaScript | `@ship-sandbox/sdk` | [sdk/typescript](../sdk/typescript) |

Both read `SHIP_API_KEY` and `SHIP_API_URL` from the environment, retry 429 and 503 responses
on idempotent requests with jittered backoff (honoring `Retry-After`), send an `Idempotency-Key`
on every create and fork, send `X-Ship-Confirm-Delete` on deletes, and verify webhook signatures.

## Configure

```bash
export SHIP_API_KEY=ship_...                       # ship api-key create sdk --preset ci
export SHIP_API_URL=https://ship.example.com       # default http://localhost:8080
```

## Python

```bash
pip install ship-sdk
```

```python
from ship_sdk import Ship

ship = Ship()
with ship.create(type="default") as sb:            # waits until ready, deletes at the end
    print(sb.exec("uname -a").stdout)
    out = sb.run_command("npm ci && npm test")     # long command, survives reconnects
    print(out.exit_code)
    sb.files.write("notes.txt", "hello")
    print(sb.host(3000).url)
    run = sb.prompt("Fix the failing test", provider="claude-code")
    print(run.result)
```

The async client `AsyncShip` has the same API (`await sb.exec(...)`, `async for ev in sb.stream(...)`).
Harbor users can run trials on Ship with `-e ship_sdk.integrations.harbor:ShipEnvironment`.
More in the [Python README](../sdk/python/README.md).

## TypeScript

```bash
npm install @ship-sandbox/sdk
```

```ts
import { Ship } from "@ship-sandbox/sdk";

const ship = new Ship();
await using sb = await ship.create({ type: "default" });   // deletes at scope end
console.log((await sb.exec("uname -a")).stdout);
for await (const ev of sb.stream("npm test")) if (ev.type === "stdout") process.stdout.write(ev.data ?? "");
await sb.files.write("notes.txt", "hello");
console.log((await sb.host(3000)).url);
const run = await sb.prompt("Fix the failing test", { provider: "claude-code" });
console.log(run.result);
```

Runs on Node 18+, Bun and Deno with no dependencies. Eve agents can use Ship sandboxes through
`@ship-sandbox/sdk/eve`. More in the [TypeScript README](../sdk/typescript/README.md).

## Webhooks

Ship signs deliveries with `Ship-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, "<t>.<raw body>")>`.

```python
from ship_sdk import verify_webhook
event = verify_webhook(secret, raw_body, headers["Ship-Signature"])
```

```ts
import { verifyWebhook } from "@ship-sandbox/sdk";
const event = await verifyWebhook(secret, rawBody, req.headers.get("ship-signature"));
```

## Regenerating

The OpenAPI file, the Python models and the TypeScript types are generated from the Go types in
`pkg/api` and the endpoint table in `sdk/tools/endpoints.py`:

```bash
python3 sdk/tools/gen.py
```
