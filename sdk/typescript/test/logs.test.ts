// Tests of the log stream of a sandbox: property tests of the lines with
// fast-check, the size limit, and the ends of the stream against a test
// server.

import fc from "fast-check";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { LogStream, MAX_LOG_LINE, RequestError, Sandpit, SandpitError, decodeLogLine, type SandboxLogEntry } from "../src/index.js";
import { json, startServer, type TestServer } from "./server.js";

const enc = new TextEncoder();

// streamOf returns a stream of the chunks.
function streamOf(chunks: Uint8Array[]): ReadableStream<Uint8Array> {
  const left = [...chunks];
  return new ReadableStream({
    pull(c) {
      const next = left.shift();
      if (next) {
        c.enqueue(next);
      } else {
        c.close();
      }
    },
  });
}

// split cuts data at the positions.
function split(data: Uint8Array, cuts: number[]): Uint8Array[] {
  const at = [...new Set(cuts.map((n) => n % (data.byteLength + 1)))].sort((a, b) => a - b);
  const out: Uint8Array[] = [];
  let start = 0;
  for (const n of [...at, data.byteLength]) {
    out.push(data.subarray(start, n));
    start = n;
  }
  return out.filter((c) => c.byteLength > 0);
}

// read reads a stream to the end, and returns the entries and the errors.
async function read(s: LogStream): Promise<(SandboxLogEntry | Error)[]> {
  const out: (SandboxLogEntry | Error)[] = [];
  for (;;) {
    try {
      const r = await s.next();
      if (r.done) {
        return out;
      }
      out.push(r.value);
    } catch (err) {
      out.push(err as Error);
    }
  }
}

const never = new AbortController().signal;

const entry: fc.Arbitrary<SandboxLogEntry> = fc.record(
  {
    source: fc.constantFrom("agent" as const, "helper" as const),
    message: fc.string({ unit: "binary", maxLength: 40 }),
    time: fc.constant("2026-01-02T03:04:05Z"),
  },
  { requiredKeys: ["source", "message"] },
);

describe("LogStream", () => {
  it("reads each entry, for each way to cut the stream", async () => {
    await fc.assert(
      fc.asyncProperty(
        fc.array(fc.tuple(entry, fc.integer({ min: 0, max: 2 }), fc.constantFrom("\n", "\r\n")), { maxLength: 6 }),
        fc.array(fc.nat(), { maxLength: 8 }),
        fc.boolean(),
        async (items, cuts, endLine) => {
          let text = items.map(([e, empty, end]) => "\n".repeat(empty) + JSON.stringify(e) + end).join("");
          if (!endLine) {
            text = text.trimEnd();
          }
          const got = await read(new LogStream(streamOf(split(enc.encode(text), cuts)), never));
          expect(got).toEqual(items.map(([e]) => e));
        },
      ),
    );
  });

  it("gives an entry or a RequestError for each line of any text", async () => {
    await fc.assert(
      fc.asyncProperty(fc.uint8Array({ maxLength: 60 }), fc.array(fc.nat(), { maxLength: 4 }), async (data, cuts) => {
        for (const r of await read(new LogStream(streamOf(split(data, cuts)), never))) {
          if (r instanceof Error) {
            expect(r).toBeInstanceOf(RequestError);
          } else {
            expect(typeof r.message).toBe("string");
          }
        }
      }),
    );
  });

  it("gives an error for a line that is not an entry, and goes on", async () => {
    const lines = ["{", "[1]", "null", '"secret-text"', '{"source":"agent"}', '{"source":"agent","message":"a","time":1}'];
    const good = '{"source":"agent","message":"a"}';
    const got = await read(new LogStream(streamOf([enc.encode([...lines, good].join("\n"))]), never));
    expect(got).toHaveLength(lines.length + 1);
    for (const err of got.slice(0, -1)) {
      expect(err).toBeInstanceOf(RequestError);
      expect((err as Error).message).toMatch(/^bad log entry from the daemon: /);
      expect((err as Error).message).not.toContain("secret-text");
    }
    expect(got.at(-1)).toEqual({ source: "agent", message: "a" });
  });

  it("limits the length of a line, and reads the next line", async () => {
    const big = new Uint8Array(MAX_LOG_LINE / 4).fill(0x61);
    const got = await read(
      new LogStream(streamOf([big, big, big, big, enc.encode('b\n{"source":"helper","message":"next"}\n')]), never),
    );
    expect(got).toHaveLength(2);
    expect((got[0] as Error).message).toBe("bad log entry from the daemon: a line is longer than 1048576 bytes");
    expect(got[1]).toEqual({ source: "helper", message: "next" });
  });

  it("decodes one line", () => {
    expect(decodeLogLine(enc.encode(" \r"))).toBeUndefined();
    expect(decodeLogLine(enc.encode('{"source":"new","message":""}'))).toEqual({ source: "new", message: "" });
  });
});

