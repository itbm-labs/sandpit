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
  removeBlock,
  ruleFromForm,
  ruleHosts,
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
