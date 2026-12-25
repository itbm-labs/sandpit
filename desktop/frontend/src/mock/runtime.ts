// A mock of the Wails runtime (@wailsio/runtime). "vite --mode mock" and
// Vitest use it in place of the real runtime (see vite.config.ts), so that
// the front end runs in a plain browser with the demo data of index.ts. It
// has the parts of the runtime that the bindings and the app use: Call,
// CancellablePromise, Create, Events and Stream. It is never part of the
// build of the app.

import { CancelError, CancellablePromise } from "@wailsio/runtime/cancellable";

export { CancelError, CancellablePromise };

/** Handler is the mock of one bound method. */
export type Handler = (...args: never[]) => unknown;

interface Method {
  name: string;
  fn: (...args: unknown[]) => unknown;
}

const methods = new Map<number, Method>();

/**
 * fnv32a returns the FNV-1a hash of the UTF-8 bytes of a text. The binding
 * generator uses it to make the ID of a method from its full name, for
 * example "github.com/itbm-labs/sandpit/desktop/internal/services.SandboxService.List".
 */
export function fnv32a(s: string): number {
  let h = 0x811c9dc5;
  for (const b of new TextEncoder().encode(s)) {
    h ^= b;
    h = Math.imul(h, 0x01000193) >>> 0;
  }
  return h >>> 0;
}

/**
 * registerMethod adds or replaces the mock of a bound method. It returns a
 * function that puts the mock before it back.
 */
export function registerMethod(name: string, fn: Handler): () => void {
  const id = fnv32a(name);
  const before = methods.get(id);
  methods.set(id, { name, fn: fn as (...args: unknown[]) => unknown });
  return () => {
    if (before) {
      methods.set(id, before);
    }
  };
}

/** registeredMethods returns the IDs and names of the mocked methods. */
export function registeredMethods(): Array<{ id: number; name: string }> {
  return Array.from(methods.entries()).map(([id, m]) => ({ id, name: m.name }));
}

/** RuntimeError is the error of a bound method that returned an error. */
export class RuntimeError extends Error {
  constructor(message: string, options?: ErrorOptions) {
    super(message, options);
    this.name = "RuntimeError";
  }
}

/** MockError makes a mocked method fail with {code, message, hint}. */
export class MockError extends Error {
  constructor(
    readonly code: string,
    message: string,
    readonly hint = "",
  ) {
    super(message);
    this.name = "MockError";
  }
}

let latency = 0;

/** setLatency sets the delay of each mocked call in milliseconds. */
export function setLatency(ms: number): void {
  latency = Math.max(0, ms);
}

// The calls go through JSON, as the real calls do. So a screen never holds
// a reference to the state of the mock, and undefined fields go away.
function viaJSON(v: unknown): unknown {
  return v === undefined ? null : JSON.parse(JSON.stringify(v));
}

function invoke(id: number | undefined, name: string | undefined, args: unknown[]): CancellablePromise<unknown> {
  const m = id !== undefined ? methods.get(id) : name !== undefined ? methods.get(fnv32a(name)) : undefined;
  return new CancellablePromise<unknown>((resolve, reject) => {
    if (!m) {
      reject(new ReferenceError(`unknown bound method ${id ?? name}`));
      return;
    }
    const run = () => {
      Promise.resolve()
        .then(() => m.fn(...(viaJSON(args) as unknown[])))
        .then(
          (v) => resolve(viaJSON(v)),
          (err: unknown) => {
            if (err instanceof MockError) {
              // The real runtime puts the object of services.MarshalError
              // into "cause", and the raw Go error text into the message.
              reject(
                new RuntimeError(`raw Go error: ${err.message}`, {
                  cause: { code: err.code, message: err.message, hint: err.hint },
                }),
              );
            } else {
              reject(err);
            }
          },
        );
    };
    if (latency > 0) {
      setTimeout(run, latency);
    } else {
      run();
    }
  });
}

type CallOptions = { methodID: number; methodName?: never; args: unknown[] } | { methodID?: never; methodName: string; args: unknown[] };

/** Call is the mock of the Call module. */
export const Call = {
  Call(options: CallOptions): CancellablePromise<unknown> {
    return invoke(options.methodID, options.methodName, options.args);
  },
  ByID(methodID: number, ...args: unknown[]): CancellablePromise<unknown> {
    return invoke(methodID, undefined, args);
  },
  ByName(methodName: string, ...args: unknown[]): CancellablePromise<unknown> {
    return invoke(undefined, methodName, args);
  },
  RuntimeError,
};

