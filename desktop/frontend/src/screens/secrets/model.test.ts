// The rules of the credential helpers in the Secrets screen that do not
// need React.

import { describe, expect, it } from "vitest";
import { helperCache, helperKeyProblem, isHelperSecret, MaxHelperCache, MaxHelperKey, MinHelperCache } from "./model.ts";

describe("credential helpers", () => {
  it("checks the key of a helper", () => {
    expect(helperKeyProblem("work/jira")).toBe("");
    expect(helperKeyProblem("op://Work/Jira token/password")).toBe("");
    expect(helperKeyProblem("secret/data/jira#token")).toBe("");
    expect(helperKeyProblem("clé/ünïcode")).toBe("");
    expect(helperKeyProblem("")).toContain("Type the key");
    expect(helperKeyProblem("a\nb")).toContain("printable characters");
    expect(helperKeyProblem("a\tb")).toContain("printable characters");
    expect(helperKeyProblem("a\u202Eb")).toContain("printable characters");
    expect(helperKeyProblem("k".repeat(MaxHelperKey))).toBe("");
    expect(helperKeyProblem("k".repeat(MaxHelperKey + 1))).toContain(`1 to ${MaxHelperKey} bytes`);
    // A key of 2048 characters of 3 bytes each is too long.
    expect(helperKeyProblem("€".repeat(2048))).toContain("bytes");
  });

  it("reads the cache time", () => {
    expect(helperCache("")).toEqual({ seconds: 0, problem: "" });
    expect(helperCache(" 0 ")).toEqual({ seconds: 0, problem: "" });
    expect(helperCache(String(MinHelperCache))).toEqual({ seconds: MinHelperCache, problem: "" });
    expect(helperCache(String(MaxHelperCache))).toEqual({ seconds: MaxHelperCache, problem: "" });
    for (const bad of ["5", "86401", "-10", "1e3", "ten", "10.5"]) {
      expect(helperCache(bad).problem, bad).toContain("The cache time must be empty");
      expect(helperCache(bad).seconds).toBe(0);
    }
  });

  it("knows the secrets of a helper", () => {
    expect(isHelperSecret({ helper: "pass" })).toBe(true);
    expect(isHelperSecret({ helper: "" })).toBe(false);
    expect(isHelperSecret({})).toBe(false);
    expect(isHelperSecret(undefined)).toBe(false);
  });
});
