/**
 * Eve sandbox provider: run Eve agents (https://www.npmjs.com/package/eve) in Ship sandboxes.
 *
 * Checked against eve 1.5 (`eve/sandbox/provider`). This module has no dependency on eve:
 * it returns the definition object that eve's `defineSandboxProvider()` takes.
 *
 * ```ts
 * import { defineSandboxProvider, SandboxSessionGoneError, SANDBOX_AGENT_ENV } from "eve/sandbox/provider";
 * import { shipSandboxProvider } from "@ship-sandbox/sdk/eve";
 *
 * export const ShipSandbox = defineSandboxProvider(shipSandboxProvider({ SandboxSessionGoneError, agentEnv: SANDBOX_AGENT_ENV }));
 * export const environment = ShipSandbox.environment({ type: "small", noEnv: true });
 * // agent/sandbox.ts: export default defineSandbox(() => environment.open());
 * ```
 *
 * Lifecycle mapping:
 * - prepare: builds a template sandbox, lets eve seed workspace and skill files, saves it as a
 *   saved snapshot named after eve's template key (reused when it already exists).
 * - start: one sandbox per eve session. The create carries an Idempotency-Key derived from the
 *   session id, so concurrent starts for the same session get the same sandbox.
 * - resume: reconnects by sandbox id (resuming a stopped sandbox), or throws SandboxSessionGoneError.
 * - onSessionIdle: stops the sandbox (files are kept). onSessionEnd: deletes it.
 * - network: "allow-all" and "deny-all" open options are enforced by Ship's host firewall; an
 *   allow list `{ allow: [...] }` maps to Ship's allow mode.
 */
import { NotFoundError } from "./errors.ts";
import { Ship, type ShipOptions } from "./client.ts";
import { Sandbox } from "./sandbox.ts";
import { sleep } from "./http.ts";
import type * as T from "./types.ts";

// ----- Structural copies of the eve 1.5 provider types we implement (no runtime import). -----

export interface EveSandboxProcess {
  readonly pid?: number;
  readonly stdin?: WritableStream<Uint8Array>;
  readonly stdout: ReadableStream<Uint8Array>;
  readonly stderr: ReadableStream<Uint8Array>;
  wait(): PromiseLike<{ exitCode: number }>;
  kill(): PromiseLike<void>;
}

export interface EveSandboxConnection {
  readonly workspaceRoot?: string;
  spawn(o: {
    readonly signal?: AbortSignal;
    readonly stdin?: boolean;
    readonly command: string;
    readonly env: Readonly<Record<string, string>>;
    readonly workingDirectory: string;
  }): Promise<EveSandboxProcess>;
  readFile(o: { readonly signal?: AbortSignal; readonly path: string }): Promise<Uint8Array | ReadableStream<Uint8Array> | null>;
  writeFiles(o: { readonly signal?: AbortSignal; readonly files: readonly { readonly content: Uint8Array; readonly path: string }[] }): Promise<void>;
  removePath(o: { readonly signal?: AbortSignal; readonly force?: boolean; readonly path: string; readonly recursive?: boolean }): Promise<void>;
  stop(): Promise<void>;
  readonly extensions?: { setNetworkPolicy(policy: EveNetworkPolicy): Promise<void> };
}

export interface EveSessionContext {
  readonly session: { readonly id: string };
  readonly kind: string;
  readonly storagePath: string;
  resolveProjectPath(path: string): string;
}

export interface EvePrepareContext {
  readonly isEmpty: boolean;
  readonly storagePath: string;
  log(message: string): void;
  populate(connection: EveSandboxConnection, options?: { readonly mountedAt?: string }): Promise<void>;
  templateKey(identity: Record<string, unknown>): string;
}

/** "allow-all", "deny-all", or an allow list of domains / IPs / CIDRs. */
export type EveNetworkPolicy = "allow-all" | "deny-all" | { readonly allow: readonly string[] };

export interface ShipEveOpenOptions {
  readonly networkPolicy?: EveNetworkPolicy;
}

export interface ShipEveArtifact {
  readonly [key: string]: string | null;
  snapshot: string | null;
}

export interface ShipEveState {
  readonly [key: string]: string | number;
  sandboxId: string;
  version: number;
}

export interface ShipEveEnvironmentOptions extends Pick<ShipOptions, "apiKey" | "baseUrl" | "org"> {
  /** Machine size (small | default | large | xlarge). */
  type?: string;
  /** Saved snapshot (or share code) that templates and sessions start from. */
  from?: string;
  /** Keep your account secrets and credentials out of the sandbox (recommended for agents others control). */
  noEnv?: boolean;
  /** Extra environment variables for every sandbox. */
  env?: Record<string, string>;
  /** Auto-stop timer in seconds (default 3600; null = never). */
  ttlSeconds?: number | null;
  /** Workspace root (default /workspace). */
  workspaceRoot?: string;
  /** Namespace mixed into sandbox identities, so two apps sharing an account do not collide. */
  namespace?: string;
}

