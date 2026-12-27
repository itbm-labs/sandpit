// Rules of the Sandbox detail screen that do not need React: the tabs, and
// the network rows from the log and from events. review.ts has the rules of
// the Changes tab. Every text of a sandbox or a record comes from the daemon
// or a guest. The functions here never make HTML of it.

import type { DaemonEvent } from "../../lib/events.ts";
import { type HostPattern, matchesHost, parseAddr, parseHostPattern, type Target } from "../../lib/hostPattern.ts";
import type { api } from "../../lib/services.ts";
import { type SandboxTab, sandboxTabs } from "../../routes.tsx";

/** PollInterval is the time between two loads of the sandbox. */
export const PollInterval = 5000;

/** LogLimit is the number of records that the Network tab loads first. */
export const LogLimit = 200;

/** MaxRows is the most rows that the Network tab keeps. */
export const MaxRows = 500;

/** hasConversations tells that the agent of a sandbox can have a conversation to continue: a shell has none. */
export function hasConversations(sb: api.Sandbox): boolean {
  return sb.agent !== "shell";
}

/** tabLabels are the labels of the tabs. */
export const tabLabels: Record<SandboxTab, string> = {
  terminal: "Terminal",
  overview: "Overview",
  display: "Display",
  network: "Network",
  diff: "Changes",
  checkpoints: "Checkpoints",
  logs: "Logs",
  settings: "Settings",
};

/** isTab tells if a value is a tab of the screen. */
export function isTab(v: unknown): v is SandboxTab {
  return typeof v === "string" && (sandboxTabs as readonly string[]).includes(v);
}

/** isReview tells if a sandbox is in review mode. */
export function isReview(sb: api.Sandbox | null | undefined): boolean {
  return !!sb && sb.mode === ("review" as api.WorkspaceMode);
}

/**
 * hasDisplay tells if a sandbox has a virtual display. The display is
 * fixed when the sandbox is made.
 */
export function hasDisplay(sb: api.Sandbox | null | undefined): boolean {
  const d = sb?.display;
  return !!d && Number.isInteger(d.width) && Number.isInteger(d.height) && d.width > 0 && d.height > 0;
}

/**
 * visibleTabs returns the tabs of a sandbox. The Display tab is only for a
 * sandbox with a display. The Changes tab is only for a sandbox in review
 * mode, and it goes away when the daemon has no review API (diffSupported
 * is false).
 */
export function visibleTabs(sb: api.Sandbox | null | undefined, diffSupported: boolean): SandboxTab[] {
  return sandboxTabs.filter((t) => (t !== "diff" || (isReview(sb) && diffSupported)) && (t !== "display" || hasDisplay(sb)));
}

/** isRunning tells if a sandbox runs. */
export function isRunning(sb: api.Sandbox | null | undefined): boolean {
  return !!sb && sb.state === ("running" as api.SandboxState);
}

/** canStart tells if a sandbox can start: it is stopped or it failed. */
export function canStart(sb: api.Sandbox | null | undefined): boolean {
  return !!sb && (sb.state === ("stopped" as api.SandboxState) || sb.state === ("error" as api.SandboxState));
}

/**
 * isOfSandbox tells if an event is about a sandbox. The daemon names the
 * sandbox of an event by its name, and some event data have its ID.
 */
export function isOfSandbox(ev: DaemonEvent, sb: Pick<api.Sandbox, "id" | "name">): boolean {
  if (ev.sandbox !== "") {
    return ev.sandbox === sb.id || ev.sandbox === sb.name;
  }
  const keys = [ev.data.sandbox, ev.data.name].filter((k): k is string => typeof k === "string" && k !== "");
  return keys.some((k) => k === sb.id || k === sb.name);
}

function str(v: unknown): string {
  return typeof v === "string" ? v : "";
}

function optStr(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : undefined;
}

function optInt(v: unknown, min: number, max: number): number | undefined {
  return typeof v === "number" && Number.isInteger(v) && v >= min && v <= max ? v : undefined;
}

/**
 * recordFromEvent reads the data of a network.decision event (an audit
 * record). It returns null when the data is not a record.
 */
export function recordFromEvent(ev: DaemonEvent): api.NetworkRecord | null {
  const d = ev.data;
  const decision = d.decision;
  if (decision !== "allow" && decision !== "deny") {
    return null;
  }
  const port = optInt(d.port, 0, 65535);
  if (port === undefined) {
    return null;
  }
  const host = str(d.host);
  const ip = optStr(d.ip);
  if (host === "" && !ip) {
    return null;
  }
  return {
    time: str(d.time) || ev.time,
    sandbox: str(d.sandbox) || ev.sandbox,
    host,
    ip,
    port,
    decision: decision as api.NetworkRecordDecision,
    path_type: str(d.path_type) as api.PathType,
    rule_id: str(d.rule_id),
    reason: optStr(d.reason),
    kind: optStr(d.kind),
    method: optStr(d.method),
    path: optStr(d.path),
    status: optInt(d.status, 0, 999),
    count: optInt(d.count, 1, Number.MAX_SAFE_INTEGER),
    since: optStr(d.since),
    mcp_server: optStr(d.mcp_server),
    mcp_tool: optStr(d.mcp_tool),
    mcp_method: optStr(d.mcp_method),
  };
}

