// The display stream client: the frame codec, the keys that type a text,
// and DisplayChannel against a fake socket and against the mock stream.

import { describe, expect, it, vi } from "vitest";
import { mockState } from "../mock/index.ts";
import {
  decodeDisplayFrame,
  DisplayChannel,
  DisplayFrame,
  DisplaySizes,
  encodeInput,
  encodeOpen,
  keysymFor,
  keysymsFor,
  MaxInput,
  MaxOutputFrame,
  parseSize,
  ReadyState,
  sizeText,
  StreamName,
  textLength,
} from "./display.ts";
import { DisplayService } from "./services.ts";
import type { SocketLike } from "./terminal.ts";

const enc = new TextEncoder();
const dec = new TextDecoder();

function frame(type: number, payload: string | Uint8Array = new Uint8Array(0)): ArrayBuffer {
  const body = typeof payload === "string" ? enc.encode(payload) : payload;
  const out = new Uint8Array(body.length + 1);
  out[0] = type;
  out.set(body, 1);
  return out.buffer;
}

/** FakeSocket is a stream that the test drives. */
class FakeSocket implements SocketLike {
  readyState = 0;
  binaryType = "blob";
  sent: Array<string | Uint8Array> = [];
  closed: number | undefined;
  onopen: ((ev: Event) => void) | null = null;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  onclose: ((ev: CloseEvent) => void) | null = null;
  onerror: ((ev: Event) => void) | null = null;

  constructor(readonly name: string) {}

  send(data: string | ArrayBufferLike | ArrayBufferView): void {
    if (this.readyState !== 1) {
      throw new Error("not open");
    }
    // A Wails stream copies binary data at once, as this does.
    this.sent.push(typeof data === "string" ? data : new Uint8Array(ArrayBuffer.isView(data) ? data.buffer.slice(data.byteOffset, data.byteOffset + data.byteLength) : (data as ArrayBuffer)));
  }
  close(code?: number): void {
    this.closed = code;
    this.readyState = 3;
  }
  open(): void {
    this.readyState = 1;
    this.onopen?.(new Event("open"));
  }
  message(data: unknown): void {
    this.onmessage?.(new MessageEvent("message", { data }));
  }
  end(): void {
    this.readyState = 3;
    this.onclose?.(new CloseEvent("close"));
  }
}

function channel() {
  const sockets: FakeSocket[] = [];
  const failures: string[] = [];
  const ch = new DisplayChannel({
    sessionID: "display-1",
    onFail: (m) => failures.push(m),
    open: (name) => {
      const s = new FakeSocket(name);
      sockets.push(s);
      return s;
    },
  });
  const events: string[] = [];
  const data: Uint8Array[] = [];
  const closes: Array<{ code: number; wasClean: boolean }> = [];
  ch.onopen = () => events.push("open");
  ch.onmessage = (e) => {
    events.push("message");
    data.push(new Uint8Array(e.data));
  };
  ch.onclose = (e) => {
    events.push("close");
    closes.push({ code: e.code, wasClean: e.wasClean });
  };
  ch.onerror = () => events.push("error");
  return { ch, sockets, failures, events, data, closes };
}

const tick = () => new Promise((r) => setTimeout(r, 0));

