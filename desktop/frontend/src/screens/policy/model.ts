// Rules of the Network policy screen that do not need React: the presets,
// the labels of the rule sources, which rules the app can remove, and the
// checks of the new rule form. The daemon checks each rule fully; the
// checks here only catch mistakes early.

import type { api } from "../../lib/services.ts";
import { cleanText, hasUnsafe } from "../../lib/text.ts";

/** MaxHosts is the most hosts of one rule (the daemon has the same limit). */
export const MaxHosts = 256;

/** MaxMethods is the most methods of one HTTP rule. */
export const MaxMethods = 16;

/** MaxPaths is the most paths of one HTTP rule. */
export const MaxPaths = 64;

/** MaxHostLength is the most characters of one host of a rule, with its port. */
export const MaxHostLength = 261;

/** MaxPathLength is the most characters of one path of a rule. */
export const MaxPathLength = 1024;

/** MaxURLLength is the most characters of the URL in the test box. */
export const MaxURLLength = 8192;

/** Methods are the HTTP methods that a rule can have. ANY matches all methods. */
export const Methods = ["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE", "ANY"] as const;

/** PresetInfo describes a preset: the default network policy of the daemon. */
export interface PresetInfo {
  value: "balanced" | "allow-all" | "deny-all";
  label: string;
  help: string;
}

/** Presets are the presets, in the order of the screen. */
export const Presets: readonly PresetInfo[] = [
  {
    value: "balanced",
    label: "Balanced",
    help: "Allows the hosts of the preset rules and of your allow rules: model APIs, package registries, code hosts, container registries and OS package mirrors.",
  },
  {
    value: "deny-all",
    label: "Deny all",
    help: "Allows only the hosts of your allow rules and of the agent rules.",
  },
  {
    value: "allow-all",
    label: "Allow all",
    help: "Allows all public hosts, except the hosts of deny rules. The sandboxes can then send your code and data to any public host.",
  },
];

/** isPreset tells if a value is a preset. */
export function isPreset(v: unknown): v is PresetInfo["value"] {
  return typeof v === "string" && Presets.some((p) => p.value === v);
}

/** sourceLabels are the labels of the rule sources. */
export const sourceLabels: Record<string, string> = {
  user: "You",
  approval: "Approval",
  env: "Environment file",
  template: "Agent or template",
  preset: "Preset",
  org: "Organisation",
};

/** sourceLabel returns the label of a rule source. An unknown source shows cleaned. */
export function sourceLabel(source: unknown): string {
  const s = typeof source === "string" ? source : "";
  return Object.hasOwn(sourceLabels, s) ? sourceLabels[s] : cleanText(s, 20) || "Unknown";
}

/**
 * removeBlock tells why the app cannot remove a rule, or returns "" when
 * it can. The daemon gives back the rules of a preset, a template and an
 * agent at its next start, and it never removes a locked rule.
 */
export function removeBlock(r: Pick<api.PolicyRule, "locked" | "source">): string {
  if (r.locked) {
    return (r.source as string) === "org" ? "Your organisation locked the rule. You cannot change or remove it." : "The rule is locked.";
  }
  switch (r.source as string) {
    case "preset":
      return "The rule is part of the preset. Add a deny rule or change the preset.";
    case "template":
      return "The rule comes from the agent or the template of the sandbox. Add a deny rule to block its hosts.";
    case "org":
      return "The rule comes from your organisation.";
  }
  return "";
}

/** canRemoveRule tells if the app can remove a rule. */
export function canRemoveRule(r: Pick<api.PolicyRule, "locked" | "source">): boolean {
  return removeBlock(r) === "";
}

/** ruleKind returns the label of the kind of a rule. */
export function ruleKind(r: Pick<api.PolicyRule, "kind">): string {
  switch (r.kind as string) {
    case "http":
      return "HTTP";
    case "group":
      return "Group";
  }
  return "Network";
}

