import { describe, expect, it } from "vitest";
import { cleanText, cleanTextFull, ELLIPSIS, hasUnsafe, isUnsafe, MaxScan, REPLACEMENT } from "./text.ts";

describe("cleanText", () => {
  it("keeps plain text", () => {
    expect(cleanText("claude-sandpit")).toBe("claude-sandpit");
    expect(cleanText("/home/dev/src/sandpit", 1024)).toBe("/home/dev/src/sandpit");
    expect(cleanText("Größe ünd 日本語 😀")).toBe("Größe ünd 日本語 😀");
  });

  it("keeps HTML as text", () => {
    const html = "<img src=x onerror=alert(1)>";
    expect(cleanText(html)).toBe(html);
  });

  it("replaces control characters", () => {
    expect(cleanText("a\u0000b\u0007c\u001bd\u007fe\u0085f\u009bg")).toBe(
      `a${REPLACEMENT}b${REPLACEMENT}c${REPLACEMENT}d${REPLACEMENT}e${REPLACEMENT}f${REPLACEMENT}g`,
    );
    expect(cleanText("line1\nline2\tx\r")).toBe(`line1${REPLACEMENT}line2${REPLACEMENT}x${REPLACEMENT}`);
  });

  it("keeps line feeds and tabs in multiline mode", () => {
    expect(cleanText("line1\nline2\tx\r", { multiline: true })).toBe(`line1\nline2\tx${REPLACEMENT}`);
  });

  it("replaces bidi controls and invisible characters", () => {
    for (const cp of [0x061c, 0x200b, 0x200e, 0x200f, 0x2028, 0x2029, 0x202a, 0x202b, 0x202c, 0x202d, 0x202e, 0x2066, 0x2067, 0x2068, 0x2069, 0xfeff, 0x00ad]) {
      const ch = String.fromCodePoint(cp);
      expect(cleanText(`a${ch}b`), cp.toString(16)).toBe(`a${REPLACEMENT}b`);
      expect(isUnsafe(cp)).toBe(true);
    }
    expect(cleanText("invoice-\u202Efdp.exe")).toBe(`invoice-${REPLACEMENT}fdp.exe`);
  });

  it("replaces tag characters, which hide text", () => {
    for (const cp of [0xe0001, 0xe0020, 0xe0041, 0xe007f]) {
      expect(isUnsafe(cp), cp.toString(16)).toBe(true);
    }
    expect(cleanText("git\u{E0068}hub.com")).toBe(`git${REPLACEMENT}hub.com`);
    expect(isUnsafe(0xe0080)).toBe(false);
  });

  it("replaces lone surrogates but keeps pairs", () => {
    expect(cleanText("a\ud800b")).toBe(`a${REPLACEMENT}b`);
    expect(cleanText("a\udc00")).toBe(`a${REPLACEMENT}`);
    expect(cleanText("😀")).toBe("😀");
  });

  it("cuts long text and ends it with an ellipsis", () => {
    const r = cleanTextFull("abcdefghij", { max: 5 });
    expect(r.text).toBe(`abcd${ELLIPSIS}`);
    expect(Array.from(r.text)).toHaveLength(5);
    expect(r.full).toBe("abcdefghij");
    expect(r.cut).toBe(true);
    expect(cleanText("abcde", 5)).toBe("abcde");
    expect(cleanText("😀😀😀😀😀😀", 3)).toBe(`😀😀${ELLIPSIS}`);
    expect(cleanText("a".repeat(10_000))).toHaveLength(256);
  });

  it("reads at most MaxScan characters of a very long value", () => {
    const r = cleanTextFull("y".repeat(1_000_000), { max: 10 });
    expect(r.cut).toBe(true);
    expect(r.full.length).toBe(MaxScan);
    expect(r.text).toBe(`${"y".repeat(9)}${ELLIPSIS}`);
    const exact = cleanTextFull("z".repeat(MaxScan), { max: MaxScan });
    expect(exact.cut).toBe(false);
    const big = cleanTextFull("z".repeat(MaxScan + 5), { max: MaxScan });
    expect(big.cut).toBe(true);
    expect(big.text.length).toBe(MaxScan);
  });

  it("takes only strings", () => {
    expect(cleanText(undefined)).toBe("");
    expect(cleanText(null)).toBe("");
    expect(cleanText(42)).toBe("");
    expect(cleanText({ toString: () => "x" })).toBe("");
  });

  it("tells what it changed", () => {
    expect(cleanTextFull("ok").replaced).toBe(false);
    expect(cleanTextFull("o\u0000k").replaced).toBe(true);
  });

  it("finds unsafe characters", () => {
    expect(hasUnsafe("/home/dev/src")).toBe(false);
    expect(hasUnsafe("/home/\u202Edev")).toBe(true);
    expect(hasUnsafe("a\nb")).toBe(true);
    expect(hasUnsafe("a\nb", true)).toBe(false);
  });

  it("never returns an unsafe character for any code point", () => {
    let all = "";
    for (let cp = 0; cp < 0x3000; cp++) {
      all += String.fromCodePoint(cp);
    }
    all += "\uFEFF\uFFF9\uFFFA\uFFFB";
    const out = cleanText(all, 100_000);
    expect(hasUnsafe(out)).toBe(false);
  });
});
