import { ShipError } from "./errors.ts";
import { clean, esc, newIdempotencyKey, type HttpClient } from "./http.ts";
import { Sandbox, ttlFields, type ForkOptions, type OnExit, type ShipContext } from "./sandbox.ts";
import type * as T from "./types.ts";
import { LIVE_STATES, waitDeletion, waitSavedSnapshot, waitState, type Waiter } from "./wait.ts";

export interface CreateOptions {
  type?: "small" | "default" | "large" | "xlarge" | string;
  name?: string;
  labels?: Record<string, string>;
  env?: Record<string, string>;
  /** Environment id or name. */
  environment?: string;
  noEnv?: boolean;
  /** Seconds until auto-stop; 0 or null = never. Default 3600. */
  ttlSeconds?: number | null;
  snapshots?: boolean;
  monitoring?: boolean;
  network?: T.NetworkPolicyRequest | "open" | "deny" | "allow";
  failFast?: boolean;
  /** Create N copies (resolves to an array). */
  count?: number;
  setupScript?: string;
  visibility?: "private" | "shared";
  hostedPorts?: (number | T.HostedPortSpec)[];
  /** Files to write: { path: content } or a FileSpec list. */
  files?: Record<string, string> | T.FileSpec[];
  org?: string;
  /** Saved snapshot name or share code (shc_...). */
  from?: string;
  /** Base image name (default ubuntu-24.04). */
  image?: string;
  /** Wait until ready (default true). */
  wait?: boolean;
  timeoutMs?: number;
  /** Sent as Idempotency-Key; generated when not given so retries never create twice. */
  idempotencyKey?: string;
  /** What `await using` / withSandbox do at the end (default "delete"). */
  onExit?: OnExit;
}

export interface ListOptions {
  state?: string | string[];
  name?: string;
  namePrefix?: string;
  labels?: Record<string, string>;
  limit?: number;
  /** Every sandbox you can see in the org. */
  all?: boolean;
  sort?: string;
}

const net = (n: CreateOptions["network"]) => (typeof n === "string" ? { mode: n } : n);
const labelQuery = (labels?: Record<string, string>) => Object.entries(labels ?? {}).map(([k, v]) => `${k}=${v}`);

function sandboxesFrom(body: { sandbox?: T.Sandbox | null; sandboxes?: T.Sandbox[] }): T.Sandbox[] {
  if (body.sandboxes?.length) return body.sandboxes;
  return body.sandbox ? [body.sandbox] : [];
}

abstract class Resource {
  protected readonly ctx: ShipContext;
  constructor(ctx: ShipContext) {
    this.ctx = ctx;
  }
  protected get http(): HttpClient {
    return this.ctx.http;
  }
  protected get waiter(): Waiter {
    return { http: this.ctx.http, pollIntervalMs: this.ctx.pollIntervalMs };
  }
}

/** ship.sandboxes */
export class Sandboxes extends Resource {
  create(o: CreateOptions & { count: number }): Promise<Sandbox[]>;
  create(o?: CreateOptions): Promise<Sandbox>;
  async create(o: CreateOptions = {}): Promise<Sandbox | Sandbox[]> {
    const files = o.files && !Array.isArray(o.files) ? Object.entries(o.files).map(([path, content]) => ({ path, content })) : o.files;
    const body = {
      ...clean({
        type: o.type,
        name: o.name,
        labels: o.labels,
        env: o.env,
        environment: o.environment,
        noEnv: o.noEnv || undefined,
        snapshots: o.snapshots,
        monitoring: o.monitoring,
        network: net(o.network),
        failFast: o.failFast || undefined,
        count: o.count,
        setupScript: o.setupScript,
        visibility: o.visibility,
        hostedPorts: o.hostedPorts?.map((h) => (typeof h === "number" ? { port: h } : h)),
        files,
        org: o.org,
        from: o.from,
        image: o.image,
      }),
      ...ttlFields(o.ttlSeconds),
    };
    const res = await this.http.json<T.SandboxResponse>({
      method: "POST",
      path: "/sandboxes",
      body,
      headers: { "Idempotency-Key": o.idempotencyKey ?? newIdempotencyKey() },
      retry: true,
    });
    return this.finish(sandboxesFrom(res), o, "create");
  }

