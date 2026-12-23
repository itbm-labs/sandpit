// This file has a small WebSocket client (RFC 6455) for the attach stream
// and the SSH stream of the daemon. It sends the handshake through the
// undici dispatcher of the client, so that it works on each transport:
// a local socket, mutual TLS and ssh. The client of undici does not give
// the status and the body of an answer that refuses the WebSocket, and it
// always offers compression. This client reads the error answer of the
// daemon, offers no extension, and limits the size of each message.

import { createHash, randomBytes } from "node:crypto";
import type { Duplex } from "node:stream";
import type { Dispatcher } from "undici";
import { RequestError } from "./errors.js";
import { MAX_ERROR_BODY, errorFromBytes, transportError } from "./http.js";
import { cleanText } from "./text.js";

/** The opcodes of RFC 6455. */
export const Opcode = {
  Continuation: 0x0,
  Text: 0x1,
  Binary: 0x2,
  Close: 0x8,
  Ping: 0x9,
  Pong: 0xa,
} as const;

/** The close codes that the client sends or reads. */
export const CloseCode = {
  Normal: 1000,
  GoingAway: 1001,
  ProtocolError: 1002,
  UnsupportedData: 1003,
  NoStatus: 1005,
  Abnormal: 1006,
  InvalidData: 1007,
  TooBig: 1009,
  InternalError: 1011,
} as const;

// The GUID of RFC 6455 for the Sec-WebSocket-Accept header.
const acceptGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11";

// The largest payload of a control frame.
const maxControlPayload = 125;

// The time that close waits for the close frame of the daemon, in
// milliseconds.
const closeWait = 5_000;

// The longest close reason in an error message, in bytes.
const maxReasonText = 200;

/**
 * WebSocketProtocolError tells that the daemon broke the WebSocket
 * protocol. closeCode is the close code that the client sends.
 */
export class WebSocketProtocolError extends RequestError {
  /** The close code that the client sends, for example 1002 or 1009. */
  readonly closeCode: number;

  constructor(closeCode: number, message: string) {
    super(message);
    this.name = "WebSocketProtocolError";
    this.closeCode = closeCode;
  }
}

/**
 * WebSocketCloseError tells that a WebSocket stream of the daemon (attach
 * or SSH) closed with a close code other than 1000 (normal), or with no
 * close frame (code 1006).
 */
export class WebSocketCloseError extends RequestError {
  /** The close code, for example 1001 when the daemon stops, or 1006 with no close frame. */
  readonly code: number;
  /** The close reason of the daemon, cleaned for one line of text. */
  readonly reason: string;

  constructor(code: number, reason: string) {
    const r = cleanText(reason, maxReasonText);
    super(
      code === CloseCode.Abnormal
        ? "the connection to the daemon closed with no WebSocket close frame"
        : `the daemon closed the WebSocket with code ${code}${r !== "" ? `: ${r}` : ""}`,
    );
    this.name = "WebSocketCloseError";
    this.code = code;
    this.reason = r;
  }
}

/** One WebSocket frame. */
export interface Frame {
  fin: boolean;
  opcode: number;
  payload: Buffer;
}

// ByteQueue holds the bytes that came and that the decoder did not use.
class ByteQueue {
  #chunks: Buffer[] = [];
  #length = 0;

  get length(): number {
    return this.#length;
  }

  push(b: Uint8Array): void {
    if (b.length > 0) {
      this.#chunks.push(Buffer.from(b.buffer, b.byteOffset, b.byteLength));
      this.#length += b.length;
    }
  }

  // peek returns a copy of the first n bytes (n is at most the length).
  peek(n: number): Buffer {
    const out = Buffer.alloc(n);
    let off = 0;
    for (const c of this.#chunks) {
      if (off >= n) {
        break;
      }
      off += c.copy(out, off, 0, Math.min(c.length, n - off));
    }
    return out;
  }

