// Errors of the bound Go methods. The Go side sends each error as the JSON
// object {code, message, hint} (services.MarshalError), and the Wails
// runtime puts this object into the "cause" field of the error that the
// call rejects with. The message of that error is the raw Go error text,
// so the app never shows it.

import { cleanText, Limits } from "./text.ts";

/** AppError is an error that the app can show. */
export interface AppError {
  /** code is a stable code of the daemon API, for example not_found. */
  code: string;
  /** message tells what went wrong. */
  message: string;
  /** hint tells what to do. It can be empty. */
  hint: string;
}

/** Codes of the daemon API that the front end handles. */
export const Codes = {
  invalid: "invalid_argument",
  notFound: "not_found",
  conflict: "conflict",
  forbidden: "forbidden",
  notImplemented: "not_implemented",
  unavailable: "unavailable",
  internal: "internal",
} as const;

const unknownError: AppError = {
  code: Codes.internal,
  message: "The app could not complete the action.",
  hint: "Look at the daemon log in Settings for more information.",
};

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null;
}

/**
 * toAppError converts the reason of a rejected call to an AppError. It
 * reads only the cause object of the Go side, and cleans its texts. A
 * cancelled call gives the code conflict.
 */
export function toAppError(reason: unknown): AppError {
  if (isRecord(reason)) {
    const cause = reason.cause;
    if (isRecord(cause) && typeof cause.message === "string" && cause.message !== "") {
      return {
        code: cleanText(typeof cause.code === "string" && cause.code ? cause.code : Codes.internal, 64),
        message: cleanText(cause.message, Limits.message),
        hint: cleanText(typeof cause.hint === "string" ? cause.hint : "", Limits.message),
      };
    }
    if (reason.name === "CancelError") {
      return { code: Codes.conflict, message: "The action was cancelled.", hint: "" };
    }
  }
  return { ...unknownError };
}

/** isCode tells if an error has a code. */
export function isCode(err: AppError | null | undefined, code: string): boolean {
  return !!err && err.code === code;
}

/**
 * logFailure writes a failure of the page to the console. It writes only
 * the kind of the error, never its text, because the text can hold data
 * from the daemon or a guest.
 */
export function logFailure(what: string, err: unknown): void {
  const kind = err instanceof Error ? err.name : typeof err;
  console.error(`${what} (${kind})`);
}