  private async finish(list: T.Sandbox[], o: { wait?: boolean; timeoutMs?: number; onExit?: OnExit; count?: number }, what: string) {
    const handles = list.map((s) => new Sandbox(this.ctx, s, o.onExit === undefined ? "delete" : o.onExit));
    if (o.wait ?? true) {
      await Promise.all(
        handles.map(async (h) => {
          if (!h.data || !LIVE_STATES.has(h.data.state)) h.setData(await waitState(this.waiter, h.id, LIVE_STATES, o.timeoutMs ?? 600_000, "ready"));
        }),
      );
    }
    if ((o.count ?? 1) > 1) return handles;
    if (!handles.length) throw new ShipError(`${what} returned no sandbox`);
    return handles[0];
  }

  /** One page of sandboxes. */
  page(o: ListOptions & { cursor?: string } = {}): Promise<T.SandboxListResponse> {
    const state = Array.isArray(o.state) ? o.state.join(",") : o.state;
    return this.http.json({
      method: "GET",
      path: "/sandboxes",
      query: { state, name: o.name, namePrefix: o.namePrefix, label: labelQuery(o.labels), limit: o.limit, cursor: o.cursor, all: o.all, sort: o.sort },
    });
  }

  /** Iterate every matching sandbox, following pagination. */
  async *iter(o: ListOptions = {}): AsyncGenerator<Sandbox> {
    let cursor: string | undefined;
    let n = 0;
    for (;;) {
      const page = await this.page({ ...o, cursor });
      for (const s of page.sandboxes ?? []) {
        yield new Sandbox(this.ctx, s, null);
        if (o.limit !== undefined && ++n >= o.limit) return;
      }
      if (!page.pageInfo?.hasMore || !page.pageInfo.nextCursor) return;
      cursor = page.pageInfo.nextCursor;
    }
  }

  /** Every matching sandbox (follows pagination). */
  async list(o: ListOptions = {}): Promise<Sandbox[]> {
    const out: Sandbox[] = [];
    for await (const s of this.iter(o)) out.push(s);
    return out;
  }

  async get(id: string): Promise<Sandbox> {
    const r = await this.http.json<T.SandboxResponse>({ method: "GET", path: `/sandboxes/${esc(id)}` });
    return new Sandbox(this.ctx, r.sandbox, null);
  }

  update(id: string, o: Parameters<Sandbox["update"]>[0]): Promise<Sandbox> {
    return new Sandbox(this.ctx, id, null).update(o);
  }

  stop(id: string, o?: Parameters<Sandbox["stop"]>[0]): Promise<Sandbox> {
    return new Sandbox(this.ctx, id, null).stop(o);
  }

  resume(id: string, o?: Parameters<Sandbox["resume"]>[0]): Promise<Sandbox> {
    return new Sandbox(this.ctx, id, null).resume(o);
  }

  fork(id: string, o: ForkOptions & { count: number }): Promise<Sandbox[]>;
  fork(id: string, o?: ForkOptions): Promise<Sandbox>;
  async fork(id: string, o: ForkOptions = {}): Promise<Sandbox | Sandbox[]> {
    const body = {
      ...clean({
        name: o.name,
        labels: o.labels,
        type: o.type,
        env: o.env,
        environment: o.environment,
        noEnv: o.noEnv || undefined,
        monitoring: o.monitoring,
        network: net(o.network),
        failFast: o.failFast || undefined,
        count: o.count,
      }),
      ...ttlFields(o.ttlSeconds),
    };
    const res = await this.http.json<T.LifecycleResponse>({
      method: "POST",
      path: `/sandboxes/${esc(id)}/fork`,
      body,
      headers: { "Idempotency-Key": o.idempotencyKey ?? newIdempotencyKey() },
      retry: true,
    });
    return this.finish(sandboxesFrom(res), o, "fork");
  }