  // take removes the first n bytes and returns them.
  take(n: number): Buffer {
    if (n === 0) {
      return Buffer.alloc(0);
    }
    const first = this.#chunks[0];
    if (first.length >= n) {
      const out = first.subarray(0, n);
      if (first.length === n) {
        this.#chunks.shift();
      } else {
        this.#chunks[0] = first.subarray(n);
      }
      this.#length -= n;
      return out;
    }
    const out = Buffer.alloc(n);
    let off = 0;
    while (off < n) {
      const c = this.#chunks[0];
      const k = Math.min(c.length, n - off);
      c.copy(out, off, 0, k);
      off += k;
      if (k === c.length) {
        this.#chunks.shift();
      } else {
        this.#chunks[0] = c.subarray(k);
      }
    }
    this.#length -= n;
    return out;
  }
}

/** The settings of a FrameDecoder. */
export interface FrameDecoderOptions {
  /** The largest payload of one frame, in bytes. */
  maxPayload: number;
  /**
   * True to read the frames of a client, which must be masked. The
   * default, false, reads the frames of a server, which must not be
   * masked.
   */
  masked?: boolean;
}

/**
 * FrameDecoder reads WebSocket frames from a byte stream. It refuses a
 * frame with a reserved bit, an unknown opcode, the wrong mask bit, a
 * control frame that is fragmented or larger than 125 bytes, and a payload
 * larger than maxPayload. It reads no extension.
 */
export class FrameDecoder {
  readonly #queue = new ByteQueue();
  readonly #max: number;
  readonly #masked: boolean;

  constructor(o: FrameDecoderOptions) {
    this.#max = o.maxPayload;
    this.#masked = o.masked ?? false;
  }

  /** push adds bytes from the stream. */
  push(chunk: Uint8Array): void {
    this.#queue.push(chunk);
  }

  /**
   * next returns the next complete frame, or undefined when more bytes
   * must come. It throws a WebSocketProtocolError for a frame that is not
   * valid.
   */
  next(): Frame | undefined {
    const q = this.#queue;
    if (q.length < 2) {
      return undefined;
    }
    const h = q.peek(Math.min(q.length, 14));
    const fin = (h[0] & 0x80) !== 0;
    const opcode = h[0] & 0x0f;
    if ((h[0] & 0x70) !== 0) {
      throw new WebSocketProtocolError(CloseCode.ProtocolError, "the daemon sent a WebSocket frame with a reserved bit");
    }
    if (opcode > Opcode.Binary && opcode < Opcode.Close) {
      throw new WebSocketProtocolError(CloseCode.ProtocolError, "the daemon sent a WebSocket frame with an unknown opcode");
    }
    if (opcode > Opcode.Pong) {
      throw new WebSocketProtocolError(CloseCode.ProtocolError, "the daemon sent a WebSocket frame with an unknown opcode");
    }
    const masked = (h[1] & 0x80) !== 0;
    if (masked !== this.#masked) {
      throw new WebSocketProtocolError(
        CloseCode.ProtocolError,
        masked ? "the daemon sent a masked WebSocket frame" : "the WebSocket frame is not masked",
      );
    }
    let len = h[1] & 0x7f;
    let off = 2;
    if (len === 126) {
      if (h.length < 4) {
        return undefined;
      }
      len = h.readUInt16BE(2);
      off = 4;
    } else if (len === 127) {
      if (h.length < 10) {
        return undefined;
      }
      const hi = h.readUInt32BE(2);
      const lo = h.readUInt32BE(6);
      if (hi >= 0x80000000) {
        throw new WebSocketProtocolError(CloseCode.ProtocolError, "the WebSocket frame length is not valid");
      }
      // A length of 2 MiB and more is over each limit of the client.
      len = hi > 0 ? Number.MAX_SAFE_INTEGER : lo;
      off = 10;
    }
    if (opcode >= Opcode.Close) {
      if (!fin) {
        throw new WebSocketProtocolError(CloseCode.ProtocolError, "the daemon sent a fragmented WebSocket control frame");
      }
      if (len > maxControlPayload) {
        throw new WebSocketProtocolError(CloseCode.ProtocolError, "the daemon sent a WebSocket control frame larger than 125 bytes");
      }
    }
    if (len > this.#max) {
      throw new WebSocketProtocolError(CloseCode.TooBig, `the WebSocket message is larger than ${this.#max} bytes`);
    }
    const maskOff = off;
    if (masked) {
      off += 4;
    }
    if (q.length < off + len) {
      return undefined;
    }
    const head = q.take(off);
    const payload = Buffer.from(q.take(len));
    if (masked) {
      unmask(payload, head.subarray(maskOff, maskOff + 4));
    }
    return { fin, opcode, payload };
  }
}