export interface ShipEveProviderOptions {
  /** eve's SandboxSessionGoneError class, so resume() can signal a lost sandbox. */
  SandboxSessionGoneError?: new (message: string) => Error;
  /** eve's SANDBOX_AGENT_ENV: variables eve's agent runtime needs in every sandbox. */
  agentEnv?: Readonly<Record<string, string>>;
  /** Override the client (tests). */
  ship?: Ship;
}

// ---------------------------------------------------------------------------------------------

const enc = new TextEncoder();

async function sha256Hex(s: string): Promise<string> {
  const d = await (globalThis as any).crypto.subtle.digest("SHA-256", enc.encode(s));
  return Array.from(new Uint8Array(d), (b: number) => b.toString(16).padStart(2, "0")).join("");
}

function networkBody(p?: EveNetworkPolicy): T.NetworkPolicyRequest | undefined {
  if (p === undefined || p === "allow-all") return undefined;
  if (p === "deny-all") return { mode: "deny" };
  if (typeof p === "object" && Array.isArray(p.allow)) return { mode: "allow", allow: [...p.allow] };
  throw new Error(`Ship cannot enforce this eve network policy: ${JSON.stringify(p)}`);
}

const q = (s: string) => `'${s.replace(/'/g, `'\\''`)}'`;

/** Wrap a Ship detached command as an eve SandboxProcess (byte streams, wait, kill, optional stdin). */
async function spawnProcess(sb: Sandbox, o: Parameters<EveSandboxConnection["spawn"]>[0]): Promise<EveSandboxProcess> {
  const cmd = await sb.spawn(o.command, { cwd: o.workingDirectory, env: { ...o.env }, keepStdin: o.stdin || undefined });
  let outCtl!: ReadableStreamDefaultController<Uint8Array>;
  let errCtl!: ReadableStreamDefaultController<Uint8Array>;
  const stdout = new ReadableStream<Uint8Array>({ start: (c) => void (outCtl = c) });
  const stderr = new ReadableStream<Uint8Array>({ start: (c) => void (errCtl = c) });
  let killed = false;
  const kill = async () => {
    if (killed) return;
    killed = true;
    await cmd.kill().catch(() => {});
  };
  o.signal?.addEventListener("abort", () => void kill(), { once: true });

  const done = (async () => {
    let exitCode = 1;
    try {
      for await (const ev of cmd.stream()) {
        if (ev.type === "stdout" && ev.data) outCtl.enqueue(enc.encode(ev.data));
        else if (ev.type === "stderr" && ev.data) errCtl.enqueue(enc.encode(ev.data));
        else if (ev.type === "exit") exitCode = ev.exitCode ?? (killed ? 137 : 1);
      }
    } catch (e) {
      if (!killed) {
        outCtl.error(e);
        errCtl.error(e);
        throw e;
      }
      exitCode = 137;
    }
    outCtl.close();
    errCtl.close();
    return { exitCode };
  })();
  done.catch(() => {});

  const stdin = o.stdin
    ? new WritableStream<Uint8Array>({
        write: (chunk) => cmd.write(chunk),
        close: () => cmd.closeStdin(),
        abort: () => cmd.closeStdin(),
      })
    : undefined;
  return { pid: cmd.processId, stdin, stdout, stderr, wait: () => done, kill };
}

function connect(sb: Sandbox, opts: ShipEveEnvironmentOptions): EveSandboxConnection {
  return {
    workspaceRoot: opts.workspaceRoot ?? "/workspace",
    spawn: (o) => spawnProcess(sb, o),
    async readFile({ path }) {
      try {
        const info = await sb.files.info(path);
        if (info.isDir) throw new Error(`${path} is a directory`);
      } catch (e) {
        if (e instanceof NotFoundError) return null;
        throw e;
      }
      return sb.files.download(path);
    },
    async writeFiles({ files }) {
      for (const f of files) await sb.files.write(f.path, f.content);
    },
    async removePath({ path, force, recursive }) {
      try {
        await sb.files.delete(path, { recursive });
      } catch (e) {
        if (force && e instanceof NotFoundError) return;
        throw e;
      }
    },
    async stop() {
      await sb.refresh().catch(() => sb);
      if (sb.state === "archived" || sb.state === "archiving") return;
      await sb.stop({ wait: false });
    },
    extensions: {
      setNetworkPolicy: async (policy: EveNetworkPolicy) => {
        await sb.network.set(networkBody(policy) ?? { mode: "open" });
      },
    },
  };
}

async function ensureLive(sb: Sandbox): Promise<Sandbox> {
  await sb.refresh();
  if (sb.state === "archived") await sb.resume();
  else if (sb.state === "archiving") {
    for (let i = 0; i < 600 && sb.state === "archiving"; i++) {
      await sleep(1000);
      await sb.refresh();
    }
    await sb.resume();
  } else if (sb.state !== "ready" && sb.state !== "idle" && sb.state !== "running") await sb.waitReady();
  return sb;
}

/** The definition object for eve's defineSandboxProvider(). */
export function shipSandboxProvider(p: ShipEveProviderOptions = {}) {
  const Gone = p.SandboxSessionGoneError ?? class SandboxSessionGoneError extends Error {};
  return {
    name: "ship",
    stateProtocolVersion: 1,
    environment(opts: ShipEveEnvironmentOptions) {
      opts ??= {};
      const ship = p.ship ?? new Ship({ apiKey: opts.apiKey, baseUrl: opts.baseUrl, org: opts.org });
      const root = opts.workspaceRoot ?? "/workspace";
      const env = { ...(p.agentEnv ?? {}), ...(opts.env ?? {}) };
      const sessionKey = async (id: string) => (await sha256Hex(`${opts.namespace ?? ""}\0${id}`)).slice(0, 32);

      const createSandbox = async (o: { name: string; labels: Record<string, string>; from?: string | null; network?: T.NetworkPolicyRequest; idempotencyKey?: string }) => {
        const sb = await ship.sandboxes.create({
          name: o.name,
          labels: o.labels,
          type: opts.type,
          from: o.from ?? undefined,
          noEnv: opts.noEnv,
          env: Object.keys(env).length ? env : undefined,
          ttlSeconds: opts.ttlSeconds === undefined ? 3600 : opts.ttlSeconds,
          network: o.network,
          idempotencyKey: o.idempotencyKey,
          onExit: null,
        });
        await sb.exec(`mkdir -p ${q(root)} && chown user:user ${q(root)}`, { user: "root" });
        return sb;
      };

      const findSession = async (key: string): Promise<Sandbox | undefined> => {
        const found = await ship.sandboxes.list({ labels: { "eve-session": key }, limit: 1 });
        return found[0];
      };

      return {
        async prepare(ctx: EvePrepareContext): Promise<ShipEveArtifact> {
          if (ctx.isEmpty) return { snapshot: opts.from ?? null };
          const name = `eve-tpl-${ctx.templateKey({ provider: "ship", from: opts.from ?? null, type: opts.type ?? null, root }).slice(0, 32)}`;
          try {
            const existing = await ship.savedSnapshots.get(name);
            if (existing.status === "ready") return { snapshot: name };
          } catch (e) {
            if (!(e instanceof NotFoundError)) throw e;
          }
          ctx.log(`ship: building template ${name}`);
          const sb = await createSandbox({ name, labels: { "eve-template": "1" }, from: opts.from });
          try {
            await ctx.populate(connect(sb, opts));
            await sb.snapshot(name);
          } finally {
            await sb.delete().catch(() => {});
          }
          return { snapshot: name };
        },

        async start(ctx: EveSessionContext, open: ShipEveOpenOptions | undefined, artifact: ShipEveArtifact) {
          const key = await sessionKey(ctx.session.id);
          let sb = await findSession(key);
          if (sb) sb = await ensureLive(sb);
          else {
            sb = await createSandbox({
              name: `eve-${key}`,
              labels: { "eve-session": key, "eve-kind": ctx.kind },
              from: artifact?.snapshot,
              network: networkBody(open?.networkPolicy),
              idempotencyKey: `eve-start-${key}`,
            });
          }
          const state: ShipEveState = { sandboxId: sb.id, version: 1 };
          return { connection: connect(sb, opts), state };
        },

        async resume(_ctx: EveSessionContext, _artifact: ShipEveArtifact, state: ShipEveState) {
          if (!state || typeof state.sandboxId !== "string") throw new Gone("Ship sandbox state is missing");
          let sb: Sandbox;
          try {
            sb = await ship.sandboxes.get(state.sandboxId);
          } catch (e) {
            if (e instanceof NotFoundError) throw new Gone(`Ship sandbox ${state.sandboxId} is gone`);
            throw e;
          }
          if (sb.data?.dataExpiredAt || sb.state === "error") throw new Gone(`Ship sandbox ${state.sandboxId} can no longer be used`);
          return connect(await ensureLive(sb), opts);
        },

        async onSessionIdle(ctx: EveSessionContext, state: ShipEveState | null) {
          const id = state?.sandboxId ?? (await findSession(await sessionKey(ctx.session.id)))?.id;
          if (!id) return;
          try {
            const sb = await ship.sandboxes.get(id);
            if (sb.state === "ready" || sb.state === "idle" || sb.state === "running") await sb.stop({ wait: false });
          } catch (e) {
            if (!(e instanceof NotFoundError)) throw e;
          }
        },

        async onSessionEnd(ctx: EveSessionContext, state: ShipEveState | null) {
          const id = state?.sandboxId ?? (await findSession(await sessionKey(ctx.session.id)))?.id;
          if (!id) return;
          try {
            await ship.sandboxes.delete(id);
          } catch (e) {
            if (!(e instanceof NotFoundError)) throw e;
          }
        },
      };
    },
  };
}
