// This file has the helpers of the HTTP requests to the daemon that the
// client and the stream helpers share. The package does not export them.

import type { Response as UndiciResponse } from "undici";
import { RequestError, SandpitError, UnreachableError, errorFromAnswer } from "./errors.js";

/** The largest error answer that the client reads, in bytes. Go reads the same. */
export const MAX_ERROR_BODY = 64 * 1024;

/** sameOrigin tells if url has the origin origin. */
export function sameOrigin(url: string, origin: string): boolean {
  try {
    return new URL(url).origin === origin;
  } catch {
    return false;
  }
}

/**
 * checkPathSegments throws a TypeError when a segment of the path of
 * pathAndQuery is empty, "." or "..", also in the %2e form. The URL parser
 * removes each "." and ".." segment, so an ID or a name "." or ".." would
 * send the request to another path: for example, deleteMCPLogin(scope,
 * "..") would remove the MCP server. An empty ID or name gives an empty
 * segment. The URL parser also removes each tab and line break, and reads
 * "\" as "/", so the check does the same. The query is not checked.
 */
export function checkPathSegments(pathAndQuery: string): void {
  const clean = pathAndQuery.replace(/[\t\n\r]/g, "");
  const end = clean.search(/[?#]/);
  const path = end >= 0 ? clean.slice(0, end) : clean;
  for (const part of path.split(/[/\\]/).slice(1)) {
    const p = part.replace(/%2e/gi, ".");
    if (p === "" || p === "." || p === "..") {
      throw new TypeError(
        'a segment of the request path is empty, "." or "..": an ID or a name in the path must not have one of these values',
      );
    }
  }
}

/** errorCodes returns the error codes in the cause chain of err. */
export function errorCodes(err: unknown): string[] {
  const out: string[] = [];
  const seen = new Set<unknown>();
  for (let e = err; e instanceof Error && !seen.has(e); e = e.cause) {
    seen.add(e);
    const code = (e as NodeJS.ErrnoException).code;
    if (typeof code === "string") {
      out.push(code);
    }
  }
  return out;
}

/** rootCause returns the last error in the cause chain of err. */
export function rootCause(err: unknown): unknown {
  const seen = new Set<unknown>();
  let e = err;
  while (e instanceof Error && e.cause !== undefined && !seen.has(e)) {
    seen.add(e);
    e = e.cause;
  }
  return e;
}

/** isAbort tells if err comes from an abort, or if signal is aborted. */
export function isAbort(err: unknown, signal?: AbortSignal | null): boolean {
  if (signal?.aborted) {
    return true;
  }
  return err instanceof Error && (err.name === "AbortError" || err.name === "TimeoutError");
}

/**
 * transportError maps an error of undici to the error of the SDK: the
 * abort reason of the signal, an UnreachableError, or a RequestError.
 */
export function transportError(err: unknown, signal?: AbortSignal | null): unknown {
  if (isAbort(err, signal) || err instanceof RequestError || err instanceof SandpitError) {
    return err;
  }
  const seen = new Set<unknown>();
  for (let e = err; e instanceof Error && !seen.has(e); e = e.cause) {
    seen.add(e);
    if (e instanceof UnreachableError) {
      return e;
    }
  }
  const root = rootCause(err);
  const text = root instanceof Error ? root.message : String(root);
  return new RequestError(`request to the Sandpit daemon failed: ${text}`, { cause: err });
}

/**
 * retryable tells if a request with an Idempotency-Key can go again: the
 * connection broke after the client sent the request (an end of file, a
 * reset or a broken pipe).
 */
export function retryable(err: unknown): boolean {
  if (!(err instanceof RequestError) || err.cause === undefined) {
    return false;
  }
  return errorCodes(err).some((c) => c === "ECONNRESET" || c === "EPIPE" || c === "UND_ERR_SOCKET");
}

/**
 * sleep waits ms milliseconds. An abort of the signal stops it with the
 * abort reason.
 */
export function sleep(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(signal.reason);
      return;
    }
    const onAbort = (): void => {
      clearTimeout(timer);
      reject(signal?.reason);
    };
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}

/**
 * readStream reads at most limit bytes of a stream. over is true when the
 * stream has more bytes; the function then cancels the stream.
 */
export async function readStream(
  stream: ReadableStream<Uint8Array>,
  limit: number,
  signal?: AbortSignal | null,
): Promise<{ data: Uint8Array; over: boolean }> {
  const reader = stream.getReader();
  const chunks: Uint8Array[] = [];
  let n = 0;
  let over = false;
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) {
        break;
      }
      if (n + value.byteLength > limit) {
        chunks.push(value.subarray(0, limit - n));
        n = limit;
        over = true;
        break;
      }
      chunks.push(value);
      n += value.byteLength;
    }
  } catch (err) {
    throw transportError(err, signal);
  } finally {
    if (over) {
      await reader.cancel().catch(() => undefined);
    }
    reader.releaseLock();
  }
  return { data: Buffer.concat(chunks, n), over };
}

/** readBody reads at most limit bytes of the body of res (see readStream). */
export async function readBody(
  res: UndiciResponse,
  limit: number,
  signal?: AbortSignal | null,
): Promise<{ data: Uint8Array; over: boolean }> {
  if (res.body === null) {
    return { data: new Uint8Array(0), over: false };
  }
  return readStream(res.body as unknown as ReadableStream<Uint8Array>, limit, signal);
}

/** withQuery adds the query q to path, when q is not empty. */
export function withQuery(path: string, q: URLSearchParams): string {
  const qs = q.toString();
  return qs === "" ? path : `${path}?${qs}`;
}

/**
 * okStream returns the body of a 200 answer of fetch as a stream. Another
 * status gives the SandpitError of the answer.
 */
export async function okStream(res: UndiciResponse, signal?: AbortSignal): Promise<ReadableStream<Uint8Array>> {
  if (res.status !== 200) {
    throw await readError(res, signal);
  }
  return (res.body ?? new ReadableStream<Uint8Array>({ start: (c) => c.close() })) as ReadableStream<Uint8Array>;
}

/**
 * readError reads the error answer res, up to 64 KiB, and returns its
 * SandpitError.
 */
export async function readError(res: UndiciResponse, signal?: AbortSignal | null): Promise<SandpitError> {
  const { data } = await readBody(res, MAX_ERROR_BODY, signal);
  return errorFromBytes(res.status, data);
}

/** errorFromBytes returns the SandpitError of an error answer with the body data. */
export function errorFromBytes(status: number, data: Uint8Array): SandpitError {
  const text = Buffer.from(data).toString("utf8");
  let body: unknown = text;
  try {
    body = JSON.parse(text);
  } catch {
    // The body is not JSON: errorFromAnswer uses its text.
  }
  return errorFromAnswer(status, body);
}