// unmask applies the masking key to b, in place. Masking and unmasking are
// the same operation.
function unmask(b: Buffer, key: Uint8Array): void {
  for (let i = 0; i < b.length; i++) {
    b[i] ^= key[i & 3];
  }
}

/** The settings of encodeFrame. */
export interface EncodeOptions {
  /** False for a frame that is not the last frame of a message. The default is true. */
  fin?: boolean;
  /** The masking key (4 bytes). A client must mask each frame. With no key, the frame is not masked. */
  mask?: Uint8Array;
}

/** encodeFrame returns one WebSocket frame with the payload. */
export function encodeFrame(opcode: number, payload: Uint8Array, o: EncodeOptions = {}): Buffer {
  const fin = o.fin ?? true;
  const n = payload.length;
  let headLen = 2;
  if (n > 0xffff) {
    headLen += 8;
  } else if (n > 125) {
    headLen += 2;
  }
  const mask = o.mask;
  if (mask !== undefined && mask.length !== 4) {
    throw new TypeError("the masking key must have 4 bytes");
  }
  const out = Buffer.alloc(headLen + (mask ? 4 : 0) + n);
  out[0] = (fin ? 0x80 : 0) | (opcode & 0x0f);
  const m = mask ? 0x80 : 0;
  if (n > 0xffff) {
    out[1] = m | 127;
    out.writeUInt32BE(Math.floor(n / 0x100000000), 2);
    out.writeUInt32BE(n % 0x100000000, 6);
  } else if (n > 125) {
    out[1] = m | 126;
    out.writeUInt16BE(n, 2);
  } else {
    out[1] = m | n;
  }
  let off = headLen;
  if (mask) {
    out.set(mask, off);
    off += 4;
  }
  out.set(payload, off);
  if (mask) {
    unmask(out.subarray(off), mask);
  }
  return out;
}

/** A message of a WebSocket. */
export type Message =
  | { type: "text" | "binary"; data: Buffer }
  | { type: "ping" | "pong"; data: Buffer }
  | { type: "close"; code: number; reason: string };

/**
 * MessageReader joins the frames of a FrameDecoder into messages. A data
 * message (text or binary) can have more than one frame. A control frame
 * can come between them. The size of a data message is at most
 * maxMessage bytes.
 */
export class MessageReader {
  readonly #decoder: FrameDecoder;
  readonly #max: number;
  #opcode = -1;
  #parts: Buffer[] = [];
  #size = 0;

  constructor(maxMessage: number, o: { masked?: boolean } = {}) {
    this.#max = maxMessage;
    this.#decoder = new FrameDecoder({ maxPayload: maxMessage, masked: o.masked });
  }

  /** push adds bytes from the stream. */
  push(chunk: Uint8Array): void {
    this.#decoder.push(chunk);
  }

  /**
   * next returns the next message, or undefined when more bytes must
   * come. It throws a WebSocketProtocolError for a stream that is not
   * valid.
   */
  next(): Message | undefined {
    for (;;) {
      const f = this.#decoder.next();
      if (f === undefined) {
        return undefined;
      }
      switch (f.opcode) {
        case Opcode.Ping:
          return { type: "ping", data: f.payload };
        case Opcode.Pong:
          return { type: "pong", data: f.payload };
        case Opcode.Close:
          return closeMessage(f.payload);
        case Opcode.Continuation:
          if (this.#opcode < 0) {
            throw new WebSocketProtocolError(CloseCode.ProtocolError, "the daemon sent a WebSocket continuation frame with no message");
          }
          break;
        default:
          if (this.#opcode >= 0) {
            throw new WebSocketProtocolError(CloseCode.ProtocolError, "the daemon sent a new WebSocket message before the last one ended");
          }
          this.#opcode = f.opcode;
      }
      this.#size += f.payload.length;
      if (this.#size > this.#max) {
        throw new WebSocketProtocolError(CloseCode.TooBig, `the WebSocket message is larger than ${this.#max} bytes`);
      }
      this.#parts.push(f.payload);
      if (f.fin) {
        const data = this.#parts.length === 1 ? this.#parts[0] : Buffer.concat(this.#parts, this.#size);
        const type = this.#opcode === Opcode.Text ? "text" : "binary";
        this.#opcode = -1;
        this.#parts = [];
        this.#size = 0;
        return { type, data };
      }
    }
  }
}

