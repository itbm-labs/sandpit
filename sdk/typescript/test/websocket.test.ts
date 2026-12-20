// Tests of the WebSocket frame decoder and the message reader: property
// tests with fast-check, and the frames that the client must refuse.

import fc from "fast-check";
import { describe, expect, it } from "vitest";
import { RequestError } from "../src/index.js";
import {
  CloseCode,
  FrameDecoder,
  MessageReader,
  Opcode,
  WebSocketCloseError,
  WebSocketProtocolError,
  encodeFrame,
  type Message,
} from "../src/websocket.js";

// A generated data message and the sizes of its fragments.
interface GenMessage {
  text: boolean;
  data: Uint8Array;
  cuts: number[];
  pings: Uint8Array[];
}

const genMessage: fc.Arbitrary<GenMessage> = fc.record({
  text: fc.boolean(),
  data: fc.oneof(
    { weight: 4, arbitrary: fc.uint8Array({ maxLength: 300 }) },
    { weight: 1, arbitrary: fc.integer({ min: 0x10000 - 2, max: 0x10000 + 2 }).map((n) => new Uint8Array(n).fill(7)) },
  ),
  cuts: fc.array(fc.nat(), { maxLength: 3 }),
  pings: fc.array(fc.uint8Array({ maxLength: 125 }), { maxLength: 2 }),
});

// fragments cuts data at the points.
function fragments(data: Uint8Array, cuts: number[]): Uint8Array[] {
  const points = [...new Set(cuts.map((c) => c % (data.length + 1)))].sort((a, b) => a - b);
  const out: Uint8Array[] = [];
  let last = 0;
  for (const p of points) {
    out.push(data.subarray(last, p));
    last = p;
  }
  out.push(data.subarray(last));
  return out;
}

// encodeMessage writes m as frames, with the pings between the fragments.
// It returns the bytes and the messages that a reader must give.
function encodeMessage(m: GenMessage, mask: () => Uint8Array | undefined): { bytes: Buffer[]; want: Message[] } {
  const parts = fragments(m.data, m.cuts);
  const bytes: Buffer[] = [];
  const want: Message[] = [];
  parts.forEach((p, i) => {
    const opcode = i === 0 ? (m.text ? Opcode.Text : Opcode.Binary) : Opcode.Continuation;
    bytes.push(encodeFrame(opcode, p, { fin: i === parts.length - 1, mask: mask() }));
    const ping = m.pings[i];
    if (ping !== undefined && i < parts.length - 1) {
      bytes.push(encodeFrame(Opcode.Ping, ping, { mask: mask() }));
      want.push({ type: "ping", data: Buffer.from(ping) });
    }
  });
  want.push({ type: m.text ? "text" : "binary", data: Buffer.from(m.data) });
  return { bytes, want };
}

// readAll gives the chunks to a reader and returns the messages.
function readAll(r: MessageReader, chunks: Uint8Array[]): Message[] {
  const out: Message[] = [];
  for (const c of chunks) {
    r.push(c);
    for (let m = r.next(); m !== undefined; m = r.next()) {
      out.push(m);
    }
  }
  return out;
}

// split cuts b into chunks at the points.
function split(b: Buffer, points: number[]): Uint8Array[] {
  return fragments(b, points);
}

const maxMessage = 1 << 20;

