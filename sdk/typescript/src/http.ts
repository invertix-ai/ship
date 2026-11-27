import { APIConnectionError, APIError, errorFromResponse } from "./errors.ts";

export const VERSION = "0.1.0";
const RETRY_STATUSES = new Set([429, 503]);
const IDEMPOTENT = new Set(["GET", "HEAD", "PUT", "DELETE", "OPTIONS"]);

export type FetchLike = (input: string | URL | Request, init?: RequestInit) => Promise<Response>;
export type QueryValue = string | number | boolean | undefined | null | readonly (string | number)[];

export interface RequestOptions {
  method: string;
  /** Relative to the API base (/api/v1), or a full URL when absolute is true. */
  path: string;
  query?: Record<string, QueryValue>;
  body?: unknown;
  /** Raw request bytes (for signed upload URLs). */
  bytes?: Uint8Array;
  headers?: Record<string, string>;
  /** Force retry eligibility. Default: only idempotent methods are retried. */
  retry?: boolean;
  accept?: string;
  /** Per request timeout in ms (default: the client timeout). 0 disables it. */
  timeoutMs?: number;
  /** Signed URLs: no auth header, path is a full URL. */
  absolute?: boolean;
  signal?: AbortSignal;
}

export interface HttpConfig {
  baseUrl: string;
  apiKey: string;
  maxRetries: number;
  timeoutMs: number;
  org?: string;
  fetch: FetchLike;
}

export function backoffMs(attempt: number, retryAfter?: number): number {
  if (retryAfter !== undefined && retryAfter >= 0) return Math.min(retryAfter, 60) * 1000 + Math.random() * 250;
  const base = Math.min(8000, 500 * 2 ** attempt);
  return base / 2 + Math.random() * (base / 2);
}

export const sleep = (ms: number, signal?: AbortSignal): Promise<void> =>
  new Promise((resolve, reject) => {
    if (signal?.aborted) return reject(signal.reason);
    const t = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    const onAbort = () => {
      clearTimeout(t);
      reject(signal?.reason);
    };
    signal?.addEventListener("abort", onAbort, { once: true });
  });

function buildQuery(q?: Record<string, QueryValue>): string {
  if (!q) return "";
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(q)) {
    if (v === undefined || v === null || v === false) continue;
    if (Array.isArray(v)) for (const x of v) sp.append(k, String(x));
    else sp.append(k, String(v));
  }
  const s = sp.toString();
  return s ? `?${s}` : "";
}

/** Combine an optional caller signal with a timeout (AbortSignal.any is not in Node 18). */
function withTimeout(signal: AbortSignal | undefined, ms: number): { signal?: AbortSignal; done: () => void } {
  if (!ms && !signal) return { done: () => {} };
  const ctrl = new AbortController();
  const timer = ms ? setTimeout(() => ctrl.abort(new APIConnectionError(`request timed out after ${ms} ms`)), ms) : undefined;
  const onAbort = () => ctrl.abort(signal?.reason);
  if (signal) {
    if (signal.aborted) ctrl.abort(signal.reason);
    else signal.addEventListener("abort", onAbort, { once: true });
  }
  return {
    signal: ctrl.signal,
    done: () => {
      if (timer) clearTimeout(timer);
      signal?.removeEventListener("abort", onAbort);
    },
  };
}

export class HttpClient {
  readonly cfg: HttpConfig;
  /** Overridable for tests. */
  backoff: (attempt: number, retryAfter?: number) => number = backoffMs;

  constructor(cfg: HttpConfig) {
    this.cfg = cfg;
  }

  private headers(o: RequestOptions): Record<string, string> {
    const h: Record<string, string> = { Accept: o.accept ?? "application/json", "X-Ship-Client": `ship-sdk-ts/${VERSION}` };
    if (!o.absolute) {
      h.Authorization = `Bearer ${this.cfg.apiKey}`;
      if (this.cfg.org) h["X-Ship-Org"] = this.cfg.org;
    }
    if (o.body !== undefined) h["Content-Type"] = "application/json";
    return { ...h, ...o.headers };
  }

