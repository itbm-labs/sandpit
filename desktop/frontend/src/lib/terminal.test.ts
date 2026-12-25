// The attach stream client: the frame codec, the link check, and a
// session against a fake socket and against the mock stream.

import { describe, expect, it } from "vitest";
import { TerminalService } from "./services.ts";
import {
  AttachSession,
  binaryToBytes,
  clampSize,
  cleanPaste,
  cleanTitle,
  decodeFrame,
  encodeOpen,
  encodeResize,
  encodeSignal,
  encodeStdin,
  FontSizes,
  Frame,
  httpsLink,
  keepFontSize,
  MaxOutputFrame,
  MaxQueue,
  MaxStdin,
  parseExit,
  type SessionState,
  type SocketLike,
  storedFontSize,
  StreamName,
  terminalAction,
} from "./terminal.ts";

const enc = new TextEncoder();
const dec = new TextDecoder();

function serverFrame(type: number, payload: string | Uint8Array): ArrayBuffer {
  const body = typeof payload === "string" ? enc.encode(payload) : payload;
  const out = new Uint8Array(body.length + 1);
  out[0] = type;
  out.set(body, 1);
  return out.buffer;
}

/** FakeSocket is a socket that the test drives. */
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
    this.sent.push(typeof data === "string" ? data : new Uint8Array(data as ArrayBuffer));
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

function session(extra: { cols?: number; rows?: number } = {}) {
  const sockets: FakeSocket[] = [];
  const output: string[] = [];
  const states: Array<[SessionState, unknown]> = [];
  const s = new AttachSession({
    execID: "exec-1",
    cols: extra.cols ?? 100,
    rows: extra.rows ?? 30,
    onOutput: (d) => output.push(dec.decode(d)),
    onState: (st, detail) => states.push([st, detail]),
    open: (name) => {
      const sock = new FakeSocket(name);
      sockets.push(sock);
      return sock;
    },
  });
  return { s, sockets, output, states };
}

describe("frame codec", () => {
  it("encodes the first message", () => {
    expect(JSON.parse(encodeOpen("exec-1", 120, 40))).toEqual({ exec_id: "exec-1", cols: 120, rows: 40 });
    expect(JSON.parse(encodeOpen("exec-1", 5000, 0))).toEqual({ exec_id: "exec-1", cols: 1000, rows: 1 });
    expect(JSON.parse(encodeOpen("exec-1", Number.NaN, Number.NaN))).toEqual({ exec_id: "exec-1", cols: 80, rows: 24 });
  });

  it("clamps the size", () => {
    expect(clampSize(0)).toBe(1);
    expect(clampSize(1001)).toBe(1000);
    expect(clampSize(80.7)).toBe(80);
    expect(clampSize(Number.POSITIVE_INFINITY, 24)).toBe(24);
  });

  it("cuts long input into frames of 64 KiB", () => {
    const frames = encodeStdin("x".repeat(MaxStdin * 2 + 5));
    expect(frames.map((f) => f.length)).toEqual([MaxStdin + 1, MaxStdin + 1, 6]);
    expect(frames.every((f) => f[0] === Frame.stdin)).toBe(true);
    expect(encodeStdin("")).toEqual([]);
    expect(Array.from(encodeStdin("é")[0])).toEqual([0, 0xc3, 0xa9]);
  });

  it("encodes resize and signal frames", () => {
    const r = encodeResize(2000, 0);
    expect(r[0]).toBe(Frame.resize);
    expect(JSON.parse(dec.decode(r.subarray(1)))).toEqual({ cols: 1000, rows: 1 });
    const s = encodeSignal("SIGINT");
    expect(s[0]).toBe(Frame.signal);
    expect(JSON.parse(dec.decode(s.subarray(1)))).toEqual({ signal: "SIGINT" });
    expect(() => encodeSignal("SIGKILL" as never)).toThrow(RangeError);
  });

  it("converts a binary string to bytes", () => {
    expect(Array.from(binaryToBytes("\x00\xff\x1b"))).toEqual([0, 255, 27]);
  });

  it("decodes output, exit and error frames", () => {
    expect(decodeFrame(serverFrame(Frame.stdout, "hi"))).toMatchObject({ type: "output", stderr: false });
    expect(decodeFrame(serverFrame(Frame.stderr, "oops"))).toMatchObject({ type: "output", stderr: true });
    expect(decodeFrame(serverFrame(Frame.exit, '{"exit_code":3}'))).toEqual({ type: "exit", code: 3 });
    expect(decodeFrame(serverFrame(Frame.exit, "nope"))).toEqual({ type: "exit", code: null });
    expect(decodeFrame(serverFrame(Frame.error, "bad\u202Etext\u001b[31m"))).toEqual({ type: "error", message: "bad\uFFFDtext\uFFFD[31m" });
    expect(decodeFrame(serverFrame(Frame.error, ""))).toEqual({ type: "error", message: "The terminal stream failed." });
    expect(decodeFrame(new Uint8Array([Frame.stdout, 65]))).toMatchObject({ type: "output" });
    expect(decodeFrame("\u0001hi")).toMatchObject({ type: "output" });
  });

  it("drops empty, unknown and very large frames", () => {
    expect(decodeFrame(new ArrayBuffer(0))).toBeNull();
    expect(decodeFrame(serverFrame(0, "stdin from the app"))).toBeNull();
    expect(decodeFrame(serverFrame(7, "x"))).toBeNull();
    expect(decodeFrame(serverFrame(Frame.stdout, new Uint8Array(MaxOutputFrame + 1)))).toBeNull();
    expect(decodeFrame(null)).toBeNull();
    expect(decodeFrame({ data: 1 })).toBeNull();
  });

  it("reads only valid exit codes", () => {
    expect(parseExit(enc.encode('{"exit_code":0}'))).toBe(0);
    expect(parseExit(enc.encode('{"exit_code":-1}'))).toBe(-1);
    expect(parseExit(enc.encode('{"exit_code":1.5}'))).toBeNull();
    expect(parseExit(enc.encode('{"exit_code":"0"}'))).toBeNull();
    expect(parseExit(enc.encode("[]"))).toBeNull();
    expect(parseExit(enc.encode(`{"exit_code":${"1".repeat(300)}}`))).toBeNull();
  });
});

