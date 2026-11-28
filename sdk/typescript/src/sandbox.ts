import { CommandError, NotFoundError, ShipError, WaitTimeoutError } from "./errors.ts";
import { clean, esc, fromBase64, sleep, toBase64 } from "./http.ts";
import type { HttpClient, QueryValue } from "./http.ts";
import type * as T from "./types.ts";
import { LIVE_STATES, pollDelays, waitSavedSnapshot, waitState, type Waiter } from "./wait.ts";

/** What a Sandbox needs from the client. */
export interface ShipContext {
  http: HttpClient;
  pollIntervalMs: number;
  deleteSandbox(id: string, opts?: { wait?: boolean; timeoutMs?: number }): Promise<T.DeletionResponse>;
  forkSandbox(id: string, opts?: ForkOptions): Promise<Sandbox | Sandbox[]>;
}

export type OnExit = "delete" | "stop" | null;

export interface CommandOptions {
  cwd?: string;
  env?: Record<string, string>;
  /** "user" (default) or "root". */
  user?: string;
  /** Seconds. Sync exec default 30, max 600; detached commands have no limit unless set. */
  timeout?: number;
  stdin?: string;
  signal?: AbortSignal;
}

export interface ExecOptions extends CommandOptions {
  /** Throw CommandError when the exit code is not 0. */
  check?: boolean;
}

export interface RunCommandOptions extends ExecOptions {
  onStdout?: (data: string) => void;
  onStderr?: (data: string) => void;
}

export interface SpawnOptions extends CommandOptions {
  /** Keep stdin open for Command.write(). */
  keepStdin?: boolean;
}

/** Collected result of runCommand / Command.wait. */
export interface CommandOutput {
  commandId: string;
  processId: number;
  exitCode: number | null;
  stdout: string;
  stderr: string;
  signal: string | null;
  timedOut: boolean;
  success: boolean;
}

export interface ForkOptions {
  name?: string;
  labels?: Record<string, string>;
  type?: string;
  env?: Record<string, string>;
  environment?: string;
  noEnv?: boolean;
  monitoring?: boolean;
  network?: T.NetworkPolicyRequest | "open" | "deny" | "allow";
  failFast?: boolean;
  /** Seconds; 0 or null = never auto-stop. */
  ttlSeconds?: number | null;
  count?: number;
  wait?: boolean;
  timeoutMs?: number;
  idempotencyKey?: string;
  onExit?: OnExit;
}

export interface PromptOptions {
  provider?: string;
  model?: string;
  reasoningEffort?: string;
  fast?: boolean;
  speed?: "standard" | "fast" | "ultrafast";
  new?: boolean;
  conversationId?: string;
  cwd?: string;
  /** Wait until the run is done (default true). */
  wait?: boolean;
  timeoutMs?: number;
  signal?: AbortSignal;
}

export interface EventsOptions {
  follow?: boolean;
  type?: string;
  conversation?: string;
  prompt?: string;
  after?: string;
  limit?: number;
  signal?: AbortSignal;
}

const NDJSON = "application/x-ndjson";
const enc = new TextEncoder();
const dec = new TextDecoder();
/** Writes above this size go as raw bytes (PUT /artifacts) instead of base64 JSON. */
export const RAW_UPLOAD_THRESHOLD = 4 * 1024 * 1024;

export function ttlFields(ttl: number | null | undefined): Record<string, unknown> {
  if (ttl === null || ttl === 0) return { noAutoStop: true };
  if (ttl !== undefined) return { ttlSeconds: ttl };
  return {};
}

function commandBody(command: string, o: CommandOptions = {}, extra: Record<string, unknown> = {}) {
  return clean({ command, cwd: o.cwd, env: o.env, user: o.user, timeoutSeconds: o.timeout, stdin: o.stdin, ...extra });
}

function check<R extends { exitCode?: number | null; stderr?: string }>(r: R, doCheck?: boolean): R {
  if (doCheck && r.exitCode !== 0) throw new CommandError(r);
  return r;
}

