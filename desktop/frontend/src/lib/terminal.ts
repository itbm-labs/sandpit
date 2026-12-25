// The client of the attach stream "sandpit.attach". A terminal of the
// page talks to a command session in a sandbox through this stream:
//
//  1. TerminalService.Open makes the session and returns its exec ID.
//  2. The page opens the stream and sends {"exec_id", "cols", "rows"} as
//     the first message.
//  3. Then each message is a frame: one type byte and the payload. The
//     page sends stdin (0), resize (3) and signal (6) frames. The app
//     sends stdout (1), stderr (2), exit (4) and error (9) frames.
//
// The output of the command comes from a guest, so it is untrusted. The
// terminal (xterm.js) shows it as text, never as HTML. An error text can
// hold text of the daemon, so the client cleans it.

import { Stream } from "@wailsio/runtime";
import { cleanText, Limits } from "./text.ts";

/** StreamName is the name of the attach stream (services.StreamAttach). */
export const StreamName = "sandpit.attach";

/** Frame types of the attach stream (desktop/internal/bridge). */
export const Frame = {
  stdin: 0,
  stdout: 1,
  stderr: 2,
  resize: 3,
  exit: 4,
  signal: 6,
  error: 9,
} as const;

/** MaxStdin is the largest input payload of one stdin frame, in bytes. */
export const MaxStdin = 64 * 1024;

/** MaxTerminalSize is the largest number of columns or rows. */
export const MaxTerminalSize = 1000;

/** Scrollback is the number of lines that the terminal keeps. */
export const Scrollback = 5000;

/**
 * MaxOutputFrame is the largest output frame in bytes that the client
 * takes. The app sends chunks of at most 64 KiB, so a larger frame is not
 * from the app, and the client drops it.
 */
export const MaxOutputFrame = 1024 * 1024;

/**
 * MaxQueue is the most input in bytes that the client keeps while the
 * stream opens. It drops more input.
 */
export const MaxQueue = 1024 * 1024;

/** Signals that the page can send to a command. */
export const Signals = ["SIGINT", "SIGTERM", "SIGHUP"] as const;

export type Signal = (typeof Signals)[number];

/** MaxURL is the longest link in bytes that the app opens (opener.MaxURL). */
export const MaxURL = 8 * 1024;

const encoder = new TextEncoder();

/**
 * clampSize returns a terminal size from 1 to MaxTerminalSize. A value
 * that is not a finite number gives def.
 */
export function clampSize(n: number, def = 80): number {
  if (!Number.isFinite(n)) {
    return def;
  }
  return Math.min(MaxTerminalSize, Math.max(1, Math.floor(n)));
}

/** encodeOpen returns the first message of the stream. */
export function encodeOpen(execID: string, cols: number, rows: number): string {
  return JSON.stringify({ exec_id: execID, cols: clampSize(cols, 80), rows: clampSize(rows, 24) });
}

function frame(type: number, payload: Uint8Array): Uint8Array {
  const out = new Uint8Array(payload.length + 1);
  out[0] = type;
  out.set(payload, 1);
  return out;
}

/**
 * encodeStdin returns the stdin frames of an input. It cuts a long input
 * into frames of at most MaxStdin bytes. An empty input gives no frame.
 */
export function encodeStdin(data: string | Uint8Array): Uint8Array[] {
  const bytes = typeof data === "string" ? encoder.encode(data) : data;
  const out: Uint8Array[] = [];
  for (let i = 0; i < bytes.length; i += MaxStdin) {
    out.push(frame(Frame.stdin, bytes.subarray(i, i + MaxStdin)));
  }
  return out;
}

/** encodeResize returns a resize frame. */
export function encodeResize(cols: number, rows: number): Uint8Array {
  return frame(Frame.resize, encoder.encode(JSON.stringify({ cols: clampSize(cols, 80), rows: clampSize(rows, 24) })));
}

/** encodeSignal returns a signal frame. */
export function encodeSignal(sig: Signal): Uint8Array {
  if (!Signals.includes(sig)) {
    throw new RangeError("the signal must be SIGINT, SIGTERM or SIGHUP");
  }
  return frame(Frame.signal, encoder.encode(JSON.stringify({ signal: sig })));
}

/** binaryToBytes converts a binary string of xterm.js (one byte for each character) to bytes. */
export function binaryToBytes(s: string): Uint8Array {
  const out = new Uint8Array(s.length);
  for (let i = 0; i < s.length; i++) {
    out[i] = s.charCodeAt(i) & 0xff;
  }
  return out;
}

/** ServerFrame is a decoded frame of the app. */
export type ServerFrame =
  | { type: "output"; data: Uint8Array; stderr: boolean }
  | { type: "exit"; code: number | null }
  | { type: "error"; message: string };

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
 * parseExit reads the payload of an exit frame, {"exit_code": N}. It
 * returns null when the payload is not valid.
 */