/**
 * ruleHosts returns the hosts of a rule as one line. The line of a group
 * rule starts with the names of the groups.
 */
export function ruleHosts(r: Pick<api.PolicyRule, "hosts" | "groups">): string {
  const hosts = (r.hosts ?? []).join(", ");
  if (!r.groups || r.groups.length === 0) {
    return hosts;
  }
  const groups = r.groups.join(", ");
  return hosts === "" ? groups : `${groups}: ${hosts}`;
}

/** ruleRequests returns the methods and the paths of an HTTP rule as one line. */
export function ruleRequests(r: Pick<api.PolicyRule, "kind" | "methods" | "paths">): string {
  if ((r.kind as string) !== "http") {
    return "";
  }
  const methods = r.methods && r.methods.length > 0 ? r.methods.join(", ") : "All methods";
  const paths = r.paths && r.paths.length > 0 ? r.paths.join(", ") : "all paths";
  return `${methods} · ${paths}`;
}

/** globalRules returns the rules that are for all sandboxes. */
export function globalRules(rules: readonly api.PolicyRule[]): api.PolicyRule[] {
  return rules.filter((r) => !r.sandbox);
}

/** splitList splits the text of a list field on commas, spaces and line feeds. */
export function splitList(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .map((s) => s.trim())
    .filter((s) => s !== "");
}

/** RuleForm is the state of the new rule form. */
export interface RuleForm {
  decision: "allow" | "deny";
  kind: "network" | "http";
  hosts: string;
  methods: string[];
  paths: string;
  /** sandbox is the ID of the sandbox of the rule, or "" for all sandboxes. */
  sandbox: string;
}

/** emptyRuleForm is the state of the form at the start. */
export const emptyRuleForm: RuleForm = { decision: "allow", kind: "network", hosts: "", methods: [], paths: "", sandbox: "" };

/**
 * ruleFromForm checks the form and returns the request of
 * NetworkService.AddRule, or the problem to show.
 */
export function ruleFromForm(f: RuleForm): { rule: api.PolicyRuleCreate | null; problem: string } {
  const hosts = splitList(f.hosts);
  if (hosts.length === 0) {
    return { rule: null, problem: "Give at least one host." };
  }
  if (hosts.length > MaxHosts) {
    return { rule: null, problem: `Give at most ${MaxHosts} hosts.` };
  }
  for (const h of hosts) {
    if (h.length > MaxHostLength || hasUnsafe(h) || /[\\@?#]/.test(h) || h.includes("://")) {
      return { rule: null, problem: "Give each host as a name, an address, a range or a pattern such as *.example.com, with an optional port." };
    }
  }
  const rule: api.PolicyRuleCreate = {
    decision: f.decision as api.RuleDecision,
    kind: f.kind as api.RuleKind,
    hosts,
  };
  if (f.sandbox !== "") {
    rule.sandbox = f.sandbox;
  }
  if (f.kind === "http") {
    const methods = f.methods.filter((m) => (Methods as readonly string[]).includes(m));
    if (methods.length > MaxMethods) {
      return { rule: null, problem: `Give at most ${MaxMethods} methods.` };
    }
    const paths = splitList(f.paths);
    if (paths.length > MaxPaths) {
      return { rule: null, problem: `Give at most ${MaxPaths} paths.` };
    }
    for (const p of paths) {
      if (!p.startsWith("/") || p.length > MaxPathLength || hasUnsafe(p)) {
        return { rule: null, problem: "Each path must start with /, for example /repos/*." };
      }
    }
    if (methods.length > 0) {
      rule.methods = methods;
    }
    if (paths.length > 0) {
      rule.paths = paths;
    }
  }
  return { rule, problem: "" };
}

/** wildcardHosts returns the hosts of the form that match more than one host. */
export function wildcardHosts(f: Pick<RuleForm, "hosts">): string[] {
  return splitList(f.hosts).filter((h) => h.includes("*"));
}

/** checkProblem checks the URL of the test box. It returns "" for a URL that the app can send. */
export function checkProblem(url: string): string {
  const u = url.trim();
  if (u === "") {
    return "Give a URL, for example https://api.github.com/user.";
  }
  if (u.length > MaxURLLength || hasUnsafe(u)) {
    return "The URL has characters that the app cannot send.";
  }
  if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(u)) {
    return "Give the full URL with its scheme, for example https://example.com/.";
  }
  return "";
}