  /** Delete a sandbox and its data (sends X-Ship-Confirm-Delete for you). */
  async delete(id: string, o: { wait?: boolean; timeoutMs?: number } = {}): Promise<T.DeletionResponse> {
    const res = await this.http.json<T.DeletionResponse>({ method: "DELETE", path: `/sandboxes/${esc(id)}`, headers: { "X-Ship-Confirm-Delete": id } });
    if (o.wait && res.operation && res.operation.status !== "completed") await waitDeletion(this.waiter, res.operation.id, o.timeoutMs ?? 600_000);
    return res;
  }

  usage(id: string, o: { since?: string; until?: string } = {}): Promise<T.SandboxUsageResponse> {
    return this.http.json({ method: "GET", path: `/sandboxes/${esc(id)}/usage`, query: o });
  }

  stopStatus(id: string, stopId: string): Promise<T.StopStatusResponse> {
    return this.http.json({ method: "GET", path: `/sandboxes/${esc(id)}/stops/${esc(stopId)}` });
  }
}

/** ship.snapshots: automatic snapshots. */
export class Snapshots extends Resource {
  async list(sandboxId?: string): Promise<T.Snapshot[]> {
    const path = sandboxId ? `/sandboxes/${esc(sandboxId)}/snapshots` : "/snapshots";
    return (await this.http.json<T.SnapshotList>({ method: "GET", path })).snapshots ?? [];
  }
  async latest(sandboxId: string): Promise<T.Snapshot | null> {
    return (await this.http.json<T.SnapshotResponse>({ method: "GET", path: `/sandboxes/${esc(sandboxId)}/snapshots/latest` })).snapshot;
  }
  delete(snapshotId: string): Promise<T.DeletionResponse> {
    return this.http.json({ method: "DELETE", path: `/snapshots/${esc(snapshotId)}`, headers: { "X-Ship-Confirm-Delete": snapshotId } });
  }
  deleteAll(sandboxId: string): Promise<T.DeletionResponse> {
    return this.http.json({ method: "DELETE", path: `/sandboxes/${esc(sandboxId)}/snapshots`, headers: { "X-Ship-Confirm-Delete": sandboxId } });
  }
  tree(snapshotId: string, o: { path?: string; limit?: number } = {}): Promise<T.SnapshotTree> {
    return this.http.json({ method: "GET", path: `/snapshots/${esc(snapshotId)}/tree`, query: o });
  }
  /** Raw bytes of a file in a snapshot (a folder comes back as a tar). */
  file(snapshotId: string, path: string): Promise<Uint8Array> {
    return this.http.bytes({ method: "GET", path: `/snapshots/${esc(snapshotId)}/files`, query: { path }, accept: "*/*" });
  }
  /** tar.gz of /home/user (whole: the whole filesystem). */
  download(snapshotId: string, o: { whole?: boolean } = {}): Promise<Uint8Array> {
    return this.http.bytes({ method: "GET", path: `/snapshots/${esc(snapshotId)}/download`, query: { whole: o.whole }, accept: "*/*", timeoutMs: 0 });
  }
  /** Start a new sandbox from this older snapshot. */
  async restore(snapshotId: string, o: { wait?: boolean; timeoutMs?: number } = {}): Promise<Sandbox> {
    const r = await this.http.json<T.SandboxResponse>({ method: "POST", path: `/snapshots/${esc(snapshotId)}/restore`, body: {} });
    const sb = new Sandbox(this.ctx, r.sandbox, null);
    if ((o.wait ?? true) && !LIVE_STATES.has(r.sandbox?.state)) await sb.waitReady({ timeoutMs: o.timeoutMs });
    return sb;
  }
}

