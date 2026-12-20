// Tests of the parser of server-sent events, decodeEvent and EventStream:
// property tests of the parser with fast-check, the size limits, and the
// reconnect rules with a fake connector and with the fake daemon.

import fc from "fast-check";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import {
  EventStream,
  MAX_SSE_DATA,
  MAX_SSE_LINE,
  RequestError,
  SSEParser,
  Sandpit,
  SandpitError,
  decodeEvent,
  type EventConnector,
  type SSEMessage,
} from "../src/index.js";
import { startFake, type Fake } from "./fake.js";

const enc = new TextEncoder();

// A generated event, before it is written as text.
interface GenEvent {
  comments: string[];
  id: string | null;
  event: string | null;
  data: string[];
  retry: number | null;
  unknown: boolean;
}

// A string with no line end.
const noLineEnd = fc.string({ maxLength: 20 }).map((s) => s.replace(/[\r\n]/g, ""));

const genEvent: fc.Arbitrary<GenEvent> = fc.record({
  comments: fc.array(noLineEnd, { maxLength: 2 }),
  id: fc.option(noLineEnd.map((s) => s.replace(/\0/g, ""))),
  event: fc.option(noLineEnd),
  data: fc.array(noLineEnd, { maxLength: 3 }),
  retry: fc.option(fc.integer({ min: 1, max: 60_000 })),
  unknown: fc.boolean(),
});

// expected returns the message that the parser must give for e, or
// undefined when the event has no data, no ID and no retry time.
function expected(e: GenEvent): SSEMessage | undefined {
  if (e.data.length === 0 && e.id === null && e.retry === null) {
    return undefined;
  }
  return { id: e.id ?? "", hasId: e.id !== null, event: e.event ?? "", data: e.data.join("\n"), retry: e.retry ?? 0 };
}

// lines returns the lines of e, with the empty line at the end.
function lines(e: GenEvent): string[] {
  const out = e.comments.map((c) => `:${c}`);
  if (e.unknown) {
    out.push("unknown: field");
  }
  if (e.id !== null) {
    out.push(`id: ${e.id}`);
  }
  if (e.event !== null) {
    out.push(`event: ${e.event}`);
  }
  for (const d of e.data) {
    out.push(`data: ${d}`);
  }
  if (e.retry !== null) {
    out.push(`retry: ${e.retry}`);
  }
  out.push("");
  return out;
}

// serialise writes the lines with the line ends. An empty line after a
// line that ends with CR must also end with CR: CR LF is one line end.
function serialise(all: string[], ends: number[], bom: boolean): string {
  const kinds = ["\n", "\r", "\r\n"];
  let out = bom ? "\ufeff" : "";
  let lastCR = false;
  all.forEach((l, i) => {
    let end = kinds[ends[i % ends.length]];
    if (lastCR && l === "") {
      end = "\r";
    }
    out += l + end;
    lastCR = end === "\r";
  });
  return out;
}

// split cuts b at the points.
function split(b: Uint8Array, points: number[]): Uint8Array[] {
  const cuts = [...new Set(points.map((p) => p % (b.length + 1)))].sort((x, y) => x - y);
  const out: Uint8Array[] = [];
  let last = 0;
  for (const c of cuts) {
    out.push(b.subarray(last, c));
    last = c;
  }
  out.push(b.subarray(last));
  return out;
}

function parseAll(chunks: Uint8Array[]): SSEMessage[] {
  const p = new SSEParser();
  const out: SSEMessage[] = [];
  for (const c of chunks) {
    out.push(...p.push(c));
  }
  p.end();
  return out;
}

