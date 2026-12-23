// The client of the display stream "sandpit.display". The Display tab
// shows the screen of a sandbox with the RFB (VNC) client of noVNC. noVNC
// needs a WebSocket, but the page opens no socket: DisplayChannel acts as
// one, and carries the bytes over the Wails stream of the app:
//
//  1. DisplayService.Open connects the app to the VNC server of the
//     sandbox through the daemon, and returns a session ID.
//  2. The page opens the stream and sends {"session_id"} as the first
//     message.
//  3. Then each message is a frame: one type byte and the payload. The
//     page sends input (0) frames. The app sends ready (2) once, then
//     output (1) frames, and error (9) before it closes the stream.
//
// The bytes of the VNC server come from a guest, so they are untrusted.
// noVNC draws them on a canvas. The desktop name and the error texts are
// text: the page shows them escaped. The display never sends the
// clipboard of this computer to the sandbox. The page types the text of
// "Copy text to the sandbox" with key events (keysymsFor).

import { Stream } from "@wailsio/runtime";
import type { SocketLike } from "./terminal.ts";
import { cleanText, Limits } from "./text.ts";

/** StreamName is the name of the display stream (services.StreamDisplay). */
export const StreamName = "sandpit.display";

/** DisplayFrame are the frame types of the display stream (desktop/internal/bridge). */
export const DisplayFrame = {
  input: 0,
  output: 1,
  ready: 2,
  error: 9,
} as const;

/** MaxInput is the largest payload of one input frame, in bytes (bridge.MaxDisplayInput). */
export const MaxInput = 64 * 1024;

/**
 * MaxOutputFrame is the largest output frame in bytes that the client
 * takes. The app sends chunks of at most 64 KiB, so a larger frame is not
 * from the app, and the client ends the connection.
 */
export const MaxOutputFrame = 1024 * 1024;

/** MaxTypeText is the most characters that "Copy text to the sandbox" types at one time. */
export const MaxTypeText = 2000;

/** ReadyState are the states of a WebSocket, which noVNC reads from the channel. */
export const ReadyState = {
  connecting: 0,
  open: 1,
  closing: 2,
  closed: 3,
} as const;

/** DisplaySize is a size of a virtual screen. */
export interface DisplaySize {
  width: number;
  height: number;
}

/** DisplaySizes are the screen sizes that the New sandbox dialog offers. The first is the default of the daemon. */
export const DisplaySizes: ReadonlyArray<DisplaySize & { label: string }> = [
  { width: 1280, height: 800, label: "1280 × 800 (default)" },
  { width: 1024, height: 768, label: "1024 × 768" },
  { width: 1440, height: 900, label: "1440 × 900" },
  { width: 1920, height: 1080, label: "1920 × 1080" },
];

/** Limits of the screen size (internal/display). */
export const DisplayLimits = { minWidth: 640, minHeight: 480, maxWidth: 3840, maxHeight: 2160 } as const;

/**
 * parseSize reads a size such as "1280x800". It returns null for a value
 * that is not a size in the limits of the daemon.
 */
export function parseSize(v: string): DisplaySize | null {
  const m = /^(\d{3,4})x(\d{3,4})$/.exec(v.trim());
  if (!m) {
    return null;
  }
  const width = Number(m[1]);
  const height = Number(m[2]);
  if (width < DisplayLimits.minWidth || width > DisplayLimits.maxWidth || height < DisplayLimits.minHeight || height > DisplayLimits.maxHeight) {
    return null;
  }
  return { width, height };
}

/** sizeText returns a size as "1280 × 800". A size that is not valid gives "". */
export function sizeText(width: unknown, height: unknown): string {
  if (typeof width !== "number" || typeof height !== "number" || !Number.isInteger(width) || !Number.isInteger(height) || width <= 0 || height <= 0) {
    return "";
  }
  return `${width} × ${height}`;
}

const encoder = new TextEncoder();

/** encodeOpen returns the first message of the stream. */
export function encodeOpen(sessionID: string): string {
  return JSON.stringify({ session_id: sessionID });
}

/**
 * encodeInput returns the input frames of bytes of the RFB client. It
 * copies the bytes, and cuts them into frames of at most MaxInput bytes.
 * No bytes give no frame.
 */
