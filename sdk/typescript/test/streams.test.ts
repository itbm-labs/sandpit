// Tests of the event stream, attach, the SSH and display streams and the
// file streams against the fake daemon, on the Unix socket and with mutual TLS.

import { PassThrough, Writable } from "node:stream";
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import {
  DEFAULT_DETACH_KEYS,
  DetachedError,
  NoExitCodeError,
  RequestError,
  Reason,
  Sandpit,
  SandpitError,
  isConflict,
  isNotFound,
  type Event,
} from "../src/index.js";
import { startFake, type Fake } from "./fake.js";
import { tarOf } from "./tar.js";

// The fixture sandboxes of the fake.
const running = "sdk-claude";
const stopped = "sdk-codex";

// collect returns an output function and the text that it got.
function collect(): { sink: (b: Uint8Array) => void; text: () => string } {
  const parts: Buffer[] = [];
  return { sink: (b) => void parts.push(Buffer.from(b)), text: () => Buffer.concat(parts).toString("utf8") };
}

// readAll reads a web stream to the end.
async function readAll(s: ReadableStream<Uint8Array>): Promise<Buffer> {
  const parts: Uint8Array[] = [];
  for await (const c of s as unknown as AsyncIterable<Uint8Array>) {
    parts.push(c);
  }
  return Buffer.concat(parts);
}

// lines returns an async iterable of the texts.
async function* lines(...texts: string[]): AsyncIterable<string> {
  for (const t of texts) {
    yield t;
  }
}

// execIn makes a command session for cmd in the running fixture sandbox.
async function execIn(sp: Sandpit, cmd: string[]): Promise<string> {
  const x = await sp.createExec(running, { cmd, stdin: true });
  return x.id;
}

