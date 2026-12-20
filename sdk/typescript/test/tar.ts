// This file has tar helpers for the tests and the e2e tests. The SDK does
// not read or write tar entries: the caller does.

/** tarOf returns a tar stream with one file (mode 0644). */
export function tarOf(name: string, data: string): Buffer {
  const body = Buffer.from(data, "utf8");
  const h = Buffer.alloc(512);
  h.write(name, 0, "utf8");
  h.write("0000644\0", 100);
  h.write("0000000\0", 108);
  h.write("0000000\0", 116);
  h.write(body.length.toString(8).padStart(11, "0") + "\0", 124);
  h.write("00000000000\0", 136);
  h.write("        ", 148);
  h.write("0", 156);
  h.write("ustar\0" + "00", 257);
  let sum = 0;
  for (const b of h) {
    sum += b;
  }
  h.write(sum.toString(8).padStart(6, "0") + "\0 ", 148);
  const pad = Buffer.alloc((512 - (body.length % 512)) % 512);
  return Buffer.concat([h, body, pad, Buffer.alloc(1024)]);
}

/**
 * tarFiles returns the regular files of a tar stream by name. It reads
 * only the ustar headers that the tests need.
 */
export function tarFiles(tar: Buffer): Map<string, Buffer> {
  const out = new Map<string, Buffer>();
  let off = 0;
  while (off + 512 <= tar.length) {
    const h = tar.subarray(off, off + 512);
    if (h.every((b) => b === 0)) {
      break;
    }
    const field = (start: number, len: number): string => h.subarray(start, start + len).toString("utf8").replace(/\0.*$/s, "");
    const prefix = field(345, 155);
    const name = prefix !== "" ? `${prefix}/${field(0, 100)}` : field(0, 100);
    const size = parseInt(field(124, 12).trim() || "0", 8);
    const type = field(156, 1);
    off += 512;
    if (type === "0" || type === "") {
      out.set(name, Buffer.from(tar.subarray(off, off + size)));
    }
    off += Math.ceil(size / 512) * 512;
  }
  return out;
}
