// A small RFB (VNC) server for the mock build and the tests. The mock
// display stream (index.ts) runs it for each display session, so that
// noVNC in the Display tab has a screen to draw:
//
//   - RFB 3.8 with the security type None. It sends only Raw rectangles,
//     in the pixel format that the client asks for (8, 16 or 32 bits for
//     each pixel, true colour).
//   - The screen is a desktop with one window. Each typed character adds a
//     block to the window, Return starts a new line, and each click adds a
//     dot. The server records the key and pointer events in input.
//   - An incremental update request waits until the screen changes, as in
//     a real server, so the client does not poll in a busy loop.
//
// The server reads only the client messages of RFB 3.8 that noVNC sends,
// and ends the connection on any other message.

/** PixelFormat is the pixel format of the client. */
export interface PixelFormat {
  bpp: number;
  bigEndian: boolean;
  redMax: number;
  greenMax: number;
  blueMax: number;
  redShift: number;
  greenShift: number;
  blueShift: number;
}

/** RFBInput are the input events that the server got. */
export interface RFBInput {
  keys: Array<{ keysym: number; down: boolean }>;
  clicks: Array<{ x: number; y: number }>;
  /** cutText counts the clipboard messages of the client. */
  cutText: number;
}

export interface FakeRFBOptions {
  width: number;
  height: number;
  name: string;
  /** send sends bytes to the client. */
  send: (b: Uint8Array) => void;
  /** close ends the connection, after an error of the client. */
  close?: () => void;
  /** input gets the input events. The default is a new record. */
  input?: RFBInput;
}

type RGB = [number, number, number];

const background: RGB = [0x1f, 0x4e, 0x79];
const windowBody: RGB = [0xf3, 0xf4, 0xf6];
const titleBar: RGB = [0x33, 0x40, 0x4d];
const textColour: RGB = [0x1d, 0x23, 0x2b];
const clickColour: RGB = [0xf0, 0x8a, 0x24];

const defaultFormat: PixelFormat = {
  bpp: 32,
  bigEndian: false,
  redMax: 255,
  greenMax: 255,
  blueMax: 255,
  redShift: 16,
  greenShift: 8,
  blueShift: 0,
};

interface Rect {
  x: number;
  y: number;
  w: number;
  h: number;
}

/** Keysyms that the server reads. */
const XK_Return = 0xff0d;
const XK_BackSpace = 0xff08;

/** FakeRFBServer is the server side of one RFB connection. */
export class FakeRFBServer {
  readonly width: number;
  readonly height: number;
  readonly name: string;
  readonly input: RFBInput;
  private readonly opts: FakeRFBOptions;
  private readonly fb: Uint8Array;
  private phase: "version" | "security" | "init" | "normal" | "closed" = "version";
  private buf = new Uint8Array(0);
  private pf: PixelFormat = { ...defaultFormat };
  private pending: Rect | null = null;
  private dirty: Rect | null = null;
  private buttons = 0;
  private cursor = { col: 0, row: 0 };
  private readonly win: Rect;

  constructor(opts: FakeRFBOptions) {
    this.opts = opts;
    this.width = Math.max(1, Math.min(4096, Math.floor(opts.width)));
    this.height = Math.max(1, Math.min(4096, Math.floor(opts.height)));
    this.name = opts.name;
    this.input = opts.input ?? { keys: [], clicks: [], cutText: 0 };
    this.fb = new Uint8Array(this.width * this.height * 3);
    this.win = {
      x: Math.round(this.width * 0.08),
      y: Math.round(this.height * 0.1),
      w: Math.round(this.width * 0.6),
      h: Math.round(this.height * 0.55),
    };
    this.drawDesktop();
  }

  /** start sends the protocol version of the server. */
  start(): void {
    this.opts.send(new TextEncoder().encode("RFB 003.008\n"));
  }

  /** close ends the connection. The server takes no more messages. */
  close(): void {
    this.phase = "closed";
  }

