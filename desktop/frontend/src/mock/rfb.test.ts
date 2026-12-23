// The fake RFB server of the mock: the handshake, the updates in each
// pixel format, the input record and the errors of the client.

import { describe, expect, it } from "vitest";
import { FakeRFBServer, keyText } from "./rfb.ts";

const enc = new TextEncoder();

function server(width = 64, height = 48) {
  const out: Uint8Array[] = [];
  let closed = 0;
  const srv = new FakeRFBServer({ width, height, name: "sandbox:99", send: (b) => out.push(b.slice()), close: () => closed++ });
  return { srv, out, closed: () => closed };
}

/** handshake runs the handshake of RFB 3.8 with the security type None. */
function handshake(srv: FakeRFBServer, out: Uint8Array[]): Uint8Array {
  srv.start();
  expect(new TextDecoder().decode(out[0])).toBe("RFB 003.008\n");
  srv.receive(enc.encode("RFB 003.008\n"));
  expect(Array.from(out[1])).toEqual([1, 1]);
  srv.receive(Uint8Array.of(1));
  expect(Array.from(out[2])).toEqual([0, 0, 0, 0]);
  srv.receive(Uint8Array.of(1));
  const init = out[3];
  out.length = 0;
  return init;
}

function update(x: number, y: number, w: number, h: number, incremental = false): Uint8Array {
  const b = new Uint8Array(10);
  const v = new DataView(b.buffer);
  b[0] = 3;
  b[1] = incremental ? 1 : 0;
  v.setUint16(2, x);
  v.setUint16(4, y);
  v.setUint16(6, w);
  v.setUint16(8, h);
  return b;
}

function key(keysym: number, down: boolean): Uint8Array {
  const b = new Uint8Array(8);
  b[0] = 4;
  b[1] = down ? 1 : 0;
  new DataView(b.buffer).setUint32(4, keysym);
  return b;
}

function pointer(mask: number, x: number, y: number): Uint8Array {
  const b = new Uint8Array(6);
  const v = new DataView(b.buffer);
  b[0] = 5;
  b[1] = mask;
  v.setUint16(2, x);
  v.setUint16(4, y);
  return b;
}