/** A detached command (from Sandbox.spawn). */
export class Command {
  readonly sandbox: Sandbox;
  readonly processId: number;
  readonly commandId: string;
  readonly info?: T.DetachedCommand;

  constructor(sandbox: Sandbox, processId: number, commandId = "", info?: T.DetachedCommand) {
    this.sandbox = sandbox;
    this.processId = processId;
    this.commandId = commandId;
    this.info = info;
  }

  private path(rest = ""): string {
    return `/sandboxes/${esc(this.sandbox.id)}/commands/${this.processId}${rest}`;
  }

  status(o: { tailBytes?: number; stdoutOffset?: number; stderrOffset?: number } = {}): Promise<T.CommandStatus> {
    return this.sandbox.http.json({ method: "GET", path: this.path(), query: o });
  }

  /** Stream CommandStreamEvent objects from the given offsets until exit, reconnecting when the connection drops. */
  async *stream(o: { stdoutOffset?: number; stderrOffset?: number; signal?: AbortSignal } = {}): AsyncGenerator<T.CommandStreamEvent> {
    yield* attach(this, o.stdoutOffset ?? 0, o.stderrOffset ?? 0, o.signal);
  }

  /** Attach until exit and collect the output. */
  async wait(o: { onStdout?: (d: string) => void; onStderr?: (d: string) => void; signal?: AbortSignal } = {}): Promise<CommandOutput> {
    let stdout = "";
    let stderr = "";
    let exit: T.CommandStreamEvent | undefined;
    for await (const ev of attach(this, 0, 0, o.signal)) {
      if (ev.type === "stdout") {
        stdout += ev.data ?? "";
        o.onStdout?.(ev.data ?? "");
      } else if (ev.type === "stderr") {
        stderr += ev.data ?? "";
        o.onStderr?.(ev.data ?? "");
      } else if (ev.type === "exit") exit = ev;
    }
    const exitCode = exit?.exitCode ?? null;
    return {
      commandId: this.commandId,
      processId: this.processId,
      exitCode,
      stdout,
      stderr,
      signal: exit?.signal ?? null,
      timedOut: exit?.timedOut ?? false,
      success: exitCode === 0,
    };
  }

  kill(): Promise<T.CommandStopped> {
    return this.sandbox.http.json({ method: "DELETE", path: this.path() });
  }

  /** Write to stdin (spawn with keepStdin: true). */
  async write(data: string | Uint8Array, o: { close?: boolean } = {}): Promise<void> {
    const body = typeof data === "string" ? { data, close: o.close ?? false } : { data: toBase64(data), encoding: "base64", close: o.close ?? false };
    await this.sandbox.http.json({ method: "POST", path: this.path("/stdin"), body });
  }

  async closeStdin(): Promise<void> {
    await this.sandbox.http.json({ method: "POST", path: this.path("/stdin"), body: { data: "", close: true } });
  }
}

/** Follow an attach stream from offsets; on a dropped stream check the status and reconnect. */
async function* attach(cmd: Command, so: number, se: number, signal?: AbortSignal): AsyncGenerator<T.CommandStreamEvent> {
  const http = cmd.sandbox.http;
  const base = `/sandboxes/${esc(cmd.sandbox.id)}/commands/${cmd.processId}`;
  for (let reconnects = 0; ; reconnects++) {
    for await (const line of http.ndjson({ method: "GET", path: `${base}/stream`, query: { stdoutOffset: so, stderrOffset: se }, timeoutMs: 0, signal })) {
      const ev = line as T.CommandStreamEvent;
      if (ev.type === "stdout") so = ev.nextOffset || so + enc.encode(ev.data ?? "").length;
      else if (ev.type === "stderr") se = ev.nextOffset || se + enc.encode(ev.data ?? "").length;
      else if (ev.type === "attached") {
        so = ev.stdoutOffset || so;
        se = ev.stderrOffset || se;
      }
      yield ev;
      if (ev.type === "exit") return;
      if (ev.type === "error") throw new ShipError(`command stream error: ${ev.error || ev.message}`);
      if (ev.type === "reconnect") break;
    }
    // The stream ended without an exit event: check the status before reconnecting.
    const st = await http.json<T.CommandStatus>({ method: "GET", path: base, query: { stdoutOffset: so, stderrOffset: se }, signal });
    if (!st.running) {
      if (st.stdout) yield { type: "stdout", data: st.stdout, processId: cmd.processId };
      if (st.stderr) yield { type: "stderr", data: st.stderr, processId: cmd.processId };
      yield { type: "exit", processId: cmd.processId, exitCode: st.exitCode, signal: st.signal, status: st.status };
      return;
    }
    await sleep(Math.min(2000, 200 * (reconnects + 1)), signal);
  }
}

