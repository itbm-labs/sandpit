// This file has the event stream of the daemon (GET /v1/events): a parser
// of server-sent events (WHATWG HTML, "Server-sent events") with size
// limits, and EventStream, which connects again when the connection breaks.
// The rules follow the Go SDK (pkg/client/events.go).

import { RequestError, SandpitError } from "./errors.js";
import type { Event } from "./generated/types.js";
import { errorCodes, isAbort, sleep, transportError } from "./http.js";

/** The longest line of the event stream, with no line end, in bytes (1 MiB). */
export const MAX_SSE_LINE = 1 << 20;

/** The largest data of one event, in bytes (4 MiB). */
export const MAX_SSE_DATA = 4 << 20;

/** The longest retry time that the stream accepts from the daemon, in milliseconds. */
export const MAX_SSE_RETRY = 60_000;

// The first and the longest wait before the stream connects again, in
// milliseconds.
const firstBackoff = 200;
const maxBackoff = 5_000;

/** One server-sent event, before the client reads its data as JSON. */
export interface SSEMessage {
  /** The ID of the event, when hasId is true. */
  id: string;
  /** True when the event has an id field with no NUL character. */
  hasId: boolean;
  /** The event type of the event field, or "". */
  event: string;
  /** The lines of the data fields, joined with a line feed. */
  data: string;
  /** The retry time of the retry field, in milliseconds, or 0. */
  retry: number;
}

/**
 * SSEParser reads server-sent events from bytes. A line ends with CR LF,
 * LF or CR. It refuses a line longer than 1 MiB and event data larger than
 * 4 MiB, with a RequestError that holds no part of the stream. An event
 * with no data, no ID and no retry time (for example a comment) is not
 * returned.
 */
export class SSEParser {
  #line: Buffer[] = [];
  #lineLen = 0;
  #skipLF = false;
  #first = true;
  #msg: SSEMessage = emptyMessage();
  #data: string[] = [];
  #dataLen = 0;
  #hasData = false;

  /**
   * push reads the bytes of chunk and returns the events that are now
   * complete. After an error, the parser is in an unknown state: drop it.
   */
  push(chunk: Uint8Array): SSEMessage[] {
    const b = Buffer.from(chunk.buffer, chunk.byteOffset, chunk.byteLength);
    const out: SSEMessage[] = [];
    let start = 0;
    if (this.#skipLF && b.length > 0) {
      this.#skipLF = false;
      if (b[0] === 0x0a) {
        start = 1;
      }
    }
    while (start < b.length) {
      const end = lineEnd(b, start);
      if (end < 0) {
        this.#addToLine(b.subarray(start));
        break;
      }
      this.#addToLine(b.subarray(start, end));
      const line = this.#takeLine();
      if (b[end] === 0x0d) {
        if (end + 1 < b.length) {
          start = b[end + 1] === 0x0a ? end + 2 : end + 1;
        } else {
          this.#skipLF = true;
          start = end + 1;
        }
      } else {
        start = end + 1;
      }
      const m = this.#processLine(line);
      if (m !== undefined) {
        out.push(m);
      }
    }
    return out;
  }

  /**
   * end tells the parser that the stream ended. It throws a RequestError
   * when the stream ended in the middle of a line. An event with no empty
   * line after it is dropped, as the standard says.
   */
  end(): void {
    if (this.#lineLen > 0) {
      throw new RequestError("the event stream ended in the middle of a line");
    }
  }

  #addToLine(part: Buffer): void {
    if (part.length === 0) {
      return;
    }
    if (this.#lineLen + part.length > MAX_SSE_LINE) {
      throw new RequestError("event stream line is too long");
    }
    // Keep a copy: the caller can use the buffer again.
    this.#line.push(Buffer.from(part));
    this.#lineLen += part.length;
  }

  #takeLine(): string {
    let s = this.#line.length === 1 ? this.#line[0].toString("utf8") : Buffer.concat(this.#line, this.#lineLen).toString("utf8");
    this.#line = [];
    this.#lineLen = 0;
    if (this.#first) {
      this.#first = false;
      if (s.startsWith("\ufeff")) {
        s = s.slice(1);
      }
    }
    return s;
  }

  #processLine(line: string): SSEMessage | undefined {
    if (line === "") {
      const m = this.#msg;
      const has = this.#hasData || m.hasId || m.retry > 0;
      if (has) {
        m.data = this.#data.join("\n");
      }
      this.#msg = emptyMessage();
      this.#data = [];
      this.#dataLen = 0;
      this.#hasData = false;
      return has ? m : undefined;
    }
    if (line.startsWith(":")) {
      return undefined;
    }
    const colon = line.indexOf(":");
    let field = line;
    let value = "";
    if (colon >= 0) {
      field = line.slice(0, colon);
      value = line.slice(colon + 1);
      if (value.startsWith(" ")) {
        value = value.slice(1);
      }
    }
    switch (field) {
      case "id":
        if (!value.includes("\0")) {
          this.#msg.id = value;
          this.#msg.hasId = true;
        }
        break;
      case "event":
        this.#msg.event = value;
        break;
      case "data": {
        const n = Buffer.byteLength(value) + (this.#hasData ? 1 : 0);
        if (this.#dataLen + n > MAX_SSE_DATA) {
          throw new RequestError("event data is too large");
        }
        this.#data.push(value);
        this.#dataLen += n;
        this.#hasData = true;
        break;
      }
      case "retry":
        if (/^[0-9]{1,6}$/.test(value)) {
          const n = Number(value);
          if (n <= MAX_SSE_RETRY) {
            this.#msg.retry = n;
          }
        }
        break;
      default:
      // The standard says to ignore other fields.
    }
    return undefined;
  }
}