/** decisionLabels are the labels of the decisions of a check. */
export const decisionLabels: Record<string, { label: string; style: string }> = {
  allow: { label: "Allowed", style: "ok" },
  deny: { label: "Denied", style: "bad" },
  ask: { label: "Asks you", style: "warn" },
};

/** decisionLabel returns the label and the badge style of a decision. */
export function decisionLabel(decision: unknown): { label: string; style: string } {
  const d = typeof decision === "string" ? decision : "";
  return Object.hasOwn(decisionLabels, d) ? decisionLabels[d] : { label: cleanText(d, 20) || "Unknown", style: "" };
}

/**
 * presetRanks orders the presets from the narrowest to the widest, as the
 * daemon does for the maximum preset of an organisation policy.
 */
export const presetRanks: Record<PresetInfo["value"], number> = { "deny-all": 0, balanced: 1, "allow-all": 2 };

/** presetLabel returns the label of a preset, or "" for a value that is not a preset. */
export function presetLabel(v: unknown): string {
  return Presets.find((p) => p.value === v)?.label ?? "";
}

/** OrgState is the state of the organisation policy, as the screen uses it. */
export type OrgState = "none" | "active" | "invalid" | "expired";

/**
 * orgState returns the state of an organisation policy. A state that the
 * app does not know counts as invalid, because the daemon then blocks
 * the network.
 */
export function orgState(org: Pick<api.OrgPolicy, "state"> | null | undefined): OrgState {
  const s = typeof org?.state === "string" ? org.state : "none";
  switch (s) {
    case "none":
    case "":
      return "none";
    case "active":
    case "expired":
    case "invalid":
      return s;
  }
  return "invalid";
}

/**
 * presetBlock tells why the organisation policy does not let the user
 * select a preset, or returns "" when the user can select it. Only an
 * active policy limits the preset.
 */
export function presetBlock(value: PresetInfo["value"], org: Pick<api.OrgPolicy, "state" | "preset" | "max_preset"> | null | undefined): string {
  if (!org || orgState(org) !== "active") {
    return "";
  }
  if (isPreset(org.preset) && org.preset !== value) {
    return `Your organisation sets the preset ${presetLabel(org.preset)}.`;
  }
  if (isPreset(org.max_preset) && presetRanks[value] > presetRanks[org.max_preset]) {
    return `Your organisation allows at most the preset ${presetLabel(org.max_preset)}.`;
  }
  return "";
}

/** OrgExpiryWarning is the time before the end of an organisation policy when the banner shows a warning. */
export const OrgExpiryWarning = 7 * 24 * 3600 * 1000;

/** orgExpiresSoon tells if an active organisation policy ends in less than OrgExpiryWarning. */
export function orgExpiresSoon(org: Pick<api.OrgPolicy, "state" | "expires"> | null | undefined, now: number): boolean {
  if (!org || orgState(org) !== "active" || !org.expires) {
    return false;
  }
  const t = Date.parse(org.expires);
  return Number.isFinite(t) && t - now < OrgExpiryWarning;
}

/** orgModeText returns the meaning of the mode of an organisation policy. */
export function orgModeText(mode: unknown): string {
  switch (mode) {
    case "closed":
      return "Closed: a host needs an allow rule of your organisation.";
    case "open":
      return "Open: your rules also apply.";
  }
  return "";
}

/** orgRuleCount returns the number of locked rules of an organisation policy. */
export function orgRuleCount(org: Pick<api.OrgPolicy, "rules"> | null | undefined): number {
  return (org?.rules ?? []).length;
}