export function parseExit(payload: Uint8Array): number | null {
  if (payload.length > 256) {
    return null;
  }
  try {
    const v: unknown = JSON.parse(new TextDecoder().decode(payload));
    if (typeof v === "object" && v !== null && "exit_code" in v) {
      const code = (v as { exit_code: unknown }).exit_code;
      if (typeof code === "number" && Number.isInteger(code) && code >= -2147483648 && code <= 2147483647) {
        return code;
      }
    }
  } catch {
    // Not JSON: the code is not known.
  }
  return null;
}

/**
 * decodeFrame reads a message of the app. It returns null for an empty
 * message, an unknown type and an output frame that is too large.
 */
export function decodeFrame(data: unknown): ServerFrame | null {
  const b = toBytes(data);
  if (!b || b.length === 0) {
    return null;
  }
  const payload = b.subarray(1);
  switch (b[0]) {
    case Frame.stdout:
    case Frame.stderr:
      if (payload.length > MaxOutputFrame) {
        return null;
      }
      return { type: "output", data: payload, stderr: b[0] === Frame.stderr };
    case Frame.exit:
      return { type: "exit", code: parseExit(payload) };
    case Frame.error: {
      const text = new TextDecoder().decode(payload.subarray(0, 4 * Limits.message));
      return { type: "error", message: cleanText(text, Limits.message) || "The terminal stream failed." };
    }
    default:
      return null;
  }
}

/**
 * httpsLink returns a link of the terminal when the app can open it: an
 * https URL with a host, with no user information, of at most MaxURL
 * bytes, with no space, control or non-ASCII character. It returns null
 * for any other text. AppService.OpenURL checks the URL again, and asks
 * the user in a native dialog before it opens it.
 */
export function httpsLink(text: string): string | null {
  if (typeof text !== "string" || text.length === 0 || text.length > MaxURL) {
    return null;
  }
  if (!text.toLowerCase().startsWith("https://")) {
    return null;
  }
  for (const ch of text) {
    const cp = ch.codePointAt(0) ?? 0;
    if (cp <= 0x20 || cp === 0x7f || cp >= 0x80 || ch === "\\") {
      return null;
    }
  }
  let u: URL;
  try {
    u = new URL(text);
  } catch {
    return null;
  }
  if (u.protocol !== "https:" || u.hostname === "" || u.username !== "" || u.password !== "") {
    return null;
  }
  return text;
}

/**
 * cleanPaste removes the control characters of a text for the terminal, but
 * keeps the tabs and the line ends. A program that knows a paste from the
 * keys of the user ends the paste at an escape sequence: with no check, a
 * text from a web page could end it early, and the rest would count as
 * keys.
 */
export function cleanPaste(text: string): string {
  // eslint-disable-next-line no-control-regex
  return text.replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f]/g, "");
}

/** The size of the text of the terminals in pixels. */
export const FontSizes = { min: 9, max: 28, normal: 13 } as const;

/** FontKey is the key of the size in the local storage. */
export const FontKey = "sandpit.terminalFont";

/** storedFontSize returns the size of the last choice of the user. */
export function storedFontSize(): number {
  let n = NaN;
  try {
    n = Number(localStorage.getItem(FontKey) ?? NaN);
  } catch {
    // The page works with no storage.
  }
  return Number.isInteger(n) && n >= FontSizes.min && n <= FontSizes.max ? n : FontSizes.normal;
}

/** keepFontSize keeps the size for the next terminal and the next start, and returns it in its limits. */
export function keepFontSize(n: number): number {
  const size = Math.min(FontSizes.max, Math.max(FontSizes.min, n));
  try {
    localStorage.setItem(FontKey, String(size));
  } catch {
    // The size then holds until the terminal closes.
  }
  return size;
}

/** TerminalAction is what a key press in a terminal does in the app, and not in the sandbox. */
export type TerminalAction = "copy" | "find" | "larger" | "smaller" | "normal" | "leave";

/**
 * terminalAction returns the action of a key press, or null for a key of
 * the sandbox. A command in the terminal needs Ctrl with a letter, so the
 * app takes Ctrl+Shift, or Cmd on macOS. The size has the usual keys of a
 * terminal: Ctrl with +, - and 0.
 */
export function terminalAction(e: KeyboardEvent, mac: boolean): TerminalAction | null {
  const mod = mac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey;
  if (!mod || e.altKey) {
    return null;
  }
  switch (e.key) {
    case "+":
    case "=":
      return "larger";
    case "-":
      return "smaller";
    case "0":
      return e.shiftKey ? null : "normal";
  }
  const key = /^[a-z]$/i.test(e.key) ? e.key.toLowerCase() : (/^Key([A-Z])$/.exec(e.code)?.[1].toLowerCase() ?? "");
  if (key === "m" && e.shiftKey) {
    return "leave";
  }
  if (mac ? e.shiftKey : !e.shiftKey) {
    return null;
  }
  return key === "c" ? "copy" : key === "f" ? "find" : null;
}

/** cleanTitle cleans the title that a command sets for the terminal. */
export function cleanTitle(title: unknown): string {
  return cleanText(title, 120);
}