function emptyMessage(): SSEMessage {
  return { id: "", hasId: false, event: "", data: "", retry: 0 };
}

// lineEnd returns the index of the next CR or LF at or after start, or -1.
function lineEnd(b: Buffer, start: number): number {
  const lf = b.indexOf(0x0a, start);
  const cr = b.indexOf(0x0d, start);
  if (lf < 0) {
    return cr;
  }
  if (cr < 0) {
    return lf;
  }
  return Math.min(lf, cr);
}

// A JSON value has the type of a field of Event.
function fieldType(v: unknown): string {
  if (v === null) {
    return "null";
  }
  return Array.isArray(v) ? "array" : typeof v;
}

/**
 * decodeEvent reads the data of a server-sent event as an Event. It
 * returns undefined for an event with no data. The event type comes from
 * the event field when the data has none, and the sequence number from the
 * ID when the data has none. Data that is not a JSON object with fields of
 * the right types gives a RequestError that holds no part of the data.
 */
export function decodeEvent(m: SSEMessage): Event | undefined {
  if (m.data === "") {
    return undefined;
  }
  let v: unknown;
  try {
    v = JSON.parse(m.data);
  } catch {
    throw new RequestError("bad event from the daemon: the data is not valid JSON");
  }
  if (fieldType(v) !== "object") {
    throw new RequestError("bad event from the daemon: the data is not a JSON object");
  }
  const ev = v as Record<string, unknown>;
  const want: Record<string, string> = { seq: "number", time: "string", type: "string", sandbox: "string", data: "object" };
  for (const [k, t] of Object.entries(want)) {
    if (Object.hasOwn(ev, k) && fieldType(ev[k]) !== t) {
      throw new RequestError(`bad event from the daemon: the field ${k} is not a JSON ${t}`);
    }
  }
  let seq = typeof ev.seq === "number" ? ev.seq : 0;
  if (seq === 0 && m.hasId && /^-?[0-9]{1,16}$/.test(m.id)) {
    seq = Number(m.id);
  }
  const type = typeof ev.type === "string" && ev.type !== "" ? ev.type : m.event;
  return {
    ...ev,
    seq,
    time: typeof ev.time === "string" ? ev.time : "",
    type,
    data: (ev.data as Record<string, unknown> | undefined) ?? {},
  } as Event;
}

/** The filter and the settings of the event stream. */
export interface EventFilter {
  /** Select these event types, for example "network.decision". Empty selects all types. */
  types?: string[];
  /** Select the events of one sandbox. */
  sandbox?: string;
  /** Continue after this event ID (the sequence number of an event). */
  lastEventId?: string;
  /**
   * Stop the stream at the first connection error. By default, the stream
   * connects again with a backoff and sends Last-Event-ID, so that no
   * event is lost.
   */
  noReconnect?: boolean;
  /**
   * A function that the stream calls before each new connection, with the
   * error that ended the last connection or the last try to connect.
   */
  onReconnect?: (err: unknown) => void;
  /** A signal that ends the stream with its abort reason. */
  signal?: AbortSignal;
}

/**
 * The function that opens one connection of the event stream: it returns
 * the body of a 200 answer, or throws the error of the daemon.
 */
export type EventConnector = (lastEventId: string, signal: AbortSignal) => Promise<ReadableStream<Uint8Array>>;

// validHeaderValue tells if an event ID can go in the Last-Event-ID header.
function validHeaderValue(s: string): boolean {
  return s.length <= 1024 && /^[\x20-\x7e]*$/.test(s);
}

/**
 * EventStream reads the events of the daemon. Read it with for await, or
 * with next. When the connection breaks, the stream connects again (unless
 * noReconnect is set), and sends the ID of the last event in the
 * Last-Event-ID header, so that the daemon sends the events that the
 * stream did not get. When the daemon refuses the new connection with a
 * 4xx status, or when the client is closed, the stream throws the error
 * and closes.
 *
 * The events can hold data from a sandbox, for example host names. Escape
 * them before you show them on a terminal or in HTML.
 */
export class EventStream implements AsyncIterableIterator<Event> {
  readonly #connect: EventConnector;
  readonly #filter: EventFilter;
  readonly #stop = new AbortController();
  #signal: AbortSignal;
  #reader: ReadableStreamDefaultReader<Uint8Array> | undefined;
  #unlisten: (() => void) | undefined;
  #parser = new SSEParser();
  #queue: SSEMessage[] = [];
  #lastId: string;
  #retry = 0;
  #closed = false;
  #busy: Promise<unknown> = Promise.resolve();