export function encodeInput(bytes: Uint8Array): Uint8Array[] {
  const out: Uint8Array[] = [];
  for (let i = 0; i < bytes.length; i += MaxInput) {
    const part = bytes.subarray(i, i + MaxInput);
    const f = new Uint8Array(part.length + 1);
    f[0] = DisplayFrame.input;
    f.set(part, 1);
    out.push(f);
  }
  return out;
}

/** DisplayServerFrame is a decoded frame of the app. */
export type DisplayServerFrame = { type: "ready" } | { type: "output"; data: Uint8Array } | { type: "error"; message: string };

function toBytes(data: unknown): Uint8Array | null {
  if (data instanceof ArrayBuffer) {
    return new Uint8Array(data);
  }
  if (ArrayBuffer.isView(data)) {
    return new Uint8Array(data.buffer, data.byteOffset, data.byteLength);
  }
  if (typeof data === "string") {
    return encoder.encode(data);
  }
  return null;
}

/**
 * decodeDisplayFrame reads a message of the app. It returns null for an
 * empty message, an unknown type, a ready frame with a payload, and an
 * output frame that is empty or too large.
 */
export function decodeDisplayFrame(data: unknown): DisplayServerFrame | null {
  const b = toBytes(data);
  if (!b || b.length === 0) {
    return null;
  }
  const payload = b.subarray(1);
  switch (b[0]) {
    case DisplayFrame.ready:
      return payload.length === 0 ? { type: "ready" } : null;
    case DisplayFrame.output:
      if (payload.length === 0 || payload.length > MaxOutputFrame) {
        return null;
      }
      return { type: "output", data: payload };
    case DisplayFrame.error: {
      const text = new TextDecoder().decode(payload.subarray(0, 4 * Limits.message));
      return { type: "error", message: cleanText(text, Limits.message) || "The display stream failed." };
    }
    default:
      return null;
  }
}

/** Keysyms of the keys that keysymFor uses (X11 keysymdef.h). */
export const Keysym = {
  return: 0xff0d,
  tab: 0xff09,
} as const;

/**
 * keysymFor returns the X11 keysym that types a character: the code point
 * for Latin-1 characters, 0x01000000 plus the code point for other
 * Unicode characters, Return for a new line and Tab for a tab. It returns
 * null for a control character, which the page does not type.
 */
export function keysymFor(ch: string): number | null {
  if (ch === "\n" || ch === "\r") {
    return Keysym.return;
  }
  if (ch === "\t") {
    return Keysym.tab;
  }
  const cp = ch.codePointAt(0);
  if (cp === undefined || [...ch].length !== 1) {
    return null;
  }
  if (cp < 0x20 || (cp >= 0x7f && cp < 0xa0) || (cp >= 0xd800 && cp <= 0xdfff) || cp > 0x10ffff) {
    return null;
  }
  if (cp <= 0xff) {
    return cp;
  }
  return 0x01000000 + cp;
}

/** TypedText is the result of keysymsFor. */
export interface TypedText {
  /** keysyms are the keys to press, one for each character. */
  keysyms: number[];
  /** skipped is the number of control characters that the page does not type. */
  skipped: number;
}

/**
 * keysymsFor returns the keys that type a text. A Windows line end (CR LF)
 * is one Return.
 */
export function keysymsFor(text: string): TypedText {
  const out: TypedText = { keysyms: [], skipped: 0 };
  for (const ch of text.replace(/\r\n?/g, "\n")) {
    const k = keysymFor(ch);
    if (k === null) {
      out.skipped++;
    } else {
      out.keysyms.push(k);
    }
  }
  return out;
}

/** textLength returns the number of characters (code points) of a text. */
export function textLength(text: string): number {
  let n = 0;
  for (const _ of text) {
    n++;
  }
  return n;
}

/** ChannelCloseEvent is the close event of DisplayChannel, as noVNC reads it. */
export interface ChannelCloseEvent {
  code: number;
  reason: string;
  wasClean: boolean;
}

export interface DisplayChannelOptions {
  /** sessionID is the session ID that DisplayService.Open returned. */
  sessionID: string;
  /** onFail gets the cleaned error text of the app, before the channel closes. */
  onFail?: (message: string) => void;
  /** open opens the stream. The default opens the Wails stream. */
  open?: (name: string) => SocketLike;
}

function openStream(name: string): SocketLike {
  return Stream(name) as unknown as SocketLike;
}

