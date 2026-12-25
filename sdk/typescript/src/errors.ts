// This file has the errors of the SDK.

import { STATUS_CODES } from "node:http";
import type { Operation } from "./generated/types.js";
import { cleanLines, cleanText } from "./text.js";

/** The error codes of the API (`SandpitError.code`). */
export const Code = {
  /** HTTP 400: the request is not valid. */
  Invalid: "invalid_argument",
  /**
   * HTTP 401: the request has no token, or a token that the daemon does
   * not accept. A remote daemon needs a token for each request.
   */
  Unauthenticated: "unauthenticated",
  /** HTTP 403: the request is not allowed. `SandpitError.reason` tells why. */
  Forbidden: "forbidden",
  /** HTTP 404: the object does not exist. */
  NotFound: "not_found",
  /** HTTP 409: the request conflicts with the state of the object. */
  Conflict: "conflict",
  /** HTTP 501: this version of the daemon does not have the feature. */
  NotImplemented: "not_implemented",
  /**
   * HTTP 429: a limit of the daemon refuses one more connection now, for
   * example a fifth viewer of a sandbox display.
   */
  TooManyRequests: "too_many_requests",
  /** HTTP 503: the daemon cannot do the request now. */
  Unavailable: "unavailable",
  /** HTTP 500: an internal error of the daemon. */
  Internal: "internal",
} as const;

/** The reasons of the API errors (`SandpitError.reason`). */
export const Reason = {
  /** With the code forbidden: the scope of the token is too low. */
  InsufficientScope: "insufficient_scope",
  /** With the code forbidden: the organisation policy locks the change. */
  OrgLocked: "org_locked",
  /** The organisation policy is not valid or has expired. */
  OrgPolicyInvalid: "org_policy_invalid",
  /** A kit is not valid. */
  KitInvalid: "kit_invalid",
  /** A kit is larger than a limit of the daemon. */
  KitTooLarge: "kit_too_large",
  /** A kit needs a capability type that the daemon does not support. */
  KitCapabilityUnsupported: "kit_capability_unsupported",
  /** The kits ask for more than their grant, and the daemon cannot ask for an approval. */
  KitApprovalRequired: "kit_approval_required",
  /** A kit needs a credential that has no secret. */
  KitCredentialMissing: "kit_credential_missing",
  /** With the code conflict: the sandbox has no display. The display is fixed at create. */
  DisplayOff: "display_off",
  /** With the code conflict: no server listens on the port of the sandbox. */
  PortClosed: "port_closed",
  /**
   * With the code forbidden: the workspace or a mount is the home folder of
   * the user, holds it, or has keys or logins. The create needs
   * allow_sensitive_folders.
   */
  SensitiveFolder: "sensitive_folder",
  /** With the code conflict: the agent session runs already, so it cannot get arguments. */
  AgentRunning: "agent_running",
} as const;

// maxMessage limits the message and the hint of an API error.
const maxMessage = 4096;

// maxCode limits the code and the reason of an API error.
const maxCode = 64;

/** The fields of a SandpitError. */
export interface SandpitErrorInit {
  status: number;
  code: string;
  message: string;
  hint?: string;
  reason?: string;
  operation?: Operation;
}

/**
 * SandpitError is an error answer of the daemon, or a failed long
 * operation. Use `code` and `reason` in code, not the message. The message
 * and the hint come from the daemon, and the SDK removes the control
 * characters from them.
 */
export class SandpitError extends Error {
  /** The HTTP status, for example 404. */
  readonly status: number;
  /** The stable code of the error, one of `Code`. */
  readonly code: string;
  /** The message of the daemon, with no hint. */
  readonly apiMessage: string;
  /** A command or an action that can correct the error, or "". */
  readonly hint: string;
  /** A stable detail code, one of `Reason`, or "". */
  readonly reason: string;
  /** For a failed long operation (`Sandpit.wait`), the final operation. */
  readonly operation?: Operation;

