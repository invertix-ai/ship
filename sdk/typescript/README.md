# @ship-sandbox/sdk (TypeScript)

TypeScript SDK for Ship, the open-source agent sandbox platform. Each sandbox is a full Ubuntu
machine you can run commands in, stop, resume, fork and snapshot.

* zero runtime dependencies: global `fetch` and Web Crypto (Node 18+, Bun, Deno, workers;
  browsers can use it with a key that is safe to expose)
* ESM and CommonJS builds with type declarations
* typed API objects (`types.Sandbox`, `types.CommandResult`, ...), typed errors
* retries with jitter for 429 and 503 on idempotent requests; create and fork always send an
  `Idempotency-Key`
* async iterators for command streams and agent events; `await using` disposal
* an [Eve](#eve) sandbox provider at `@ship-sandbox/sdk/eve`

## Install

```bash
npm install @ship-sandbox/sdk      # or bun add / pnpm add
export SHIP_API_KEY=ship_...
export SHIP_API_URL=https://ship.example.com   # default http://localhost:8080
```

## Quickstart

```ts
import { Ship } from "@ship-sandbox/sdk";

const ship = new Ship(); // or new Ship({ apiKey, baseUrl })

await using sb = await ship.create({ type: "default", labels: { job: "ci" } }); // deleted at scope end
const r = await sb.exec("uname -a");
console.log(r.exitCode, r.stdout);

await sb.files.write("/home/user/app/main.py", "print('hi')\n");
console.log((await sb.exec("python3 app/main.py", { check: true })).stdout);
```

Without `await using` (older runtimes or TS before 5.2):

```ts
const out = await ship.withSandbox({ type: "small" }, async (sb) => (await sb.exec("npm test")).exitCode);
```

`create()` waits until the sandbox is ready (`wait: false` returns at once; then `sb.waitReady()`).
`onExit: "stop"` stops instead of deleting, `onExit: null` keeps it. Options mirror the REST
create request: `ttlSeconds` (`null` = never stop), `env`, `environment`, `noEnv`,
`network: "deny"`, `from: "my-snapshot"`, `files: { path: content }`, `count` (returns an array).

## Commands

```ts
await sb.exec("npm test", { cwd: "/home/user/app", env: { CI: "1" }, timeout: 300 });

// Long commands: detached + attached until exit, reconnecting from offsets when needed.
const out = await sb.runCommand("npm run build", { onStdout: (d) => process.stdout.write(d) });

for await (const ev of sb.stream("pytest -q")) {
  if (ev.type === "stdout" || ev.type === "stderr") process.stdout.write(ev.data ?? "");
  if (ev.type === "exit") console.log("exit", ev.exitCode);
}

const cmd = await sb.spawn("cat", { keepStdin: true });
await cmd.write("hello\n");
await cmd.closeStdin();
console.log((await cmd.wait()).stdout);
```

## Files, ports, desktop, network

```ts
await sb.files.write("notes.txt", "hello");                 // relative to /home/user
await sb.files.write("blob.bin", new Uint8Array([0, 1]));
await sb.files.read("notes.txt");
await sb.files.list(".");
await sb.files.find("TODO", "app");
await sb.files.upload("/home/user/big.tar", bytes);         // raw bytes, no size limit
const tar = await sb.files.downloadDir("/home/user/out");   // a folder comes back as a tar

const port = await sb.host(3000);                           // private URL with ?_token=
const desk = await sb.desktop();                            // Selkies H.264 stream; desk.novncUrl is the fallback
const watch = await sb.desktop({ viewOnly: true });         // watch-only link; { stream: "vnc" } opens noVNC
await sb.sshKey(publicKey);
await sb.network.set({ mode: "allow", allow: ["registry.npmjs.org"] });
```

## Lifecycle, forks, snapshots

```ts
await sb.stop();                       // waits until archived; the disk is kept
await sb.resume();
const child = await sb.fork({ name: "try-2" });
await sb.snapshot("my-stack");         // saved snapshot, waits until ready
const fresh = await ship.create({ from: "my-stack" });
const { shareCode } = await ship.savedSnapshots.shares.create("my-stack");
await sb.delete();                     // sends X-Ship-Confirm-Delete for you
```

## Integrated coding agents

```ts
const run = await sb.prompt("Make the failing test pass", { provider: "claude-code" });
console.log(run.status, run.result);

const queued = await sb.prompt("Refactor utils.ts", { provider: "codex", wait: false });
for await (const ev of sb.events({ follow: true, prompt: queued.promptId })) {
  console.log(ev.type, ev.data);
  if (ev.type.startsWith("turn.") && ev.type !== "turn.started") break;
}
await sb.steer("Also add tests");
await sb.interrupt();
```

## Account resources

```ts
await ship.sandboxes.list({ labels: { job: "ci" }, state: ["ready", "idle"] });
for await (const s of ship.sandboxes.iter()) console.log(s.id);
await ship.environments.create("web", { envContents: "API_URL=https://example.com\n" });
await ship.credentials.keys.set("default", "anthropic-api-key", "sk-ant-...");
const { secret } = await ship.apiKeys.create({ name: "ci", preset: "ci" });
await ship.webhooks.create({ url: "https://example.com/hook", events: ["sandbox.ready"] });
await ship.telemetry.set("https://otlp.example.com", { Authorization: "Bearer x" });
await ship.limits(); await ship.me(); await ship.orgs.list(); await ship.ai.models();
```

## Errors

Everything throws `ShipError` subclasses. API errors are `APIError` with `status`, `code`,
`retryAfter` and `requestId`: `NotFoundError`, `ConflictError`, `RateLimitError`,
`UnavailableError`, `AuthenticationError`, `PermissionDeniedError`, `BadRequestError`,
`ServerError`. Waits throw `WaitTimeoutError`; `check: true` throws `CommandError`.

## Webhooks

```ts
import { verifyWebhook } from "@ship-sandbox/sdk";

export async function POST(req: Request) {
  const raw = new Uint8Array(await req.arrayBuffer());   // the raw body, not re-serialized JSON
  const event = await verifyWebhook(process.env.SHIP_WEBHOOK_SECRET!, raw, req.headers.get("ship-signature"));
  console.log(event.type, event.sandbox.id);
  return new Response("ok");
}
```

`Ship-Signature: t=<unix>,v1=<hex>`, HMAC-SHA256 over `"<t>.<raw body>"`, 300 s tolerance.

## Eve

`@ship-sandbox/sdk/eve` returns the definition that eve's `defineSandboxProvider()` takes
(checked against eve 1.5; no dependency on eve):

```ts
// agent/lib/ship-sandbox.ts
import { defineSandboxProvider, SandboxSessionGoneError, SANDBOX_AGENT_ENV } from "eve/sandbox/provider";
import { shipSandboxProvider } from "@ship-sandbox/sdk/eve";

export const ShipSandbox = defineSandboxProvider(
  shipSandboxProvider({ SandboxSessionGoneError, agentEnv: SANDBOX_AGENT_ENV }),
);

// agent/sandbox.ts
import { defineSandbox } from "eve/sandbox";
import { ShipSandbox } from "./lib/ship-sandbox";

export const environment = ShipSandbox.environment({ type: "small", noEnv: true });
export default defineSandbox(() => environment.open({ networkPolicy: "deny-all" }));
```

* `prepare` builds a template sandbox, lets eve seed the workspace and skills, and saves it as a
  saved snapshot named from eve's template key (reused while the key is unchanged).
* `start` makes one sandbox per eve session (labelled, created with an idempotency key derived
  from the session id); `resume` reconnects by id and resumes stopped sandboxes.
* idle sessions are stopped (files kept); ended sessions are deleted.
* network policies `"allow-all"`, `"deny-all"` and `{ allow: [...] }` are enforced by Ship on the
  host, also at runtime through `sandbox.setNetworkPolicy()`.

Options: `type`, `from` (saved snapshot to build on), `noEnv`, `env`, `ttlSeconds`,
`workspaceRoot` (default `/workspace`), `namespace`, plus `apiKey`, `baseUrl`, `org`.

## Development

```bash
npm install
npm test                 # node --test on the TypeScript sources (Node 22.6+), fake fetch
npm run test:bun         # same tests under Bun
npm run typecheck        # tsc --noEmit, sources and tests
npm run build            # dist/esm and dist/cjs
python3 ../tools/gen.py  # regenerate src/types.ts from pkg/api
```