/**
 * isMcpRecord tells if a record comes from the MCP gateway: an MCP call,
 * or a connection of the gateway to a remote MCP server.
 */
export function isMcpRecord(r: Pick<api.NetworkRecord, "path_type" | "kind">): boolean {
  return r.path_type === ("mcp" as api.PathType) || r.kind === "mcp-call";
}

/**
 * isMcpCall tells if a record is an MCP call of the gateway, or a request
 * to a server that the gateway blocked. Such a record names the server. A
 * network rule does not change an MCP call: the definition of the server
 * does. A connection of the gateway to a remote server has no server name,
 * and a network rule for its host changes it.
 */
export function isMcpCall(r: Pick<api.NetworkRecord, "path_type" | "kind" | "mcp_server">): boolean {
  return r.kind === "mcp-call" || (r.path_type === ("mcp" as api.PathType) && !!r.mcp_server);
}

/** mcpCallText returns the MCP method and the tool of a record, as "tools/call search_code". */
export function mcpCallText(r: Pick<api.NetworkRecord, "mcp_method" | "mcp_tool">): string {
  return [r.mcp_method ?? "", r.mcp_tool ?? ""].filter(Boolean).join(" ");
}

function timeOf(r: api.NetworkRecord): number {
  const t = Date.parse(r.time);
  return Number.isFinite(t) ? t : 0;
}

/** newestFirst sorts records by time, the newest first, and keeps at most max. */
export function newestFirst(records: readonly api.NetworkRecord[], max = MaxRows): api.NetworkRecord[] {
  return records
    .map((r, i) => ({ r, i, t: timeOf(r) }))
    .sort((a, b) => b.t - a.t || b.i - a.i)
    .slice(0, max)
    .map((x) => x.r);
}

/** prependRecord adds a live record before the others, and keeps at most max. */
export function prependRecord(records: readonly api.NetworkRecord[], r: api.NetworkRecord, max = MaxRows): api.NetworkRecord[] {
  return [r, ...records].slice(0, max);
}

/** ManyHosts is the host of a summary record that stands for records of more than one host. */
export const ManyHosts = "*";

/**
 * ruleTarget returns the host of the rule that a row button makes: the
 * exact host and port, or the address and port when the record has no
 * host name. It returns "" when the record has neither, or when the record
 * is a summary for more than one host.
 */
export function ruleTarget(r: Pick<api.NetworkRecord, "host" | "ip" | "port">): string {
  const port = r.port;
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    return "";
  }
  const host = r.host ? r.host : (r.ip ?? "");
  if (host === "" || host === ManyHosts) {
    return "";
  }
  return host.includes(":") && !host.startsWith("[") ? `[${host}]:${port}` : `${host}:${port}`;
}

/**
 * ruleProblem tells why a network rule does not change a record, or
 * returns "" when a rule can. The Go side checks it again
 * (internal/recordrule).
 */
export function ruleProblem(r: Pick<api.NetworkRecord, "host" | "ip" | "port" | "path_type" | "kind" | "mcp_server">): string {
  if (isMcpCall(r)) {
    return "A network rule does not change an MCP call. Manage the server on the MCP servers screen.";
  }
  if (r.path_type === ("dns" as api.PathType)) {
    return "This is a lookup of a name. Make the rule from the row of the connection, or on the Network policy screen.";
  }
  if (r.path_type === ("host-port" as api.PathType)) {
    return "This is a connection to a host port of a kit. A network rule does not change it.";
  }
  if (r.path_type === ("udp" as api.PathType) || r.path_type === ("icmp" as api.PathType)) {
    return "Sandpit dropped a UDP or ICMP packet. A network rule opens only TCP.";
  }
  if (r.kind === "credential-misuse") {
    return "Sandpit blocked a secret in this request. A network rule does not change it.";
  }
  if (r.host === ManyHosts) {
    return "The row is a summary for more than one host. Make the rule from the row of one connection.";
  }
  if (parseAddr(r.host || (r.ip ?? ""))?.value === 0n) {
    return r.path_type === ("mcp" as api.PathType)
      ? "No rule can allow this address. For an MCP server on the host, use 127.0.0.1 in its URL and in the rule."
      : "No rule can allow this address. For a service on the host, use host.sandpit.internal in the sandbox.";
  }
  return ruleTarget(r) === "" ? "The row has no host and no address." : "";
}

/** denyPatterns keeps the patterns of the rules of a list, so that each row does not read them again. */
const denyPatterns = new WeakMap<api.PolicyRule, HostPattern[]>();

