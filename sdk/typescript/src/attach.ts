// This file has the attach stream of a command session (GET
// /v1/execs/{id}/attach): a WebSocket with one frame in each binary
// message. The first byte of a frame is its type, and the payload follows.
// The rules follow the Go SDK (pkg/client/attach.go).

import { RequestError } from "./errors.js";
import { CloseCode, type WebSocketConnection } from "./websocket.js";

/** The frame types of the attach stream. */
export const FrameType = {
  /** Client to daemon: raw bytes. */
  Stdin: 0,
  /** Daemon to client: raw bytes. */
  Stdout: 1,
  /** Daemon to client: raw bytes. */
  Stderr: 2,
  /** Client to daemon: {"cols": 80, "rows": 24}. */
  Resize: 3,
  /** Daemon to client: {"exit_code": 0}. */
  Exit: 4,
  /** Client to daemon: no payload. */
  CloseStdin: 5,
  /** Client to daemon: {"signal": "SIGINT"}. */
  Signal: 6,
} as const;

/** The largest frame of the attach stream, with its type byte, in bytes (1 MiB). */
export const MAX_ATTACH_FRAME = 1 << 20;

/** The detach keys of Docker: Ctrl-P Ctrl-Q. */
export const DEFAULT_DETACH_KEYS: Uint8Array = Uint8Array.of(0x10, 0x11);

// The longest detach key sequence.
const maxDetachKeys = 32;

// The largest payload of one stdin frame that the client sends. The
// daemon accepts frames of at most 1 MiB.
const maxStdinPayload = 64 * 1024;

// The largest terminal size.
const maxTerminalSize = 0xffff;

/**
 * DetachedError tells that the attach ended because of the detach keys or
 * close. The command session keeps running in the sandbox.
 */
export class DetachedError extends Error {
  constructor() {
    super("detached from the session");
    this.name = "DetachedError";
  }
}

/** NoExitCodeError tells that the attach connection closed before the command exited. */
export class NoExitCodeError extends Error {
  constructor(options?: { cause?: unknown }) {
    super("the attach connection closed before the command exited", options);
    this.name = "NoExitCodeError";
  }
}

/** One frame of the attach stream. */
export interface AttachFrame {
  type: number;
  payload: Uint8Array;
}

/** encodeAttachFrame returns the message of one frame: the type byte, then the payload. */
export function encodeAttachFrame(type: number, payload: Uint8Array = new Uint8Array(0)): Buffer {
  if (!Number.isInteger(type) || type < 0 || type > 0xff) {
    throw new TypeError("the frame type must be a byte");
  }
  if (1 + payload.length > MAX_ATTACH_FRAME) {
    throw new RangeError(`an attach frame must be at most ${MAX_ATTACH_FRAME} bytes`);
  }
  const out = Buffer.alloc(1 + payload.length);
  out[0] = type;
  out.set(payload, 1);
  return out;
}

/**
 * decodeAttachFrame reads one message of the attach stream. It returns
 * undefined for an empty message, which has no frame. It throws a
 * RequestError for a message larger than 1 MiB.
 */
export function decodeAttachFrame(msg: Uint8Array): AttachFrame | undefined {
  if (msg.length === 0) {
    return undefined;
  }
  if (msg.length > MAX_ATTACH_FRAME) {
    throw new RequestError(`the daemon sent an attach frame larger than ${MAX_ATTACH_FRAME} bytes`);
  }
  return { type: msg[0], payload: msg.subarray(1) };
}

/**
 * parseExitPayload reads the payload of an exit frame and returns the exit
 * code. A payload that is not {"exit_code": N} with an integer N gives a
 * RequestError that holds no part of the payload.
 */
export function parseExitPayload(payload: Uint8Array): number {
  let v: unknown;
  try {
    v = JSON.parse(Buffer.from(payload.buffer, payload.byteOffset, payload.byteLength).toString("utf8"));
  } catch {
    throw new RequestError("bad exit frame from the daemon");
  }
  if (typeof v !== "object" || v === null || Array.isArray(v)) {
    throw new RequestError("bad exit frame from the daemon");
  }
  const code = (v as { exit_code?: unknown }).exit_code;
  if (typeof code !== "number" || !Number.isSafeInteger(code)) {
    throw new RequestError("bad exit frame from the daemon");
  }
  return code;
}

/**
 * Detacher finds the detach key sequence in a byte stream. It holds back a
 * partial match until the next bytes show if the sequence is complete. The
 * sequence itself is never sent.
 */
export class Detacher {
  readonly #keys: Uint8Array;
  #held: number[] = [];