/** Create is a copy of the Create module, which the bindings use. */
export const Create = {
  Any<T = unknown>(source: T): T {
    return source;
  },
  ByteSlice(source: unknown): unknown {
    return source == null ? "" : source;
  },
  Array(element: (source: unknown) => unknown) {
    return (source: unknown[] | null) => (source === null ? [] : source.map(element));
  },
  Map(_key: unknown, value: (source: unknown) => unknown) {
    return (source: Record<string, unknown> | null) => {
      if (source === null) {
        return {};
      }
      for (const k of Object.keys(source)) {
        source[k] = value(source[k]);
      }
      return source;
    };
  },
  Nullable(element: (source: unknown) => unknown) {
    return (source: unknown) => (source === null ? null : element(source));
  },
  Struct(createField: Record<string, (source: unknown) => unknown>) {
    return (source: Record<string, unknown>) => {
      for (const name of Object.keys(createField)) {
        if (name in source) {
          source[name] = createField[name](source[name]);
        }
      }
      return source;
    };
  },
  DateFromTime(source: unknown): Date {
    return new Date(source as string);
  },
  Events: {} as Record<string, (source: unknown) => unknown>,
};

/** WailsEvent is an event of the Events module. */
export class WailsEvent {
  sender?: string;
  constructor(
    readonly name: string,
    readonly data: unknown = null,
  ) {}
}

interface Listener {
  cb: (ev: WailsEvent) => void;
  left: number;
}

const listeners = new Map<string, Listener[]>();

function addListener(name: string, cb: (ev: WailsEvent) => void, max: number): () => void {
  const l: Listener = { cb, left: max };
  listeners.set(name, [...(listeners.get(name) ?? []), l]);
  return () => {
    const rest = (listeners.get(name) ?? []).filter((x) => x !== l);
    if (rest.length === 0) {
      listeners.delete(name);
    } else {
      listeners.set(name, rest);
    }
  };
}

/**
 * emit sends an event to the listeners of the page, as the Go side does
 * with app.Event.Emit. Mocked methods and tests use it.
 */
export function emit(name: string, data: unknown = null): void {
  const ev = new WailsEvent(name, name in Create.Events ? Create.Events[name](viaJSON(data)) : viaJSON(data));
  for (const l of [...(listeners.get(name) ?? [])]) {
    if (l.left === 0) {
      continue;
    }
    if (l.left > 0) {
      l.left--;
    }
    try {
      l.cb(ev);
    } catch (err) {
      console.error("an event listener failed", err);
    }
  }
  const rest = (listeners.get(name) ?? []).filter((l) => l.left !== 0);
  if (rest.length === 0) {
    listeners.delete(name);
  } else {
    listeners.set(name, rest);
  }
}

/** listenerCount returns the number of listeners of an event. Tests use it. */
export function listenerCount(name: string): number {
  return listeners.get(name)?.length ?? 0;
}

/** Events is the mock of the Events module. */
export const Events = {
  WailsEvent,
  Types: {},
  On(name: string, cb: (ev: WailsEvent) => void): () => void {
    return addListener(name, cb, -1);
  },
  Once(name: string, cb: (ev: WailsEvent) => void): () => void {
    return addListener(name, cb, 1);
  },
  OnMultiple(name: string, cb: (ev: WailsEvent) => void, max: number): () => void {
    return addListener(name, cb, max);
  },
  Off(...names: string[]): void {
    for (const n of names) {
      listeners.delete(n);
    }
  },
  OffAll(): void {
    listeners.clear();
  },
  Emit(name: string, data?: unknown): Promise<boolean> {
    emit(name, data);
    return Promise.resolve(false);
  },
};

/**
 * StreamPeer is the Go side of a mock stream: it gets the messages of the
 * page and sends messages to it.
 */
export interface StreamPeer {
  send(data: string | Uint8Array): void;
  close(code?: number, reason?: string): void;
  onmessage: ((data: Uint8Array) => void) | null;
  onclose: (() => void) | null;
}

type StreamHandler = (peer: StreamPeer) => void;

const streams = new Map<string, StreamHandler>();

/** registerStream adds the Go side of a mock stream. */
export function registerStream(name: string, handler: StreamHandler): void {
  streams.set(name, handler);
}

