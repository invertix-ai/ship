import assert from "node:assert/strict";
import { test } from "node:test";

import { CommandError, ConfigError, NotFoundError, RateLimitError, Ship, WaitTimeoutError } from "../src/index.ts";
import { FakeAPI, makeShip, ndjson, sandboxJSON } from "./fake.ts";

test("config from env and base URL normalization", () => {
  process.env.SHIP_API_KEY = "ship_env";
  process.env.SHIP_API_URL = "https://ship.example.com/";
  const s = new Ship({ fetch: async () => new Response("{}") });
  assert.equal(s.baseUrl, "https://ship.example.com/api/v1");
  delete process.env.SHIP_API_KEY;
  delete process.env.SHIP_API_URL;
  assert.throws(() => new Ship(), ConfigError);
});

test("create waits until ready and sends an idempotency key", async () => {
  const api = new FakeAPI()
    .on("POST", "/sandboxes", { ok: true, sandbox: sandboxJSON({ state: "provisioning" }) })
    .on("GET", "/sandboxes/{id}", [{ ok: true, sandbox: sandboxJSON({ state: "provisioning" }) }, { ok: true, sandbox: sandboxJSON() }]);
  const ship = makeShip(api);
  const sb = await ship.create({ type: "small", from: "my-stack", ttlSeconds: null, network: "deny", hostedPorts: [3000] });
  assert.equal(sb.state, "ready");
  assert.equal(sb.data?.memoryGB, 4);
  const req = api.calls("POST", "/sandboxes")[0];
  assert.ok(req.headers.get("idempotency-key"));
  assert.equal(req.headers.get("authorization"), "Bearer ship_test");
  assert.deepEqual(req.json(), { type: "small", from: "my-stack", noAutoStop: true, network: { mode: "deny" }, hostedPorts: [{ port: 3000 }] });
  assert.equal(api.calls("GET", "/sandboxes/sb_1").length, 2);
});

test("create is retried with the same key on 503", async () => {
  const api = new FakeAPI().on("POST", "/sandboxes", [
    Response.json({ ok: false, code: "no_capacity" }, { status: 503, headers: { "Retry-After": "0" } }),
    { ok: true, sandbox: sandboxJSON() },
  ]);
  const sb = await makeShip(api).create({ idempotencyKey: "k1" });
  assert.equal(sb.id, "sb_1");
  assert.deepEqual(api.calls("POST", "/sandboxes").map((r) => r.headers.get("idempotency-key")), ["k1", "k1"]);
});

test("429 on GET is retried then raised with retryAfter", async () => {
  const api = new FakeAPI().on("GET", "/sandboxes/{id}", () =>
    Response.json({ ok: false, type: "error", status: 429, code: "rate_limited", message: "slow", retryAfterSeconds: 7 }, { status: 429 }),
  );
  await assert.rejects(makeShip(api).get("sb_1"), (e: any) => e instanceof RateLimitError && e.retryAfter === 7 && e.code === "rate_limited");
  assert.equal(api.calls("GET", "/sandboxes/sb_1").length, 4);
});

test("POST exec is not retried; 404 maps to NotFoundError", async () => {
  const api = new FakeAPI().on("POST", "/sandboxes/{id}/commands", () => Response.json({ ok: false, code: "busy" }, { status: 503 }));
  const ship = makeShip(api);
  await assert.rejects(ship.sandbox("sb_1").exec("true"));
  assert.equal(api.calls("POST", "/sandboxes/sb_1/commands").length, 1);
  await assert.rejects(ship.get("nope"), NotFoundError);
});

test("exec with check", async () => {
  const api = new FakeAPI().on("POST", "/sandboxes/{id}/commands", async (req: Request) => {
    const b = await req.json();
    return { ok: true, exitCode: b.command === "ok" ? 0 : 2, stdout: "hi", stderr: "boom" };
  });
  const sb = makeShip(api).sandbox("sb_1");
  const r = await sb.exec("ok", { cwd: "/tmp", env: { A: "1" }, timeout: 5 });
  assert.equal(r.stdout, "hi");
  assert.deepEqual(api.requests.at(-1)!.json(), { command: "ok", cwd: "/tmp", env: { A: "1" }, timeoutSeconds: 5 });
  await assert.rejects(sb.exec("bad", { check: true }), (e: any) => e instanceof CommandError && /code 2: boom/.test(e.message));
});