  constructor(init: SandpitErrorInit) {
    const hint = init.hint ?? "";
    super(hint ? `${init.message} (${hint})` : init.message);
    this.name = "SandpitError";
    this.status = init.status;
    this.code = init.code;
    this.apiMessage = init.message;
    this.hint = hint;
    this.reason = init.reason ?? "";
    if (init.operation) {
      this.operation = init.operation;
    }
  }
}

/**
 * UnreachableError tells that the SDK cannot connect to the daemon. The
 * `cause` has the error of the connection.
 */
export class UnreachableError extends Error {
  /**
   * The path of the API socket, the name of the named pipe on Windows, or
   * the host of a remote daemon, for example "tcp://server:7443".
   */
  readonly socket: string;

  constructor(socket: string, cause: unknown) {
    super(`cannot connect to the Sandpit daemon at ${socket}: ${causeText(cause)}`, { cause });
    this.name = "UnreachableError";
    this.socket = socket;
  }
}

/**
 * RequestError tells that a request to the daemon failed after the
 * connection was made, for example because the connection broke, or that
 * the answer was not valid. The `cause` has the error of the transport, if
 * there is one.
 */
export class RequestError extends Error {
  constructor(message: string, options?: { cause?: unknown }) {
    super(message, options);
    this.name = "RequestError";
  }
}

/**
 * ForeignDaemonError tells that the socket of the daemon belongs to
 * another user, so the process on it is not your daemon. The SDK sends it
 * nothing.
 */
export class ForeignDaemonError extends Error {
  /** The user ID of the owner of the socket. */
  readonly uid: number;
  /** The path of the socket. */
  readonly path: string;

  constructor(path: string, uid: number) {
    super(`the socket ${path} belongs to another user (uid ${uid}), so it is not your daemon`);
    this.name = "ForeignDaemonError";
    this.uid = uid;
    this.path = path;
  }
}

/**
 * UnsafeDirError tells that the runtime folder of the local daemon is not
 * safe to use: it is a symbolic link, it belongs to another user, or other
 * users can change what is in it.
 */
export class UnsafeDirError extends Error {
  /** The runtime folder. */
  readonly dir: string;
  /** Why the folder is not safe, for example "is a symbolic link". */
  readonly why: string;
  /** What to do. */
  readonly hint: string;

  constructor(dir: string, why: string, hint: string) {
    super(`runtime folder ${dir} ${why}`);
    this.name = "UnsafeDirError";
    this.dir = dir;
    this.why = why;
    this.hint = hint;
  }
}

/**
 * HostError tells that a host value is not valid. The message never has
 * the value of an ssh:// or a tcp:// host, because it can have a password.
 */
export class HostError extends Error {
  /** True when the host has a scheme that the SDK does not know. */
  readonly unknownScheme: boolean;

  constructor(message: string, unknownScheme = false) {
    super(message);
    this.name = "HostError";
    this.unknownScheme = unknownScheme;
  }
}

/**
 * TLSBundleError tells that a client bundle (format sandpit-tls-client/1)
 * or another TLS option is not valid. The message never has the private
 * key or the token.
 */
export class TLSBundleError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "TLSBundleError";
  }
}

/** isSandpitError tells if err is a SandpitError. */
export function isSandpitError(err: unknown): err is SandpitError {
  return err instanceof SandpitError;
}

function hasCode(err: unknown, code: string): boolean {
  return err instanceof SandpitError && err.code === code;
}

/** isNotFound tells if err is an API error with the code not_found. */
export function isNotFound(err: unknown): boolean {
  return hasCode(err, Code.NotFound);
}

/** isConflict tells if err is an API error with the code conflict. */
export function isConflict(err: unknown): boolean {
  return hasCode(err, Code.Conflict);
}

/**
 * isNotImplemented tells if err is an API error with the code
 * not_implemented: this version of the daemon does not have the feature.
 */
export function isNotImplemented(err: unknown): boolean {
  return hasCode(err, Code.NotImplemented);
}

/**
 * isUnauthenticated tells if err is an API error with the code
 * unauthenticated (HTTP 401): the request needs a valid token.
 */
export function isUnauthenticated(err: unknown): boolean {
  return hasCode(err, Code.Unauthenticated);
}

