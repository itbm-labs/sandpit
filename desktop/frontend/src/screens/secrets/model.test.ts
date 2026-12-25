// The rules of the Secrets screen that do not need React: the texts of a
// secret, and the credential helpers.

import { describe, expect, it } from "vitest";
import {
  helperCache,
  helperKeyProblem,
  isHelperSecret,
  MaxHelperCache,
  MaxHelperKey,
  MinHelperCache,
  scopeLabel,
  secretProblem,
} from "./model.ts";
import { type api } from "../../lib/services.ts";

describe("the texts of a secret", () => {
  it("names the scope", () => {
    expect(scopeLabel("global")).toBe("All sandboxes");
    expect(scopeLabel("claude-my-app")).toBe("claude-my-app");
    expect(scopeLabel("account_work")).toBe("Account work");
  });

  it("tells the problem of a secret", () => {
    const status = (state: string, hint?: string) => ({ status: { state: state as api.SecretStatusState, message: "It failed.", hint } });
    expect(secretProblem({})).toBeUndefined();
    expect(secretProblem(status("ok"))).toBeUndefined();
    // A state of a newer daemon has no mark.
    expect(secretProblem(status("other"))).toBeUndefined();
    expect(secretProblem(status("rejected", "Set it again."))).toEqual({ label: "Refused by the server", text: "It failed. Set it again." });
    expect(secretProblem(status("helper_failed"))).toEqual({ label: "Helper failed", text: "It failed." });
  });
});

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