test("stream yields NDJSON events", async () => {
  const api = new FakeAPI().on("POST", "/sandboxes/{id}/commands", () =>
    ndjson({ type: "stdout", data: "a" }, { type: "heartbeat" }, { type: "stderr", data: "b" }, { type: "exit", exitCode: 3 }),
  );
  const types: string[] = [];
  let code: number | null | undefined;
  for await (const ev of makeShip(api).sandbox("sb_1").stream("make")) {
    types.push(ev.type);
    if (ev.type === "exit") code = ev.exitCode;
  }
  assert.deepEqual(types, ["stdout", "heartbeat", "stderr", "exit"]);
  assert.equal(code, 3);
  assert.equal(api.requests[0].json().stream, true);
  assert.equal(api.requests[0].headers.get("accept"), "application/x-ndjson");
});

test("runCommand reconnects from offsets", async () => {
  const api = new FakeAPI()
    .on("POST", "/sandboxes/{id}/commands", { ok: true, processId: 7, commandId: "cmd_7" })
    .on("GET", "/sandboxes/{id}/commands/{pid}/stream", [
      () => ndjson({ type: "attached", processId: 7 }, { type: "stdout", data: "one\n", nextOffset: 4 }),
      () => ndjson({ type: "stdout", data: "two\n", nextOffset: 8 }, { type: "exit", exitCode: 0 }),
    ])
    .on("GET", "/sandboxes/{id}/commands/{pid}", { ok: true, status: "running", running: true });
  const seen: string[] = [];
  const out = await makeShip(api).sandbox("sb_1").runCommand("long", { onStdout: (d) => seen.push(d) });
  assert.equal(out.stdout, "one\ntwo\n");
  assert.equal(out.success, true);
  assert.deepEqual(seen, ["one\n", "two\n"]);
  assert.equal(api.calls("GET", "/sandboxes/sb_1/commands/7/stream")[1].url.searchParams.get("stdoutOffset"), "4");
  assert.equal(api.calls("POST", "/sandboxes/sb_1/commands")[0].json().detached, true);
});

test("runCommand finishes from status when the stream ends", async () => {
  const api = new FakeAPI()
    .on("POST", "/sandboxes/{id}/commands", { ok: true, processId: 9, commandId: "c9" })
    .on("GET", "/sandboxes/{id}/commands/{pid}/stream", () => ndjson({ type: "stdout", data: "x" }))
    .on("GET", "/sandboxes/{id}/commands/{pid}", { ok: true, status: "exited", running: false, exitCode: 1, stdout: "y" });
  const out = await makeShip(api).sandbox("sb_1").runCommand("c");
  assert.equal(out.exitCode, 1);
  assert.equal(out.stdout, "xy");
});

test("files: text, bytes, raw upload and download", async () => {
  const store = new Map<string, Uint8Array>();
  const api = new FakeAPI()
    .on("PUT", "/sandboxes/{id}/files", async (req: Request) => {
      const b = await req.json();
      store.set(b.path, b.encoding === "base64" ? Uint8Array.from(atob(b.content), (c) => c.charCodeAt(0)) : new TextEncoder().encode(b.content));
      return { ok: true, path: b.path };
    })
    .on("GET", "/sandboxes/{id}/files", (req: Request) => {
      const u = new URL(req.url);
      const data = store.get(u.searchParams.get("path")!);
      if (!data) return Response.json({ ok: false, code: "not_found" }, { status: 404 });
      return { ok: true, encoding: "base64", content: btoa(String.fromCharCode(...data)) };
    })
    .on("PUT", "/sandboxes/{id}/artifacts", async (req: Request) => {
      store.set(new URL(req.url).searchParams.get("path")!, new Uint8Array(await req.arrayBuffer()));
      return { ok: true };
    })
    .on("GET", "/sandboxes/{id}/artifacts", (req: Request) => new Response(store.get(new URL(req.url).searchParams.get("path")!) as any));
  const f = makeShip(api).sandbox("sb_1").files;
  await f.write("/w/a.txt", "héllo");
  await f.write("/w/b.bin", new Uint8Array([0, 1, 255]));
  assert.equal(await f.read("/w/a.txt"), "héllo");
  assert.deepEqual(await f.readBytes("/w/b.bin"), new Uint8Array([0, 1, 255]));
  await f.upload("/w/big.bin", new Uint8Array([9, 9]));
  assert.deepEqual(await f.download("/w/big.bin"), new Uint8Array([9, 9]));
  const put = api.calls("PUT", "/sandboxes/sb_1/artifacts")[0];
  assert.equal(put.headers.get("content-type"), "application/octet-stream");
  assert.deepEqual(put.bytes, new Uint8Array([9, 9]));
});

