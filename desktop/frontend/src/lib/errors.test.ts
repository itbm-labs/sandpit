import { CancelError } from "@wailsio/runtime/cancellable";
import { describe, expect, it, vi } from "vitest";
import { Codes, isCode, logFailure, toAppError } from "./errors.ts";

describe("toAppError", () => {
  it("reads the cause of a call error", () => {
    const err = new Error("raw go error with /secret/path", {
      cause: { code: "not_found", message: 'sandbox "x" not found', hint: "Run sandpit ls." },
    });
    expect(toAppError(err)).toEqual({ code: "not_found", message: 'sandbox "x" not found', hint: "Run sandpit ls." });
  });

  it("never shows the raw message of the error", () => {
    const e = toAppError(new Error("raw go error: token=abc"));
    expect(e.code).toBe(Codes.internal);
    expect(e.message).not.toContain("token");
    expect(e.message).toBe("The app could not complete the action.");
    expect(toAppError("a string").message).toBe("The app could not complete the action.");
    expect(toAppError(undefined).code).toBe(Codes.internal);
  });

  it("cleans the texts of the cause", () => {
    const e = toAppError({ cause: { code: "bad\u202Ecode", message: "a\u0007b", hint: 5 } });
    expect(e.code).toBe("bad\uFFFDcode");
    expect(e.message).toBe("a\uFFFDb");
    expect(e.hint).toBe("");
  });

  it("uses internal when the cause has no code", () => {
    expect(toAppError({ cause: { message: "boom" } })).toEqual({ code: Codes.internal, message: "boom", hint: "" });
  });

  it("ignores a cause with no message", () => {
    expect(toAppError({ cause: { code: "conflict" } }).code).toBe(Codes.internal);
  });

  it("treats a cancelled call as a conflict", () => {
    expect(toAppError(new CancelError("Promise cancelled.")).code).toBe(Codes.conflict);
  });

  it("compares codes", () => {
    expect(isCode({ code: "unavailable", message: "", hint: "" }, Codes.unavailable)).toBe(true);
    expect(isCode(null, Codes.unavailable)).toBe(false);
  });
});

describe("logFailure", () => {
  it("writes the kind of the error, never its text", () => {
    const spy = vi.spyOn(console, "error").mockImplementation(() => {});
    logFailure("a poll failed", new TypeError("token sk-secret-value"));
    logFailure("a poll failed", "token sk-secret-value");
    expect(spy.mock.calls).toEqual([["a poll failed (TypeError)"], ["a poll failed (string)"]]);
  });
});
