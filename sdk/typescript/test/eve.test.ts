import assert from "node:assert/strict";
import { test } from "node:test";

import { shipSandboxProvider } from "../src/eve.ts";
import { FakeAPI, makeShip, ndjson, sandboxJSON } from "./fake.ts";

class GoneError extends Error {}

const ctx = { session: { id: "session-1" }, kind: "session", storagePath: "/tmp", resolveProjectPath: (p: string) => p };

async function readAll(s: ReadableStream<Uint8Array>): Promise<string> {
  return new Response(s).text();
}

function api() {
  return new FakeAPI()
    .on("GET", "/sandboxes", { ok: true, sandboxes: [], pageInfo: { hasMore: false } })
    .on("POST", "/sandboxes", { ok: true, sandbox: sandboxJSON({ id: "sb_eve" }) })
    .on("POST", "/sandboxes/{id}/commands", async (req: Request) => {
      const b = await req.json();
      if (b.detached) return { ok: true, processId: 5, commandId: "c5" };
      return { ok: true, exitCode: 0, stdout: "" };
    })
    .on("GET", "/sandboxes/{id}/commands/{pid}/stream", () =>
      ndjson({ type: "stdout", data: "out" }, { type: "stderr", data: "err" }, { type: "exit", exitCode: 4 }),
    )
    .on("GET", "/sandboxes/{id}/files/info", (req: Request) =>
      new URL(req.url).searchParams.get("path") === "/workspace/missing"
        ? Response.json({ ok: false, code: "not_found" }, { status: 404 })
        : { ok: true, path: "/workspace/a.txt", isDir: false },
    )
    .on("GET", "/sandboxes/{id}/artifacts", () => new Response("hello"))
    .on("PUT", "/sandboxes/{id}/files", { ok: true })
    .on("DELETE", "/sandboxes/{id}/files", () => Response.json({ ok: false, code: "not_found" }, { status: 404 }))
    .on("DELETE", "/sandboxes/{id}", { ok: true, operation: { id: "d", status: "pending" } })
    .on("PUT", "/sandboxes/{id}/network", { ok: true, network: { mode: "deny" } });
}

test("eve provider: start, spawn, files, end", async () => {
  const fake = api();
  const env = shipSandboxProvider({ ship: makeShip(fake), SandboxSessionGoneError: GoneError, agentEnv: { EVE: "1" } }).environment({ noEnv: true });
  const { connection, state } = await env.start(ctx, { networkPolicy: "deny-all" }, { snapshot: "tpl" });
  assert.equal(state.sandboxId, "sb_eve");
  const create = fake.calls("POST", "/sandboxes")[0];
  const body = create.json();
  assert.equal(body.from, "tpl");
  assert.equal(body.noEnv, true);
  assert.deepEqual(body.env, { EVE: "1" });
  assert.deepEqual(body.network, { mode: "deny" });
  assert.match(create.headers.get("idempotency-key")!, /^eve-start-[0-9a-f]{32}$/);
  assert.match(body.labels["eve-session"], /^[0-9a-f]{32}$/);

  const proc = await connection.spawn({ command: "make", env: { A: "1" }, workingDirectory: "/workspace" });
  const [out, err, res] = await Promise.all([readAll(proc.stdout), readAll(proc.stderr), proc.wait()]);
  assert.equal(out, "out");
  assert.equal(err, "err");
  assert.equal(res.exitCode, 4);
  const spawned = fake.calls("POST", "/sandboxes/sb_eve/commands").map((r) => r.json()).find((b) => b.detached);
  assert.deepEqual(spawned, { command: "make", cwd: "/workspace", env: { A: "1" }, detached: true });

  assert.equal(await connection.readFile({ path: "/workspace/missing" }), null);
  assert.equal(new TextDecoder().decode((await connection.readFile({ path: "/workspace/a.txt" })) as Uint8Array), "hello");
  await connection.writeFiles({ files: [{ path: "/workspace/x", content: new Uint8Array([1]) }] });
  await connection.removePath({ path: "/workspace/gone", force: true });
  await assert.rejects(connection.removePath({ path: "/workspace/gone" }));
  await connection.extensions!.setNetworkPolicy({ allow: ["example.com"] });
  assert.deepEqual(fake.calls("PUT", "/sandboxes/sb_eve/network")[0].json(), { mode: "allow", allow: ["example.com"] });

  await env.onSessionEnd(ctx, state);
  assert.equal(fake.calls("DELETE", "/sandboxes/sb_eve")[0].headers.get("x-ship-confirm-delete"), "sb_eve");
});

test("eve provider: resume throws the gone error for a deleted sandbox", async () => {
  const fake = api().on("GET", "/sandboxes/{id}", () => Response.json({ ok: false, code: "not_found" }, { status: 404 }));
  const env = shipSandboxProvider({ ship: makeShip(fake), SandboxSessionGoneError: GoneError }).environment({});
  await assert.rejects(env.resume(ctx, { snapshot: null }, { sandboxId: "sb_old", version: 1 }), GoneError);
});

test("eve provider: prepare builds and saves a template", async () => {
  const fake = api()
    .on("GET", "/saved-snapshots/{name}", (req: Request, p: Record<string, string>) =>
      fake.calls("POST", "/saved-snapshots").length ? { ok: true, snapshot: { name: p.name, status: "ready" } } : Response.json({ ok: false, code: "not_found" }, { status: 404 }),
    )
    .on("POST", "/saved-snapshots", { ok: true, snapshot: { name: "x", status: "saving" } });
  const env = shipSandboxProvider({ ship: makeShip(fake) }).environment({});
  let populated = false;
  const artifact = await env.prepare({
    isEmpty: false,
    storagePath: "/tmp",
    log: () => {},
    populate: async (c) => {
      populated = true;
      assert.equal(c.workspaceRoot, "/workspace");
    },
    templateKey: () => "a".repeat(64),
  });
  assert.ok(populated);
  assert.equal(artifact.snapshot, `eve-tpl-${"a".repeat(32)}`);
  assert.deepEqual(fake.calls("POST", "/saved-snapshots")[0].json(), { sandboxId: "sb_eve", name: artifact.snapshot });
  assert.equal(fake.calls("DELETE", "/sandboxes/sb_eve").length, 1);
});