/** File operations inside a sandbox (sandbox.files). Relative paths resolve from /home/user. */
export class Files {
  readonly sandbox: Sandbox;
  constructor(sandbox: Sandbox) {
    this.sandbox = sandbox;
  }

  private p(rest = ""): string {
    return `/sandboxes/${esc(this.sandbox.id)}/files${rest}`;
  }

  private get http(): HttpClient {
    return this.sandbox.http;
  }

  /** Read a text file (UTF-8, max 5 MiB: use download for bigger files). */
  async read(path: string): Promise<string> {
    const fc = await this.http.json<T.FileContent>({ method: "GET", path: this.p(), query: { path } });
    return fc.encoding === "base64" ? dec.decode(fromBase64(fc.content)) : fc.content;
  }

  async readBytes(path: string): Promise<Uint8Array> {
    const fc = await this.http.json<T.FileContent>({ method: "GET", path: this.p(), query: { path, encoding: "base64" } });
    return fc.encoding === "base64" ? fromBase64(fc.content) : enc.encode(fc.content);
  }

  /** Write a file, creating parent directories. Bytes go base64 (or raw above 4 MiB). */
  async write(path: string, content: string | Uint8Array, o: { mode?: string } = {}): Promise<T.FileWritten> {
    if (typeof content !== "string" && content.length > RAW_UPLOAD_THRESHOLD) return this.putRaw(path, content, o.mode);
    const body =
      typeof content === "string"
        ? clean({ path, content, mode: o.mode })
        : clean({ path, content: toBase64(content), encoding: "base64", mode: o.mode });
    return this.http.json({ method: "PUT", path: this.p(), body });
  }

  private async putRaw(path: string, data: Uint8Array, mode?: string, extract = false): Promise<T.FileWritten> {
    await this.http.json({
      method: "PUT",
      path: `/sandboxes/${esc(this.sandbox.id)}/artifacts`,
      query: { path, extract },
      bytes: data,
      headers: { "Content-Type": extract ? "application/x-tar" : "application/octet-stream" },
      timeoutMs: 0,
    });
    if (mode) await this.chmod(path, mode);
    return { ok: true, type: "file.written", success: true, path, encoding: "base64", size: data.length };
  }

  async list(path = "."): Promise<T.FileInfo[]> {
    return (await this.http.json<T.FileList>({ method: "GET", path: this.p("/list"), query: { path } })).files ?? [];
  }

  info(path: string): Promise<T.FileInfoResponse> {
    return this.http.json({ method: "GET", path: this.p("/info"), query: { path } });
  }

  async exists(path: string): Promise<boolean> {
    try {
      await this.info(path);
      return true;
    } catch (e) {
      if (e instanceof NotFoundError) return false;
      throw e;
    }
  }

  /** Files whose names match a glob. */
  async search(pattern: string, path = "."): Promise<string[]> {
    return (await this.http.json<T.FileSearch>({ method: "GET", path: this.p("/search"), query: { path, pattern } })).files ?? [];
  }