describe("SSEParser", () => {
  it("reads the same events for each line end and each split of the bytes", () => {
    fc.assert(
      fc.property(
        fc.array(genEvent, { maxLength: 6 }),
        fc.array(fc.integer({ min: 0, max: 2 }), { minLength: 1, maxLength: 8 }),
        fc.boolean(),
        fc.array(fc.nat(), { maxLength: 12 }),
        (events, ends, bom, points) => {
          // A BOM alone is a line with no end.
          const text = serialise(events.flatMap(lines), ends, bom && events.length > 0);
          const got = parseAll(split(enc.encode(text), points));
          const want = events.map(expected).filter((m) => m !== undefined);
          expect(got).toEqual(want);
        },
      ),
      { numRuns: 300 },
    );
  });

  it("gives only events or a RequestError for random bytes", () => {
    fc.assert(
      fc.property(fc.array(fc.uint8Array({ maxLength: 64 }), { maxLength: 8 }), (chunks) => {
        try {
          const p = new SSEParser();
          for (const c of chunks) {
            for (const m of p.push(c)) {
              expect(typeof m.data).toBe("string");
            }
          }
          p.end();
        } catch (err) {
          expect(err).toBeInstanceOf(RequestError);
        }
      }),
    );
  });

  it("does not change the bytes that the caller uses again", () => {
    const p = new SSEParser();
    const b = Buffer.from("data: one");
    expect(p.push(b)).toEqual([]);
    b.fill(0x78);
    expect(p.push(enc.encode("\n\n"))).toEqual([{ id: "", hasId: false, event: "", data: "one", retry: 0 }]);
  });

  it("reads a field with no colon and a value with no space", () => {
    expect(parseAll([enc.encode("data\ndata:x\n\n")])).toEqual([{ id: "", hasId: false, event: "", data: "\nx", retry: 0 }]);
  });

  it("ignores an ID with a NUL character and a retry time that is not valid", () => {
    const got = parseAll([enc.encode("id: a\0b\nretry: 1x\nretry: 60001\nretry: -1\ndata: d\n\n")]);
    expect(got).toEqual([{ id: "", hasId: false, event: "", data: "d", retry: 0 }]);
  });

  it("drops an event with no empty line after it", () => {
    expect(parseAll([enc.encode("data: d\n")])).toEqual([]);
  });

  it("refuses a stream that ends in the middle of a line", () => {
    const p = new SSEParser();
    p.push(enc.encode("data: d"));
    expect(() => p.end()).toThrow(/middle of a line/);
  });

  it(`accepts a line of ${MAX_SSE_LINE} bytes and refuses a longer line`, () => {
    const ok = new SSEParser();
    const line = Buffer.alloc(MAX_SSE_LINE, 0x61);
    line.write("data:", 0);
    expect(ok.push(line)).toEqual([]);
    expect(ok.push(enc.encode("\n\n"))[0].data.length).toBe(MAX_SSE_LINE - 5);

    const bad = new SSEParser();
    bad.push(line);
    let msg = "";
    try {
      bad.push(enc.encode("a"));
    } catch (err) {
      expect(err).toBeInstanceOf(RequestError);
      msg = (err as Error).message;
    }
    expect(msg).toBe("event stream line is too long");
  });

  it(`refuses event data larger than ${MAX_SSE_DATA} bytes`, () => {
    const p = new SSEParser();
    const line = Buffer.alloc(MAX_SSE_LINE - 100, 0x62);
    line.write("data: ", 0);
    line[line.length - 1] = 0x0a;
    let err: unknown;
    try {
      for (let i = 0; i < 5; i++) {
        p.push(line);
      }
    } catch (e) {
      err = e;
    }
    expect(err).toBeInstanceOf(RequestError);
    expect((err as Error).message).toBe("event data is too large");
  });
});