  /** pixel returns the colour of a pixel of the screen. */
  pixel(x: number, y: number): RGB {
    const i = (y * this.width + x) * 3;
    return [this.fb[i], this.fb[i + 1], this.fb[i + 2]];
  }

  /** receive takes bytes of the client. */
  receive(b: Uint8Array): void {
    if (this.closed()) {
      return;
    }
    const all = new Uint8Array(this.buf.length + b.length);
    all.set(this.buf);
    all.set(b, this.buf.length);
    let off = 0;
    for (;;) {
      const n = this.step(all.subarray(off));
      if (n <= 0) {
        break;
      }
      off += n;
      // step can end the connection.
      if (this.closed()) {
        return;
      }
    }
    this.buf = all.slice(off);
    // A client sends little data. Much data that the server cannot read
    // is an error.
    if (this.buf.length > 1 << 20) {
      this.fail();
    }
  }

  private closed(): boolean {
    return this.phase === "closed";
  }

  private fail(): void {
    this.phase = "closed";
    this.opts.close?.();
  }

  // step reads one message, and returns its length, or 0 when the bytes
  // do not hold a whole message.
  private step(b: Uint8Array): number {
    switch (this.phase) {
      case "version":
        if (b.length < 12) {
          return 0;
        }
        if (new TextDecoder().decode(b.subarray(0, 4)) !== "RFB ") {
          this.fail();
          return 0;
        }
        // One security type: None.
        this.opts.send(Uint8Array.of(1, 1));
        this.phase = "security";
        return 12;
      case "security":
        if (b.length < 1) {
          return 0;
        }
        if (b[0] !== 1) {
          this.fail();
          return 0;
        }
        this.opts.send(Uint8Array.of(0, 0, 0, 0));
        this.phase = "init";
        return 1;
      case "init":
        if (b.length < 1) {
          return 0;
        }
        this.opts.send(this.serverInit());
        this.phase = "normal";
        return 1;
      case "normal":
        return this.message(b);
      default:
        return 0;
    }
  }

  private serverInit(): Uint8Array {
    const name = new TextEncoder().encode(this.name);
    const out = new Uint8Array(24 + name.length);
    const v = new DataView(out.buffer);
    v.setUint16(0, this.width);
    v.setUint16(2, this.height);
    out.set(formatBytes(defaultFormat), 4);
    v.setUint32(20, name.length);
    out.set(name, 24);
    return out;
  }

  private message(b: Uint8Array): number {
    if (b.length < 1) {
      return 0;
    }
    const v = new DataView(b.buffer, b.byteOffset, b.byteLength);
    switch (b[0]) {
      case 0: // SetPixelFormat
        if (b.length < 20) {
          return 0;
        }
        this.setFormat(b.subarray(4, 20));
        return 20;
      case 2: {
        // SetEncodings: the server sends Raw rectangles only.
        if (b.length < 4) {
          return 0;
        }
        const n = 4 + 4 * v.getUint16(2);
        return b.length < n ? 0 : n;
      }
      case 3: {
        // FramebufferUpdateRequest
        if (b.length < 10) {
          return 0;
        }
        const r = clip({ x: v.getUint16(2), y: v.getUint16(4), w: v.getUint16(6), h: v.getUint16(8) }, this.width, this.height);
        if (b[1] === 0) {
          this.sendUpdate(r);
        } else {
          this.pending = r;
          this.flush();
        }
        return 10;
      }
      case 4: // KeyEvent
        if (b.length < 8) {
          return 0;
        }
        this.key(v.getUint32(4), b[1] !== 0);
        return 8;
      case 5: // PointerEvent
        if (b.length < 6) {
          return 0;
        }
        this.pointer(b[1], v.getUint16(2), v.getUint16(4));
        return 6;
      case 6: {
        // ClientCutText: the server reads it and drops the text.
        if (b.length < 8) {
          return 0;
        }
        const len = Math.abs(v.getInt32(4));
        if (b.length < 8 + len) {
          return 0;
        }
        this.input.cutText++;
        return 8 + len;
      }
      default:
        this.fail();
        return 0;
    }
  }

