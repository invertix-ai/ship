import { ShipError } from "./errors.ts";

/**
 * Ship signs each webhook delivery with
 *
 *     Ship-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256(secret, "<t>." + raw body)>
 *
 * During a secret rotation the header may carry several v1 entries; any match is accepted.
 * Uses Web Crypto, so it runs in Node 18+, Bun, Deno, workers and browsers.
 */
export const SIGNATURE_HEADER = "Ship-Signature";

export class WebhookVerificationError extends ShipError {}

export interface VerifyOptions {
  /** Allowed clock skew in seconds (default 300; 0 disables the check). */
  tolerance?: number;
  /** Current time in unix seconds (tests). */
  now?: number;
}

const enc = new TextEncoder();

function subtle(): SubtleCrypto {
  const c = (globalThis as any).crypto;
  if (!c?.subtle) throw new ShipError("Web Crypto (crypto.subtle) is not available");
  return c.subtle;
}

function hex(buf: ArrayBuffer): string {
  return Array.from(new Uint8Array(buf), (b) => b.toString(16).padStart(2, "0")).join("");
}

function concat(a: Uint8Array, b: Uint8Array): Uint8Array {
  const out = new Uint8Array(a.length + b.length);
  out.set(a);
  out.set(b, a.length);
  return out;
}

async function hmacHex(secret: string, data: Uint8Array): Promise<string> {
  const key = await subtle().importKey("raw", enc.encode(secret), { name: "HMAC", hash: "SHA-256" }, false, ["sign"]);
  return hex(await subtle().sign("HMAC", key, data as unknown as BufferSource));
}

function timingSafeEqual(a: string, b: string): boolean {
  if (a.length !== b.length) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) diff |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return diff === 0;
}

export function parseSignatureHeader(header: string | null | undefined): { timestamp?: number; signatures: string[] } {
  let timestamp: number | undefined;
  const signatures: string[] = [];
  for (const part of (header ?? "").split(",")) {
    const i = part.indexOf("=");
    if (i < 0) continue;
    const k = part.slice(0, i).trim();
    const v = part.slice(i + 1).trim();
    if (k === "t" && /^\d+$/.test(v)) timestamp = Number(v);
    else if (k === "v1" && v) signatures.push(v.toLowerCase());
  }
  return { timestamp, signatures };
}

const bytesOf = (body: string | Uint8Array | ArrayBuffer): Uint8Array =>
  typeof body === "string" ? enc.encode(body) : body instanceof Uint8Array ? body : new Uint8Array(body);

/** Build a Ship-Signature header value (handy in tests). */
export async function signWebhook(secret: string, body: string | Uint8Array, timestamp = Math.floor(Date.now() / 1000)): Promise<string> {
  const mac = await hmacHex(secret, concat(enc.encode(`${timestamp}.`), bytesOf(body)));
  return `t=${timestamp},v1=${mac}`;
}

/**
 * Verify a delivery and return its parsed JSON payload. Pass the raw body exactly as received
 * (before JSON parsing) and the Ship-Signature header. Throws WebhookVerificationError.
 */
export async function verifyWebhook<P = any>(
  secret: string,
  body: string | Uint8Array | ArrayBuffer,
  signatureHeader: string | null | undefined,
  o: VerifyOptions = {},
): Promise<P> {
  const raw = bytesOf(body);
  const { timestamp, signatures } = parseSignatureHeader(signatureHeader);
  if (timestamp === undefined || signatures.length === 0) throw new WebhookVerificationError("malformed Ship-Signature header");
  const tolerance = o.tolerance ?? 300;
  const now = o.now ?? Date.now() / 1000;
  if (tolerance && Math.abs(now - timestamp) > tolerance) throw new WebhookVerificationError("webhook timestamp outside the tolerance window");
  const expected = await hmacHex(secret, concat(enc.encode(`${timestamp}.`), raw));
  if (!signatures.some((s) => timingSafeEqual(s, expected))) throw new WebhookVerificationError("webhook signature does not match");
  try {
    return JSON.parse(new TextDecoder().decode(raw) || "{}") as P;
  } catch {
    throw new WebhookVerificationError("webhook body is not JSON");
  }
}