describe("sandboxLogs", () => {
  let srv: TestServer;
  let sp: Sandpit;
  let closed: Promise<void>;

  beforeEach(async () => {
    srv = await startServer();
    sp = Sandpit.connect({ host: srv.host });
    // The server sends one entry and an empty line, and keeps the
    // connection open. closed resolves when the client ends it.
    closed = new Promise((resolve) => {
      srv.handler = (_req, res) => {
        res.on("close", () => resolve());
        res.writeHead(200, { "content-type": "application/x-ndjson" });
        res.write('{"source":"agent","message":"one"}\n\n');
      };
    });
  });

  afterEach(async () => {
    await sp.close();
    await srv.close();
  });

  it("sends the options in the query", async () => {
    srv.handler = (_req, res) => res.end();
    expect(await read(await sp.sandboxLogs("a b"))).toEqual([]);
    expect(await read(await sp.sandboxLogs("sb1", { source: "helper", tail: 0, follow: true }))).toEqual([]);
    expect(srv.requests.map((r) => r.url)).toEqual([
      "/v1/sandboxes/a%20b/logs",
      "/v1/sandboxes/sb1/logs?source=helper&tail=0&follow=true",
    ]);
    expect(srv.requests[0].headers.accept).toBe("application/x-ndjson");
  });

  it("gives the error of the daemon at the call", async () => {
    srv.handler = (_req, res) => json(res, 404, { error: { code: "not_found", message: "no sandbox sb1" } });
    const err = await sp.sandboxLogs("sb1").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SandpitError);
    expect((err as SandpitError).status).toBe(404);
  });

  it("ends the connection when the loop stops early", async () => {
    const stream = await sp.sandboxLogs("sb1", { follow: true });
    for await (const e of stream) {
      expect(e.message).toBe("one");
      break;
    }
    await closed;
    expect(await stream.next()).toEqual({ done: true, value: undefined });
  });

  it("stops a read that waits at close of the stream", async () => {
    const stream = await sp.sandboxLogs("sb1", { follow: true });
    await stream.next();
    const waits = stream.next();
    await stream.close();
    expect(await waits).toEqual({ done: true, value: undefined });
    await closed;
  });

  it("stops a read that waits with the signal, with its reason", async () => {
    const stop = new AbortController();
    const stream = await sp.sandboxLogs("sb1", { follow: true, signal: stop.signal });
    await stream.next();
    const waits = stream.next();
    const reason = new Error("enough");
    stop.abort(reason);
    await expect(waits).rejects.toBe(reason);
    await closed;
  });

  it("ends the stream at close of the client", async () => {
    const stream = await sp.sandboxLogs("sb1", { follow: true });
    await stream.next();
    const waits = stream.next().catch((e: unknown) => e);
    await sp.close();
    const err = await waits;
    expect(err).toBeInstanceOf(RequestError);
    expect((err as Error).message).toBe("the client is closed");
  });

  it("gives a RequestError when the connection breaks", async () => {
    srv.handler = (_req, res) => {
      res.writeHead(200, { "content-type": "application/x-ndjson" });
      res.write('{"source":"agent","message":"one"}\n{"source":"ag', () => res.destroy());
    };
    const stream = await sp.sandboxLogs("sb1");
    const got = [];
    let err: unknown;
    try {
      for await (const e of stream) {
        got.push(e.message);
      }
    } catch (e) {
      err = e;
    }
    expect(got).toEqual(["one"]);
    expect(err).toBeInstanceOf(RequestError);
    expect(await stream.next()).toEqual({ done: true, value: undefined });
  });
});