/**
 * DisplayChannel is the raw channel that noVNC gets instead of a
 * WebSocket. It has the properties that noVNC needs: send, close,
 * binaryType, protocol, readyState and the four event handlers. The
 * channel opens only the stream StreamName. It is "open" only after the
 * ready frame of the app, so noVNC starts the RFB handshake when the app
 * is connected to the VNC server.
 */
export class DisplayChannel {
  binaryType = "arraybuffer";
  readonly protocol = "";
  readyState: number = ReadyState.connecting;
  onopen: ((ev: Event) => void) | null = null;
  onmessage: ((ev: { data: ArrayBuffer }) => void) | null = null;
  onclose: ((ev: ChannelCloseEvent) => void) | null = null;
  onerror: ((ev: Event) => void) | null = null;
  // The fields that noVNC does not need start with an underscore, as in
  // noVNC.
  private _sock: SocketLike | null = null;
  private _failure = "";
  private _started = false;
  private readonly _opts: DisplayChannelOptions;

  constructor(opts: DisplayChannelOptions) {
    this._opts = opts;
  }

  /** failure is the error text of the app or of the channel, or "". */
  get failure(): string {
    return this._failure;
  }

  /** start opens the stream. A second call does nothing. */
  start(): void {
    if (this._started) {
      return;
    }
    this._started = true;
    let sock: SocketLike;
    try {
      sock = (this._opts.open ?? openStream)(StreamName);
    } catch {
      this._fail("The app could not open the display stream.");
      return;
    }
    this._sock = sock;
    sock.binaryType = "arraybuffer";
    sock.onopen = () => {
      if (this.readyState === ReadyState.connecting && this._sock === sock) {
        sock.send(encodeOpen(this._opts.sessionID));
      }
    };
    sock.onmessage = (ev) => this._receive(ev.data);
    sock.onclose = () => {
      if (this._sock === sock) {
        this._sock = null;
        this._closed(this._failure === "");
      }
    };
    sock.onerror = () => {
      // A close event follows. A Wails stream also sends an error event
      // for a message that it cannot read, and stays open.
    };
  }

  private _receive(data: unknown): void {
    if (this.readyState === ReadyState.closing || this.readyState === ReadyState.closed) {
      return;
    }
    const f = decodeDisplayFrame(data);
    if (!f) {
      this._fail("The app sent a display frame that is not valid.");
      return;
    }
    switch (f.type) {
      case "ready":
        if (this.readyState !== ReadyState.connecting) {
          this._fail("The app sent a display frame that is not valid.");
          return;
        }
        this.readyState = ReadyState.open;
        this.onopen?.(new Event("open"));
        return;
      case "output": {
        if (this.readyState !== ReadyState.open) {
          this._fail("The app sent a display frame that is not valid.");
          return;
        }
        // noVNC keeps the buffer, so give it a copy of the payload only.
        const copy = f.data.slice();
        this.onmessage?.({ data: copy.buffer });
        return;
      }
      case "error":
        this._fail(f.message);
        return;
    }
  }

  /** send sends bytes of noVNC to the VNC server. It does nothing when the channel is not open. */
  send(data: ArrayBuffer | ArrayBufferView | string): void {
    if (this.readyState !== ReadyState.open || !this._sock) {
      return;
    }
    const bytes = toBytes(data);
    if (!bytes) {
      return;
    }
    for (const f of encodeInput(bytes)) {
      this._sock.send(f);
    }
  }

  private _fail(message: string): void {
    if (this._failure === "") {
      this._failure = message;
      this._opts.onFail?.(message);
    }
    this.close();
  }

  /**
   * close closes the stream. The app then closes the connection to the VNC
   * server. The close event comes later, as for a WebSocket.
   */
  close(): void {
    if (this.readyState === ReadyState.closing || this.readyState === ReadyState.closed) {
      return;
    }
    this.readyState = ReadyState.closing;
    const s = this._sock;
    this._sock = null;
    if (s) {
      s.onmessage = null;
      s.onclose = null;
      try {
        s.close(1000);
      } catch {
        // The stream is closed.
      }
    }
    const clean = this._failure === "";
    setTimeout(() => this._closed(clean), 0);
  }

  private _closed(clean: boolean): void {
    if (this.readyState === ReadyState.closed) {
      return;
    }
    this.readyState = ReadyState.closed;
    this.onclose?.({ code: clean ? 1000 : 1006, reason: "", wasClean: clean });
  }
}