// closeMessage reads the payload of a close frame.
function closeMessage(p: Buffer): Message {
  if (p.length === 0) {
    return { type: "close", code: CloseCode.NoStatus, reason: "" };
  }
  if (p.length === 1) {
    throw new WebSocketProtocolError(CloseCode.ProtocolError, "the daemon sent a WebSocket close frame of 1 byte");
  }
  return { type: "close", code: p.readUInt16BE(0), reason: p.subarray(2).toString("utf8") };
}

/** The settings of dialWebSocket. */
export interface DialWebSocketOptions {
  /** The dispatcher of the client. */
  dispatcher: Dispatcher;
  /** The origin of the API, for example "http://sandpitd". */
  origin: string;
  /** The path of the request, with the query. */
  path: string;
  /** More request headers, for example the User-Agent and the Authorization header. */
  headers?: Record<string, string>;
  /** A signal that stops the handshake. It has no effect after the handshake. */
  signal?: AbortSignal;
}

/**
 * dialWebSocket sends the WebSocket handshake through the dispatcher and
 * returns the connection. An answer other than 101 gives the SandpitError
 * of the answer, read up to 64 KiB. A transport error is an
 * UnreachableError or a RequestError.
 */
export function dialWebSocket(o: DialWebSocketOptions): Promise<Duplex> {
  const key = randomBytes(16).toString("base64");
  const expect = createHash("sha1").update(key + acceptGUID).digest("base64");
  const signal = o.signal;
  return new Promise<Duplex>((resolve, reject) => {
    let settled = false;
    let controller: Dispatcher.DispatchController | undefined;
    let status = 0;
    const body: Buffer[] = [];
    let bodyLen = 0;
    const onAbort = (): void => controller?.abort(signal?.reason);
    const settle = (err: unknown, socket?: Duplex): void => {
      if (settled) {
        socket?.destroy();
        return;
      }
      settled = true;
      signal?.removeEventListener("abort", onAbort);
      if (socket !== undefined) {
        resolve(socket);
      } else {
        reject(err);
      }
    };
    if (signal?.aborted) {
      reject(signal.reason);
      return;
    }
    signal?.addEventListener("abort", onAbort, { once: true });
    const handler: Dispatcher.DispatchHandler = {
      onRequestStart(c) {
        controller = c;
        if (signal?.aborted) {
          c.abort(signal.reason);
        }
      },
      onRequestUpgrade(_c, statusCode, headers, socket) {
        if (statusCode !== 101) {
          socket.destroy();
          settle(new RequestError(`the daemon answered the WebSocket handshake with status ${statusCode}`));
          return;
        }
        const problem = checkUpgrade(headers, expect);
        if (problem !== "") {
          socket.destroy();
          settle(new RequestError(`the WebSocket handshake of the daemon is not valid: ${problem}`));
          return;
        }
        settle(undefined, socket);
      },
      onResponseStart(_c, statusCode) {
        status = statusCode;
      },
      onResponseData(c, chunk) {
        if (bodyLen < MAX_ERROR_BODY) {
          const part = chunk.subarray(0, MAX_ERROR_BODY - bodyLen);
          body.push(part);
          bodyLen += part.length;
        }
        if (bodyLen >= MAX_ERROR_BODY) {
          // The rest of the body has no use.
          finishError();
          c.abort(new RequestError("the error answer is complete"));
        }
      },
      onResponseEnd() {
        finishError();
      },
      onResponseError(_c, err) {
        if (status !== 0) {
          finishError();
          return;
        }
        settle(transportError(err, signal));
      },
    };
    const finishError = (): void => {
      if (status >= 200 && status < 300) {
        settle(new RequestError(`the daemon answered the WebSocket handshake with status ${status}, not 101`));
        return;
      }
      settle(errorFromBytes(status, Buffer.concat(body, bodyLen)));
    };
    try {
      o.dispatcher.dispatch(
        {
          origin: o.origin,
          path: o.path,
          method: "GET",
          headers: {
            ...o.headers,
            "sec-websocket-key": key,
            "sec-websocket-version": "13",
          },
          upgrade: "websocket",
        },
        handler,
      );
    } catch (err) {
      settle(transportError(err, signal));
    }
  });
}

