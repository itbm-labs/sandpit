// @vitest-environment node

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { matchesHost, parseAddr, parseHostPattern } from "./hostPattern.ts";

interface Case {
  pattern: string;
  host?: string;
  ip?: string;
  port: number;
  match: boolean;
}

const repo = join(__dirname, "..", "..", "..", "..");
const cases = JSON.parse(readFileSync(join(repo, "internal", "policy", "testdata", "patterns.json"), "utf8")) as Case[];

describe("the host patterns", () => {
  // The tests of the daemon read the same file.
  it.each(cases)("$pattern with $host $ip and port $port", (c) => {
    const p = parseHostPattern(c.pattern);
    expect(p).not.toBeNull();
    expect(matchesHost(p!, c)).toBe(c.match);
  });

  it("knows a text that is not a pattern", () => {
    for (const s of ["", " ", ":443", "a.*.b", "*", "*.", "**.", "a b", "a:0", "a:99999", "a:x", "10.0.0.0/33", "10.0.0/8", "[::1", "[::1]:", "1:2:3", "x/8"]) {
      expect(parseHostPattern(s), s).toBeNull();
    }
  });

  it("reads each form of an address", () => {
    expect(parseAddr("::ffff:1.2.3.4")).toEqual(parseAddr("1.2.3.4"));
    expect(parseAddr("2001:DB8:0:0:0:0:0:1")).toEqual(parseAddr("2001:db8::1%eth0"));
    expect(parseAddr("::")).toEqual({ bits: 128, value: 0n });
    for (const s of ["1.2.3", "1.2.3.256", "01.2.3.4", "1::2::3", ":::", "1:2:3:4:5:6:7", "1:2:3:4:5:6:7:8:9", "12345::", "::1.2.3", "example.com", ""]) {
      expect(parseAddr(s), s).toBeNull();
    }
  });

  // The host of a record comes from a guest.
  it("stops at no text", () => {
    const parts = ["*", "**", ".", ":", "/", "[", "]", "a", "é", "0", "255", "ffff", "::", "%", "@", "?", "#", " ", "\u0000", "\u202e", "443", "-"];
    let seed = 11;
    const rnd = (n: number) => {
      seed = (Math.imul(seed, 1103515245) + 12345) & 0x7fffffff;
      return (seed >> 8) % n;
    };
    const text = () => Array.from({ length: rnd(8) }, () => parts[rnd(parts.length)]).join("");
    for (let i = 0; i < 5000; i++) {
      const p = parseHostPattern(text());
      if (p) {
        expect(typeof matchesHost(p, { host: text(), ip: text(), port: rnd(70000) })).toBe("boolean");
      }
    }
  });
});