  /** keys is the sequence. An empty sequence turns detach off. */
  constructor(keys: Uint8Array = new Uint8Array(0)) {
    if (keys.length > maxDetachKeys) {
      throw new RangeError(`the detach key sequence must be at most ${maxDetachKeys} bytes`);
    }
    this.#keys = Uint8Array.from(keys);
  }

  /**
   * feed returns the bytes to send, and detach true when the full sequence
   * came. After the sequence, the other bytes of p are dropped.
   */
  feed(p: Uint8Array): { out: Uint8Array; detach: boolean } {
    const k = this.#keys;
    if (k.length === 0) {
      return { out: p, detach: false };
    }
    const out: number[] = [];
    for (const b of p) {
      this.#held.push(b);
      // Send the held bytes from the start until they are again a prefix
      // of the sequence.
      while (this.#held.length > 0 && !this.#isPrefix()) {
        out.push(this.#held.shift()!);
      }
      if (this.#held.length === k.length) {
        this.#held = [];
        return { out: Uint8Array.from(out), detach: true };
      }
    }
    return { out: Uint8Array.from(out), detach: false };
  }

  /** flush returns the bytes of a partial match. */
  flush(): Uint8Array {
    const b = Uint8Array.from(this.#held);
    this.#held = [];
    return b;
  }

  #isPrefix(): boolean {
    const h = this.#held;
    for (let i = 0; i < h.length; i++) {
      if (h[i] !== this.#keys[i]) {
        return false;
      }
    }
    return true;
  }
}

/**
 * The output of a command: a Node.js writable stream (for example
 * process.stdout), a web WritableStream, or a function. The session waits
 * for each write (or for the drain event of a Node.js stream) before it
 * reads the next frame. The session does not close the output.
 */
export type OutputSink = NodeJS.WritableStream | WritableStream<Uint8Array> | ((chunk: Uint8Array) => void | Promise<void>);

/** The input of a command: a Node.js readable stream, a web ReadableStream, or another async iterable of bytes or text. */
export type InputSource = AsyncIterable<Uint8Array | string> | ReadableStream<Uint8Array>;

/** The options of attach. */
export interface AttachOptions {
  /**
   * The input of the command, sent as stdin frames. With no value, the
   * session sends no input: use write.
   *
   * The session reads the input until it ends or until the attach ends.
   * When the attach ends first, the session stops the input at once: it
   * destroys a Node.js stream such as process.stdin, cancels a web
   * ReadableStream, and stops the iterator of another source. To keep a
   * stream open after the attach, leave this option unset, and copy from
   * the stream to write.
   */
  stdin?: InputSource;
  /** The stdout of the command. With no value, the output is dropped. For a TTY session, all output is stdout. */
  stdout?: OutputSink;
  /** The stderr of the command. With no value, the output is dropped. */
  stderr?: OutputSink;
  /**
   * A key sequence in stdin that ends the attach and leaves the command
   * session running, at most 32 bytes. With no value, detach is off. Use
   * DEFAULT_DETACH_KEYS for Ctrl-P Ctrl-Q.
   */
  detachKeys?: Uint8Array;
  /** Send a close-stdin frame when stdin ends. */
  closeStdin?: boolean;
  /** The terminal width. With rows, the session sends a resize frame first. */
  cols?: number;
  /** The terminal height. With cols, the session sends a resize frame first. */
  rows?: number;
  /** A signal that ends the attach with its abort reason. The command session keeps running. */
  signal?: AbortSignal;
}

// writerOf returns the function that writes to an output, or undefined
// when the output is dropped, with a function that releases the output.
function writerOf(s: OutputSink | undefined): { write?: (b: Uint8Array) => void | Promise<void>; release: () => void } {
  if (s === undefined) {
    return { release: () => undefined };
  }
  if (typeof s === "function") {
    return { write: s, release: () => undefined };
  }
  if (typeof (s as WritableStream<Uint8Array>).getWriter === "function") {
    const w = (s as WritableStream<Uint8Array>).getWriter();
    return { write: (b) => w.write(b), release: () => w.releaseLock() };
  }
  const n = s as NodeJS.WritableStream;
  return {
    write: (b) => {
      if (n.write(b)) {
        return;
      }
      return new Promise<void>((resolve, reject) => {
        const done = (err?: unknown): void => {
          n.removeListener("drain", onDrain);
          n.removeListener("error", onError);
          n.removeListener("close", onClose);
          if (err !== undefined) {
            reject(err instanceof Error ? err : new Error(String(err)));
          } else {
            resolve();
          }
        };
        const onDrain = (): void => done();
        const onError = (err: unknown): void => done(err);
        const onClose = (): void => done(new Error("the output stream closed"));
        n.on("drain", onDrain);
        n.on("error", onError);
        n.on("close", onClose);
      });
    },
    release: () => undefined,
  };
}

// InputReader reads an input source. stop ends the input, also during a
// read that waits, so that the input does not keep the Node.js process
// alive after the attach.
interface InputReader {
  next(): Promise<{ done: true } | { done: false; value: Uint8Array }>;
  stop(): void;
}

// readerOf returns the reader of an input source. stop cancels a web
// ReadableStream, and destroys a Node.js stream.
function readerOf(src: InputSource): InputReader {
  if (typeof (src as ReadableStream<Uint8Array>).getReader === "function") {
    const r = (src as ReadableStream<Uint8Array>).getReader();
    return {
      next: async () => {
        const x = await r.read();
        return x.done ? { done: true } : { done: false, value: x.value };
      },
      stop: () => void r.cancel().catch(() => undefined),
    };
  }
  const it = (src as AsyncIterable<Uint8Array | string>)[Symbol.asyncIterator]();
  return {
    next: async () => {
      const x = await it.next();
      if (x.done) {
        return { done: true };
      }
      return { done: false, value: typeof x.value === "string" ? Buffer.from(x.value, "utf8") : x.value };
    },
    stop: () => {
      // A read of a Node.js stream waits until the stream gets data or
      // ends: destroy the stream to end it now.
      const s = src as { destroy?: () => unknown };
      if (typeof s.destroy === "function") {
        try {
          s.destroy();
        } catch {
          // The stream is already destroyed.
        }
      }
      void Promise.resolve(it.return?.()).catch(() => undefined);
    },
  };
}

/**
 * AttachSession is an attached command session. Use wait to get the exit
 * code. Call close to end the attach: the command session keeps running
 * in the sandbox.
 *
 * The output comes from the guest: it is untrusted data. Escape it before
 * you show it in HTML. A terminal shows the escape sequences of the
 * output, as with the sandpit CLI.
 */
export class AttachSession {
  readonly #ws: WebSocketConnection;
  readonly #result: Promise<{ code: number; err?: unknown }>;
  #finishResult!: (r: { code: number; err?: unknown }) => void;
  #finished = false;
  readonly #releases: Array<() => void> = [];
  // #stopInput stops the input of the stdin option while the session copies it.
  #stopInput: (() => void) | undefined;
  readonly #signal: AbortSignal | undefined;
  readonly #onAbort = (): void => this.#finish(-1, this.#signal?.reason);