test("delete sends the confirm header; await using deletes", async () => {
  const api = new FakeAPI()
    .on("POST", "/sandboxes", { ok: true, sandbox: sandboxJSON({ id: "sb_9" }) })
    .on("DELETE", "/sandboxes/{id}", () => Response.json({ ok: true, type: "sandbox.deleting", operation: { id: "d1", status: "pending" } }, { status: 202 }));
  const ship = makeShip(api);
  {
    await using sb = await ship.create();
    assert.equal(sb.id, "sb_9");
  }
  assert.equal(api.calls("DELETE", "/sandboxes/sb_9")[0].headers.get("x-ship-confirm-delete"), "sb_9");
  const r = await ship.withSandbox({ onExit: "delete" }, async (s) => s.id);
  assert.equal(r, "sb_9");
  assert.equal(api.calls("DELETE", "/sandboxes/sb_9").length, 2);
});

test("stop waits until archived; waitReady times out", async () => {
  const api = new FakeAPI()
    .on("POST", "/sandboxes/{id}/stop", { ok: true, status: "pending" })
    .on("GET", "/sandboxes/{id}", [{ ok: true, sandbox: sandboxJSON({ state: "archiving" }) }, { ok: true, sandbox: sandboxJSON({ state: "archived" }) }]);
  const ship = makeShip(api);
  const sb = await ship.sandbox("sb_1").stop();
  assert.equal(sb.state, "archived");
  const api2 = new FakeAPI().on("GET", "/sandboxes/{id}", { ok: true, sandbox: sandboxJSON({ state: "provisioning" }) });
  await assert.rejects(makeShip(api2).sandbox("sb_1").waitReady({ timeoutMs: 10 }), WaitTimeoutError);
});

test("prompt waits for the run", async () => {
  const api = new FakeAPI()
    .on("POST", "/sandboxes/{id}/prompt", { ok: true, promptId: "p1", promptRun: { promptId: "p1", status: "queued", done: false } })
    .on("GET", "/sandboxes/{id}/prompts/{pid}", [
      { ok: true, promptRun: { promptId: "p1", status: "running", done: false } },
      { ok: true, promptRun: { promptId: "p1", status: "finished", done: true, result: "All tests pass" } },
    ]);
  const ship = makeShip(api);
  const run = await ship.sandbox("sb_1").prompt("fix the tests", { provider: "claude-code", timeoutMs: 30_000 });
  assert.equal(run.result, "All tests pass");
  assert.deepEqual(api.calls("POST", "/sandboxes/sb_1/prompt")[0].json(), { prompt: "fix the tests", provider: "claude-code" });
});

test("events: paging with after, follow skips heartbeats", async () => {
  const api = new FakeAPI().on("GET", "/sandboxes/{id}/events", (req: Request) => {
    const u = new URL(req.url).searchParams;
    if (u.get("follow") === "1")
      return u.get("after") === "evt_3"
        ? ndjson({ id: "evt_4", seq: 4, type: "message" })
        : ndjson({ type: "heartbeat" }, { id: "evt_3", seq: 3, type: "message" });
    if (u.get("after") === "evt_1") return { ok: true, events: [{ id: "evt_2", seq: 2, type: "turn.completed" }], pageInfo: { hasMore: false } };
    return { ok: true, events: [{ id: "evt_1", seq: 1, type: "message" }], pageInfo: { hasMore: true, nextCursor: null } };
  });
  const sb = makeShip(api).sandbox("sb_1");
  const seqs: number[] = [];
  for await (const e of sb.events({ prompt: "p1" })) seqs.push(e.seq);
  assert.deepEqual(seqs, [1, 2]);
  const ids: string[] = [];
  for await (const e of sb.events({ follow: true })) {
    ids.push(e.id);
    if (ids.length === 2) break;
  }
  assert.deepEqual(ids, ["evt_3", "evt_4"]);
});

test("create retries 409 idempotency_in_progress", async () => {
  const api = new FakeAPI().on("POST", "/sandboxes", [
    () => Response.json({ ok: false, code: "idempotency_in_progress" }, { status: 409 }),
    { ok: true, sandbox: sandboxJSON() },
  ]);
  assert.equal((await makeShip(api).create()).id, "sb_1");
  assert.equal(api.calls("POST", "/sandboxes").length, 2);
});

