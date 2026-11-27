import { ConfigError } from "./errors.ts";
import { HttpClient, type FetchLike, type QueryValue } from "./http.ts";
import {
  AI,
  APIKeys,
  Credentials,
  DataRetentionResource,
  Deletions,
  Environments,
  Orgs,
  SavedSnapshots,
  Sandboxes,
  Snapshots,
  Telemetry,
  Webhooks,
  type CreateOptions,
} from "./resources.ts";
import { Sandbox, type ForkOptions, type OnExit, type ShipContext } from "./sandbox.ts";
import type * as T from "./types.ts";

export const DEFAULT_BASE_URL = "http://localhost:8080";

export interface ShipOptions {
  /** Default: SHIP_API_KEY. */
  apiKey?: string;
  /** Server origin or API base. Default: SHIP_API_URL, then http://localhost:8080. */
  baseUrl?: string;
  /** Per request timeout in ms (default 60000). */
  timeoutMs?: number;
  /** Retries for 429/503 on idempotent requests (default 3). */
  maxRetries?: number;
  /** Polling interval for waits in ms (default 1000). */
  pollIntervalMs?: number;
  /** Act for this org (sends X-Ship-Org). */
  org?: string;
  /** Custom fetch (tests, proxies). Default: globalThis.fetch. */
  fetch?: FetchLike;
}

function env(name: string): string | undefined {
  const g = globalThis as any;
  try {
    if (g.process?.env) return g.process.env[name];
    if (g.Deno?.env?.get) return g.Deno.env.get(name);
  } catch {
    // Deno without --allow-env
  }
  return undefined;
}

export function normalizeBaseUrl(url: string): string {
  let u = url.trim().replace(/\/+$/, "");
  if (!u.endsWith("/api/v1")) u += "/api/v1";
  return u;
}

/**
 * The Ship client.
 *
 * ```ts
 * const ship = new Ship(); // SHIP_API_KEY, SHIP_API_URL
 * await using sb = await ship.create({ type: "default" });
 * console.log((await sb.exec("uname -a")).stdout);
 * ```
 */
export class Ship {
  readonly http: HttpClient;
  readonly baseUrl: string;
  pollIntervalMs: number;
  readonly sandboxes: Sandboxes;
  readonly snapshots: Snapshots;
  readonly savedSnapshots: SavedSnapshots;
  readonly environments: Environments;
  readonly credentials: Credentials;
  readonly ai: AI;
  readonly apiKeys: APIKeys;
  readonly webhooks: Webhooks;
  readonly telemetry: Telemetry;
  readonly orgs: Orgs;
  readonly dataRetention: DataRetentionResource;
  readonly deletions: Deletions;
  private readonly ctx: ShipContext;

  constructor(o: ShipOptions = {}) {
    const apiKey = o.apiKey ?? env("SHIP_API_KEY");
    if (!apiKey) throw new ConfigError("no API key: pass { apiKey } or set SHIP_API_KEY");
    const f = o.fetch ?? (globalThis.fetch?.bind(globalThis) as FetchLike | undefined);
    if (!f) throw new ConfigError("no fetch available: pass { fetch } (Node 18+, Bun and Deno have one)");
    this.baseUrl = normalizeBaseUrl(o.baseUrl ?? env("SHIP_API_URL") ?? DEFAULT_BASE_URL);
    this.http = new HttpClient({ baseUrl: this.baseUrl, apiKey, maxRetries: o.maxRetries ?? 3, timeoutMs: o.timeoutMs ?? 60_000, org: o.org, fetch: f });
    this.pollIntervalMs = o.pollIntervalMs ?? 1000;
    const self = this;
    this.ctx = {
      http: this.http,
      get pollIntervalMs() {
        return self.pollIntervalMs;
      },
      deleteSandbox: (id, opts) => this.sandboxes.delete(id, opts),
      forkSandbox: (id, opts) => this.sandboxes.fork(id, opts as ForkOptions),
    };
    this.sandboxes = new Sandboxes(this.ctx);
    this.snapshots = new Snapshots(this.ctx);
    this.savedSnapshots = new SavedSnapshots(this.ctx);
    this.environments = new Environments(this.ctx);
    this.credentials = new Credentials(this.ctx);
    this.ai = new AI(this.ctx);
    this.apiKeys = new APIKeys(this.ctx);
    this.webhooks = new Webhooks(this.ctx);
    this.telemetry = new Telemetry(this.ctx);
    this.orgs = new Orgs(this.ctx);
    this.dataRetention = new DataRetentionResource(this.ctx);
    this.deletions = new Deletions(this.ctx);
  }

  /** Create a sandbox and wait until it is ready. */
  create(o: CreateOptions & { count: number }): Promise<Sandbox[]>;
  create(o?: CreateOptions): Promise<Sandbox>;
  create(o: CreateOptions = {}): Promise<Sandbox | Sandbox[]> {
    return this.sandboxes.create(o);
  }

  get(id: string): Promise<Sandbox> {
    return this.sandboxes.get(id);
  }

  list(o?: Parameters<Sandboxes["list"]>[0]): Promise<Sandbox[]> {
    return this.sandboxes.list(o);
  }

  /** A handle on an existing sandbox without fetching it. */
  sandbox(id: string, onExit: OnExit = null): Sandbox {
    return new Sandbox(this.ctx, id, onExit);
  }

  /** Create a sandbox, run fn, then delete it (or stop it with onExit: "stop"), even when fn throws. */
  async withSandbox<R>(o: CreateOptions, fn: (sb: Sandbox) => Promise<R>): Promise<R> {
    const sb = await this.sandboxes.create({ ...o, count: undefined });
    try {
      return await fn(sb);
    } finally {
      await sb.dispose();
    }
  }

  me(): Promise<T.MeResponse> {
    return this.http.json({ method: "GET", path: "/me" });
  }

  limits(): Promise<T.LimitsResponse> {
    return this.http.json({ method: "GET", path: "/limits" });
  }

  usage(o: { since?: string; until?: string } = {}): Promise<T.UsageResponse> {
    return this.http.json({ method: "GET", path: "/usage", query: o });
  }

  health(): Promise<T.Health> {
    return this.http.json({ method: "GET", path: "/health" });
  }

  async callerAddress(): Promise<string | null> {
    return (await this.http.json<T.CallerAddress>({ method: "GET", path: "/caller-address" })).address;
  }

  /** Call any endpoint (path relative to /api/v1). */
  request<R = any>(method: string, path: string, o: { body?: unknown; query?: Record<string, QueryValue> } = {}): Promise<R> {
    return this.http.json({ method: method.toUpperCase(), path: path.startsWith("/") ? path : `/${path}`, body: o.body, query: o.query });
  }
}