function toBytes(data: string | ArrayBufferLike | ArrayBufferView | Blob): Uint8Array {
  if (typeof data === "string") {
    return new TextEncoder().encode(data);
  }
  if (ArrayBuffer.isView(data)) {
    return new Uint8Array(data.buffer.slice(data.byteOffset, data.byteOffset + data.byteLength));
  }
  if (data instanceof ArrayBuffer) {
    return new Uint8Array(data.slice(0));
  }
  throw new TypeError("the mock stream does not take this type of data");
}

/** MockSocket is the page side of a mock stream, like a WebSocket. */
export class MockSocket extends EventTarget {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSING = 2;
  static readonly CLOSED = 3;
  readonly CONNECTING = 0;
  readonly OPEN = 1;
  readonly CLOSING = 2;
  readonly CLOSED = 3;
  readonly protocol = "";
  readonly extensions = "";
  readonly url: string;
  readonly bufferedAmount = 0;
  binaryType: "arraybuffer" | "blob" = "arraybuffer";
  readyState = MockSocket.CONNECTING;
  onopen: ((ev: Event) => void) | null = null;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  onclose: ((ev: CloseEvent) => void) | null = null;
  onerror: ((ev: Event) => void) | null = null;
  private peer: StreamPeer | null = null;

  constructor(readonly name: string) {
    super();
    this.url = "mock://stream/" + encodeURIComponent(name);
    const handler = streams.get(name);
    setTimeout(() => {
      if (this.readyState !== MockSocket.CONNECTING) {
        return;
      }
      if (!handler) {
        this.fire("error", new Event("error"));
        this.finish(1011, "unknown stream");
        return;
      }
      const send = (data: string | Uint8Array) => {
        if (this.readyState !== MockSocket.OPEN) {
          return;
        }
        const payload = typeof data === "string" ? data : data.slice().buffer;
        setTimeout(() => this.fire("message", new MessageEvent("message", { data: payload })), 0);
      };
      const close = (code = 1000, reason = "") => {
        setTimeout(() => this.finish(code, reason), 0);
      };
      const peer: StreamPeer = { onmessage: null, onclose: null, send, close };
      this.peer = peer;
      this.readyState = MockSocket.OPEN;
      this.fire("open", new Event("open"));
      handler(peer);
    }, 0);
  }

  send(data: string | ArrayBufferLike | ArrayBufferView | Blob): void {
    if (this.readyState === MockSocket.CONNECTING) {
      throw new DOMException("Still in CONNECTING state.", "InvalidStateError");
    }
    if (this.readyState !== MockSocket.OPEN) {
      return;
    }
    const bytes = toBytes(data);
    const peer = this.peer;
    setTimeout(() => peer?.onmessage?.(bytes), 0);
  }

  close(code = 1000, reason = ""): void {
    if (this.readyState === MockSocket.CLOSED || this.readyState === MockSocket.CLOSING) {
      return;
    }
    this.readyState = MockSocket.CLOSING;
    setTimeout(() => this.finish(code, reason), 0);
  }

  private finish(code: number, reason: string): void {
    if (this.readyState === MockSocket.CLOSED) {
      return;
    }
    this.readyState = MockSocket.CLOSED;
    this.peer?.onclose?.();
    this.fire("close", new CloseEvent("close", { code, reason, wasClean: code === 1000 }));
  }

  private fire(type: "open" | "message" | "close" | "error", ev: Event): void {
    const prop = (this as unknown as Record<string, unknown>)["on" + type];
    if (typeof prop === "function") {
      (prop as (e: Event) => void).call(this, ev);
    }
    this.dispatchEvent(ev);
  }
}

/** Stream opens a mock stream. */
export function Stream(name: string): MockSocket {
  return new MockSocket(name);
}

/** Window is a small mock of the Window module. */
export const Window = {
  Show: () => Promise.resolve(),
  Hide: () => Promise.resolve(),
  Close: () => Promise.resolve(),
  Focus: () => Promise.resolve(),
  SetTitle: (_title: string) => Promise.resolve(),
  Name: () => Promise.resolve("main"),
};

/** Application is a small mock of the Application module. */
export const Application = {
  Quit: () => Promise.resolve(),
  Hide: () => Promise.resolve(),
  Show: () => Promise.resolve(),
};

/** System is a small mock of the System module. */
export const System = {
  IsDarkMode: () => Promise.resolve(window.matchMedia?.("(prefers-color-scheme: dark)").matches ?? false),
  IsLinux: () => true,
  IsMac: () => false,
  IsWindows: () => false,
};
