// The rules of the Network policy screen that do not need React.

import { describe, expect, it } from "vitest";
import type { api } from "../../lib/services.ts";
import {
  canRemoveRule,
  checkProblem,
  decisionLabel,
  emptyRuleForm,
  globalRules,
  isPreset,
  MaxHosts,
  OrgExpiryWarning,
  orgExpiresSoon,
  orgModeText,
  orgRuleCount,
  orgState,
  presetBlock,
  presetLabel,
  removeBlock,
  ruleFromForm,
  ruleHosts,
  ruleKind,
  ruleRequests,
  sourceLabel,
  splitList,
  wildcardHosts,
} from "./model.ts";

describe("presets and sources", () => {
  it("knows the presets", () => {
    expect(isPreset("balanced")).toBe(true);
    expect(isPreset("deny-all")).toBe(true);
    expect(isPreset("allow-all")).toBe(true);
    expect(isPreset("open")).toBe(false);
    expect(isPreset(undefined)).toBe(false);
  });

  it("labels the sources and cleans unknown ones", () => {
    expect(sourceLabel("user")).toBe("You");
    expect(sourceLabel("env")).toBe("Environment file");
    expect(sourceLabel("template")).toBe("Agent or template");
    expect(sourceLabel("x\u202Ey")).toBe("x\uFFFDy");
    expect(sourceLabel(null)).toBe("Unknown");
  });

  it("removes only the rules that the daemon can remove", () => {
    expect(canRemoveRule({ source: "user" as api.PolicyRuleSource })).toBe(true);
    expect(canRemoveRule({ source: "approval" as api.PolicyRuleSource })).toBe(true);
    expect(canRemoveRule({ source: "env" as api.PolicyRuleSource })).toBe(true);
    expect(canRemoveRule({ source: "preset" as api.PolicyRuleSource })).toBe(false);
    expect(canRemoveRule({ source: "template" as api.PolicyRuleSource })).toBe(false);
    expect(canRemoveRule({ source: "org" as api.PolicyRuleSource })).toBe(false);
    expect(canRemoveRule({ source: "user" as api.PolicyRuleSource, locked: true })).toBe(false);
    expect(removeBlock({ source: "preset" as api.PolicyRuleSource })).toContain("preset");
  });

  it("shows the hosts and the requests of a rule", () => {
    const r = { kind: "http", hosts: ["a.com", "b.com"], methods: ["GET"], paths: ["/x"] } as unknown as api.PolicyRule;
    expect(ruleHosts(r)).toBe("a.com, b.com");
    expect(ruleRequests(r)).toBe("GET · /x");
    expect(ruleRequests({ ...r, methods: null, paths: null })).toBe("All methods · all paths");
    expect(ruleRequests({ ...r, kind: "network" as api.RuleKind })).toBe("");
  });

  it("names the groups of a group rule before its hosts", () => {
    const r = { kind: "group", hosts: ["a.com", "b.com"], groups: ["playwright", "cypress"] } as unknown as api.PolicyRule;
    expect(ruleKind(r)).toBe("Group");
    expect(ruleHosts(r)).toBe("playwright, cypress: a.com, b.com");
    expect(ruleHosts({ ...r, hosts: [] })).toBe("playwright, cypress");
    expect(ruleKind({ kind: "http" as api.RuleKind })).toBe("HTTP");
    expect(ruleKind({ kind: "network" as api.RuleKind })).toBe("Network");
  });

  it("keeps the global rules", () => {
    const rules = [{ id: "1" }, { id: "2", sandbox: "s" }, { id: "3", sandbox: "" }] as api.PolicyRule[];
    expect(globalRules(rules).map((r) => r.id)).toEqual(["1", "3"]);
  });
});

describe("ruleFromForm", () => {
  it("splits a list on commas, spaces and line feeds", () => {
    expect(splitList(" a.com, b.com\nc.com  d.com,,")).toEqual(["a.com", "b.com", "c.com", "d.com"]);
  });

  it("makes a network rule for all sandboxes", () => {
    expect(ruleFromForm({ ...emptyRuleForm, hosts: "api.example.com, 10.0.0.0/8, [2001:db8::1]:22" })).toEqual({
      rule: { decision: "allow", kind: "network", hosts: ["api.example.com", "10.0.0.0/8", "[2001:db8::1]:22"] },
      problem: "",
    });
  });

  it("makes an HTTP rule for one sandbox", () => {
    const { rule } = ruleFromForm({ decision: "deny", kind: "http", hosts: "api.github.com", methods: ["POST", "BAD"], paths: "/repos/*", sandbox: "sb-1" });
    expect(rule).toEqual({ decision: "deny", kind: "http", hosts: ["api.github.com"], sandbox: "sb-1", methods: ["POST"], paths: ["/repos/*"] });
  });

  it("leaves out the methods and paths of a network rule", () => {
    const { rule } = ruleFromForm({ ...emptyRuleForm, hosts: "a.com", methods: ["GET"], paths: "/x" });
    expect(rule).toEqual({ decision: "allow", kind: "network", hosts: ["a.com"] });
  });

  it("refuses bad input", () => {
    expect(ruleFromForm({ ...emptyRuleForm }).problem).toBe("Give at least one host.");
    expect(ruleFromForm({ ...emptyRuleForm, hosts: "https://a.com/" }).rule).toBeNull();
    expect(ruleFromForm({ ...emptyRuleForm, hosts: "user@a.com" }).rule).toBeNull();
    expect(ruleFromForm({ ...emptyRuleForm, hosts: "a\u202E.com" }).rule).toBeNull();
    expect(ruleFromForm({ ...emptyRuleForm, hosts: Array.from({ length: MaxHosts + 1 }, (_, i) => `h${i}.com`).join(" ") }).rule).toBeNull();
    expect(ruleFromForm({ ...emptyRuleForm, kind: "http", hosts: "a.com", paths: "repos" }).rule).toBeNull();
  });

  it("finds the patterns", () => {
    expect(wildcardHosts({ hosts: "a.com *.b.com **" })).toEqual(["*.b.com", "**"]);
  });
});