test("list follows pagination with label filters", async () => {
  const api = new FakeAPI().on("GET", "/sandboxes", (req: Request) =>
    new URL(req.url).searchParams.get("cursor") === "n"
      ? { ok: true, sandboxes: [sandboxJSON({ id: "sb_b" })], pageInfo: { hasMore: false, nextCursor: null } }
      : { ok: true, sandboxes: [sandboxJSON({ id: "sb_a" })], pageInfo: { hasMore: true, nextCursor: "n" } },
  );
  const out = await makeShip(api).list({ labels: { team: "x" }, state: ["ready", "idle"] });
  assert.deepEqual(out.map((s) => s.id), ["sb_a", "sb_b"]);
  const first = api.calls("GET", "/sandboxes")[0].url.searchParams;
  assert.equal(first.get("label"), "team=x");
  assert.equal(first.get("state"), "ready,idle");
});

test("saved snapshot, fork and misc resources", async () => {
  const api = new FakeAPI()
    .on("POST", "/saved-snapshots", () => Response.json({ ok: true, snapshot: { name: "base", status: "saving" } }, { status: 202 }))
    .on("GET", "/saved-snapshots/{name}", { ok: true, snapshot: { name: "base", status: "ready", sizeBytes: 10 } })
    .on("POST", "/sandboxes/{id}/fork", { ok: true, sandbox: sandboxJSON({ id: "sb_f", forkedFrom: "sb_1" }) })
    .on("POST", "/api-keys/scoped", { ok: true, apiKey: { id: "k1" }, secret: "ship_abc" })
    .on("GET", "/provider-models", { ok: true, providers: [], models: [{ provider: "codex", id: "gpt" }] })
    .on("PUT", "/environments/{id}/vars/{key}", { ok: true, success: true, environment: { id: "env_1" } });
  const ship = makeShip(api);
  const sb = ship.sandbox("sb_1");
  assert.equal((await sb.snapshot("base")).sizeBytes, 10);
  const f = await sb.fork({ name: "child" });
  assert.equal(f.data?.forkedFrom, "sb_1");
  assert.ok(api.calls("POST", "/sandboxes/sb_1/fork")[0].headers.get("idempotency-key"));
  assert.equal((await ship.apiKeys.create({ name: "ci", preset: "ci" })).secret, "ship_abc");
  assert.equal((await ship.ai.models()).models[0].provider, "codex");
  await ship.environments.vars.set("env_1", "FOO", "bar");
  assert.deepEqual(api.requests.at(-1)!.json(), { value: "bar" });
});

test("org header and ok:false body", async () => {
  const api = new FakeAPI().on("GET", "/limits", { ok: true, plan: "free" }).on("GET", "/me", { ok: false, code: "weird" });
  const ship = new Ship({ apiKey: "k", baseUrl: "http://ship.test", org: "acme", fetch: api.fetch });
  assert.equal((await ship.limits()).plan, "free");
  assert.equal(api.requests[0].headers.get("x-ship-org"), "acme");
  await assert.rejects(ship.me(), /weird/);
});

test("desktop: stream option and the stream answer", async () => {
  const api = new FakeAPI()
    .on("POST", "/sandboxes", { ok: true, sandbox: sandboxJSON() })
    .on("POST", "/sandboxes/{id}/desktop", {
      ok: true, type: "desktop.url", success: true, mode: "desktop", provisioning: false, ip: null,
      desktopUrl: "https://sb-6100.example/?token=c", stream: "selkies", novncUrl: "https://sb-6080.example/vnc.html",
    });
  const ship = makeShip(api);
  const sb = await ship.create();
  const d = await sb.desktop({ viewOnly: true, resize: true });
  assert.equal(d.stream, "selkies");
  assert.equal(d.novncUrl, "https://sb-6080.example/vnc.html");
  assert.deepEqual(api.calls("POST", "/sandboxes/sb_1/desktop")[0].json(), { viewOnly: true, resize: true });
  await sb.desktop({ stream: "vnc", vnc: true });
  const second = api.calls("POST", "/sandboxes/sb_1/desktop")[1];
  assert.deepEqual(second.json(), { stream: "vnc" });
  assert.equal(second.url.searchParams.get("vnc"), "true");
});