  /** Lines matching text (or a regex) in files. */
  async find(pattern: string, path = ".", o: { regex?: boolean } = {}): Promise<T.FindMatch[]> {
    const q: Record<string, QueryValue> = { path, pattern, regex: o.regex };
    return (await this.http.json<T.FileFind>({ method: "GET", path: this.p("/find"), query: q })).matches ?? [];
  }

  mkdir(path: string, o: { mode?: string } = {}): Promise<T.FileInfoResponse> {
    return this.http.json({ method: "POST", path: this.p("/folder"), body: clean({ path, mode: o.mode }) });
  }

  move(source: string, destination: string, o: { overwrite?: boolean } = {}): Promise<T.MoveResponse> {
    return this.http.json({ method: "POST", path: this.p("/move"), body: { source, destination, overwrite: o.overwrite ?? false } });
  }

  chmod(path: string, mode: string): Promise<T.FileInfoResponse> {
    return this.http.json({ method: "POST", path: this.p("/permissions"), body: { path, mode } });
  }

  /** Replace literal text in files. */
  async replace(paths: string | string[], pattern: string, newValue: string): Promise<T.ReplaceResult[]> {
    const body = { paths: Array.isArray(paths) ? paths : [paths], pattern, newValue };
    return (await this.http.json<T.ReplaceResponse>({ method: "POST", path: this.p("/replace"), body })).results ?? [];
  }

  async delete(path: string, o: { recursive?: boolean } = {}): Promise<void> {
    await this.http.json({ method: "DELETE", path: this.p(), query: { path, recursive: o.recursive } });
  }

  downloadUrl(path: string, o: { ttlSeconds?: number } = {}): Promise<T.SignedURL> {
    return this.http.json({ method: "POST", path: this.p("/download-url"), body: clean({ path, ttlSeconds: o.ttlSeconds }) });
  }

  uploadUrl(path: string, o: { ttlSeconds?: number } = {}): Promise<T.SignedURL> {
    return this.http.json({ method: "POST", path: this.p("/upload-url"), body: clean({ path, ttlSeconds: o.ttlSeconds }) });
  }

  /** Upload raw bytes to a path (no size limit). */
  upload(path: string, data: Uint8Array, o: { mode?: string } = {}): Promise<T.FileWritten> {
    return this.putRaw(path, data, o.mode);
  }

  /** Upload a tar archive and unpack it into dir. */
  async uploadTar(dir: string, tar: Uint8Array): Promise<void> {
    await this.putRaw(dir, tar, undefined, true);
  }

  /** Raw bytes of a file (no size limit). A directory comes back as a tar archive. */
  download(path: string): Promise<Uint8Array> {
    return this.http.bytes({ method: "GET", path: `/sandboxes/${esc(this.sandbox.id)}/artifacts`, query: { path }, accept: "*/*", timeoutMs: 0 });
  }

  /** A directory as tar bytes (same as download on a folder). */
  downloadDir(path: string): Promise<Uint8Array> {
    return this.download(path);
  }
}

/** Network policy of a sandbox (sandbox.network). */
export class Network {
  readonly sandbox: Sandbox;
  constructor(sandbox: Sandbox) {
    this.sandbox = sandbox;
  }

  get(): Promise<T.NetworkResponse> {
    return this.sandbox.http.json({ method: "GET", path: `/sandboxes/${esc(this.sandbox.id)}/network` });
  }

  /** mode: open | deny | allow (only the allow list) | environment. */
  set(policy: T.NetworkPolicyRequest): Promise<T.NetworkResponse> {
    return this.sandbox.http.json({ method: "PUT", path: `/sandboxes/${esc(this.sandbox.id)}/network`, body: policy });
  }
}

// Runtimes before Node 22 / TS 5.2 lack Symbol.asyncDispose; this is the polyfill TypeScript documents.
(Symbol as any).asyncDispose ??= Symbol.for("Symbol.asyncDispose");

/**
 * A handle on one sandbox. `sandbox.data` is the last fetched object; `refresh()` fetches it again.
 * Supports `await using sb = await ship.create()` (deletes on scope exit, or stops when onExit is "stop").
 */
