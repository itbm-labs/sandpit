// This file has LogStream, the stream of the logs of a sandbox (GET
// /v1/sandboxes/{id}/logs). Each line of the answer is one log entry as
// JSON (application/x-ndjson).

import { RequestError } from "./errors.js";
import type { SandboxLogEntry } from "./generated/types.js";
import { transportError } from "./http.js";

/** The longest line of the log stream, in bytes (1 MiB). */
export const MAX_LOG_LINE = 1024 * 1024;

const newline = 0x0a;

/**
 * decodeLogLine returns the log entry of one line of the log stream. An
 * empty line gives undefined: the daemon sends it to keep the connection
 * open. A line that is not a log entry throws a RequestError that holds no
 * part of the line.
 */
export function decodeLogLine(line: Uint8Array): SandboxLogEntry | undefined {
  const text = Buffer.from(line.buffer, line.byteOffset, line.byteLength).toString("utf8").trim();
  if (text === "") {
    return undefined;
  }
  let v: unknown;
  try {
    v = JSON.parse(text);
  } catch {
    throw new RequestError("bad log entry from the daemon: a line is not valid JSON");
  }
  if (typeof v !== "object" || v === null || Array.isArray(v)) {
    throw new RequestError("bad log entry from the daemon: a line is not a JSON object");
  }
  const e = v as Partial<SandboxLogEntry>;
  if (typeof e.source !== "string" || typeof e.message !== "string") {
    throw new RequestError("bad log entry from the daemon: a line has no source or no message");
  }
  if (e.time !== undefined && typeof e.time !== "string") {
    throw new RequestError("bad log entry from the daemon: the field time is not a JSON string");
  }
  return e as SandboxLogEntry;
}

/**
 * LogStream reads the log entries of a sandbox. Read it with for await, or
 * with next. It ends at the end of the logs, or, when the logs follow the
 * sandbox, when the sandbox stops. It does not connect again when the
 * connection breaks: it throws the error and closes.
 *
 * The messages are untrusted data of the sandbox. The daemon removes the
 * control characters from them. Escape them before you show them in HTML.
 */
export class LogStream implements AsyncIterableIterator<SandboxLogEntry> {
  readonly #reader: ReadableStreamDefaultReader<Uint8Array>;
  readonly #signal: AbortSignal;
  // The parts of the line that has no line end yet, and their size. over
  // is true when that line is too long: the stream drops its parts.
  #parts: Uint8Array[] = [];
  #size = 0;
  #over = false;
  #lines: (Uint8Array | RequestError)[] = [];
  #ended = false;
  #closed = false;
  #busy: Promise<unknown> = Promise.resolve();

  /** Make a stream from the body of the answer. signal is the signal of the request. */
  constructor(body: ReadableStream<Uint8Array>, signal: AbortSignal) {
    this.#reader = body.getReader();
    this.#signal = signal;
  }

  [Symbol.asyncIterator](): this {
    return this;
  }

  /**
   * next returns the next entry. It waits until an entry comes, the signal
   * aborts, or close is called. After close, it returns done. A line that
   * is not a log entry, or that is longer than 1 MiB, gives a RequestError,
   * and the next call reads the next line.
   */
  next(): Promise<IteratorResult<SandboxLogEntry, undefined>> {
    const p = this.#busy.then(() => this.#next());
    this.#busy = p.catch(() => undefined);
    return p;
  }

  /** return closes the stream. A for await loop calls it when it stops early. */
  async return(): Promise<IteratorResult<SandboxLogEntry, undefined>> {
    await this.close();
    return { done: true, value: undefined };
  }

  /** close ends the stream and its connection. You can call it more than one time. */
  async close(): Promise<void> {
    if (this.#closed) {
      return;
    }
    this.#closed = true;
    this.#lines = [];
    this.#parts = [];
    await this.#reader.cancel().catch(() => undefined);
  }

  async #next(): Promise<IteratorResult<SandboxLogEntry, undefined>> {
    while (!this.#closed) {
      const line = this.#lines.shift();
      if (line instanceof RequestError) {
        throw line;
      }
      if (line !== undefined) {
        const e = decodeLogLine(line);
        if (e !== undefined) {
          return { done: false, value: e };
        }
        continue;
      }
      if (this.#ended) {
        await this.close();
        break;
      }
      try {
        const { done, value } = await this.#reader.read();
        if (done) {
          // The last line can have no line end.
          this.#ended = true;
          this.#endLine();
        } else {
          this.#push(value);
        }
      } catch (err) {
        if (this.#closed) {
          break;
        }
        await this.close();
        throw transportError(err, this.#signal);
      }
    }
    return { done: true, value: undefined };
  }

  #push(chunk: Uint8Array): void {
    let start = 0;
    for (let i = chunk.indexOf(newline); i >= 0; i = chunk.indexOf(newline, start)) {
      this.#add(chunk.subarray(start, i));
      this.#endLine();
      start = i + 1;
    }
    this.#add(chunk.subarray(start));
  }

  #add(part: Uint8Array): void {
    if (this.#over || part.byteLength === 0) {
      return;
    }
    if (this.#size + part.byteLength > MAX_LOG_LINE) {
      this.#over = true;
      this.#parts = [];
      return;
    }
    this.#parts.push(part);
    this.#size += part.byteLength;
  }

  #endLine(): void {
    if (this.#over) {
      this.#lines.push(new RequestError(`bad log entry from the daemon: a line is longer than ${MAX_LOG_LINE} bytes`));
    } else if (this.#size > 0) {
      this.#lines.push(Buffer.concat(this.#parts, this.#size));
    }
    this.#parts = [];
    this.#size = 0;
    this.#over = false;
  }
}
