// A tiny fake Ship API behind a fetch function.
import { Ship } from "../src/index.ts";

export type Handler = (req: Request, params: Record<string, string>) => unknown | Promise<unknown>;

export interface Recorded {
  method: string;
  url: URL;
  headers: Headers;
  body: string;
  bytes: Uint8Array;
  json(): any;
}

export class FakeAPI {
  routes: { method: string; rx: RegExp; handler: Handler }[] = [];
  requests: Recorded[] = [];

  /** handler: a value, a function, or a list consumed one per call (the last repeats). */
  on(method: string, path: string, handler: unknown): this {
    const rx = new RegExp("^/api/v1" + path.replace(/\{(\w+)\}/g, "(?<$1>[^/]+)") + "$");
    let h: Handler;
    if (Array.isArray(handler)) {
      const queue = [...handler];
      h = (req, p) => {
        const item = queue.length > 1 ? queue.shift() : queue[0];
        return typeof item === "function" ? (item as Handler)(req, p) : item;
      };
    } else if (typeof handler === "function") h = handler as Handler;
    else h = () => handler;
    this.routes.unshift({ method, rx, handler: h });
    return this;
  }

  fetch = async (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
    const req = new Request(input, init);
    const bytes = new Uint8Array(await req.clone().arrayBuffer());
    const body = new TextDecoder().decode(bytes);
    const url = new URL(req.url);
    this.requests.push({ method: req.method, url, headers: req.headers, body, bytes, json: () => JSON.parse(body || "{}") });
    for (const r of this.routes) {
      const m = r.method === req.method ? url.pathname.match(r.rx) : null;
      if (m) {
        const out = await r.handler(req, m.groups ?? {});
        if (out instanceof Response) return out;
        return Response.json(out);
      }
    }
    return Response.json({ ok: false, type: "error", status: 404, code: "not_found", message: `no route ${req.method} ${url.pathname}` }, { status: 404 });
  };

  calls(method: string, path: string): Recorded[] {
    return this.requests.filter((r) => r.method === method && r.url.pathname === "/api/v1" + path);
  }
}

export function sandboxJSON(extra: Record<string, unknown> = {}) {
  return {
    id: "sb_1",
    name: "test",
    state: "ready",
    labels: {},
    type: "default",
    vcpu: 2,
    memoryGB: 4,
    createdAt: "2026-11-27T10:00:00Z",
    network: { mode: "open", allow: [], status: "none" },
    ...extra,
  };
}

export const ndjson = (...events: unknown[]) =>
  new Response(events.map((e) => JSON.stringify(e)).join("\n") + "\n", { headers: { "Content-Type": "application/x-ndjson" } });

export function makeShip(api: FakeAPI): Ship {
  const ship = new Ship({ apiKey: "ship_test", baseUrl: "http://ship.test", fetch: api.fetch, pollIntervalMs: 1 });
  ship.http.backoff = () => 0;
  return ship;
}
