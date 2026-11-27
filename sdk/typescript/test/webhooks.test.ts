import assert from "node:assert/strict";
import { createHmac } from "node:crypto";
import { test } from "node:test";

import { signWebhook, verifyWebhook, WebhookVerificationError } from "../src/index.ts";

const SECRET = "whsec_test";
const BODY = '{"id":"evt_1","type":"sandbox.ready","sandbox":{"id":"sb_1"}}';

test("valid signature and known vector", async () => {
  const header = await signWebhook(SECRET, BODY, 1000);
  const mac = createHmac("sha256", SECRET).update(`1000.${BODY}`).digest("hex");
  assert.equal(header, `t=1000,v1=${mac}`);
  const payload = await verifyWebhook(SECRET, new TextEncoder().encode(BODY), header, { now: 1100 });
  assert.equal(payload.type, "sandbox.ready");
});

test("rotation: any v1 entry may match", async () => {
  const good = (await signWebhook(SECRET, BODY, 1000)).split("v1=")[1];
  assert.ok(await verifyWebhook(SECRET, BODY, `t=1000,v1=${"0".repeat(64)},v1=${good}`, { now: 1000 }));
});

test("rejects malformed, wrong secret, tampered and stale", async () => {
  for (const h of ["", "t=abc,v1=00", "v1=00", "t=1000", null]) {
    await assert.rejects(verifyWebhook(SECRET, BODY, h, { now: 1000 }), WebhookVerificationError);
  }
  const header = await signWebhook(SECRET, BODY, 1000);
  await assert.rejects(verifyWebhook("whsec_other", BODY, header, { now: 1000 }), WebhookVerificationError);
  await assert.rejects(verifyWebhook(SECRET, BODY + " ", header, { now: 1000 }), WebhookVerificationError);
  await assert.rejects(verifyWebhook(SECRET, BODY, header, { now: 1301 }), /tolerance/);
  assert.ok(await verifyWebhook(SECRET, BODY, header, { now: 9999, tolerance: 0 }));
});