// checkUpgrade checks the headers of a 101 answer. It returns "" when
// they are valid, or the problem.
function checkUpgrade(headers: Record<string, string | string[] | undefined>, expect: string): string {
  const get = (name: string): string => {
    const v = headers[name];
    return Array.isArray(v) ? v.join(",") : (v ?? "");
  };
  if (get("upgrade").toLowerCase() !== "websocket") {
    return "the Upgrade header is not websocket";
  }
  if (!get("connection").toLowerCase().split(",").some((t) => t.trim() === "upgrade")) {
    return "the Connection header has no upgrade";
  }
  if (get("sec-websocket-accept") !== expect) {
    return "the Sec-WebSocket-Accept header is not correct";
  }
  if (get("sec-websocket-extensions") !== "") {
    return "the daemon selected an extension that the client did not offer";
  }
  if (get("sec-websocket-protocol") !== "") {
    return "the daemon selected a subprotocol that the client did not offer";
  }
  return "";
}

/** The functions that get the events of a WebSocketConnection. */
export interface WebSocketHandlers {
  /**
   * onMessage gets each data message. The connection reads the next
   * message when the returned promise settles. A rejected promise ends the
   * connection with its error.
   */
  onMessage(type: "text" | "binary", data: Buffer): void | Promise<void>;
  /**
   * onEnd runs once, at the end of the connection. err is undefined after a
   * close frame with the code 1000 (normal) or with no code; else it tells
   * why the connection ended.
   */
  onEnd(err: Error | undefined): void;
}

/**
 * WebSocketConnection is the client side of a WebSocket on a socket after
 * the handshake. It answers each ping, and it sends a close frame to answer
 * the close frame of the daemon.
 */
export class WebSocketConnection {
  readonly #socket: Duplex;
  readonly #reader: MessageReader;
  #handlers: WebSocketHandlers | undefined;
  #closeSent = false;
  // #closedByClient is true when close sent the first close frame.
  #closedByClient = false;
  #ended = false;
  #endTimer: NodeJS.Timeout | undefined;

  /** maxMessage is the largest message that the connection reads, in bytes. */
  constructor(socket: Duplex, maxMessage: number) {
    this.#socket = socket;
    this.#reader = new MessageReader(maxMessage);
    // The read loop reports the errors of the socket.
    socket.on("error", () => undefined);
  }

  /** start starts to read the messages. Call it once. */
  start(h: WebSocketHandlers): void {
    if (this.#handlers !== undefined) {
      throw new Error("the WebSocket connection has already started");
    }
    this.#handlers = h;
    void this.#readLoop();
  }

  /** ended tells if the connection has ended. */
  get ended(): boolean {
    return this.#ended;
  }

  /**
   * send sends one data message. The promise settles when the socket
   * accepted the bytes. It rejects after close.
   */
  send(type: "text" | "binary", data: Uint8Array): Promise<void> {
    if (this.#closeSent || this.#ended) {
      return Promise.reject(new RequestError("the WebSocket connection is closed"));
    }
    return this.#write(encodeFrame(type === "text" ? Opcode.Text : Opcode.Binary, data, { mask: randomBytes(4) }));
  }