describe("httpsLink", () => {
  it.each([
    ["https://example.com/path?q=1", "https://example.com/path?q=1"],
    ["HTTPS://example.com", "HTTPS://example.com"],
    ["https://example.com:8443/", "https://example.com:8443/"],
  ])("takes %s", (text, want) => {
    expect(httpsLink(text)).toBe(want);
  });

  it.each([
    ["http://example.com"],
    ["java" + "script:alert(1)"],
    ["file:///etc/passwd"],
    ["https://user:pass@example.com/"],
    ["https://exa mple.com/"],
    ["https://example.com/\u202E"],
    ["https://ex\u00E4mple.com/"],
    ["https://example.com\\@evil.com"],
    ["https://"],
    [""],
    ["https://example.com/" + "a".repeat(9000)],
  ])("refuses %s", (text) => {
    expect(httpsLink(text)).toBeNull();
  });
});

describe("cleanTitle", () => {
  it("cleans and cuts the title", () => {
    expect(cleanTitle("vim \u202Efile")).toBe("vim \uFFFDfile");
    expect(cleanTitle("x".repeat(200)).length).toBe(120);
    expect(cleanTitle(42)).toBe("");
  });
});

describe("AttachSession", () => {
  it("sends the first message, then the queued input", () => {
    const { s, sockets, states } = session();
    s.start();
    expect(sockets.map((x) => x.name)).toEqual([StreamName]);
    expect(sockets[0].binaryType).toBe("arraybuffer");
    s.write("ls\r");
    s.resize(120, 40);
    expect(sockets[0].sent).toEqual([]);
    sockets[0].open();
    expect(JSON.parse(sockets[0].sent[0] as string)).toEqual({ exec_id: "exec-1", cols: 120, rows: 40 });
    expect(Array.from(sockets[0].sent[1] as Uint8Array)).toEqual([0, ...enc.encode("ls\r")]);
    expect(states.map((x) => x[0])).toEqual(["connecting", "open"]);
    s.start();
    expect(sockets.length).toBe(1);
  });

  it("passes output, then ends with the exit code", () => {
    const { s, sockets, output, states } = session();
    s.start();
    sockets[0].open();
    sockets[0].message(serverFrame(Frame.stdout, "hello "));
    sockets[0].message(serverFrame(Frame.stderr, "world"));
    sockets[0].message(serverFrame(42, "dropped"));
    sockets[0].message(serverFrame(Frame.exit, '{"exit_code":7}'));
    expect(output).toEqual(["hello ", "world"]);
    expect(states.at(-1)).toEqual(["exited", { code: 7 }]);
    expect(sockets[0].closed).toBe(1000);
    // Output after the end is dropped.
    sockets[0].message(serverFrame(Frame.stdout, "late"));
    expect(output).toEqual(["hello ", "world"]);
    expect(s.state).toBe("exited");
  });

  it("fails with the cleaned error text", () => {
    const { s, sockets, states } = session();
    s.start();
    sockets[0].open();
    sockets[0].message(serverFrame(Frame.error, "The terminal session is not known.\u0007"));
    expect(states.at(-1)).toEqual(["failed", { message: "The terminal session is not known.\uFFFD" }]);
  });

  it("sends resize only when the size changes, and signals", () => {
    const { s, sockets } = session({ cols: 80, rows: 24 });
    s.start();
    sockets[0].open();
    s.resize(80, 24);
    s.resize(100, 24);
    s.resize(100, 24);
    s.signal("SIGINT");
    const sent = sockets[0].sent.slice(1) as Uint8Array[];
    expect(sent.map((f) => f[0])).toEqual([Frame.resize, Frame.signal]);
    expect(JSON.parse(dec.decode(sent[0].subarray(1)))).toEqual({ cols: 100, rows: 24 });
  });

  it("drops input over the queue limit while the stream opens", () => {
    const { s, sockets } = session();
    s.start();
    for (let i = 0; i < 20; i++) {
      s.write(new Uint8Array(MaxStdin));
    }
    sockets[0].open();
    const queued = (sockets[0].sent.slice(1) as Uint8Array[]).reduce((n, f) => n + f.length, 0);
    expect(queued).toBeLessThanOrEqual(MaxQueue);
    expect(queued).toBeGreaterThan(0);
  });

  it("tells when the stream ends with no exit frame", () => {
    const { s, sockets, states } = session();
    s.start();
    sockets[0].open();
    sockets[0].end();
    expect(states.at(-1)?.[0]).toBe("closed");
    s.write("x");
    expect(sockets[0].sent.length).toBe(1);
  });

  it("closes the stream on close", () => {
    const { s, sockets, states } = session();
    s.start();
    sockets[0].open();
    s.close();
    expect(sockets[0].closed).toBe(1000);
    expect(states.at(-1)?.[0]).toBe("closed");
    s.signal("SIGTERM");
    expect(sockets[0].sent.length).toBe(1);
  });

  it("fails when the stream cannot open", () => {
    const states: SessionState[] = [];
    const s = new AttachSession({
      execID: "exec-1",
      cols: 80,
      rows: 24,
      onOutput: () => undefined,
      onState: (st) => states.push(st),
      open: () => {
        throw new Error("no stream");
      },
    });
    s.start();
    expect(states).toEqual(["connecting", "failed"]);
  });

  it("runs against the mock stream", async () => {
    const info = await TerminalService.Open("sb-7f3a9c", "shell", 80, 24);
    const output: string[] = [];
    const states: SessionState[] = [];
    const s = new AttachSession({
      execID: info!.exec_id,
      cols: 80,
      rows: 24,
      onOutput: (d) => output.push(dec.decode(d)),
      onState: (st) => states.push(st),
    });
    s.start();
    await expect.poll(() => output.join("")).toContain("hello from the sandbox");
    s.write("echo hi\r");
    await expect.poll(() => output.join("")).toContain("echo hi\r\n");
    s.write("exit\r");
    await expect.poll(() => states.at(-1)).toBe("exited");
  });

  it("fails against the mock stream for an unknown session", async () => {
    let message = "";
    const s = new AttachSession({
      execID: "exec-unknown",
      cols: 80,
      rows: 24,
      onOutput: () => undefined,
      onState: (st, d) => {
        if (st === "failed") {
          message = d.message ?? "";
        }
      },
    });
    s.start();
    await expect.poll(() => message).toBe("the terminal session is not known");
  });
});