/** ship.savedSnapshots: named snapshots that new sandboxes start from. */
export class SavedSnapshots extends Resource {
  readonly shares = {
    list: async (name: string): Promise<T.SnapshotShare[]> =>
      (await this.http.json<T.SnapshotShareList>({ method: "GET", path: `/saved-snapshots/${esc(name)}/shares` })).shares ?? [],
    /** The share code (shc_...) is only in this response. */
    create: (name: string): Promise<T.SnapshotShareResponse> => this.http.json({ method: "POST", path: `/saved-snapshots/${esc(name)}/shares`, body: {} }),
    revoke: (name: string, shareId: string): Promise<T.SnapshotShareResponse> =>
      this.http.json({ method: "DELETE", path: `/saved-snapshots/${esc(name)}/shares/${esc(shareId)}` }),
  };

  async list(o: { namePrefix?: string } = {}): Promise<T.SavedSnapshot[]> {
    return (await this.http.json<T.SavedSnapshotList>({ method: "GET", path: "/saved-snapshots", query: o })).snapshots ?? [];
  }
  async create(sandboxId: string, name: string, o: { wait?: boolean; timeoutMs?: number } = {}): Promise<T.SavedSnapshot> {
    const r = await this.http.json<T.SavedSnapshotResponse>({ method: "POST", path: "/saved-snapshots", body: { sandboxId, name } });
    if ((o.wait ?? true) && r.snapshot?.status !== "ready") return waitSavedSnapshot(this.waiter, name, o.timeoutMs ?? 1_800_000);
    return r.snapshot;
  }
  async get(name: string): Promise<T.SavedSnapshot> {
    return (await this.http.json<T.SavedSnapshotResponse>({ method: "GET", path: `/saved-snapshots/${esc(name)}` })).snapshot;
  }
  wait(name: string, o: { timeoutMs?: number } = {}): Promise<T.SavedSnapshot> {
    return waitSavedSnapshot(this.waiter, name, o.timeoutMs ?? 1_800_000);
  }
  delete(name: string): Promise<T.SavedSnapshotResponse> {
    return this.http.json({ method: "DELETE", path: `/saved-snapshots/${esc(name)}`, headers: { "X-Ship-Confirm-Delete": name } });
  }
}

export type EnvironmentUpdate = Partial<Omit<T.UpdateEnvironmentRequest, "network">> & { network?: T.NetworkPolicyRequest | "open" | "deny" | "allow" };

/** ship.environments */
export class Environments extends Resource {
  readonly vars = {
    set: (envId: string, key: string, value: string): Promise<T.EnvironmentResponse> =>
      this.http.json({ method: "PUT", path: `/environments/${esc(envId)}/vars/${esc(key)}`, body: { value } }),
    delete: (envId: string, key: string): Promise<T.EnvironmentResponse> => this.http.json({ method: "DELETE", path: `/environments/${esc(envId)}/vars/${esc(key)}` }),
  };
  readonly secretFiles = {
    set: (envId: string, path: string, contents: string): Promise<T.EnvironmentResponse> =>
      this.http.json({ method: "PUT", path: `/environments/${esc(envId)}/secret-files`, body: { path, contents } }),
    delete: (envId: string, path: string): Promise<T.EnvironmentResponse> =>
      this.http.json({ method: "DELETE", path: `/environments/${esc(envId)}/secret-files`, query: { path } }),
  };
  readonly repos = {
    add: (envId: string, repo: { repositoryId: string; baseBranch?: string; setupScript?: string; setupBlocking?: boolean; path?: string }): Promise<T.EnvironmentResponse> =>
      this.http.json({ method: "POST", path: `/environments/${esc(envId)}/repos`, body: clean(repo) }),
    remove: (envId: string, repositoryId: string): Promise<T.EnvironmentResponse> =>
      this.http.json({ method: "DELETE", path: `/environments/${esc(envId)}/repos/${esc(repositoryId)}` }),
    /** GitHub repositories you can add. */
    available: async (o: { q?: string; sync?: boolean } = {}): Promise<T.Repo[]> =>
      (await this.http.json<T.RepoList>({ method: "GET", path: "/repos", query: o })).repositories ?? [],
  };