describe("decodeEvent", () => {
  const msg = (data: string, more: Partial<SSEMessage> = {}): SSEMessage => ({
    id: "",
    hasId: false,
    event: "",
    data,
    retry: 0,
    ...more,
  });

  it("reads an event, with the type and the sequence number from the fields", () => {
    expect(decodeEvent(msg('{"time":"t","data":{"k":1}}', { id: "42", hasId: true, event: "sandbox.started" }))).toEqual({
      seq: 42,
      time: "t",
      type: "sandbox.started",
      data: { k: 1 },
    });
    expect(decodeEvent(msg('{"seq":7,"type":"a","time":"t","sandbox":"s"}', { id: "8", hasId: true, event: "b" }))).toEqual({
      seq: 7,
      time: "t",
      type: "a",
      sandbox: "s",
      data: {},
    });
  });

  it("returns undefined for an event with no data", () => {
    expect(decodeEvent(msg(""))).toBeUndefined();
  });

  it("refuses data that is not a JSON object, with no data in the error", () => {
    const secret = "sandpit_secretvalue";
    for (const d of [`{"${secret}"`, `["${secret}"]`, `"${secret}"`, `{"seq":"${secret}"}`, `{"data":["${secret}"]}`, `{"type":1}`]) {
      let err: unknown;
      try {
        decodeEvent(msg(d));
      } catch (e) {
        err = e;
      }
      expect(err, d).toBeInstanceOf(RequestError);
      expect((err as Error).message).toMatch(/^bad event from the daemon: /);
      expect((err as Error).message).not.toContain(secret);
    }
  });
});

// body returns a stream with the text, which ends or fails after it.
function body(text: string, fail?: Error): ReadableStream<Uint8Array> {
  let sent = false;
  return new ReadableStream({
    pull(c) {
      if (!sent) {
        sent = true;
        c.enqueue(enc.encode(text));
      } else if (fail) {
        c.error(fail);
      } else {
        c.close();
      }
    },
  });
}

// hanging returns a stream that sends the text and then waits until it is
// cancelled.
function hanging(text: string): ReadableStream<Uint8Array> {
  return new ReadableStream({
    start(c) {
      c.enqueue(enc.encode(text));
    },
  });
}

const ev = (seq: number): string => `id: ${seq}\nevent: x.y\ndata: {"seq":${seq},"type":"x.y","time":"t"}\n\n`;