  /** Send with retries. The caller owns the returned response (and must read or cancel its body). */
  async send(o: RequestOptions): Promise<{ res: Response; done: () => void }> {
    const url = o.absolute ? o.path : this.cfg.baseUrl + o.path + buildQuery(o.query);
    const canRetry = o.retry ?? IDEMPOTENT.has(o.method.toUpperCase());
    for (let attempt = 0; ; attempt++) {
      const t = withTimeout(o.signal, o.timeoutMs ?? this.cfg.timeoutMs);
      let res: Response;
      try {
        res = await this.cfg.fetch(url, {
          method: o.method,
          headers: this.headers(o),
          body: o.bytes ?? (o.body !== undefined ? JSON.stringify(o.body) : undefined),
          signal: t.signal,
        } as RequestInit);
      } catch (e) {
        t.done();
        if (o.signal?.aborted) throw o.signal.reason ?? e;
        if (canRetry && attempt < this.cfg.maxRetries) {
          await sleep(this.backoff(attempt));
          continue;
        }
        if (e instanceof APIConnectionError) throw e;
        throw new APIConnectionError(e instanceof Error ? e.message : String(e), e);
      }
      if (RETRY_STATUSES.has(res.status) && canRetry && attempt < this.cfg.maxRetries) {
        const ra = res.headers.get("retry-after");
        await res.body?.cancel().catch(() => {});
        t.done();
        await sleep(this.backoff(attempt, ra && !Number.isNaN(Number(ra)) ? Number(ra) : undefined));
        continue;
      }
      if (res.status >= 400) {
        const text = await res.text().catch(() => "");
        t.done();
        const body = parseJSON(text) as any;
        // 409 idempotency_in_progress: the first attempt with this key is still running.
        const code = body?.code ?? body?.error?.code;
        if (res.status === 409 && code === "idempotency_in_progress" && o.headers?.["Idempotency-Key"] && attempt < this.cfg.maxRetries) {
          await sleep(this.backoff(attempt));
          continue;
        }
        throw errorFromResponse(res.status, body ?? text, res.headers);
      }
      return { res, done: t.done };
    }
  }

  /** JSON request: returns the decoded body (throws APIError on errors or ok: false). */
  async json<T = any>(o: RequestOptions): Promise<T> {
    const { res, done } = await this.send(o);
    try {
      const text = await res.text();
      if (!text) return {} as T;
      const body = parseJSON(text);
      if (body === undefined) throw new APIError({ status: res.status, code: "invalid_json", message: `response is not JSON: ${text.slice(0, 200)}` });
      if (body && typeof body === "object" && (body as any).ok === false) throw errorFromResponse(500, body, res.headers);
      return body as T;
    } finally {
      done();
    }
  }

  async bytes(o: RequestOptions): Promise<Uint8Array> {
    const { res, done } = await this.send(o);
    try {
      return new Uint8Array(await res.arrayBuffer());
    } finally {
      done();
    }
  }

  /** NDJSON request: yields one object per line until the stream ends. */
  async *ndjson(o: RequestOptions): AsyncGenerator<Record<string, any>> {
    const { res, done } = await this.send({ accept: "application/x-ndjson", ...o });
    try {
      if (!res.body) return;
      yield* readNDJSON(res.body);
    } finally {
      done();
    }
  }
}

function parseJSON(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

/** Split a byte stream into JSON lines. Cancels the stream when the consumer stops early. */
export async function* readNDJSON(body: ReadableStream<Uint8Array>): AsyncGenerator<Record<string, any>> {
  const reader = body.getReader();
  const dec = new TextDecoder();
  let buf = "";
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (value) buf += dec.decode(value, { stream: true });
      let nl: number;
      while ((nl = buf.indexOf("\n")) >= 0) {
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (line) yield parseLine(line);
      }
      if (done) break;
    }
    const rest = (buf + dec.decode()).trim();
    if (rest) yield parseLine(rest);
  } finally {
    await reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

function parseLine(line: string): Record<string, any> {
  const v = parseJSON(line);
  if (v && typeof v === "object" && !Array.isArray(v)) return v as Record<string, any>;
  return v === undefined ? { type: "error", error: "invalid_json", message: line.slice(0, 200) } : { type: "data", data: v };
}

export const esc = (s: string | number): string => encodeURIComponent(String(s));

/** Drop undefined values so the server applies its defaults. */
export function clean<T extends Record<string, unknown>>(o: T): Partial<T> {
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(o)) if (v !== undefined) out[k] = v;
  return out as Partial<T>;
}

export function newIdempotencyKey(): string {
  const c = (globalThis as any).crypto;
  if (c?.randomUUID) return c.randomUUID();
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}-${Math.random().toString(36).slice(2)}`;
}

// Base64 without Buffer, for browsers and Deno.
export function toBase64(bytes: Uint8Array): string {
  let s = "";
  for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  return btoa(s);
}

export function fromBase64(b64: string): Uint8Array {
  const s = atob(b64);
  const out = new Uint8Array(s.length);
  for (let i = 0; i < s.length; i++) out[i] = s.charCodeAt(i);
  return out;
}