  async list(): Promise<T.Environment[]> {
    return (await this.http.json<T.EnvironmentList>({ method: "GET", path: "/environments" })).environments ?? [];
  }
  /** Create an environment; extra fields are applied with update(). */
  async create(name: string, fields?: EnvironmentUpdate): Promise<T.Environment> {
    let r = await this.http.json<T.EnvironmentResponse>({ method: "POST", path: "/environments", body: { name } });
    if (fields && Object.keys(fields).length) r = await this.update(r.environment.id, fields);
    return r.environment;
  }
  async get(id: string): Promise<T.Environment> {
    return (await this.http.json<T.EnvironmentResponse>({ method: "GET", path: `/environments/${esc(id)}` })).environment;
  }
  /** Every field optional; a save makes a new version. */
  update(id: string, fields: EnvironmentUpdate): Promise<T.EnvironmentResponse> {
    const body = { ...fields, network: net(fields.network) };
    return this.http.json({ method: "PUT", path: `/environments/${esc(id)}`, body: clean(body) });
  }
  delete(id: string): Promise<T.EnvironmentResponse> {
    return this.http.json({ method: "DELETE", path: `/environments/${esc(id)}` });
  }
  /** Move sandboxes (all, or the given ids) to the latest version. */
  upgrade(id: string, sandboxIds?: string[]): Promise<T.UpgradeResponse> {
    return this.http.json({ method: "POST", path: `/environments/${esc(id)}/upgrade`, body: clean({ sandboxIds }) });
  }
}

/** ship.credentials */
export class Credentials extends Resource {
  private pp(profile: string, rest = ""): string {
    return `/credential-profiles/${esc(profile)}${rest}`;
  }
  readonly profiles = {
    list: async (): Promise<T.CredentialProfile[]> => (await this.http.json<T.CredentialProfileList>({ method: "GET", path: "/credential-profiles" })).profiles ?? [],
    create: async (name: string, o: { copyFrom?: string } = {}): Promise<T.CredentialProfile> =>
      (await this.http.json<T.CredentialProfileResponse>({ method: "POST", path: "/credential-profiles", body: clean({ name, copyFrom: o.copyFrom }) })).profile,
    update: async (profile: string, o: { name?: string; isDefault?: boolean }): Promise<T.CredentialProfile> =>
      (await this.http.json<T.CredentialProfileResponse>({ method: "PUT", path: this.pp(profile), body: clean(o) })).profile,
    delete: async (profile: string): Promise<void> => {
      await this.http.json({ method: "DELETE", path: this.pp(profile) });
    },
  };
  /** Credentials such as anthropic-api-key, openai-api-key, claude-subscription. */
  readonly keys = {
    set: async (profile: string, credential: string, value: string, o: { keepCurrent?: boolean } = {}): Promise<T.CredentialProfile> =>
      (await this.http.json<T.CredentialProfileResponse>({ method: "PUT", path: this.pp(profile, `/keys/${esc(credential)}`), body: clean({ value, keepCurrent: o.keepCurrent || undefined }) })).profile,
    delete: async (profile: string, credential: string): Promise<T.CredentialProfile> =>
      (await this.http.json<T.CredentialProfileResponse>({ method: "DELETE", path: this.pp(profile, `/keys/${esc(credential)}`) })).profile,
  };
  readonly accounts = {
    list: async (profile: string, credential: string): Promise<T.CredentialAccount[]> =>
      (await this.http.json<T.CredentialAccountsResponse>({ method: "GET", path: this.pp(profile, `/accounts/${esc(credential)}`) })).accounts ?? [],
    add: async (profile: string, credential: string, value: string, o: { keepCurrent?: boolean } = {}): Promise<T.CredentialAccount[]> =>
      (await this.http.json<T.CredentialAccountsResponse>({ method: "POST", path: this.pp(profile, `/accounts/${esc(credential)}`), body: clean({ value, keepCurrent: o.keepCurrent || undefined }) })).accounts ?? [],
    activate: async (profile: string, credential: string, accountId: string): Promise<T.CredentialAccount[]> =>
      (await this.http.json<T.CredentialAccountsResponse>({ method: "PUT", path: this.pp(profile, `/accounts/${esc(credential)}/${esc(accountId)}/active`), body: {} })).accounts ?? [],
    remove: async (profile: string, credential: string, accountId: string): Promise<T.CredentialAccount[]> =>
      (await this.http.json<T.CredentialAccountsResponse>({ method: "DELETE", path: this.pp(profile, `/accounts/${esc(credential)}/${esc(accountId)}`) })).accounts ?? [],
  };
  /** OpenAI-compatible custom APIs. */
  readonly customApis = {
    set: async (profile: string, name: string, value: string, baseUrl: string): Promise<T.CredentialProfile> =>
      (await this.http.json<T.CredentialProfileResponse>({ method: "PUT", path: this.pp(profile, `/custom-apis/${esc(name)}`), body: { value, baseUrl } })).profile,
    delete: async (profile: string, name: string): Promise<T.CredentialProfile> =>
      (await this.http.json<T.CredentialProfileResponse>({ method: "DELETE", path: this.pp(profile, `/custom-apis/${esc(name)}`) })).profile,
  };
}