describe("EventStream", () => {
  it("connects again with the last event ID and the retry time of the daemon", async () => {
    const ids: string[] = [];
    const errors: unknown[] = [];
    const connect: EventConnector = async (last) => {
      ids.push(last);
      if (ids.length === 1) {
        return body(`retry: 10\n\n${ev(1)}${ev(2)}`);
      }
      return hanging(ev(3));
    };
    const s = await EventStream.open(connect, { lastEventId: "0", onReconnect: (e) => errors.push(e) });
    const seqs: number[] = [];
    for await (const e of s) {
      seqs.push(e.seq);
      if (seqs.length === 3) {
        break;
      }
    }
    expect(seqs).toEqual([1, 2, 3]);
    expect(ids).toEqual(["0", "2"]);
    expect(errors).toHaveLength(1);
    expect(errors[0]).toBeInstanceOf(RequestError);
    expect(s.lastEventId).toBe("3");
    expect(await s.next()).toEqual({ done: true, value: undefined });
  });

  it("throws the first error of open", async () => {
    const refused = new SandpitError({ status: 403, code: "forbidden", message: "no" });
    await expect(EventStream.open(() => Promise.reject(refused))).rejects.toBe(refused);
  });

  it("stops at a 4xx answer to a new connection", async () => {
    let n = 0;
    const refused = new SandpitError({ status: 401, code: "unauthenticated", message: "no" });
    const s = await EventStream.open(async () => {
      n++;
      if (n === 1) {
        return body(`retry: 1\n\n${ev(1)}`);
      }
      throw refused;
    });
    expect((await s.next()).value?.seq).toBe(1);
    await expect(s.next()).rejects.toBe(refused);
    expect(await s.next()).toEqual({ done: true, value: undefined });
  });

  it("connects again after a 5xx answer", async () => {
    let n = 0;
    const s = await EventStream.open(async () => {
      n++;
      if (n === 1) {
        return body(`retry: 1\n\n${ev(1)}`);
      }
      if (n === 2) {
        throw new SandpitError({ status: 503, code: "unavailable", message: "busy" });
      }
      return hanging(ev(2));
    });
    expect((await s.next()).value?.seq).toBe(1);
    expect((await s.next()).value?.seq).toBe(2);
    expect(n).toBe(3);
    await s.close();
  });

  it("gives onReconnect the error of a failed try to connect", async () => {
    let n = 0;
    const busy = new SandpitError({ status: 503, code: "unavailable", message: "busy" });
    const errors: unknown[] = [];
    const s = await EventStream.open(
      async () => {
        n++;
        if (n === 1) {
          return body(`retry: 1\n\n${ev(1)}`);
        }
        if (n === 2) {
          throw busy;
        }
        return hanging(ev(2));
      },
      { onReconnect: (e) => errors.push(e) },
    );
    expect((await s.next()).value?.seq).toBe(1);
    expect((await s.next()).value?.seq).toBe(2);
    expect(errors).toHaveLength(2);
    expect(errors[1]).toBe(busy);
    await s.close();
  });

  it("stops when the client is closed", async () => {
    let n = 0;
    const closed = Object.assign(new Error("closed"), { code: "UND_ERR_CLOSED" });
    const s = await EventStream.open(async () => {
      n++;
      if (n === 1) {
        return body(`retry: 1\n\n${ev(1)}`);
      }
      throw closed;
    });
    expect((await s.next()).value?.seq).toBe(1);
    await expect(s.next()).rejects.toBe(closed);
    expect(n).toBe(2);
    expect(await s.next()).toEqual({ done: true, value: undefined });
  });

  it("throws at the first connection error with noReconnect", async () => {
    const s = await EventStream.open(async () => body(ev(1), new Error("reset")), { noReconnect: true });
    expect((await s.next()).value?.seq).toBe(1);
    await expect(s.next()).rejects.toThrow(/^event stream ended: /);
    expect(await s.next()).toEqual({ done: true, value: undefined });
  });

  it("gives a RequestError for an event that is not valid, then reads the next event", async () => {
    const s = await EventStream.open(async () => hanging(`id: 1\ndata: [1]\n\n${ev(2)}`));
    await expect(s.next()).rejects.toBeInstanceOf(RequestError);
    expect((await s.next()).value?.seq).toBe(2);
    await s.close();
  });

  it("ends with the reason of the signal", async () => {
    const ac = new AbortController();
    const s = await EventStream.open(async () => hanging(ev(1)), { signal: ac.signal });
    expect((await s.next()).value?.seq).toBe(1);
    const p = s.next();
    ac.abort(new Error("stop now"));
    await expect(p).rejects.toThrow("stop now");
  });

  it("returns done after close, also for a waiting next", async () => {
    const s = await EventStream.open(async () => hanging(""));
    const p = s.next();
    await s.close();
    expect(await p).toEqual({ done: true, value: undefined });
    await s.close();
  });

  it("does not send an event ID with a control character in Last-Event-ID", async () => {
    const ids: string[] = [];
    const s = await EventStream.open(async (last) => {
      ids.push(last);
      if (ids.length === 1) {
        return body(`retry: 1\n\nid: 5\ndata: {}\n\nid: a\u0001b\ndata: {}\n\n`);
      }
      return hanging("");
    });
    await s.next();
    await s.next();
    const p = s.next();
    await new Promise((r) => setTimeout(r, 300));
    await s.close();
    await p;
    expect(ids).toEqual(["", "5"]);
  });
});

describe("events of the fake daemon", () => {
  let fake: Fake;

  beforeAll(async () => {
    fake = await startFake("--events", "50ms", "--drop-events", "2");
  });

  afterAll(async () => {
    await fake?.stop();
  });

  it("connects again after the daemon drops the stream, and loses no event", async () => {
    const sp = Sandpit.connect({ host: fake.env.SANDPIT_HOST });
    let reconnects = 0;
    try {
      const s = await sp.events({ types: ["network.decision"], onReconnect: () => reconnects++ });
      const seqs: number[] = [];
      for await (const e of s) {
        expect(e.type).toBe("network.decision");
        seqs.push(e.seq);
        if (seqs.length === 4) {
          break;
        }
      }
      expect(reconnects).toBe(1);
      for (let i = 1; i < seqs.length; i++) {
        expect(seqs[i]).toBeGreaterThan(seqs[i - 1]);
      }
    } finally {
      await sp.close();
    }
  });
});
