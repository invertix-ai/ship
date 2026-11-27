/** Base class of every error thrown by the SDK. */
export class ShipError extends Error {
  constructor(message: string) {
    super(message);
    this.name = new.target.name;
  }
}

/** The client is missing configuration, such as an API key. */
export class ConfigError extends ShipError {}

/** The server could not be reached. */
export class APIConnectionError extends ShipError {
  readonly cause?: unknown;
  constructor(message: string, cause?: unknown) {
    super(message);
    this.cause = cause;
  }
}

/** A wait (waitReady, prompt with wait, saved snapshot) ran out of time. */
export class WaitTimeoutError extends ShipError {}

export interface APIErrorInit {
  status: number;
  code?: string;
  message?: string;
  retryAfter?: number;
  requestId?: string;
  details?: Record<string, unknown>;
  body?: unknown;
}

/** The API answered with an error. */
export class APIError extends ShipError {
  readonly status: number;
  readonly code: string;
  /** Seconds to wait before retrying (429 and 503), when the server said. */
  readonly retryAfter?: number;
  readonly requestId?: string;
  readonly details: Record<string, unknown>;
  readonly body: unknown;

  constructor(init: APIErrorInit) {
    const msg = init.message || init.code || `HTTP ${init.status}`;
    super(init.code ? `${init.status} ${init.code}: ${msg}` : `${init.status}: ${msg}`);
    this.status = init.status;
    this.code = init.code ?? "";
    this.retryAfter = init.retryAfter;
    this.requestId = init.requestId;
    this.details = init.details ?? {};
    this.body = init.body;
  }
}

export class BadRequestError extends APIError {}
export class AuthenticationError extends APIError {}
export class PermissionDeniedError extends APIError {}
export class NotFoundError extends APIError {}
/** 409: wrong state, or a delete confirmation that did not match. */
export class ConflictError extends APIError {}
export class RateLimitError extends APIError {}
export class ServerError extends APIError {}
export class UnavailableError extends ServerError {}

/** A command exited non-zero and `check: true` was set. */
export class CommandError extends ShipError {
  readonly result: { exitCode?: number | null; stderr?: string };
  constructor(result: { exitCode?: number | null; stderr?: string }) {
    const tail = (result.stderr ?? "").trim().slice(-500);
    super(`command exited with code ${result.exitCode}${tail ? `: ${tail}` : ""}`);
    this.result = result;
  }
}

const BY_STATUS: Record<number, new (init: APIErrorInit) => APIError> = {
  400: BadRequestError,
  401: AuthenticationError,
  403: PermissionDeniedError,
  404: NotFoundError,
  409: ConflictError,
  429: RateLimitError,
  503: UnavailableError,
};

/** Build the matching APIError subclass from an error response body. */
export function errorFromResponse(status: number, body: unknown, headers?: Headers): APIError {
  let code = "";
  let message = "";
  let requestId: string | undefined;
  let details: Record<string, unknown> | undefined;
  let retryAfter: number | undefined;
  if (body && typeof body === "object") {
    const b = body as Record<string, any>;
    const err = b.error && typeof b.error === "object" ? b.error : {};
    code = b.code || err.code || "";
    message = b.message || err.message || "";
    requestId = b.requestId;
    details = err.details;
    if (b.retryAfterSeconds) retryAfter = Number(b.retryAfterSeconds);
  } else if (typeof body === "string") {
    message = body.trim().slice(0, 500);
  }
  const ra = headers?.get("retry-after");
  if (retryAfter === undefined && ra && !Number.isNaN(Number(ra))) retryAfter = Number(ra);
  requestId ??= headers?.get("x-request-id") ?? undefined;
  const Cls = BY_STATUS[status] ?? (status >= 500 ? ServerError : APIError);
  return new Cls({ status, code, message, retryAfter, requestId, details, body });
}