/** ship.ai */
export class AI extends Resource {
  readonly proxy = {
    get: (): Promise<T.AIProxyInfo> => this.http.json({ method: "GET", path: "/ai-proxy" }),
    set: (enabled: boolean): Promise<T.AIProxyInfo> => this.http.json({ method: "PUT", path: "/ai-proxy", body: { enabled } }),
  };
  usage(o: { days?: number; profile?: string } = {}): Promise<T.AIUsage> {
    return this.http.json({ method: "GET", path: "/ai-usage", query: o });
  }
  sandboxUsage(sandboxId: string, o: { days?: number } = {}): Promise<T.SandboxAIUsage> {
    return this.http.json({ method: "GET", path: `/sandboxes/${esc(sandboxId)}/ai-usage`, query: o });
  }
  async setAccess(sandboxId: string, blocked: boolean): Promise<void> {
    await this.http.json({ method: "PUT", path: `/sandboxes/${esc(sandboxId)}/ai-access`, body: { blocked } });
  }
  /** Integrated agent providers and their models. */
  models(): Promise<T.ProviderModels> {
    return this.http.json({ method: "GET", path: "/provider-models" });
  }
}

/** ship.apiKeys */
export class APIKeys extends Resource {
  list(): Promise<T.APIKeyList> {
    return this.http.json({ method: "GET", path: "/api-keys" });
  }
  /** The secret (ship_...) is only in this response. */
  create(o: T.CreateAPIKeyRequest): Promise<T.APIKeyResponse> {
    return this.http.json({ method: "POST", path: "/api-keys/scoped", body: clean(o as unknown as Record<string, unknown>) });
  }
  delete(id: string): Promise<T.APIKeyResponse> {
    return this.http.json({ method: "DELETE", path: `/api-keys/${esc(id)}` });
  }
  rotate(id: string): Promise<T.APIKeyResponse> {
    return this.http.json({ method: "POST", path: `/api-keys/${esc(id)}/rotate`, body: {} });
  }
  usage(id: string): Promise<T.APIKeyUsage> {
    return this.http.json({ method: "GET", path: `/api-keys/${esc(id)}/usage` });
  }
}

/** ship.webhooks. Verify deliveries with verifyWebhook. */
export class Webhooks extends Resource {
  async list(): Promise<T.Webhook[]> {
    return (await this.http.json<T.WebhookList>({ method: "GET", path: "/webhooks" })).webhooks ?? [];
  }
  /** The signing secret (whsec_...) is only in this response. */
  create(o: { url: string; events: string[]; name?: string }): Promise<T.WebhookResponse> {
    return this.http.json({ method: "POST", path: "/webhooks", body: clean(o) });
  }
  async get(id: string): Promise<T.Webhook> {
    return (await this.http.json<T.WebhookResponse>({ method: "GET", path: `/webhooks/${esc(id)}` })).webhook;
  }
  async update(id: string, o: { url?: string; events?: string[]; name?: string }): Promise<T.Webhook> {
    return (await this.http.json<T.WebhookResponse>({ method: "PATCH", path: `/webhooks/${esc(id)}`, body: clean(o) })).webhook;
  }
  async delete(id: string): Promise<void> {
    await this.http.json({ method: "DELETE", path: `/webhooks/${esc(id)}` });
  }
  rotate(id: string): Promise<T.WebhookResponse> {
    return this.http.json({ method: "POST", path: `/webhooks/${esc(id)}/rotate`, body: {} });
  }
}