describe("check", () => {
  it("checks the URL", () => {
    expect(checkProblem("https://api.github.com/user")).toBe("");
    expect(checkProblem("http://example.com:8080/")).toBe("");
    expect(checkProblem("")).not.toBe("");
    expect(checkProblem("example.com")).not.toBe("");
    expect(checkProblem("https://a.com/\u0007")).not.toBe("");
    expect(checkProblem("https://a.com/" + "a".repeat(9000))).not.toBe("");
  });

  it("labels the decisions", () => {
    expect(decisionLabel("allow")).toEqual({ label: "Allowed", style: "ok" });
    expect(decisionLabel("ask")).toEqual({ label: "Asks you", style: "warn" });
    expect(decisionLabel("x")).toEqual({ label: "x", style: "" });
  });
});

describe("organisation policy", () => {
  const active = { state: "active" as api.OrgPolicyState };

  it("tells the state, and takes an unknown state as not valid", () => {
    expect(orgState(undefined)).toBe("none");
    expect(orgState({ state: "none" as api.OrgPolicyState })).toBe("none");
    expect(orgState(active)).toBe("active");
    expect(orgState({ state: "expired" as api.OrgPolicyState })).toBe("expired");
    expect(orgState({ state: "invalid" as api.OrgPolicyState })).toBe("invalid");
    expect(orgState({ state: "<img src=x>" as api.OrgPolicyState })).toBe("invalid");
  });

  it("blocks the presets above the maximum preset", () => {
    const org = { ...active, max_preset: "balanced" as api.Preset };
    expect(presetBlock("deny-all", org)).toBe("");
    expect(presetBlock("balanced", org)).toBe("");
    expect(presetBlock("allow-all", org)).toBe("Your organisation allows at most the preset Balanced.");
  });

  it("blocks each preset but the one that the organisation sets", () => {
    const org = { ...active, preset: "deny-all" as api.Preset };
    expect(presetBlock("deny-all", org)).toBe("");
    expect(presetBlock("balanced", org)).toBe(`Your organisation sets the preset ${presetLabel("deny-all")}.`);
    expect(presetBlock("allow-all", org)).toContain("sets the preset");
  });

  it("blocks no preset when the policy is not active", () => {
    expect(presetBlock("allow-all", undefined)).toBe("");
    expect(presetBlock("allow-all", { state: "expired" as api.OrgPolicyState, max_preset: "deny-all" as api.Preset })).toBe("");
    expect(presetBlock("allow-all", { ...active, max_preset: "wide-open" as api.Preset })).toBe("");
  });

  it("tells that a policy ends soon", () => {
    const now = Date.parse("2026-06-01T00:00:00Z");
    const at = (ms: number) => new Date(now + ms).toISOString();
    expect(orgExpiresSoon({ ...active, expires: at(OrgExpiryWarning + 60_000) }, now)).toBe(false);
    expect(orgExpiresSoon({ ...active, expires: at(OrgExpiryWarning - 60_000) }, now)).toBe(true);
    expect(orgExpiresSoon({ ...active, expires: "not a date" }, now)).toBe(false);
    expect(orgExpiresSoon({ state: "expired" as api.OrgPolicyState, expires: at(1000) }, now)).toBe(false);
    expect(orgExpiresSoon({ ...active }, now)).toBe(false);
  });

  it("explains the mode and counts the locked rules", () => {
    expect(orgModeText("closed")).toContain("allow rule of your organisation");
    expect(orgModeText("open")).toContain("your rules also apply");
    expect(orgModeText("other")).toBe("");
    expect(orgRuleCount(undefined)).toBe(0);
    expect(orgRuleCount({ rules: [{ id: "a" } as api.PolicyRule, { id: "b" } as api.PolicyRule] })).toBe(2);
  });

  it("tells that the organisation locked a rule", () => {
    expect(removeBlock({ source: "org" as api.PolicyRuleSource, locked: true })).toBe("Your organisation locked the rule. You cannot change or remove it.");
    expect(removeBlock({ source: "user" as api.PolicyRuleSource, locked: true })).toBe("The rule is locked.");
  });
});
