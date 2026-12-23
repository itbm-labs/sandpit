import fc from "fast-check";
import { describe, expect, it } from "vitest";
import {
  Code,
  SandpitError,
  UnreachableError,
  codeForStatus,
  errorFromAnswer,
  errorFromOperation,
  isConflict,
  isForbidden,
  isNotFound,
  isNotImplemented,
  isSandpitError,
  isUnauthenticated,
  isUnreachable,
  statusForCode,
} from "../src/errors.js";
import type { Operation } from "../src/generated/types.js";
import { cleanLines, cleanText, goQuote, trimSpace } from "../src/text.js";

// unsafeChar returns the first control character, C1 control character,
// separator, lone surrogate or character that changes the direction of
// the text in s, or "" when there is none. keep lists the characters that
// are allowed.
function unsafeChar(s: string, keep = ""): string {
  const bidi = [0x061c, 0x200e, 0x200f, 0x2028, 0x2029, 0x202a, 0x202b, 0x202c, 0x202d, 0x202e, 0x2066, 0x2067, 0x2068, 0x2069];
  for (const ch of s) {
    const c = ch.codePointAt(0) ?? 0;
    if (keep.includes(ch)) {
      continue;
    }
    if (c < 0x20 || (c >= 0x7f && c <= 0x9f) || (c >= 0xd800 && c <= 0xdfff) || bidi.includes(c)) {
      return ch;
    }
  }
  return "";
}

describe("errorFromAnswer", () => {
  // This is TestErrorTextIsCleaned of the Go SDK.
  it("cleans the text of the daemon", () => {
    const body = JSON.parse(String.raw`{"code":"invalid_argument","message":"bad\u001b[2Jvalue\nline 2","hint":"try\u202eagain"}`);
    const e = errorFromAnswer(400, body);
    expect(e.apiMessage).toBe("bad [2Jvalue\nline 2");
    expect(e.hint).toBe("try again");
    expect(e.message).toBe("bad [2Jvalue\nline 2 (try again)");
    expect(e.code).toBe(Code.Invalid);
    expect(e.status).toBe(400);

    const plain = errorFromAnswer(502, "\x1b]0;title\x07" + "x".repeat(300));
    expect(plain.message).not.toContain("\x1b");
    expect(plain.message).not.toContain("\x07");
    expect(Buffer.byteLength(plain.apiMessage)).toBeLessThanOrEqual(300);
    expect(plain.code).toBe(Code.Internal);

    const long = errorFromAnswer(500, { code: Code.Internal, message: "y".repeat(10000) });
    expect(Buffer.byteLength(long.apiMessage)).toBeLessThanOrEqual(4096 + 3);
  });

  it("uses the status when the body is not an API error", () => {
    const e = errorFromAnswer(404, "");
    expect(e.code).toBe(Code.NotFound);
    expect(e.message).toBe("the daemon answered HTTP 404: Not Found");
    expect(errorFromAnswer(503, { other: 1 }).message).toBe('the daemon answered HTTP 503: {"other":1}');
    expect(errorFromAnswer(409, undefined).code).toBe(Code.Conflict);
    expect(errorFromAnswer(200, undefined).message).toBe("unexpected answer from the daemon (HTTP 200)");
  });

  it("keeps the reason", () => {
    const e = errorFromAnswer(403, { code: "forbidden", message: "no", reason: "insufficient_scope\u001b" });
    expect(e.reason).toBe("insufficient_scope");
    expect(isForbidden(e)).toBe(true);
  });

  it("never lets the text of the daemon change the terminal", () => {
    fc.assert(
      fc.property(fc.string({ unit: "binary", maxLength: 300 }), fc.string({ unit: "binary", maxLength: 300 }), (message, hint) => {
        const e = errorFromAnswer(400, { code: "x", message: message || "m", hint });
        expect(unsafeChar(e.message, "\n\t")).toBe("");
        const p = errorFromAnswer(500, message);
        expect(unsafeChar(p.message)).toBe("");
      }),
    );
  });
});