export class Sandbox {
  readonly id: string;
  data?: T.Sandbox;
  onExit: OnExit;
  readonly files: Files;
  readonly network: Network;
  /** @internal */
  readonly ctx: ShipContext;

  constructor(ctx: ShipContext, data: T.Sandbox | string, onExit: OnExit = "delete") {
    this.ctx = ctx;
    if (typeof data === "string") this.id = data;
    else {
      this.id = data.id;
      this.data = data;
    }
    this.onExit = onExit;
    this.files = new Files(this);
    this.network = new Network(this);
  }

  /** @internal */
  get http(): HttpClient {
    return this.ctx.http;
  }

  get state(): T.SandboxState | undefined {
    return this.data?.state;
  }

  get name(): string | undefined {
    return this.data?.name;
  }

  private p(rest = ""): string {
    return `/sandboxes/${esc(this.id)}${rest}`;
  }

  private waiter(): Waiter {
    return { http: this.http, pollIntervalMs: this.ctx.pollIntervalMs };
  }

  /** @internal */
  setData(sb?: T.Sandbox | null): this {
    if (sb && sb.id) this.data = sb;
    return this;
  }

  // ------------------------------------------------------------ lifecycle

  async refresh(): Promise<this> {
    const r = await this.http.json<T.SandboxResponse>({ method: "GET", path: this.p() });
    return this.setData(r.sandbox);
  }

  /** Wait until the sandbox is ready (ready, idle or running). Default timeout 10 minutes. */
  async waitReady(o: { timeoutMs?: number; signal?: AbortSignal } = {}): Promise<this> {
    return this.setData(await waitState(this.waiter(), this.id, LIVE_STATES, o.timeoutMs ?? 600_000, "ready", o.signal));
  }

  async update(o: { name?: string; labels?: Record<string, string>; ttlSeconds?: number | null; subdomain?: string }): Promise<this> {
    const body = { ...clean({ name: o.name, labels: o.labels, subdomain: o.subdomain }), ...ttlFields(o.ttlSeconds) };
    const r = await this.http.json<T.SandboxResponse>({ method: "PATCH", path: this.p(), body });
    return this.setData(r.sandbox);
  }

  /** Stop (archive) the sandbox; the disk is kept. With wait (default) resolve once archived. */
  async stop(o: { wait?: boolean; force?: boolean; timeoutMs?: number } = {}): Promise<this> {
    const r = await this.http.json<T.LifecycleResponse>({ method: "POST", path: this.p("/stop"), body: o.force ? { force: true } : {} });
    this.setData(r.sandbox);
    if (o.wait ?? true) this.setData(await waitState(this.waiter(), this.id, new Set(["archived"]), o.timeoutMs ?? 600_000, "stopped"));
    return this;
  }

  async resume(
    o: { wait?: boolean; timeoutMs?: number; type?: string; env?: Record<string, string>; environment?: string; noEnv?: boolean; ttlSeconds?: number | null; failFast?: boolean } = {},
  ): Promise<this> {
    const body = { ...clean({ type: o.type, env: o.env, environment: o.environment, noEnv: o.noEnv || undefined, failFast: o.failFast || undefined }), ...ttlFields(o.ttlSeconds) };
    const r = await this.http.json<T.LifecycleResponse>({ method: "POST", path: this.p("/resume"), body });
    this.setData(r.sandbox);
    if (o.wait ?? true) await this.waitReady({ timeoutMs: o.timeoutMs });
    return this;
  }

  /** Fork from the newest snapshot. Resolves to the new sandbox (an array when count > 1). */
  fork(o: ForkOptions & { count: number }): Promise<Sandbox[]>;
  fork(o?: ForkOptions): Promise<Sandbox>;
  fork(o: ForkOptions = {}): Promise<Sandbox | Sandbox[]> {
    return this.ctx.forkSandbox(this.id, o);
  }