/** SocketLike is the part of a WebSocket that the client uses. */
export interface SocketLike {
  readonly readyState: number;
  binaryType: string;
  send(data: string | ArrayBufferLike | ArrayBufferView): void;
  close(code?: number, reason?: string): void;
  onopen: ((ev: Event) => void) | null;
  onmessage: ((ev: MessageEvent) => void) | null;
  onclose: ((ev: CloseEvent) => void) | null;
  onerror: ((ev: Event) => void) | null;
}

/** SessionState is the state of an attach session. */
export type SessionState = "idle" | "connecting" | "open" | "exited" | "failed" | "closed";

/** StateDetail tells more about a state: the exit code or the error text. */
export interface StateDetail {
  code?: number | null;
  message?: string;
}

export interface AttachOptions {
  /** execID is the exec ID that TerminalService.Open returned. */
  execID: string;
  /** cols and rows are the size of the terminal. */
  cols: number;
  rows: number;
  /** onOutput gets each output chunk of the command. */
  onOutput: (data: Uint8Array) => void;
  /** onState gets each change of the state. */
  onState?: (state: SessionState, detail: StateDetail) => void;
  /** open opens the stream. The default opens the Wails stream. */
  open?: (name: string) => SocketLike;
}

function openStream(name: string): SocketLike {
  return Stream(name) as unknown as SocketLike;
}

/**
 * AttachSession connects a terminal to a command session. Input before
 * the stream opens waits in a queue of at most MaxQueue bytes. The
 * session never opens a stream other than StreamName.
 */
export class AttachSession {
  private sock: SocketLike | null = null;
  private st: SessionState = "idle";
  private queue: Uint8Array[] = [];
  private queued = 0;
  private cols: number;
  private rows: number;
  private sentSize = "";

  constructor(private readonly opts: AttachOptions) {
    this.cols = clampSize(opts.cols, 80);
    this.rows = clampSize(opts.rows, 24);
  }

  /** state returns the state of the session. */
  get state(): SessionState {
    return this.st;
  }

  private setState(st: SessionState, detail: StateDetail = {}): void {
    this.st = st;
    this.opts.onState?.(st, detail);
  }

  /** start opens the stream. A second call does nothing. */
  start(): void {
    if (this.st !== "idle") {
      return;
    }
    this.setState("connecting");
    let sock: SocketLike;
    try {
      sock = (this.opts.open ?? openStream)(StreamName);
    } catch {
      this.setState("failed", { message: "The app could not open the terminal stream." });
      return;
    }
    this.sock = sock;
    sock.binaryType = "arraybuffer";
    sock.onopen = () => {
      if (this.st !== "connecting") {
        return;
      }
      sock.send(encodeOpen(this.opts.execID, this.cols, this.rows));
      this.sentSize = `${this.cols}x${this.rows}`;
      this.setState("open");
      for (const f of this.queue) {
        sock.send(f);
      }
      this.queue = [];
      this.queued = 0;
    };
    sock.onmessage = (ev) => this.receive(ev.data);
    sock.onclose = () => {
      this.sock = null;
      if (this.st === "connecting" || this.st === "open") {
        this.setState("closed");
      }
    };
    sock.onerror = () => {
      // A close event follows. A Wails stream also sends an error event
      // for a message that it cannot read, and stays open.
    };
  }

  private receive(data: unknown): void {
    if (this.st !== "open") {
      return;
    }
    const f = decodeFrame(data);
    if (!f) {
      return;
    }
    switch (f.type) {
      case "output":
        this.opts.onOutput(f.data);
        return;
      case "exit":
        this.setState("exited", { code: f.code });
        this.shut();
        return;
      case "error":
        this.setState("failed", { message: f.message });
        this.shut();
        return;
    }
  }

  private send(f: Uint8Array): void {
    if (this.st === "open" && this.sock) {
      this.sock.send(f);
      return;
    }
    if (this.st === "connecting" && this.queued + f.length <= MaxQueue) {
      this.queue.push(f);
      this.queued += f.length;
    }
  }

  /** write sends input to the command. A string is sent as UTF-8. */
  write(data: string | Uint8Array): void {
    for (const f of encodeStdin(data)) {
      this.send(f);
    }
  }

  /** resize tells the command the new size of the terminal. */
  resize(cols: number, rows: number): void {
    this.cols = clampSize(cols, this.cols);
    this.rows = clampSize(rows, this.rows);
    const key = `${this.cols}x${this.rows}`;
    if (this.st !== "open" || !this.sock || key === this.sentSize) {
      return;
    }
    this.sentSize = key;
    this.sock.send(encodeResize(this.cols, this.rows));
  }

  /** signal sends a signal to the command. */
  signal(sig: Signal): void {
    if (this.st === "open" && this.sock) {
      this.sock.send(encodeSignal(sig));
    }
  }

  private shut(): void {
    const s = this.sock;
    this.sock = null;
    if (s) {
      s.onmessage = null;
      try {
        s.close(1000);
      } catch {
        // The stream is closed.
      }
    }
  }

  /**
   * close closes the stream. The command keeps running in the sandbox,
   * as after a detach in the CLI.
   */
  close(): void {
    this.queue = [];
    this.queued = 0;
    if (this.st === "connecting" || this.st === "open" || this.st === "idle") {
      this.setState("closed");
    }
    this.shut();
  }
}