for (const transport of ["unix", "tls"] as const) {
  describe(`streams over ${transport}`, () => {
    let fake: Fake;
    let sp: Sandpit;

    beforeAll(async () => {
      fake = transport === "unix" ? await startFake("--events", "50ms") : await startFake("--events", "50ms", "--tls", "127.0.0.1:0");
      sp = Sandpit.fromEnv({}, { SANDPIT_HOST: fake.env.SANDPIT_HOST, SANDPIT_TLS_BUNDLE: fake.env.SANDPIT_TLS_BUNDLE ?? "" });
    });

    afterAll(async () => {
      await sp?.close();
      await fake?.stop();
    });

    it("reads events and keeps the last event ID", async () => {
      const stream = await sp.events({ types: ["network.decision"] });
      const got: Event[] = [];
      for await (const ev of stream) {
        got.push(ev);
        if (got.length === 3) {
          break;
        }
      }
      expect(got.map((e) => e.type)).toEqual(["network.decision", "network.decision", "network.decision"]);
      expect(got[1].seq).toBeGreaterThan(got[0].seq);
      expect(stream.lastEventId).toBe(String(got[2].seq));
      expect((await stream.next()).done).toBe(true);
    });

    it("ends the event streams at close and keeps an attach session open", async () => {
      const own = Sandpit.fromEnv({}, { SANDPIT_HOST: fake.env.SANDPIT_HOST, SANDPIT_TLS_BUNDLE: fake.env.SANDPIT_TLS_BUNDLE ?? "" });
      const stream = await own.events();
      expect((await stream.next()).done).toBe(false);
      const out = collect();
      const cat = await own.attach(await execIn(own, ["cat"]), { stdout: out.sink });
      await own.close();
      // The stream first gives the events that it has read.
      let err: unknown;
      for (let i = 0; i < 100 && err === undefined; i++) {
        await stream.next().catch((e: unknown) => (err = e));
      }
      expect(err).toBeInstanceOf(RequestError);
      expect((err as Error).message).toBe("the client is closed");
      expect(await stream.next()).toEqual({ done: true, value: undefined });
      await expect(own.events()).rejects.toThrow();
      await cat.write("still open\n");
      await cat.closeStdin();
      expect(await cat.wait()).toBe(0);
      expect(out.text()).toBe("still open\n");
    });

    it("attaches to a command and gets its output and exit code", async () => {
      const out = collect();
      const s = await sp.attach(await execIn(sp, ["echo", "hello", "world"]), { stdout: out.sink });
      expect(await s.wait()).toBe(0);
      expect(out.text()).toBe("hello world\n");
    });

    it("gives stderr and a non-zero exit code", async () => {
      const err = collect();
      const s = await sp.attach(await execIn(sp, ["stderr", "bad", "thing"]), { stderr: err.sink });
      expect(await s.wait()).toBe(1);
      expect(err.text()).toBe("bad thing\n");
    });

    it("sends stdin, closes stdin and sends a signal", async () => {
      const out = collect();
      const cat = await sp.attach(await execIn(sp, ["cat"]), { stdout: out.sink });
      await cat.write("line one\n");
      await cat.write(Buffer.from("line two\n"));
      await cat.closeStdin();
      expect(await cat.wait()).toBe(0);
      expect(out.text()).toBe("line one\nline two\n");

      const sigOut = collect();
      const w = await sp.attach(await execIn(sp, ["wait-signal"]), { stdout: sigOut.sink, cols: 100, rows: 30 });
      await w.resize(120, 40);
      await w.signal("SIGINT");
      expect(await w.wait()).toBe(130);
      expect(sigOut.text()).toBe("got SIGINT\n");
    });

    it("copies a stdin stream and detaches on the detach keys", async () => {
      const out = collect();
      const input = (async function* () {
        yield Buffer.from("abc");
        yield Buffer.from([0x10]);
        yield Buffer.from([0x11, 0x41]);
      })();
      const s = await sp.attach(await execIn(sp, ["cat"]), { stdout: out.sink, stdin: input, detachKeys: DEFAULT_DETACH_KEYS });
      await expect(s.wait()).rejects.toBeInstanceOf(DetachedError);
    });

    it("closes stdin at the end of a stdin stream", async () => {
      const chunks: Buffer[] = [];
      const out = new Writable({
        write(c: Buffer, _e, cb) {
          chunks.push(c);
          cb();
        },
      });
      const s = await sp.attach(await execIn(sp, ["cat"]), { stdout: out, stdin: lines("one ", "two"), closeStdin: true });
      expect(await s.wait()).toBe(0);
      expect(Buffer.concat(chunks).toString()).toBe("one two");
    });

    it("stops a stdin stream that stays open when the command exits", async () => {
      const input = new PassThrough();
      const s = await sp.attach(await execIn(sp, ["echo", "done"]), { stdin: input });
      expect(await s.wait()).toBe(0);
      expect(input.destroyed).toBe(true);

      let cancelled = false;
      const web = new ReadableStream<Uint8Array>({
        cancel() {
          cancelled = true;
        },
      });
      const t = await sp.attach(await execIn(sp, ["echo", "done"]), { stdin: web });
      expect(await t.wait()).toBe(0);
      await vi.waitFor(() => expect(cancelled).toBe(true));
    });

    it("ends an attach with close and with a signal", async () => {
      const s = await sp.attach(await execIn(sp, ["cat"]));
      await s.close();
      await expect(s.wait()).rejects.toBeInstanceOf(DetachedError);
      await expect(s.write("late")).rejects.toBeInstanceOf(RequestError);

      const ac = new AbortController();
      const t = await sp.attach(await execIn(sp, ["cat"]), { signal: ac.signal });
      ac.abort(new Error("stop now"));
      await expect(t.wait()).rejects.toThrow("stop now");
    });

    it("gives not_found for an unknown command session", async () => {
      const err = await sp.attach("nosuchexec").catch((e: unknown) => e);
      expect(isNotFound(err)).toBe(true);
    });

    it("carries the bytes of an SSH connection", async () => {
      const conn = await sp.dialSSH(running);
      const got: Buffer[] = [];
      conn.on("data", (b: Buffer) => got.push(b));
      const ended = new Promise((resolve) => conn.once("close", resolve));
      const big = Buffer.alloc(200 * 1024, 7);
      conn.write("SSH-2.0-test\r\n");
      conn.write(big);
      await new Promise<void>((resolve) => {
        const check = (): void => {
          if (Buffer.concat(got).length >= big.length + 14) {
            resolve();
          } else {
            setTimeout(check, 10);
          }
        };
        check();
      });
      expect(Buffer.concat(got).subarray(0, 14).toString()).toBe("SSH-2.0-test\r\n");
      expect(Buffer.concat(got).subarray(14).equals(big)).toBe(true);
      conn.end();
      await ended;
    });

    it("gives conflict for SSH to a stopped sandbox and not_found for an unknown one", async () => {
      expect(isConflict(await sp.dialSSH(stopped).catch((e: unknown) => e))).toBe(true);
      expect(isNotFound(await sp.dialSSH("nosuchsandbox").catch((e: unknown) => e))).toBe(true);
    });

    it("gets the display of a sandbox", async () => {
      const d = await sp.sandboxDisplay(running);
      expect(d.enabled).toBe(true);
      expect(d.state).toBe("ready");
      expect([d.width, d.height]).toEqual([1280, 800]);
      const off = await sp.sandboxDisplay(stopped);
      expect(off.enabled).toBe(false);
      expect(off.state).toBe("off");
    });

    it("carries the bytes of a VNC viewer connection", async () => {
      const conn = await sp.dialDisplay(running);
      const got: Buffer[] = [];
      conn.on("data", (b: Buffer) => got.push(b));
      const ended = new Promise((resolve) => conn.once("close", resolve));
      await new Promise<void>((resolve) => {
        const check = (): void => {
          if (Buffer.concat(got).length >= 12) {
            resolve();
          } else {
            setTimeout(check, 10);
          }
        };
        check();
      });
      // The fake VNC server sends its RFB version first.
      expect(Buffer.concat(got).subarray(0, 12).toString()).toBe("RFB 003.008\n");
      conn.end();
      await ended;
    });

    it("gives display_off for a sandbox with no display and not_found for an unknown one", async () => {
      const off = await sp.dialDisplay(stopped).catch((e: unknown) => e);
      expect(isConflict(off)).toBe(true);
      expect((off as SandpitError).reason).toBe(Reason.DisplayOff);
      expect(isNotFound(await sp.dialDisplay("nosuchsandbox").catch((e: unknown) => e))).toBe(true);
    });

    it("carries the bytes of a connection to a port, with a half close", async () => {
      // Port 7 of the fake has an echo server.
      const conn = await sp.dialPort(running, 7);
      const got: Buffer[] = [];
      conn.on("data", (b: Buffer) => got.push(b));
      const closed = new Promise<void>((resolve, reject) => {
        conn.once("close", resolve);
        conn.once("error", reject);
      });
      const big = Buffer.alloc(200 * 1024, 7);
      conn.write("hello");
      // The answer comes after the end of the request too.
      conn.end(big);
      await closed;
      expect(Buffer.concat(got).equals(Buffer.concat([Buffer.from("hello"), big]))).toBe(true);
    });

    it("gives port_closed for a port with no server, and refuses a bad port", async () => {
      const err = await sp.dialPort(running, 81).catch((e: unknown) => e);
      expect(isConflict(err)).toBe(true);
      expect((err as SandpitError).reason).toBe(Reason.PortClosed);
      expect(isConflict(await sp.dialPort(stopped, 7).catch((e: unknown) => e))).toBe(true);
      expect(isNotFound(await sp.dialPort("nosuchsandbox", 7).catch((e: unknown) => e))).toBe(true);
      for (const port of [0, -1, 1.5, 65536, Number.NaN]) {
        await expect(sp.dialPort(running, port)).rejects.toThrow(RangeError);
      }
    });

    it("copies files out of and into a sandbox", async () => {
      const tar = await readAll(await sp.copyFrom(running, "/home/sdk/hello.txt"));
      expect(tar.subarray(0, 9).toString()).toBe("hello.txt");
      expect(tar.toString("latin1")).toContain("hello from the SDK fake\n");
      await sp.copyTo(running, "/home/sdk", tarOf("new.txt", "new data\n"));
      expect(isNotFound(await sp.copyFrom(running, "/nosuch/file").catch((e: unknown) => e))).toBe(true);
    });
  });
}

describe("no exit code", () => {
  it("is the error when the daemon stops during an attach", async () => {
    const fake = await startFake();
    const sp = Sandpit.connect({ host: fake.env.SANDPIT_HOST });
    try {
      const s = await sp.attach(await execIn(sp, ["cat"]));
      await fake.stop();
      await expect(s.wait()).rejects.toBeInstanceOf(NoExitCodeError);
    } finally {
      await sp.close();
      await fake.stop();
    }
  });
});