  private setFormat(b: Uint8Array): void {
    const v = new DataView(b.buffer, b.byteOffset, b.byteLength);
    const bpp = b[0];
    if (![8, 16, 32].includes(bpp) || b[3] === 0) {
      this.fail();
      return;
    }
    this.pf = {
      bpp,
      bigEndian: b[2] !== 0,
      redMax: v.getUint16(4),
      greenMax: v.getUint16(6),
      blueMax: v.getUint16(8),
      redShift: b[10],
      greenShift: b[11],
      blueShift: b[12],
    };
  }

  private key(keysym: number, down: boolean): void {
    this.input.keys.push({ keysym, down });
    if (!down) {
      return;
    }
    const cols = Math.max(1, Math.floor((this.win.w - 24) / 10));
    const rows = Math.max(1, Math.floor((this.win.h - 44) / 16));
    if (keysym === XK_Return) {
      this.cursor = { col: 0, row: (this.cursor.row + 1) % rows };
      return;
    }
    if (keysym === XK_BackSpace) {
      if (this.cursor.col > 0) {
        this.cursor.col--;
        this.fill(this.cell(), windowBody);
      }
      return;
    }
    // Only keys that type a character: Latin-1 and Unicode keysyms.
    if (!((keysym >= 0x20 && keysym <= 0xff) || (keysym >= 0x01000100 && keysym <= 0x0110ffff))) {
      return;
    }
    if (keysym !== 0x20) {
      const c = this.cell();
      this.fill({ x: c.x + 1, y: c.y + 2, w: 7, h: 11 }, textColour);
    }
    this.cursor.col++;
    if (this.cursor.col >= cols) {
      this.cursor = { col: 0, row: (this.cursor.row + 1) % rows };
    }
  }

  private cell(): Rect {
    return { x: this.win.x + 12 + this.cursor.col * 10, y: this.win.y + 34 + this.cursor.row * 16, w: 10, h: 16 };
  }

  private pointer(mask: number, x: number, y: number): void {
    const pressed = mask & 1 && !(this.buttons & 1);
    this.buttons = mask;
    if (!pressed) {
      return;
    }
    this.input.clicks.push({ x, y });
    this.fill({ x: x - 3, y: y - 3, w: 7, h: 7 }, clickColour);
  }

  private drawDesktop(): void {
    for (let y = 0; y < this.height; y++) {
      // A vertical gradient from the background colour to a darker one.
      const k = 1 - (0.35 * y) / this.height;
      const c: RGB = [Math.round(background[0] * k), Math.round(background[1] * k), Math.round(background[2] * k)];
      for (let x = 0; x < this.width; x++) {
        this.set(x, y, c);
      }
    }
    const w = this.win;
    this.fill({ x: w.x + 6, y: w.y + 6, w: w.w, h: w.h }, [0x14, 0x30, 0x4a]);
    this.fill(w, windowBody);
    this.fill({ x: w.x, y: w.y, w: w.w, h: 24 }, titleBar);
    this.fill({ x: w.x + w.w - 20, y: w.y + 7, w: 10, h: 10 }, [0xe0, 0x5a, 0x4f]);
    this.dirty = null;
  }

  private set(x: number, y: number, c: RGB): void {
    const i = (y * this.width + x) * 3;
    this.fb[i] = c[0];
    this.fb[i + 1] = c[1];
    this.fb[i + 2] = c[2];
  }

  private fill(r: Rect, c: RGB): void {
    const cr = clip(r, this.width, this.height);
    if (cr.w === 0 || cr.h === 0) {
      return;
    }
    for (let y = cr.y; y < cr.y + cr.h; y++) {
      for (let x = cr.x; x < cr.x + cr.w; x++) {
        this.set(x, y, c);
      }
    }
    this.dirty = this.dirty ? union(this.dirty, cr) : cr;
    this.flush();
  }