function denies(rule: api.PolicyRule, t: Target): boolean {
  let patterns = denyPatterns.get(rule);
  if (!patterns) {
    patterns = (rule.hosts ?? []).map(parseHostPattern).filter((p) => p !== null);
    denyPatterns.set(rule, patterns);
  }
  return patterns.some((p) => matchesHost(p, t));
}

/**
 * ruleNow returns what the rules do now with one host and port, or "" when
 * the app cannot tell. A deny rule wins, as in the daemon, also when its
 * host is a pattern: "**" of the choice "Block all hosts", "*.example.com"
 * or a range of addresses. For an allow, the rule must have the exact host,
 * as the buttons of a row make it, because a wider allow does not open each
 * host. A rule for some requests only gives no answer.
 */
export function ruleNow(
  rules: readonly api.PolicyRule[],
  sb: Pick<api.Sandbox, "id" | "name">,
  r: Pick<api.NetworkRecord, "host" | "ip" | "port">,
): "allow" | "deny" | "" {
  const target = ruleTarget(r).toLowerCase();
  if (target === "") {
    return "";
  }
  const host = target.slice(0, target.lastIndexOf(":"));
  let found: "allow" | "deny" | "" = "";
  for (const rule of rules) {
    if (rule.kind !== ("network" as api.RuleKind) || (rule.sandbox && rule.sandbox !== sb.id && rule.sandbox !== sb.name)) {
      continue;
    }
    if ((rule.methods ?? []).length > 0 || (rule.paths ?? []).length > 0) {
      continue;
    }
    if (rule.decision === ("deny" as api.RuleDecision)) {
      if (denies(rule, { host: r.host, ip: r.ip ?? undefined, port: r.port })) {
        return "deny";
      }
    } else if ((rule.hosts ?? []).some((h) => h.toLowerCase() === target || h.toLowerCase() === host)) {
      found = "allow";
    }
  }
  return found;
}

/** RuleScope is the scope of a rule from a row: this sandbox or all sandboxes. */
export type RuleScope = "sandbox" | "global";

/**
 * recordRule returns the request of NetworkService.RuleForRecord for a row.
 * It sends the path type and the kind of the row, so that RuleForRecord
 * can refuse a row that a network rule cannot change.
 */
export function recordRule(sb: Pick<api.Sandbox, "id">, r: api.NetworkRecord, decision: "allow" | "deny", scope: RuleScope) {
  return { sandbox: sb.id, host: r.host ?? "", ip: r.ip ?? "", port: r.port, path_type: r.path_type ?? "", kind: r.kind ?? "", decision, scope };
}

/** sandboxRules returns the rules of one sandbox from a list of rules. */
export function sandboxRules(rules: readonly api.PolicyRule[], sb: Pick<api.Sandbox, "id" | "name">): api.PolicyRule[] {
  return rules.filter((r) => !!r.sandbox && (r.sandbox === sb.id || r.sandbox === sb.name));
}

/** sandboxSecrets returns the secrets in the scope of a sandbox. */
export function sandboxSecrets(secrets: readonly api.Secret[], sb: Pick<api.Sandbox, "name">): api.Secret[] {
  return secrets.filter((s) => s.scope === sb.name);
}

/** canSaveWorkspace tells if "Save as template" can include the workspace. */
export function canSaveWorkspace(sb: api.Sandbox): boolean {
  return sb.mode === ("mountless" as api.WorkspaceMode) || sb.mode === ("clone" as api.WorkspaceMode);
}

/** RefPattern is a rough check of a template reference; the daemon checks it fully. */
export const RefPattern = /^[a-z0-9][a-z0-9._/:@-]{0,254}$/;

/** parsePort reads a port number from a field. It returns null for a value that is not a port. */
export function parsePort(v: string, allowZero = false): number | null {
  if (!/^\d{1,5}$/.test(v.trim())) {
    return null;
  }
  const n = Number(v.trim());
  if (n > 65535 || (n === 0 && !allowZero)) {
    return null;
  }
  return n;
}

/** DefaultHostIP is the host address of a new published port. */
export const DefaultHostIP = "127.0.0.1";

/**
 * hostIPProblem checks the host address of a new published port. It
 * returns "" for an IPv4 or IPv6 address; the daemon checks it fully.
 */
export function hostIPProblem(ip: string): string {
  const v = ip.trim();
  if (v === "") {
    return "";
  }
  const v4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(v);
  if (v4) {
    return v4.slice(1).every((n) => Number(n) <= 255) ? "" : "Give an IPv4 or IPv6 address, for example 127.0.0.1.";
  }
  if (v.length <= 45 && /^[0-9a-fA-F:.]+$/.test(v) && v.includes(":")) {
    return "";
  }
  return "Give an IPv4 or IPv6 address, for example 127.0.0.1.";
}

/** isLoopback tells if a host address lets only programs on the host connect. */
export function isLoopback(ip: string): boolean {
  const v = ip.trim();
  return v === "" || /^127\.\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(v) || v === "::1" || /^(0{1,4}:){7}0{0,3}1$/.test(v);
}