/**
 * isForbidden tells if err is an API error with the code forbidden (HTTP
 * 403). `SandpitError.reason` tells why.
 */
export function isForbidden(err: unknown): boolean {
  return hasCode(err, Code.Forbidden);
}

/** isUnreachable tells if err is an UnreachableError. */
export function isUnreachable(err: unknown): err is UnreachableError {
  return err instanceof UnreachableError;
}

// errnoText gives the text of the Go SDK for the errors of a connection.
const errnoText: Record<string, string> = {
  ENOENT: "the socket does not exist",
  ECONNREFUSED: "connection refused",
  EACCES: "permission denied",
};

// causeText returns the text of the cause of an UnreachableError.
function causeText(cause: unknown): string {
  if (cause instanceof Error) {
    const code = (cause as NodeJS.ErrnoException).code;
    if (typeof code === "string" && errnoText[code]) {
      return errnoText[code];
    }
    return cause.message;
  }
  return String(cause);
}

// codeForStatus returns the code of an error answer with no API error body.
export function codeForStatus(status: number): string {
  switch (status) {
    case 400:
      return Code.Invalid;
    case 401:
      return Code.Unauthenticated;
    case 403:
      return Code.Forbidden;
    case 404:
      return Code.NotFound;
    case 409:
      return Code.Conflict;
    case 429:
      return Code.TooManyRequests;
    case 501:
      return Code.NotImplemented;
    case 503:
      return Code.Unavailable;
  }
  return Code.Internal;
}

// statusForCode returns the HTTP status of an error code.
export function statusForCode(code: string): number {
  switch (code) {
    case Code.Invalid:
      return 400;
    case Code.Unauthenticated:
      return 401;
    case Code.Forbidden:
      return 403;
    case Code.NotFound:
      return 404;
    case Code.Conflict:
      return 409;
    case Code.TooManyRequests:
      return 429;
    case Code.NotImplemented:
      return 501;
    case Code.Unavailable:
      return 503;
  }
  return 500;
}

function stringField(o: Record<string, unknown>, name: string): string | undefined {
  const v = o[name];
  return typeof v === "string" ? v : undefined;
}

/**
 * errorFromAnswer makes a SandpitError from an answer that is not a
 * success. body is the JSON value of the body, or its text when it is not
 * JSON.
 */
export function errorFromAnswer(status: number, body: unknown): SandpitError {
  if (body !== null && typeof body === "object" && !Array.isArray(body)) {
    const o = body as Record<string, unknown>;
    const message = stringField(o, "message");
    if (message) {
      return new SandpitError({
        status,
        code: cleanText(stringField(o, "code") ?? "", maxCode),
        message: cleanLines(message, maxMessage),
        hint: cleanLines(stringField(o, "hint") ?? "", maxMessage),
        reason: cleanText(stringField(o, "reason") ?? "", maxCode),
      });
    }
  }
  if (status >= 200 && status < 300) {
    return new SandpitError({ status, code: Code.Internal, message: `unexpected answer from the daemon (HTTP ${status})` });
  }
  let text = "";
  if (typeof body === "string") {
    text = body;
  } else if (body !== undefined && body !== null) {
    text = JSON.stringify(body);
  }
  const msg = cleanText(text, 200) || STATUS_CODES[status] || "";
  return new SandpitError({ status, code: codeForStatus(status), message: `the daemon answered HTTP ${status}: ${msg}` });
}

/**
 * errorFromOperation makes a SandpitError from the error of a failed long
 * operation.
 */
export function errorFromOperation(op: Operation): SandpitError {
  const e = op.error;
  if (!e) {
    return new SandpitError({ status: 500, code: Code.Internal, message: `operation ${cleanText(op.kind, maxCode)} failed`, operation: op });
  }
  const code = cleanText(e.code ?? "", maxCode);
  return new SandpitError({
    status: statusForCode(code),
    code,
    message: cleanLines(e.message ?? "", maxMessage) || "the operation failed",
    hint: cleanLines(e.hint ?? "", maxMessage),
    reason: cleanText(e.reason ?? "", maxCode),
    operation: op,
  });
}