  // flush answers a waiting incremental request when the screen changed.
  private flush(): void {
    if (!this.pending || !this.dirty) {
      return;
    }
    const r = intersect(this.pending, this.dirty);
    if (!r) {
      return;
    }
    this.pending = null;
    this.dirty = null;
    this.sendUpdate(r);
  }

  private sendUpdate(r: Rect): void {
    const bytes = this.pf.bpp / 8;
    const out = new Uint8Array(4 + 12 + r.w * r.h * bytes);
    const v = new DataView(out.buffer);
    v.setUint16(2, 1);
    v.setUint16(4, r.x);
    v.setUint16(6, r.y);
    v.setUint16(8, r.w);
    v.setUint16(10, r.h);
    v.setInt32(12, 0);
    let off = 16;
    for (let y = r.y; y < r.y + r.h; y++) {
      for (let x = r.x; x < r.x + r.w; x++) {
        const i = (y * this.width + x) * 3;
        const p = this.encode(this.fb[i], this.fb[i + 1], this.fb[i + 2]);
        if (bytes === 4) {
          v.setUint32(off, p, !this.pf.bigEndian);
        } else if (bytes === 2) {
          v.setUint16(off, p, !this.pf.bigEndian);
        } else {
          out[off] = p;
        }
        off += bytes;
      }
    }
    this.opts.send(out);
  }

  private encode(r: number, g: number, b: number): number {
    const f = this.pf;
    const scale = (c: number, max: number) => Math.round((c * max) / 255);
    return ((scale(r, f.redMax) << f.redShift) | (scale(g, f.greenMax) << f.greenShift) | (scale(b, f.blueMax) << f.blueShift)) >>> 0;
  }
}

function formatBytes(f: PixelFormat): Uint8Array {
  const out = new Uint8Array(16);
  const v = new DataView(out.buffer);
  out[0] = f.bpp;
  out[1] = 24;
  out[2] = f.bigEndian ? 1 : 0;
  out[3] = 1;
  v.setUint16(4, f.redMax);
  v.setUint16(6, f.greenMax);
  v.setUint16(8, f.blueMax);
  out[10] = f.redShift;
  out[11] = f.greenShift;
  out[12] = f.blueShift;
  return out;
}

function clip(r: Rect, width: number, height: number): Rect {
  const x = Math.max(0, Math.min(width, r.x));
  const y = Math.max(0, Math.min(height, r.y));
  const x1 = Math.max(x, Math.min(width, r.x + r.w));
  const y1 = Math.max(y, Math.min(height, r.y + r.h));
  return { x, y, w: x1 - x, h: y1 - y };
}

function union(a: Rect, b: Rect): Rect {
  const x = Math.min(a.x, b.x);
  const y = Math.min(a.y, b.y);
  return { x, y, w: Math.max(a.x + a.w, b.x + b.w) - x, h: Math.max(a.y + a.h, b.y + b.h) - y };
}

function intersect(a: Rect, b: Rect): Rect | null {
  const x = Math.max(a.x, b.x);
  const y = Math.max(a.y, b.y);
  const x1 = Math.min(a.x + a.w, b.x + b.w);
  const y1 = Math.min(a.y + a.h, b.y + b.h);
  return x1 > x && y1 > y ? { x, y, w: x1 - x, h: y1 - y } : null;
}

/** keyText turns the recorded key presses into text: the characters of the Latin-1 and Unicode keysyms, and "\n" for Return. */
export function keyText(keys: ReadonlyArray<{ keysym: number; down: boolean }>): string {
  let out = "";
  for (const k of keys) {
    if (!k.down) {
      continue;
    }
    if (k.keysym === XK_Return) {
      out += "\n";
    } else if (k.keysym === 0xff09) {
      out += "\t";
    } else if (k.keysym >= 0x20 && k.keysym <= 0xff) {
      out += String.fromCodePoint(k.keysym);
    } else if (k.keysym >= 0x01000100 && k.keysym <= 0x0110ffff) {
      out += String.fromCodePoint(k.keysym - 0x01000000);
    }
  }
  return out;
}