describe("MessageReader", () => {
  for (const masked of [false, true]) {
    it(`reads the same messages for each fragmentation and each split of the bytes (masked: ${masked})`, () => {
      fc.assert(
        fc.property(
          fc.array(genMessage, { maxLength: 5 }),
          fc.array(fc.nat(), { maxLength: 20 }),
          fc.uint8Array({ minLength: 4, maxLength: 4 }),
          (messages, points, key) => {
            const mask = (): Uint8Array | undefined => (masked ? key : undefined);
            const bytes: Buffer[] = [];
            const want: Message[] = [];
            for (const m of messages) {
              const e = encodeMessage(m, mask);
              bytes.push(...e.bytes);
              want.push(...e.want);
            }
            bytes.push(encodeFrame(Opcode.Close, Buffer.from([0x03, 0xe8, 0x6f, 0x6b]), { mask: mask() }));
            want.push({ type: "close", code: 1000, reason: "ok" });
            const got = readAll(new MessageReader(maxMessage, { masked }), split(Buffer.concat(bytes), points));
            expect(got).toEqual(want);
          },
        ),
        { numRuns: 200 },
      );
    });
  }

  it("gives only frames or a WebSocketProtocolError for random bytes", () => {
    fc.assert(
      fc.property(fc.array(fc.uint8Array({ maxLength: 40 }), { maxLength: 8 }), fc.boolean(), (chunks, masked) => {
        const r = new MessageReader(64, { masked });
        try {
          readAll(r, chunks);
        } catch (err) {
          expect(err).toBeInstanceOf(WebSocketProtocolError);
          expect(err).toBeInstanceOf(RequestError);
          expect([CloseCode.ProtocolError, CloseCode.TooBig]).toContain((err as WebSocketProtocolError).closeCode);
        }
      }),
    );
  });

  // protocolError returns the close code of the error of the bytes.
  function protocolError(bytes: Uint8Array, max = 1000, masked = false): number {
    try {
      readAll(new MessageReader(max, { masked }), [bytes]);
    } catch (err) {
      expect(err).toBeInstanceOf(WebSocketProtocolError);
      return (err as WebSocketProtocolError).closeCode;
    }
    return 0;
  }

  const key = Uint8Array.of(1, 2, 3, 4);

  it("refuses a masked frame from the daemon, and a frame with no mask from a client", () => {
    expect(protocolError(encodeFrame(Opcode.Binary, Buffer.from("x"), { mask: key }))).toBe(CloseCode.ProtocolError);
    expect(protocolError(encodeFrame(Opcode.Binary, Buffer.from("x")), 1000, true)).toBe(CloseCode.ProtocolError);
  });

  it("refuses a reserved bit and an unknown opcode", () => {
    const f = encodeFrame(Opcode.Binary, Buffer.from("x"));
    for (const bit of [0x40, 0x20, 0x10]) {
      const b = Buffer.from(f);
      b[0] |= bit;
      expect(protocolError(b)).toBe(CloseCode.ProtocolError);
    }
    for (const op of [3, 4, 5, 6, 7, 0xb, 0xc, 0xf]) {
      expect(protocolError(encodeFrame(op, Buffer.from("x")))).toBe(CloseCode.ProtocolError);
    }
  });

  it("refuses a fragmented control frame and a control frame larger than 125 bytes", () => {
    expect(protocolError(encodeFrame(Opcode.Ping, Buffer.from("x"), { fin: false }))).toBe(CloseCode.ProtocolError);
    expect(protocolError(encodeFrame(Opcode.Ping, Buffer.alloc(126)))).toBe(CloseCode.ProtocolError);
    expect(protocolError(encodeFrame(Opcode.Close, Buffer.alloc(126)))).toBe(CloseCode.ProtocolError);
  });

  it("refuses a frame or a message larger than the limit with code 1009", () => {
    expect(protocolError(encodeFrame(Opcode.Binary, Buffer.alloc(11)), 10)).toBe(CloseCode.TooBig);
    const two = Buffer.concat([
      encodeFrame(Opcode.Binary, Buffer.alloc(6), { fin: false }),
      encodeFrame(Opcode.Continuation, Buffer.alloc(5)),
    ]);
    expect(protocolError(two, 10)).toBe(CloseCode.TooBig);
    // The decoder refuses the length before the payload comes.
    const head = encodeFrame(Opcode.Binary, Buffer.alloc(70_000)).subarray(0, 10);
    expect(protocolError(head, 1000)).toBe(CloseCode.TooBig);
  });

  it("refuses a 64-bit length with the high bit", () => {
    const b = Buffer.alloc(10);
    b[0] = 0x82;
    b[1] = 127;
    b[2] = 0x80;
    expect(protocolError(b)).toBe(CloseCode.ProtocolError);
  });

  it("refuses a continuation with no message and a new message before the last one ended", () => {
    expect(protocolError(encodeFrame(Opcode.Continuation, Buffer.from("x")))).toBe(CloseCode.ProtocolError);
    const b = Buffer.concat([
      encodeFrame(Opcode.Text, Buffer.from("a"), { fin: false }),
      encodeFrame(Opcode.Binary, Buffer.from("b")),
    ]);
    expect(protocolError(b)).toBe(CloseCode.ProtocolError);
  });

  it("reads the close frames", () => {
    const r = new MessageReader(100);
    expect(readAll(r, [encodeFrame(Opcode.Close, new Uint8Array(0))])).toEqual([{ type: "close", code: 1005, reason: "" }]);
    expect(protocolError(encodeFrame(Opcode.Close, Uint8Array.of(3)))).toBe(CloseCode.ProtocolError);
  });

  it("waits for the rest of a frame", () => {
    const f = encodeFrame(Opcode.Binary, Buffer.alloc(200, 1));
    const d = new FrameDecoder({ maxPayload: 1000 });
    for (let i = 0; i < f.length - 1; i++) {
      d.push(f.subarray(i, i + 1));
      expect(d.next()).toBeUndefined();
    }
    d.push(f.subarray(f.length - 1));
    expect(d.next()).toEqual({ fin: true, opcode: Opcode.Binary, payload: Buffer.alloc(200, 1) });
  });
});

describe("encodeFrame", () => {
  it("masks the payload and refuses a key that does not have 4 bytes", () => {
    const f = encodeFrame(Opcode.Binary, Buffer.from("abcd"), { mask: Uint8Array.of(1, 1, 1, 1) });
    expect(f[1] & 0x80).toBe(0x80);
    expect(Buffer.from(f.subarray(6)).toString()).toBe("`cbe");
    expect(() => encodeFrame(Opcode.Binary, Buffer.from("x"), { mask: Uint8Array.of(1) })).toThrow(TypeError);
  });
});

describe("WebSocketCloseError", () => {
  it("cleans the close reason", () => {
    const e = new WebSocketCloseError(1011, `bad\u001b[31m ${"x".repeat(400)}`);
    expect(e).toBeInstanceOf(RequestError);
    expect(e.reason).not.toContain("\u001b[");
    // At most 200 bytes, then "...".
    expect(Buffer.byteLength(e.reason)).toBeLessThanOrEqual(203);
    expect(e.reason.endsWith("...")).toBe(true);
    expect(e.message).toMatch(/^the daemon closed the WebSocket with code 1011: bad/);
    expect(new WebSocketCloseError(1006, "").message).toBe("the connection to the daemon closed with no WebSocket close frame");
  });
});