  /** Delete the sandbox and its data (sends X-Ship-Confirm-Delete). */
  delete(o: { wait?: boolean; timeoutMs?: number } = {}): Promise<T.DeletionResponse> {
    return this.ctx.deleteSandbox(this.id, o);
  }

  usage(o: { since?: string; until?: string } = {}): Promise<T.SandboxUsageResponse> {
    return this.http.json({ method: "GET", path: this.p("/usage"), query: o });
  }

  /** Make the sandbox visible to your org (visibility shared). */
  async share(): Promise<this> {
    return this.setData((await this.http.json<T.SandboxResponse>({ method: "POST", path: this.p("/share"), body: {} })).sandbox);
  }

  async unshare(): Promise<this> {
    return this.setData((await this.http.json<T.SandboxResponse>({ method: "POST", path: this.p("/unshare"), body: {} })).sandbox);
  }

  recover(): Promise<T.SimpleResponse> {
    return this.http.json({ method: "POST", path: this.p("/recover"), body: {} });
  }

  // ------------------------------------------------------------ commands

  /** Run a command with bash -lc and wait for it (sync: up to 600 s). */
  async exec(command: string, o: ExecOptions = {}): Promise<T.CommandResult> {
    const r = await this.http.json<T.CommandResult>({
      method: "POST",
      path: this.p("/commands"),
      body: commandBody(command, o),
      timeoutMs: ((o.timeout ?? 600) + 30) * 1000,
      signal: o.signal,
    });
    return check(r, o.check);
  }

  /** Start a detached command and return a Command handle at once. */
  async spawn(command: string, o: SpawnOptions = {}): Promise<Command> {
    const info = await this.http.json<T.DetachedCommand>({
      method: "POST",
      path: this.p("/commands"),
      body: commandBody(command, o, { detached: true, keepStdin: o.keepStdin || undefined }),
      signal: o.signal,
    });
    return new Command(this, info.processId, info.commandId, info);
  }

  /** Start a detached command and stay attached until it exits (survives dropped connections). */
  async runCommand(command: string, o: RunCommandOptions = {}): Promise<CommandOutput> {
    const cmd = await this.spawn(command, o);
    const out = await cmd.wait({ onStdout: o.onStdout, onStderr: o.onStderr, signal: o.signal });
    return check(out, o.check);
  }

  /** Run a command and iterate its events: stdout, stderr, heartbeat, exit. */
  async *stream(command: string, o: CommandOptions = {}): AsyncGenerator<T.CommandStreamEvent> {
    for await (const line of this.http.ndjson({
      method: "POST",
      path: this.p("/commands"),
      body: commandBody(command, o, { stream: true }),
      timeoutMs: 0,
      retry: false,
      signal: o.signal,
    })) {
      const ev = line as T.CommandStreamEvent;
      yield ev;
      if (ev.type === "exit" || ev.type === "error") return;
    }
  }

  /** A handle on an existing detached command. */
  command(processId: number): Command {
    return new Command(this, processId);
  }

  async history(o: { mode?: string; q?: string; limit?: number; cursor?: string } = {}): Promise<T.CommandRecord[]> {
    return (await this.http.json<T.CommandHistoryResponse>({ method: "GET", path: this.p("/command-history"), query: o })).commands ?? [];
  }

  async commandRecord(commandId: string): Promise<T.CommandRecord> {
    return (await this.http.json<T.CommandRecordResponse>({ method: "GET", path: this.p(`/command-history/${esc(commandId)}`) })).command;
  }

  commandLogs(commandId: string, o: { stream?: "stdout" | "stderr"; offset?: number; limit?: number; encoding?: string } = {}): Promise<T.CommandLogs> {
    return this.http.json({ method: "GET", path: this.p(`/command-history/${esc(commandId)}/logs`), query: { stream: "stdout", ...o } });
  }

  async processes(): Promise<T.Process[]> {
    return (await this.http.json<T.ProcessList>({ method: "GET", path: this.p("/processes") })).processes ?? [];
  }

