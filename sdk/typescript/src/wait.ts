import { ShipError, WaitTimeoutError } from "./errors.ts";
import { esc, sleep, type HttpClient } from "./http.ts";
import type * as T from "./types.ts";

export const LIVE_STATES: ReadonlySet<string> = new Set(["ready", "idle", "running"]);

export interface Waiter {
  http: HttpClient;
  pollIntervalMs: number;
}

/** Delays that start short and settle at intervalMs. */
export function* pollDelays(intervalMs: number): Generator<number, never> {
  let d = Math.min(250, intervalMs);
  for (;;) {
    yield d;
    d = Math.min(intervalMs, d * 2);
  }
}

export async function waitState(
  w: Waiter,
  id: string,
  want: ReadonlySet<string>,
  timeoutMs: number | undefined,
  what: string,
  signal?: AbortSignal,
): Promise<T.Sandbox> {
  const deadline = timeoutMs === undefined ? undefined : Date.now() + timeoutMs;
  const delays = pollDelays(w.pollIntervalMs);
  for (;;) {
    const { sandbox } = await w.http.json<T.SandboxResponse>({ method: "GET", path: `/sandboxes/${esc(id)}`, signal });
    if (want.has(sandbox.state)) return sandbox;
    if (sandbox.state === "error") throw new ShipError(`sandbox ${id} is in state error: ${sandbox.error ?? "unknown error"}`);
    if (deadline !== undefined && Date.now() >= deadline) {
      throw new WaitTimeoutError(`sandbox ${id} not ${what} after ${timeoutMs} ms (state ${sandbox.state})`);
    }
    await sleep(delays.next().value, signal);
  }
}

export async function waitSavedSnapshot(w: Waiter, name: string, timeoutMs: number | undefined): Promise<T.SavedSnapshot> {
  const deadline = timeoutMs === undefined ? undefined : Date.now() + timeoutMs;
  const delays = pollDelays(w.pollIntervalMs);
  for (;;) {
    const { snapshot } = await w.http.json<T.SavedSnapshotResponse>({ method: "GET", path: `/saved-snapshots/${esc(name)}` });
    if (snapshot?.status === "ready") return snapshot;
    if (snapshot?.status === "failed") throw new ShipError(`saved snapshot ${name} failed: ${snapshot.error || "unknown error"}`);
    if (deadline !== undefined && Date.now() >= deadline) throw new WaitTimeoutError(`saved snapshot ${name} not ready after ${timeoutMs} ms`);
    await sleep(delays.next().value);
  }
}

export async function waitDeletion(w: Waiter, operationId: string, timeoutMs: number | undefined): Promise<T.DeletionOperation> {
  const deadline = timeoutMs === undefined ? undefined : Date.now() + timeoutMs;
  const delays = pollDelays(w.pollIntervalMs);
  for (;;) {
    const { operation } = await w.http.json<T.DeletionResponse>({ method: "GET", path: `/deletion-operations/${esc(operationId)}` });
    if (operation?.status === "completed") return operation;
    if (operation?.status === "blocked") throw new ShipError(`deletion ${operationId} is blocked (stage ${operation.stage || "unknown"})`);
    if (deadline !== undefined && Date.now() >= deadline) throw new WaitTimeoutError(`deletion ${operationId} not completed after ${timeoutMs} ms`);
    await sleep(delays.next().value);
  }
}