/** ship.telemetry: OTLP/HTTP export. */
export class Telemetry extends Resource {
  get(): Promise<T.TelemetryResponse> {
    return this.http.json({ method: "GET", path: "/telemetry" });
  }
  set(endpoint: string, headers?: Record<string, string>): Promise<T.TelemetryResponse> {
    return this.http.json({ method: "PUT", path: "/telemetry", body: clean({ endpoint, headers }) });
  }
  delete(): Promise<T.TelemetryResponse> {
    return this.http.json({ method: "DELETE", path: "/telemetry" });
  }
}

/** ship.orgs */
export class Orgs extends Resource {
  async list(): Promise<T.Org[]> {
    return (await this.http.json<T.OrgList>({ method: "GET", path: "/orgs" })).orgs ?? [];
  }
  async create(name: string): Promise<T.Org> {
    return (await this.http.json<T.OrgResponse>({ method: "POST", path: "/orgs", body: { name } })).org;
  }
  async update(org: string, o: { name?: string; newSandboxesPrivate?: boolean }): Promise<T.Org> {
    return (await this.http.json<T.OrgResponse>({ method: "PATCH", path: `/orgs/${esc(org)}`, body: clean(o) })).org;
  }
  /** Sticky active org (null = your personal account). */
  async setActive(org: string | null): Promise<T.OrgRef> {
    return (await this.http.json<T.ActiveOrgResponse>({ method: "PATCH", path: "/orgs/active", body: { org } })).active;
  }
  async members(org: string): Promise<T.OrgMember[]> {
    return (await this.http.json<T.OrgMembers>({ method: "GET", path: `/orgs/${esc(org)}/members` })).members ?? [];
  }
  invite(org: string, o: { login?: string; email?: string; role?: string } = {}): Promise<T.InviteResponse> {
    return this.http.json({ method: "POST", path: `/orgs/${esc(org)}/invites`, body: clean(o) });
  }
  async join(inviteCode: string): Promise<T.Org> {
    return (await this.http.json<T.OrgResponse>({ method: "POST", path: "/orgs/join", body: { inviteCode } })).org;
  }
  async updateMember(org: string, userId: string, o: { role?: string; usageCapDollars?: number | null }): Promise<void> {
    await this.http.json({ method: "PUT", path: `/orgs/${esc(org)}/members/${esc(userId)}`, body: clean(o) });
  }
  async removeMember(org: string, userId: string): Promise<void> {
    await this.http.json({ method: "DELETE", path: `/orgs/${esc(org)}/members/${esc(userId)}` });
  }
}

/** ship.dataRetention */
export class DataRetentionResource extends Resource {
  get(): Promise<T.DataRetention> {
    return this.http.json({ method: "GET", path: "/account/data-retention" });
  }
  /** Enabling zero data retention needs confirmation: "DELETE MY DATA". */
  update(o: T.DataRetentionRequest): Promise<T.DataRetention> {
    return this.http.json({ method: "PATCH", path: "/account/data-retention", body: clean(o as unknown as Record<string, unknown>) });
  }
}

/** ship.deletions */
export class Deletions extends Resource {
  async get(operationId: string): Promise<T.DeletionOperation | null | undefined> {
    return (await this.http.json<T.DeletionResponse>({ method: "GET", path: `/deletion-operations/${esc(operationId)}` })).operation;
  }
  wait(operationId: string, o: { timeoutMs?: number } = {}): Promise<T.DeletionOperation> {
    return waitDeletion(this.waiter, operationId, o.timeoutMs ?? 600_000);
  }
}