describe("FakeRFBServer", () => {
  it("sends the size, the pixel format and the name in ServerInit", () => {
    const { srv, out } = server(800, 600);
    const init = handshake(srv, out);
    const v = new DataView(init.buffer);
    expect([v.getUint16(0), v.getUint16(2)]).toEqual([800, 600]);
    expect(init[4]).toBe(32);
    expect(init[7]).toBe(1);
    expect(v.getUint32(20)).toBe("sandbox:99".length);
    expect(new TextDecoder().decode(init.subarray(24))).toBe("sandbox:99");
  });

  it("takes the handshake in pieces and in one message", () => {
    const { srv, out } = server();
    srv.start();
    srv.receive(enc.encode("RFB 00"));
    expect(out.length).toBe(1);
    const rest = new Uint8Array([...enc.encode("3.008\n"), 1, 1]);
    srv.receive(rest);
    expect(out.length).toBe(4);
    expect(out[3].length).toBe(24 + "sandbox:99".length);
  });

  it("sends a full update as Raw pixels", () => {
    const { srv, out } = server();
    handshake(srv, out);
    srv.receive(update(0, 0, 2, 1));
    expect(out.length).toBe(1);
    const u = out[0];
    const v = new DataView(u.buffer);
    expect(u[0]).toBe(0);
    expect(v.getUint16(2)).toBe(1);
    expect([v.getUint16(4), v.getUint16(6), v.getUint16(8), v.getUint16(10), v.getInt32(12)]).toEqual([0, 0, 2, 1, 0]);
    // Little endian BGRX: the colour of the top left pixel.
    const [r, g, b] = srv.pixel(0, 0);
    expect(Array.from(u.subarray(16, 20))).toEqual([b, g, r, 0]);
  });

  it("clips an update to the screen", () => {
    const { srv, out } = server(10, 10);
    handshake(srv, out);
    srv.receive(update(8, 8, 100, 100));
    const v = new DataView(out[0].buffer);
    expect([v.getUint16(8), v.getUint16(10)]).toEqual([2, 2]);
  });

  it("uses the pixel format of the client", () => {
    const { srv, out } = server();
    handshake(srv, out);
    // 16 bits, big endian, RGB565.
    const pf = new Uint8Array(20);
    const v = new DataView(pf.buffer);
    pf[0] = 0;
    pf[4] = 16;
    pf[5] = 16;
    pf[6] = 1;
    pf[7] = 1;
    v.setUint16(8, 31);
    v.setUint16(10, 63);
    v.setUint16(12, 31);
    pf[14] = 11;
    pf[15] = 5;
    pf[16] = 0;
    srv.receive(pf);
    srv.receive(Uint8Array.of(2, 0, 0, 2, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0x21));
    srv.receive(update(0, 0, 1, 1));
    expect(out[0].length).toBe(16 + 2);
    const [r, g, b] = srv.pixel(0, 0);
    const p = new DataView(out[0].buffer).getUint16(16, false);
    expect(p).toBe((Math.round((r * 31) / 255) << 11) | (Math.round((g * 63) / 255) << 5) | Math.round((b * 31) / 255));
  });

  it("answers an incremental request when the screen changes", () => {
    const { srv, out } = server(200, 160);
    handshake(srv, out);
    srv.receive(update(0, 0, 200, 160, true));
    expect(out.length).toBe(0);
    srv.receive(key(0x61, true));
    expect(out.length).toBe(1);
    srv.receive(key(0x61, false));
    expect(out.length).toBe(1);
    srv.receive(pointer(1, 150, 150));
    srv.receive(pointer(0, 150, 150));
    // No request waits, so no update.
    expect(out.length).toBe(1);
    srv.receive(update(0, 0, 200, 160, true));
    expect(out.length).toBe(2);
    expect(srv.pixel(150, 150)).toEqual([0xf0, 0x8a, 0x24]);
  });

  it("records keys, clicks and clipboard messages", () => {
    const { srv, out } = server();
    handshake(srv, out);
    srv.receive(new Uint8Array([...key(0x68, true), ...key(0x68, false), ...key(0xff0d, true), ...key(0x010020ac, true)]));
    srv.receive(pointer(1, 3, 4));
    srv.receive(pointer(1, 5, 6));
    srv.receive(pointer(0, 5, 6));
    srv.receive(Uint8Array.of(6, 0, 0, 0, 0, 0, 0, 2, 0x68, 0x69));
    expect(srv.input.keys.length).toBe(4);
    expect(keyText(srv.input.keys)).toBe("h\n€");
    expect(srv.input.clicks).toEqual([{ x: 3, y: 4 }]);
    expect(srv.input.cutText).toBe(1);
  });

  it("ends the connection on a message that it does not know", () => {
    const { srv, out, closed } = server();
    handshake(srv, out);
    srv.receive(Uint8Array.of(99));
    expect(closed()).toBe(1);
    srv.receive(update(0, 0, 1, 1));
    expect(out.length).toBe(0);
  });

  it("ends the connection on a bad version or security type", () => {
    const a = server();
    a.srv.start();
    a.srv.receive(enc.encode("HTTP/1.1 200"));
    expect(a.closed()).toBe(1);
    const b = server();
    b.srv.start();
    b.srv.receive(enc.encode("RFB 003.008\n"));
    b.srv.receive(Uint8Array.of(2));
    expect(b.closed()).toBe(1);
  });
});

describe("keyText", () => {
  it("writes the pressed characters", () => {
    expect(
      keyText([
        { keysym: 0x61, down: true },
        { keysym: 0x61, down: false },
        { keysym: 0xff09, down: true },
        { keysym: 0xffe3, down: true },
        { keysym: 0x0101f600, down: true },
      ]),
    ).toBe("a\t😀");
  });
});