  /**
   * close sends a close frame with the code and waits at most 5 seconds for
   * the close frame of the daemon. Then it closes the socket. The reason
   * must be at most 123 bytes.
   */
  async close(code: number = CloseCode.Normal, reason = ""): Promise<void> {
    if (this.#ended) {
      return;
    }
    if (!this.#closeSent) {
      this.#closeSent = true;
      this.#closedByClient = true;
      const r = Buffer.from(reason, "utf8").subarray(0, maxControlPayload - 2);
      const p = Buffer.alloc(2 + r.length);
      p.writeUInt16BE(code, 0);
      r.copy(p, 2);
      try {
        await this.#write(encodeFrame(Opcode.Close, p, { mask: randomBytes(4) }));
      } catch {
        this.destroy();
        return;
      }
    }
    if (this.#ended) {
      return;
    }
    await new Promise<void>((resolve) => {
      this.#socket.once("close", resolve);
      this.#endTimer ??= setTimeout(() => this.destroy(), closeWait);
      this.#endTimer.unref?.();
      if (this.#socket.destroyed) {
        resolve();
      }
    });
  }

  /** destroy closes the socket with no close frame. */
  destroy(): void {
    this.#socket.destroy();
  }

  #write(b: Buffer): Promise<void> {
    return new Promise((resolve, reject) => {
      if (this.#socket.destroyed || this.#socket.writableEnded) {
        reject(new RequestError("the WebSocket connection is closed"));
        return;
      }
      this.#socket.write(b, (err) => {
        if (err) {
          reject(transportError(err));
        } else {
          resolve();
        }
      });
    });
  }

  async #readLoop(): Promise<void> {
    const h = this.#handlers!;
    let end: Error | undefined = new WebSocketCloseError(CloseCode.Abnormal, "");
    try {
      read: for await (const chunk of this.#socket) {
        this.#reader.push(chunk as Buffer);
        for (;;) {
          const m = this.#reader.next();
          if (m === undefined) {
            break;
          }
          if (m.type === "ping") {
            if (!this.#closeSent) {
              this.#write(encodeFrame(Opcode.Pong, m.data, { mask: randomBytes(4) })).catch(() => undefined);
            }
            continue;
          }
          if (m.type === "pong") {
            continue;
          }
          if (m.type === "close") {
            end = m.code === CloseCode.Normal || m.code === CloseCode.NoStatus ? undefined : new WebSocketCloseError(m.code, m.reason);
            if (!this.#closeSent) {
              this.#closeSent = true;
              const p = Buffer.alloc(2);
              p.writeUInt16BE(m.code === CloseCode.NoStatus ? CloseCode.Normal : m.code, 0);
              await this.#write(encodeFrame(Opcode.Close, p, { mask: randomBytes(4) })).catch(() => undefined);
            }
            break read;
          }
          if (this.#closeSent) {
            // The client closes: it drops the data that comes after its
            // close frame.
            continue;
          }
          await h.onMessage(m.type, m.data);
        }
      }
    } catch (err) {
      if (err instanceof WebSocketProtocolError) {
        end = err;
        if (!this.#closeSent) {
          this.#closeSent = true;
          const p = Buffer.alloc(2);
          p.writeUInt16BE(err.closeCode, 0);
          await this.#write(encodeFrame(Opcode.Close, p, { mask: randomBytes(4) })).catch(() => undefined);
        }
      } else if (err instanceof Error && end instanceof WebSocketCloseError && end.code === CloseCode.Abnormal) {
        // An error of the socket, or of onMessage.
        end = err;
        if (this.#closedByClient && (err as NodeJS.ErrnoException).code === "ERR_STREAM_PREMATURE_CLOSE") {
          end = new WebSocketCloseError(CloseCode.Abnormal, "");
        }
      }
    }
    if (this.#closedByClient && end instanceof WebSocketCloseError && end.code === CloseCode.Abnormal) {
      // The client closed first: a connection that ends with no close
      // frame of the daemon is a normal end.
      end = undefined;
    }
    this.#ended = true;
    if (this.#endTimer !== undefined) {
      clearTimeout(this.#endTimer);
    }
    this.#socket.destroy();
    h.onEnd(end);
  }
}