describe("frame codec", () => {
  it("encodes the first message", () => {
    expect(JSON.parse(encodeOpen("display-1"))).toEqual({ session_id: "display-1" });
  });

  it("copies the input and cuts it into frames of 64 KiB", () => {
    const b = new Uint8Array(MaxInput * 2 + 3).fill(7);
    const frames = encodeInput(b);
    expect(frames.map((f) => f.length)).toEqual([MaxInput + 1, MaxInput + 1, 4]);
    expect(frames.every((f) => f[0] === DisplayFrame.input)).toBe(true);
    b.fill(9);
    expect(frames[0][1]).toBe(7);
    expect(encodeInput(new Uint8Array(0))).toEqual([]);
  });

  it("decodes the frames of the app", () => {
    expect(decodeDisplayFrame(frame(DisplayFrame.ready))).toEqual({ type: "ready" });
    const out = decodeDisplayFrame(frame(DisplayFrame.output, Uint8Array.of(1, 2, 3)));
    expect(out?.type).toBe("output");
    expect(out?.type === "output" ? Array.from(out.data) : []).toEqual([1, 2, 3]);
    expect(decodeDisplayFrame(new Uint8Array(frame(DisplayFrame.error, "the VNC server ended")))).toEqual({ type: "error", message: "the VNC server ended" });
  });

  it("refuses frames that are not valid", () => {
    expect(decodeDisplayFrame(new ArrayBuffer(0))).toBeNull();
    expect(decodeDisplayFrame(frame(DisplayFrame.ready, "x"))).toBeNull();
    expect(decodeDisplayFrame(frame(DisplayFrame.output))).toBeNull();
    expect(decodeDisplayFrame(frame(DisplayFrame.output, new Uint8Array(MaxOutputFrame + 1)))).toBeNull();
    expect(decodeDisplayFrame(frame(DisplayFrame.input, "x"))).toBeNull();
    expect(decodeDisplayFrame(frame(77, "x"))).toBeNull();
    expect(decodeDisplayFrame(42)).toBeNull();
    expect(decodeDisplayFrame(null)).toBeNull();
  });

  it("cleans the error text", () => {
    const f = decodeDisplayFrame(frame(DisplayFrame.error, "bad\u001b[31m \u202ered\u202c " + "x".repeat(5000)));
    expect(f?.type).toBe("error");
    const message = f?.type === "error" ? f.message : "";
    // eslint-disable-next-line no-control-regex
    expect(message).not.toMatch(/[\u0000-\u001f\u202e]/);
    expect(message.length).toBeLessThan(2100);
    expect(decodeDisplayFrame(frame(DisplayFrame.error))).toEqual({ type: "error", message: "The display stream failed." });
  });
});

describe("sizes", () => {
  it("reads a size in the limits of the daemon", () => {
    expect(parseSize("1280x800")).toEqual({ width: 1280, height: 800 });
    expect(parseSize(" 3840x2160 ")).toEqual({ width: 3840, height: 2160 });
    expect(parseSize("640x480")).toEqual({ width: 640, height: 480 });
    for (const bad of ["", "1280", "1280x", "x800", "639x480", "640x479", "3841x2160", "3840x2161", "1280X800", "-1280x800", "1280x800x1"]) {
      expect(parseSize(bad), bad).toBeNull();
    }
    for (const s of DisplaySizes) {
      expect(parseSize(`${s.width}x${s.height}`)).toEqual({ width: s.width, height: s.height });
    }
  });

  it("writes a size", () => {
    expect(sizeText(1280, 800)).toBe("1280 × 800");
    expect(sizeText(0, 800)).toBe("");
    expect(sizeText(1280.5, 800)).toBe("");
    expect(sizeText("1280", 800)).toBe("");
    expect(sizeText(undefined, undefined)).toBe("");
  });
});

describe("keys that type a text", () => {
  it("gives the keysym of each character", () => {
    expect(keysymFor("a")).toBe(0x61);
    expect(keysymFor("~")).toBe(0x7e);
    expect(keysymFor(" ")).toBe(0x20);
    expect(keysymFor("é")).toBe(0xe9);
    expect(keysymFor("\u00a0")).toBe(0xa0);
    expect(keysymFor("€")).toBe(0x010020ac);
    expect(keysymFor("😀")).toBe(0x0101f600);
    expect(keysymFor("\n")).toBe(0xff0d);
    expect(keysymFor("\t")).toBe(0xff09);
  });

  it("does not type control characters", () => {
    for (const ch of ["\u0000", "\u001b", "\u007f", "\u0085", "\u009f", "ab", ""]) {
      expect(keysymFor(ch), JSON.stringify(ch)).toBeNull();
    }
  });

  it("types a text, and makes CR LF one Return", () => {
    expect(keysymsFor("hi\r\nyou\r!")).toEqual({ keysyms: [0x68, 0x69, 0xff0d, 0x79, 0x6f, 0x75, 0xff0d, 0x21], skipped: 0 });
    expect(keysymsFor("a\u001b[31mb")).toEqual({ keysyms: [0x61, 0x5b, 0x33, 0x31, 0x6d, 0x62], skipped: 1 });
    expect(keysymsFor("")).toEqual({ keysyms: [], skipped: 0 });
  });

  it("counts characters, not UTF-16 units", () => {
    expect(textLength("😀é")).toBe(2);
    expect(textLength("")).toBe(0);
  });
});