  private constructor(connect: EventConnector, filter: EventFilter) {
    this.#connect = connect;
    this.#filter = filter;
    this.#lastId = filter.lastEventId ?? "";
    this.#signal = filter.signal ? AbortSignal.any([filter.signal, this.#stop.signal]) : this.#stop.signal;
  }

  /**
   * open opens the stream. It throws the error of the first connection:
   * a SandpitError, an UnreachableError or a RequestError.
   */
  static async open(connect: EventConnector, filter: EventFilter = {}): Promise<EventStream> {
    const s = new EventStream(connect, filter);
    try {
      await s.#open();
    } catch (err) {
      s.#closed = true;
      s.#stop.abort();
      throw err;
    }
    return s;
  }

  /** The ID of the last event that the stream returned, or the lastEventId of the filter. */
  get lastEventId(): string {
    return this.#lastId;
  }

  [Symbol.asyncIterator](): this {
    return this;
  }

  /**
   * next returns the next event. It waits until an event comes, the
   * signal aborts, or close is called. After close, it returns done. An
   * event with data that is not valid gives a RequestError, and the next
   * call reads the next event.
   */
  next(): Promise<IteratorResult<Event, undefined>> {
    const p = this.#busy.then(() => this.#next());
    this.#busy = p.catch(() => undefined);
    return p;
  }

  /** return closes the stream. A for await loop calls it when it stops early. */
  async return(): Promise<IteratorResult<Event, undefined>> {
    await this.close();
    return { done: true, value: undefined };
  }

  /** close ends the stream and its connection. You can call it more than one time. */
  async close(): Promise<void> {
    if (this.#closed) {
      return;
    }
    this.#closed = true;
    this.#stop.abort();
    this.#unlisten?.();
    const r = this.#reader;
    this.#reader = undefined;
    await r?.cancel().catch(() => undefined);
  }

  async #open(): Promise<void> {
    const body = await this.#connect(this.#lastId, this.#signal);
    if (this.#closed) {
      await body.cancel().catch(() => undefined);
      return;
    }
    // The signal also stops a read of a connector that does not use the
    // signal.
    this.#unlisten?.();
    const reader = body.getReader();
    const onAbort = (): void => void reader.cancel().catch(() => undefined);
    this.#signal.addEventListener("abort", onAbort, { once: true });
    this.#unlisten = () => this.#signal.removeEventListener("abort", onAbort);
    this.#reader = reader;
    this.#parser = new SSEParser();
    this.#queue = [];
  }

  async #next(): Promise<IteratorResult<Event, undefined>> {
    let backoff = firstBackoff;
    // err is the error that ended the last connection, or the error of the
    // last try to connect again.
    let err: unknown;
    for (;;) {
      if (this.#closed) {
        return { done: true, value: undefined };
      }
      const m = this.#queue.shift();
      if (m !== undefined) {
        if (m.retry > 0) {
          this.#retry = m.retry;
        }
        const ev = decodeEvent(m);
        if (m.hasId && validHeaderValue(m.id)) {
          this.#lastId = m.id;
        }
        if (ev !== undefined) {
          return { done: false, value: ev };
        }
        continue;
      }
      if (this.#reader !== undefined) {
        try {
          const { done, value } = await this.#reader.read();
          if (!done) {
            this.#queue = this.#parser.push(value);
            continue;
          }
          this.#parser.end();
          err = new RequestError("the daemon ended the event stream");
        } catch (e) {
          err = e instanceof RequestError ? e : transportError(e, this.#signal);
        }
        const r = this.#reader;
        this.#reader = undefined;
        await r?.cancel().catch(() => undefined);
      }
      if (this.#closed) {
        return { done: true, value: undefined };
      }
      if (this.#filter.signal?.aborted) {
        await this.close();
        throw this.#filter.signal.reason;
      }
      if (this.#filter.noReconnect) {
        await this.close();
        throw new RequestError(`event stream ended: ${errorText(err)}`, { cause: err });
      }
      this.#filter.onReconnect?.(err);
      try {
        await sleep(Math.max(backoff, this.#retry), this.#signal);
      } catch {
        // close or the signal stopped the wait.
        continue;
      }
      backoff = Math.min(backoff * 2, maxBackoff);
      try {
        await this.#open();
        backoff = firstBackoff;
        err = undefined;
      } catch (e) {
        if (this.#closed) {
          continue;
        }
        if (isAbort(e, this.#signal)) {
          continue;
        }
        if (e instanceof SandpitError && e.status >= 400 && e.status < 500) {
          await this.close();
          throw e;
        }
        // A closed client cannot connect again.
        if (errorCodes(e).some((c) => c === "UND_ERR_CLOSED" || c === "UND_ERR_DESTROYED")) {
          await this.close();
          throw e;
        }
        err = e;
      }
    }
  }
}

function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}
