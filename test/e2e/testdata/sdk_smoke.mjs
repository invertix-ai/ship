// TypeScript SDK smoke test against a live shipd. Usage:
//   SHIP_API_URL=... SHIP_API_KEY=... node sdk_smoke.mjs /path/to/dist/esm/index.js
// Prints "TS-SDK-OK" on success; any failure throws.
import assert from "node:assert/strict";

const { Ship } = await import(process.argv[2]);
const ship = new Ship({ apiKey: process.env.SHIP_API_KEY, baseUrl: process.env.SHIP_API_URL });
const sb = await ship.create({ type: "small", name: "ts-sdk" });
try {
  assert.equal(sb.state, "ready");
  const r = await sb.exec("echo ts-42");
  assert.equal(r.exitCode, 0);
  assert.equal(r.stdout.trim(), "ts-42");
  await sb.files.write("/home/user/ts.txt", "from ts\n");
  assert.equal(await sb.files.read("/home/user/ts.txt"), "from ts\n");
  assert.equal((await sb.exec("exit 3")).exitCode, 3);
  await sb.stop();
  await sb.resume();
  assert.equal((await sb.exec("cat /home/user/ts.txt")).stdout, "from ts\n");
} finally {
  await sb.delete();
}
console.log("TS-SDK-OK");