  // ------------------------------------------------------------ access

  /** Expose a port on a URL. Private URLs carry ?_token=. */
  host(port: number, o: { public?: boolean; localhost?: boolean; title?: string; protocol?: "http" | "tcp" | "udp" } = {}): Promise<T.HostResponse> {
    const body = clean({ port, public: o.public || undefined, localhost: o.localhost || undefined, title: o.title, protocol: o.protocol });
    return this.http.json({ method: "POST", path: this.p("/host"), body });
  }

  async hosts(): Promise<T.HostedPort[]> {
    return (await this.http.json<T.HostListResponse>({ method: "GET", path: this.p("/host") })).ports ?? [];
  }

  async unhost(port: number): Promise<void> {
    await this.http.json({ method: "DELETE", path: this.p(`/host/${port}`) });
  }

  /**
   * Start the desktop and get its URL. `stream` is "selkies" (default: H.264 over
   * WebSocket, low latency) or "vnc" (noVNC); the answer's `stream` says which one is
   * served and `novncUrl` is the fallback. `resize` lets the browser resize the desktop.
   */
  desktop(o: T.DesktopStreamRequest & { vnc?: boolean } = {}): Promise<T.DesktopStreamResponse> {
    const { vnc, ...body } = o;
    return this.http.json({ method: "POST", path: this.p("/desktop"), query: { vnc }, body });
  }

  /** PNG bytes of the desktop. */
  screenshot(): Promise<Uint8Array> {
    return this.http.bytes({ method: "GET", path: this.p("/desktop/screenshot"), accept: "image/png" });
  }

  /** Authorize an SSH public key. */
  sshKey(publicKey: string, o: { user?: string } = {}): Promise<T.SSHKeyResponse> {
    return this.http.json({ method: "POST", path: this.p("/sshkey"), body: clean({ key: publicKey, user: o.user }) });
  }

  // ------------------------------------------------------------ agents

  /**
   * Send a prompt to an integrated coding agent. With wait (default) resolve with the finished
   * PromptRun (`run.result` is the final assistant text).
   */
  async prompt(text: string, o: PromptOptions = {}): Promise<T.PromptRun> {
    const body = clean({
      prompt: text,
      provider: o.provider,
      model: o.model,
      reasoningEffort: o.reasoningEffort,
      fast: o.fast,
      speed: o.speed,
      new: o.new || undefined,
      conversationId: o.conversationId,
      cwd: o.cwd,
    });
    const res = await this.http.json<T.PromptResponse>({ method: "POST", path: this.p("/prompt"), body, signal: o.signal });
    let run: T.PromptRun = res.promptRun ?? ({ promptId: res.promptId, status: res.status, done: false } as T.PromptRun);
    const promptId = run.promptId || res.promptId;
    if (!(o.wait ?? true) || run.done) return run;
    const deadline = o.timeoutMs === undefined ? undefined : Date.now() + o.timeoutMs;
    const delays = pollDelays(Math.max(this.ctx.pollIntervalMs, 1000));
    for (;;) {
      await sleep(delays.next().value as number, o.signal);
      const r = await this.http.json<T.PromptResponse>({ method: "GET", path: this.p(`/prompts/${esc(promptId)}`), signal: o.signal });
      run = r.promptRun ?? run;
      if (run.done || ["finished", "failed", "interrupted"].includes(run.status)) return run;
      if (deadline !== undefined && Date.now() >= deadline) {
        throw new WaitTimeoutError(`prompt ${promptId} not done after ${o.timeoutMs} ms (status ${run.status})`);
      }
    }
  }

  async promptStatus(promptId: string): Promise<T.PromptRun> {
    return (await this.http.json<T.PromptResponse>({ method: "GET", path: this.p(`/prompts/${esc(promptId)}`) })).promptRun;
  }

