// Tests of the frames of the attach stream and of the detach keys:
// property tests with fast-check and the frames that the client refuses.

import fc from "fast-check";
import { describe, expect, it } from "vitest";
import {
  DEFAULT_DETACH_KEYS,
  Detacher,
  FrameType,
  MAX_ATTACH_FRAME,
  RequestError,
  decodeAttachFrame,
  encodeAttachFrame,
  parseExitPayload,
} from "../src/index.js";

// indexOf returns the index of the first n in h, or -1.
function indexOf(h: Uint8Array, n: Uint8Array): number {
  return Buffer.from(h).indexOf(Buffer.from(n));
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

describe("attach frames", () => {
  it("decodes each frame that it encodes", () => {
    fc.assert(
      fc.property(fc.integer({ min: 0, max: 255 }), fc.uint8Array({ maxLength: 2000 }), (type, payload) => {
        const f = decodeAttachFrame(encodeAttachFrame(type, payload));
        expect(f?.type).toBe(type);
        expect(Buffer.from(f!.payload)).toEqual(Buffer.from(payload));
      }),
    );
  });

  it("gives a frame, undefined or a RequestError for each message", () => {
    fc.assert(
      fc.property(fc.uint8Array({ maxLength: 64 }), (msg) => {
        const f = decodeAttachFrame(msg);
        if (msg.length === 0) {
          expect(f).toBeUndefined();
        } else {
          expect(f?.type).toBe(msg[0]);
        }
      }),
    );
  });

  it(`refuses a frame larger than ${MAX_ATTACH_FRAME} bytes`, () => {
    const payload = new Uint8Array(MAX_ATTACH_FRAME - 1);
    expect(encodeAttachFrame(FrameType.Stdin, payload)).toHaveLength(MAX_ATTACH_FRAME);
    expect(() => encodeAttachFrame(FrameType.Stdin, new Uint8Array(MAX_ATTACH_FRAME))).toThrow(RangeError);
    expect(() => decodeAttachFrame(new Uint8Array(MAX_ATTACH_FRAME + 1))).toThrow(RequestError);
    expect(() => encodeAttachFrame(256)).toThrow(TypeError);
    expect(() => encodeAttachFrame(-1)).toThrow(TypeError);
  });

  it("reads the exit code and refuses an exit frame that is not valid, with no payload in the error", () => {
    const enc = new TextEncoder();
    expect(parseExitPayload(enc.encode('{"exit_code":3}'))).toBe(3);
    expect(parseExitPayload(enc.encode('{"exit_code":-1,"more":true}'))).toBe(-1);
    const secret = "sandpit_secretvalue";
    for (const p of [secret, `["${secret}"]`, `{"exit_code":"${secret}"}`, '{"exit_code":1.5}', "null", "{}"]) {
      let err: unknown;
      try {
        parseExitPayload(enc.encode(p));
      } catch (e) {
        err = e;
      }
      expect(err, p).toBeInstanceOf(RequestError);
      expect((err as Error).message).toBe("bad exit frame from the daemon");
    }
  });
});

describe("Detacher", () => {
  it("sends the bytes before the first detach sequence, for each split of the input", () => {
    // A small alphabet makes partial matches common.
    const bytes = fc.uint8Array({ min: 1, max: 3, maxLength: 40 });
    fc.assert(
      fc.property(bytes, fc.uint8Array({ min: 1, max: 3, minLength: 1, maxLength: 4 }), fc.array(fc.nat(), { maxLength: 10 }), (input, keys, points) => {
        const d = new Detacher(keys);
        const out: number[] = [];
        let detached = false;
        for (const c of split(input, points)) {
          const r = d.feed(c);
          out.push(...r.out);
          if (r.detach) {
            detached = true;
            break;
          }
        }
        const at = indexOf(input, keys);
        if (at >= 0) {
          expect(detached).toBe(true);
          expect(Uint8Array.from(out)).toEqual(input.subarray(0, at));
        } else {
          expect(detached).toBe(false);
          out.push(...d.flush());
          expect(Uint8Array.from(out)).toEqual(input);
        }
      }),
      { numRuns: 500 },
    );
  });

  it("finds the default keys of Docker", () => {
    const d = new Detacher(DEFAULT_DETACH_KEYS);
    expect(d.feed(Uint8Array.of(0x61, 0x10))).toEqual({ out: Uint8Array.of(0x61), detach: false });
    expect(d.feed(Uint8Array.of(0x10))).toEqual({ out: Uint8Array.of(0x10), detach: false });
    expect(d.feed(Uint8Array.of(0x11, 0x62))).toEqual({ out: new Uint8Array(0), detach: true });
  });

  it("sends each byte with no keys, and refuses more than 32 keys", () => {
    const b = Uint8Array.of(0x10, 0x11);
    expect(new Detacher().feed(b)).toEqual({ out: b, detach: false });
    expect(() => new Detacher(new Uint8Array(33))).toThrow(RangeError);
  });
});