describe("errorFromOperation", () => {
  const op = (error?: Operation["error"]): Operation =>
    ({ id: "op-1", kind: "sandbox.create", state: "failed", error }) as unknown as Operation;

  it("uses the error of the operation", () => {
    const e = errorFromOperation(op({ code: "conflict", message: "name\u0007 in use", hint: "pick another" }));
    expect(e.status).toBe(409);
    expect(e.code).toBe(Code.Conflict);
    expect(e.apiMessage).toBe("name  in use");
    expect(e.hint).toBe("pick another");
    expect(e.operation?.id).toBe("op-1");
    expect(isConflict(e)).toBe(true);
  });

  it("works with no error", () => {
    const e = errorFromOperation(op());
    expect(e.code).toBe(Code.Internal);
    expect(e.message).toBe("operation sandbox.create failed");
    expect(errorFromOperation(op({ code: "internal", message: "" })).message).toBe("the operation failed");
  });
});

describe("codes", () => {
  it("maps codes and statuses both ways", () => {
    for (const code of Object.values(Code)) {
      expect(codeForStatus(statusForCode(code))).toBe(code);
    }
    expect(codeForStatus(418)).toBe(Code.Internal);
    expect(statusForCode("other")).toBe(500);
  });

  it("has helpers for each code", () => {
    const e = (code: string) => new SandpitError({ status: statusForCode(code), code, message: "m" });
    expect(isNotFound(e(Code.NotFound))).toBe(true);
    expect(isNotFound(e(Code.Conflict))).toBe(false);
    expect(isNotImplemented(e(Code.NotImplemented))).toBe(true);
    expect(isUnauthenticated(e(Code.Unauthenticated))).toBe(true);
    expect(isSandpitError(e(Code.Internal))).toBe(true);
    expect(isSandpitError(new Error("x"))).toBe(false);
    expect(isNotFound(new Error("not_found"))).toBe(false);
  });

  it("gives the text of the Go SDK for a missing socket", () => {
    const cause = Object.assign(new Error("connect ENOENT /x.sock"), { code: "ENOENT" });
    const e = new UnreachableError("/x.sock", cause);
    expect(e.message).toBe("cannot connect to the Sandpit daemon at /x.sock: the socket does not exist");
    expect(e.cause).toBe(cause);
    expect(isUnreachable(e)).toBe(true);
  });
});

describe("cleanText", () => {
  it("replaces control and direction characters with spaces", () => {
    expect(cleanText("a\u0000b\u009bc\u202ed\u2028e", 100)).toBe("a b c d e");
    expect(cleanText("  a\tb\n ", 100)).toBe("a b");
    expect(cleanLines(" a\tb\nc\r\n ", 100)).toBe("a\tb\nc");
    expect(cleanText("\ud800x", 100)).toBe("x");
  });

  it("stops after max bytes", () => {
    expect(cleanText("abcdef", 3)).toBe("abc...");
    expect(cleanText("ééé", 4)).toBe("éé...");
    expect(cleanText("abc", 3)).toBe("abc");
  });

  it("has no unsafe character and no more than max+3 bytes", () => {
    fc.assert(
      fc.property(fc.string({ unit: "binary", maxLength: 400 }), fc.integer({ min: 0, max: 300 }), (s, max) => {
        const out = cleanText(s, max);
        expect(unsafeChar(out)).toBe("");
        expect(Buffer.byteLength(out)).toBeLessThanOrEqual(max + 3);
        const lines = cleanLines(s, max);
        expect(unsafeChar(lines, "\n\t")).toBe("");
        expect(Buffer.byteLength(lines)).toBeLessThanOrEqual(max + 3);
      }),
      { numRuns: 1000 },
    );
  });
});

describe("trimSpace", () => {
  it("removes the white space of Go", () => {
    expect(trimSpace("\u00a0\t x \u3000\n")).toBe("x");
    // Go keeps U+FEFF.
    expect(trimSpace("\ufeffx")).toBe("\ufeffx");
  });
});

describe("goQuote", () => {
  it("quotes as Go's %q does", () => {
    expect(goQuote("a\"b\\c")).toBe(String.raw`"a\"b\\c"`);
    expect(goQuote("\u0000\u0007\t\n\u007f")).toBe(String.raw`"\x00\a\t\n\x7f"`);
    expect(goQuote("é😀")).toBe('"é😀"');
    expect(goQuote("\u202e\u0085")).toBe(String.raw`"\u202e\u0085"`);
    expect(goQuote("\u{e0001}")).toBe(String.raw`"\U000e0001"`);
  });
});