describe("cleanPaste", () => {
  it("keeps the text, the tabs and the lines", () => {
    expect(cleanPaste("a\tb\r\nc\n\u00e9 \u{1f600}")).toBe("a\tb\r\nc\n\u00e9 \u{1f600}");
  });

  // ESC[201~ ends a bracketed paste: the rest of the text would go to the
  // command as if the user typed it.
  it("removes the characters that a terminal reads as a command", () => {
    expect(cleanPaste("ls\u001b[201~\u0003rm\u009b1m\u007f")).toBe("ls[201~rm1m");
  });

  it("never returns a control character", () => {
    for (let i = 0; i < 500; i++) {
      const text = Array.from({ length: 40 }, () => String.fromCharCode(Math.floor(Math.random() * 0x180))).join("");
      // eslint-disable-next-line no-control-regex
      expect(cleanPaste(text)).not.toMatch(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f]/);
    }
  });
});

describe("terminalAction", () => {
  const ev = (over: Partial<KeyboardEvent>) => ({ key: "", code: "", ctrlKey: false, shiftKey: false, metaKey: false, altKey: false, ...over }) as KeyboardEvent;

  it("reads the keys of Linux", () => {
    expect(terminalAction(ev({ key: "C", code: "KeyC", ctrlKey: true, shiftKey: true }), false)).toBe("copy");
    expect(terminalAction(ev({ key: "F", code: "KeyF", ctrlKey: true, shiftKey: true }), false)).toBe("find");
    expect(terminalAction(ev({ key: "M", code: "KeyM", ctrlKey: true, shiftKey: true }), false)).toBe("leave");
    expect(terminalAction(ev({ key: "+", ctrlKey: true, shiftKey: true }), false)).toBe("larger");
    expect(terminalAction(ev({ key: "=", ctrlKey: true }), false)).toBe("larger");
    expect(terminalAction(ev({ key: "-", ctrlKey: true }), false)).toBe("smaller");
    expect(terminalAction(ev({ key: "0", ctrlKey: true }), false)).toBe("normal");
  });

  it("reads the keys of macOS", () => {
    expect(terminalAction(ev({ key: "c", code: "KeyC", metaKey: true }), true)).toBe("copy");
    expect(terminalAction(ev({ key: "f", code: "KeyF", metaKey: true }), true)).toBe("find");
    expect(terminalAction(ev({ key: "+", metaKey: true }), true)).toBe("larger");
  });

  it("leaves the keys of the commands to the command", () => {
    for (const mac of [true, false]) {
      expect(terminalAction(ev({ key: "c", code: "KeyC", ctrlKey: true }), mac)).toBeNull();
      expect(terminalAction(ev({ key: "f", code: "KeyF", ctrlKey: true }), mac)).toBeNull();
      expect(terminalAction(ev({ key: "Tab" }), mac)).toBeNull();
      expect(terminalAction(ev({ key: "c", code: "KeyC" }), mac)).toBeNull();
      expect(terminalAction(ev({ key: "0", ctrlKey: true, altKey: true }), mac)).toBeNull();
    }
    expect(terminalAction(ev({ key: "c", code: "KeyC", metaKey: true }), false)).toBeNull();
  });
});

describe("the size of the text", () => {
  it("keeps a size in the limits", () => {
    localStorage.clear();
    expect(storedFontSize()).toBe(FontSizes.normal);
    keepFontSize(17);
    expect(storedFontSize()).toBe(17);
    for (const bad of ["", "x", "1e9", "-3", "12.5"]) {
      localStorage.setItem("sandpit.terminalFont", bad);
      const n = storedFontSize();
      expect(n).toBeGreaterThanOrEqual(FontSizes.min);
      expect(n).toBeLessThanOrEqual(FontSizes.max);
      expect(Number.isInteger(n)).toBe(true);
    }
    localStorage.clear();
  });
});