describe("DisplayChannel", () => {
  it("has the properties that noVNC needs of a raw channel", () => {
    // noVNC (core/websock.js) checks these names on the object and on its
    // prototype before it uses the object as a channel.
    const ch = new DisplayChannel({ sessionID: "display-1", open: (n) => new FakeSocket(n) });
    const names = new Set([...Object.keys(ch), ...Object.getOwnPropertyNames(Object.getPrototypeOf(ch))]);
    for (const p of ["send", "close", "binaryType", "onerror", "onmessage", "onopen", "protocol", "readyState"]) {
      expect(names.has(p), p).toBe(true);
    }
    expect(ch.readyState).toBe(ReadyState.connecting);
    expect(ch.binaryType).toBe("arraybuffer");
    expect(ch.protocol).toBe("");
  });

  it("opens the display stream, sends the session ID, and is open after the ready frame", () => {
    const { ch, sockets, events } = channel();
    ch.start();
    ch.start();
    expect(sockets.length).toBe(1);
    const s = sockets[0];
    expect(s.name).toBe(StreamName);
    expect(s.binaryType).toBe("arraybuffer");
    s.open();
    expect(s.sent).toEqual([encodeOpen("display-1")]);
    expect(ch.readyState).toBe(ReadyState.connecting);
    // noVNC sends nothing before the channel is open.
    ch.send(Uint8Array.of(1));
    expect(s.sent.length).toBe(1);
    s.message(frame(DisplayFrame.ready));
    expect(ch.readyState).toBe(ReadyState.open);
    expect(events).toEqual(["open"]);
  });

  it("gives noVNC a copy of each output frame as an ArrayBuffer", () => {
    const { ch, sockets, data } = channel();
    let got: unknown = null;
    ch.onmessage = (e) => {
      got = e.data;
      data.push(new Uint8Array(e.data));
    };
    ch.start();
    const s = sockets[0];
    s.open();
    s.message(frame(DisplayFrame.ready));
    const buf = new Uint8Array(frame(DisplayFrame.output, "RFB 003.008\n"));
    s.message(buf.buffer);
    expect(got).toBeInstanceOf(ArrayBuffer);
    expect((got as ArrayBuffer).byteLength).toBe(12);
    buf.fill(0);
    expect(dec.decode(data[0])).toBe("RFB 003.008\n");
  });

  it("copies the bytes of noVNC into input frames", () => {
    const { ch, sockets } = channel();
    ch.start();
    const s = sockets[0];
    s.open();
    s.message(frame(DisplayFrame.ready));
    // noVNC sends views of a buffer that it uses again.
    const reused = new Uint8Array(MaxInput + 10);
    reused.fill(5);
    ch.send(reused.subarray(0, MaxInput + 2));
    reused.fill(6);
    expect(s.sent.length).toBe(3);
    const a = s.sent[1] as Uint8Array;
    const b = s.sent[2] as Uint8Array;
    expect(a.length).toBe(MaxInput + 1);
    expect(a[0]).toBe(DisplayFrame.input);
    expect(a[1]).toBe(5);
    expect(Array.from(b)).toEqual([DisplayFrame.input, 5, 5]);
    ch.send(new ArrayBuffer(0));
    expect(s.sent.length).toBe(3);
  });

  it("fails on an error frame, and closes later", async () => {
    const { ch, sockets, failures, events, closes } = channel();
    ch.start();
    const s = sockets[0];
    s.open();
    s.message(frame(DisplayFrame.ready));
    s.message(frame(DisplayFrame.error, "The display connection failed: EOF"));
    expect(failures).toEqual(["The display connection failed: EOF"]);
    expect(ch.failure).toBe("The display connection failed: EOF");
    expect(ch.readyState).toBe(ReadyState.closing);
    expect(s.closed).toBe(1000);
    // noVNC needs the close event after close returns, as for a WebSocket.
    expect(events).toEqual(["open"]);
    await tick();
    expect(ch.readyState).toBe(ReadyState.closed);
    expect(closes).toEqual([{ code: 1006, wasClean: false }]);
    // The channel takes no more frames and sends nothing.
    s.readyState = 1;
    s.message(frame(DisplayFrame.output, "x"));
    ch.send(Uint8Array.of(1));
    expect(events).toEqual(["open", "close"]);
    expect(s.sent.length).toBe(1);
  });

  it("fails on frames that are not valid or come in the wrong order", async () => {
    for (const bad of [frame(DisplayFrame.output, "x"), frame(5, "x"), frame(DisplayFrame.ready, "x"), "text"]) {
      const { ch, sockets, failures, closes } = channel();
      ch.start();
      sockets[0].open();
      sockets[0].message(bad);
      expect(failures).toEqual(["The app sent a display frame that is not valid."]);
      await tick();
      expect(closes).toEqual([{ code: 1006, wasClean: false }]);
    }
    const { ch, sockets, failures } = channel();
    ch.start();
    sockets[0].open();
    sockets[0].message(frame(DisplayFrame.ready));
    sockets[0].message(frame(DisplayFrame.ready));
    expect(failures).toEqual(["The app sent a display frame that is not valid."]);
    expect(ch.readyState).toBe(ReadyState.closing);
  });

  it("closes cleanly when noVNC closes it", async () => {
    const { ch, sockets, closes, failures } = channel();
    ch.start();
    const s = sockets[0];
    s.open();
    s.message(frame(DisplayFrame.ready));
    ch.close();
    ch.close();
    expect(s.closed).toBe(1000);
    expect(closes).toEqual([]);
    await tick();
    expect(closes).toEqual([{ code: 1000, wasClean: true }]);
    expect(failures).toEqual([]);
    expect(ch.failure).toBe("");
  });

  it("reports the end of the stream", () => {
    const { ch, sockets, closes } = channel();
    ch.start();
    const s = sockets[0];
    s.open();
    s.message(frame(DisplayFrame.ready));
    s.end();
    expect(ch.readyState).toBe(ReadyState.closed);
    expect(closes).toEqual([{ code: 1000, wasClean: true }]);
  });

  it("fails when the stream cannot open", async () => {
    const failures: string[] = [];
    const closes: number[] = [];
    const ch = new DisplayChannel({
      sessionID: "display-1",
      onFail: (m) => failures.push(m),
      open: () => {
        throw new Error("no stream");
      },
    });
    ch.onclose = (e) => closes.push(e.code);
    ch.start();
    expect(failures).toEqual(["The app could not open the display stream."]);
    await tick();
    expect(closes).toEqual([1006]);
  });

  it("carries an RFB handshake against the mock stream", async () => {
    mockState().displayInput.keys.length = 0;
    const info = await DisplayService.Open("sb-7f3a9c");
    expect(info?.stream).toBe(StreamName);
    const ch = new DisplayChannel({ sessionID: info!.session_id });
    const got: Uint8Array[] = [];
    const opened = new Promise<void>((r) => (ch.onopen = () => r()));
    ch.onmessage = (e) => got.push(new Uint8Array(e.data));
    ch.start();
    await opened;
    const until = async (n: number) => {
      await vi.waitFor(() => expect(got.reduce((a, b) => a + b.length, 0)).toBeGreaterThanOrEqual(n));
      const all = new Uint8Array(got.reduce((a, b) => a + b.length, 0));
      let off = 0;
      for (const b of got) {
        all.set(b, off);
        off += b.length;
      }
      return all;
    };
    expect(dec.decode(await until(12))).toBe("RFB 003.008\n");
    ch.send(enc.encode("RFB 003.008\n"));
    expect(Array.from((await until(14)).subarray(12, 14))).toEqual([1, 1]);
    ch.send(Uint8Array.of(1));
    await until(18);
    ch.send(Uint8Array.of(1));
    const init = await until(18 + 24);
    const v = new DataView(init.buffer, 18);
    expect([v.getUint16(0), v.getUint16(2)]).toEqual([1280, 800]);
    // A key press and its release.
    ch.send(Uint8Array.of(4, 1, 0, 0, 0, 0, 0, 0x61, 4, 0, 0, 0, 0, 0, 0, 0x61));
    await vi.waitFor(() => expect(mockState().displayInput.keys).toEqual([{ keysym: 0x61, down: true }, { keysym: 0x61, down: false }]));
    expect(mockState().displays[info!.session_id]).toEqual({ sandbox: "sb-7f3a9c", claimed: true });
    ch.close();
    await vi.waitFor(() => expect(mockState().displays[info!.session_id]).toBeUndefined());
  });

  it("fails against the mock stream for a session that is not known", async () => {
    const ch = new DisplayChannel({ sessionID: "display-none" });
    const closed = new Promise<{ code: number }>((r) => (ch.onclose = (e) => r(e)));
    ch.start();
    expect((await closed).code).toBe(1006);
    expect(ch.failure).toBe("The display session is not known. Connect to the display again.");
  });
});