  /**
   * Iterate agent and lifecycle events, oldest first. With follow the stream never ends on its
   * own: break out of the loop (or abort the signal) when you are done. Heartbeats are skipped.
   */
  async *events(o: EventsOptions = {}): AsyncGenerator<T.Event> {
    const q = { type: o.type, conversation: o.conversation, prompt: o.prompt, after: o.after };
    if (o.follow) {
      // The stream never ends on its own: an end is a dropped connection, so reconnect after the last event.
      let after = o.after;
      for (let drops = 1; ; drops++) {
        for await (const line of this.http.ndjson({ method: "GET", path: this.p("/events"), query: { ...q, after, follow: 1 }, timeoutMs: 0, signal: o.signal })) {
          if (line.type === "heartbeat") continue;
          const ev = line as T.Event;
          after = ev.id || (ev.seq ? String(ev.seq) : after);
          drops = 0;
          yield ev;
        }
        await sleep(Math.min(5000, 200 * drops), o.signal);
      }
    }
    let after = o.after;
    for (;;) {
      const page = await this.http.json<T.EventList>({ method: "GET", path: this.p("/events"), query: { ...q, after, limit: o.limit }, signal: o.signal });
      const evs = page.events ?? [];
      yield* evs;
      if (!evs.length || !page.pageInfo?.hasMore) return;
      after = page.pageInfo.nextCursor ?? evs[evs.length - 1].id;
    }
  }

  async conversations(): Promise<T.Conversation[]> {
    return (await this.http.json<T.ConversationList>({ method: "GET", path: this.p("/conversations") })).conversations ?? [];
  }

  /** Add a message to the running prompt. */
  steer(message: string, o: { conversation?: string } = {}): Promise<T.SteerResponse> {
    return this.http.json({ method: "POST", path: this.p("/steer"), body: clean({ message, conversation: o.conversation }) });
  }

  interrupt(o: { conversation?: string } = {}): Promise<T.LifecycleResponse> {
    return this.http.json({ method: "POST", path: this.p("/interrupt"), query: { conversation: o.conversation }, body: {} });
  }

  aiUsage(o: { days?: number } = {}): Promise<T.SandboxAIUsage> {
    return this.http.json({ method: "GET", path: this.p("/ai-usage"), query: o });
  }

  async setAiAccess(blocked: boolean): Promise<void> {
    await this.http.json({ method: "PUT", path: this.p("/ai-access"), body: { blocked } });
  }

  // ------------------------------------------------------------ snapshots

  /** Save as a named snapshot that new sandboxes can start from (`create({ from: name })`). */
  async snapshot(name: string, o: { wait?: boolean; timeoutMs?: number } = {}): Promise<T.SavedSnapshot> {
    const r = await this.http.json<T.SavedSnapshotResponse>({ method: "POST", path: "/saved-snapshots", body: { sandboxId: this.id, name } });
    if ((o.wait ?? true) && r.snapshot?.status !== "ready") return waitSavedSnapshot(this.waiter(), name, o.timeoutMs ?? 1_800_000);
    return r.snapshot;
  }

  async snapshots(): Promise<T.Snapshot[]> {
    return (await this.http.json<T.SnapshotList>({ method: "GET", path: this.p("/snapshots") })).snapshots ?? [];
  }

  async latestSnapshot(): Promise<T.Snapshot | null> {
    return (await this.http.json<T.SnapshotResponse>({ method: "GET", path: this.p("/snapshots/latest") })).snapshot;
  }

  // ------------------------------------------------------------ disposal

  /** What `await using` and Ship.withSandbox run at the end: delete, stop or nothing (onExit). */
  async dispose(): Promise<void> {
    try {
      if (this.onExit === "delete") await this.ctx.deleteSandbox(this.id);
      else if (this.onExit === "stop") await this.http.json({ method: "POST", path: this.p("/stop"), body: {} });
    } catch (e) {
      if (!(e instanceof NotFoundError)) throw e;
    }
  }

  [Symbol.asyncDispose](): Promise<void> {
    return this.dispose();
  }

  toJSON(): unknown {
    return this.data ?? { id: this.id };
  }
}
