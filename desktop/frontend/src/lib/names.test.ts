import { describe, expect, it } from "vitest";
import { defaultName, nameProblem } from "./names.ts";

describe("nameProblem", () => {
  it("takes the names that the daemon takes", () => {
    for (const n of ["", "ab", "a1", "Claude-Web.App", "a".repeat(63), "1.2", "0123456789a", "0123456789ABC"]) {
      expect(nameProblem(n), n).toBe("");
    }
  });

  it("tells what to change", () => {
    expect(nameProblem("a")).toBe("The name must have 2 to 63 characters.");
    expect(nameProblem("a".repeat(64))).toBe("The name must have 2 to 63 characters.");
    for (const n of ["my box", "a_b", "é1", "a/b", "ab\n", "a\u202eb"]) {
      expect(nameProblem(n), n).toBe("Use only letters, digits, hyphens and periods.");
    }
    for (const n of ["-ab", "ab-", "a..b", ".ab", "ab.", "a.-b"]) {
      expect(nameProblem(n), n).toContain("with a letter or a digit");
    }
    expect(nameProblem("Global")).toBe("The name Global is reserved. Use another name.");
    expect(nameProblem("0123456789ab")).toContain("looks like a sandbox ID");
  });
});

describe("defaultName", () => {
  // The values come from the daemon (TestDefaultName and TestSanitizeName in internal/sandbox).
  it("gives the name of the daemon", () => {
    expect(defaultName("claude", "/home/dev/src/webapp/")).toBe("claude-webapp");
    expect(defaultName("codex", "C:\\Users\\dev\\docs")).toBe("codex-docs");
    expect(defaultName("shell", "")).toBe("shell-mountless");
    expect(defaultName("claude", "/w/My App (2)")).toBe("claude-my-app-2");
    expect(defaultName("claude", "/w/app.v2")).toBe("claude-app.v2");
    expect(defaultName("claude", "/w/日本")).toBe("claude");
    expect(defaultName("claude", "/")).toBe("claude");
    expect(defaultName("claude", `/w/${"x".repeat(80)}`)).toBe(`claude-${"x".repeat(51)}`);
  });
});