  private constructor(ws: WebSocketConnection, o: AttachOptions) {
    this.#ws = ws;
    this.#signal = o.signal;
    this.#result = new Promise((resolve) => {
      this.#finishResult = resolve;
    });
  }

  /**
   * start starts a session on a WebSocket connection after the handshake.
   * Use Sandpit.attach.
   */
  static async start(ws: WebSocketConnection, o: AttachOptions = {}): Promise<AttachSession> {
    if (o.detachKeys !== undefined && o.detachKeys.length > maxDetachKeys) {
      ws.destroy();
      throw new RangeError(`the detach key sequence must be at most ${maxDetachKeys} bytes`);
    }
    const s = new AttachSession(ws, o);
    const out = writerOf(o.stdout);
    const err = writerOf(o.stderr);
    s.#releases.push(out.release, err.release);
    ws.start({
      onMessage: (type, data) => s.#onMessage(type, data, out.write, err.write),
      onEnd: (e) => s.#finish(-1, e === undefined ? new NoExitCodeError() : new NoExitCodeError({ cause: e })),
    });
    if (o.signal?.aborted) {
      s.#finish(-1, o.signal.reason);
    } else {
      o.signal?.addEventListener("abort", s.#onAbort, { once: true });
    }
    if (o.cols !== undefined && o.rows !== undefined && o.cols > 0 && o.rows > 0) {
      try {
        await s.resize(o.cols, o.rows);
      } catch (e) {
        s.#finish(-1, e);
        throw e;
      }
    }
    if (o.stdin !== undefined) {
      void s.#stdinLoop(o.stdin, o.detachKeys, o.closeStdin ?? false);
    }
    return s;
  }

  /** write sends bytes to the stdin of the command. Text is sent as UTF-8. */
  async write(data: Uint8Array | string): Promise<void> {
    const b = typeof data === "string" ? Buffer.from(data, "utf8") : data;
    for (let off = 0; off < b.length; off += maxStdinPayload) {
      await this.#send(FrameType.Stdin, b.subarray(off, off + maxStdinPayload));
    }
  }

  /** resize sends the terminal size: integers from 1 to 65535. */
  async resize(cols: number, rows: number): Promise<void> {
    for (const n of [cols, rows]) {
      if (!Number.isInteger(n) || n < 1 || n > maxTerminalSize) {
        throw new RangeError(`the terminal size must be an integer from 1 to ${maxTerminalSize}`);
      }
    }
    await this.#send(FrameType.Resize, Buffer.from(JSON.stringify({ cols, rows })));
  }

  /** signal sends a signal to the command, for example "SIGINT". */
  async signal(name: string): Promise<void> {
    if (typeof name !== "string" || !/^[A-Za-z0-9+]{1,32}$/.test(name)) {
      throw new TypeError('the signal must be a name such as "SIGINT"');
    }
    await this.#send(FrameType.Signal, Buffer.from(JSON.stringify({ signal: name })));
  }

  /** closeStdin closes the stdin of the command. */
  async closeStdin(): Promise<void> {
    await this.#send(FrameType.CloseStdin);
  }

  /**
   * wait waits until the attach ends. It returns the exit code of the
   * command. It throws a DetachedError after a detach or close, a
   * NoExitCodeError when the connection closed before the command exited,
   * the abort reason of the signal, or another error.
   */
  async wait(): Promise<number> {
    const r = await this.#result;
    if (r.err !== undefined) {
      throw r.err;
    }
    return r.code;
  }

  /** done is a promise that settles with no value when the attach ends. */
  get done(): Promise<void> {
    return this.#result.then(() => undefined);
  }

  /** close ends the attach. The command session keeps running in the sandbox. */
  async close(): Promise<void> {
    this.#finish(-1, new DetachedError());
    await this.#result;
  }

  async #send(type: number, payload?: Uint8Array): Promise<void> {
    if (this.#finished) {
      throw new RequestError("the attach session has ended");
    }
    await this.#ws.send("binary", encodeAttachFrame(type, payload));
  }

  async #onMessage(
    type: "text" | "binary",
    data: Buffer,
    stdout: ((b: Uint8Array) => void | Promise<void>) | undefined,
    stderr: ((b: Uint8Array) => void | Promise<void>) | undefined,
  ): Promise<void> {
    if (this.#finished || type !== "binary") {
      return;
    }
    const f = decodeAttachFrame(data);
    if (f === undefined) {
      return;
    }
    const write = f.type === FrameType.Stdout ? stdout : f.type === FrameType.Stderr ? stderr : undefined;
    if (write !== undefined) {
      try {
        await write(f.payload);
      } catch (err) {
        this.#finish(-1, new Error("cannot write the output of the command", { cause: err }));
      }
      return;
    }
    if (f.type === FrameType.Exit) {
      let code: number;
      try {
        code = parseExitPayload(f.payload);
      } catch (err) {
        this.#finish(-1, err);
        return;
      }
      this.#finish(code, undefined);
    }
    // Other frame types are for later versions: ignore them.
  }

  async #stdinLoop(src: InputSource, keys: Uint8Array | undefined, closeOnEnd: boolean): Promise<void> {
    const d = new Detacher(keys);
    const input = readerOf(src);
    if (this.#finished) {
      input.stop();
      return;
    }
    // #finish stops the input, also while a read waits.
    this.#stopInput = input.stop;
    try {
      for (;;) {
        const r = await input.next();
        if (r.done) {
          break;
        }
        if (this.#finished) {
          return;
        }
        const { out, detach } = d.feed(r.value);
        if (out.length > 0) {
          await this.write(out);
        }
        if (detach) {
          this.#finish(-1, new DetachedError());
          return;
        }
      }
      // The input ended: there is nothing to stop.
      this.#stopInput = undefined;
      const rest = d.flush();
      if (rest.length > 0) {
        await this.write(rest);
      }
      if (closeOnEnd) {
        await this.closeStdin();
      }
    } catch {
      // The attach ended, or the input failed: stop to copy, as the Go
      // SDK does.
    }
  }

  #finish(code: number, err: unknown): void {
    if (this.#finished) {
      return;
    }
    this.#finished = true;
    this.#signal?.removeEventListener("abort", this.#onAbort);
    const stop = this.#stopInput;
    this.#stopInput = undefined;
    stop?.();
    for (const r of this.#releases) {
      try {
        r();
      } catch {
        // The output is already released.
      }
    }
    if (err === undefined || err instanceof DetachedError) {
      void this.#ws.close(CloseCode.Normal);
    } else {
      this.#ws.destroy();
    }
    this.#finishResult({ code, err });
  }
}
