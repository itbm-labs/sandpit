// Rules of the Sandbox detail screen that do not need React: the tabs,
// the network rows from the log and from events, and the review diff.
// Every text of a sandbox, a record, a change or a patch comes from the
// daemon or a guest. The functions here never make HTML of it.

import type { DaemonEvent } from "../../lib/events.ts";
import { plural } from "../../lib/format.ts";
import type { api } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { type SandboxTab, sandboxTabs } from "../../routes.tsx";

/** PollInterval is the time between two loads of the sandbox. */
export const PollInterval = 5000;

/** LogLimit is the number of records that the Network tab loads first. */
export const LogLimit = 200;

/** MaxRows is the most rows that the Network tab keeps. */
export const MaxRows = 500;

/** MaxPatchLines is the most lines of a patch that the Diff tab shows. */
export const MaxPatchLines = 5000;

/** MaxPatchLine is the most characters of one patch line that the Diff tab shows. */
export const MaxPatchLine = 2000;

/** TerminalKinds are the kinds of terminal session. */
export const TerminalKinds: ReadonlyArray<{ kind: "agent" | "shell"; label: string }> = [
  { kind: "agent", label: "Agent session" },
  { kind: "shell", label: "Shell" },
];

/** tabLabels are the labels of the tabs. */
export const tabLabels: Record<SandboxTab, string> = {
  terminal: "Terminal",
  display: "Display",
  network: "Network",
  diff: "Changes",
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

/**
 * ruleTarget returns the host of the rule that a row button makes: the
 * exact host and port, or the address and port when the record has no
 * host name. It returns "" when the record has neither.
 */
export function ruleTarget(r: Pick<api.NetworkRecord, "host" | "ip" | "port">): string {
  const port = r.port;
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    return "";
  }
  const host = r.host ? r.host : (r.ip ?? "");
  if (host === "") {
    return "";
  }
  return host.includes(":") && !host.startsWith("[") ? `[${host}]:${port}` : `${host}:${port}`;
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

/** kindLabels are the labels of the kinds of change. */
export const kindLabels: Record<string, string> = {
  added: "Added",
  modified: "Modified",
  deleted: "Deleted",
  type_changed: "Type changed",
};

/** kindStyles are the badge styles of the kinds of change. */
export const kindStyles: Record<string, string> = {
  added: "ok",
  modified: "info",
  deleted: "bad",
  type_changed: "warn",
};

/** noteLabels are the labels of the notes of a change. */
export const noteLabels: Record<string, string> = {
  mode: "Mode changed",
  executable: "Executable",
  "setuid-dropped": "Set-ID bit dropped",
  "host-code": "Host code",
  large: "Large",
  "host-edited": "Host edited it too",
};

/** kindLabel returns the label of a kind of change. An unknown kind shows cleaned. */
export function kindLabel(kind: unknown): string {
  const k = str(kind);
  return Object.hasOwn(kindLabels, k) ? kindLabels[k] : cleanText(k, 20) || "Changed";
}

/** noteLabel returns the label of a note of a change. An unknown note shows cleaned. */
export function noteLabel(note: unknown): string {
  const n = str(note);
  return Object.hasOwn(noteLabels, n) ? noteLabels[n] : cleanText(n, 30);
}

/**
 * expectFor returns the expect items of ReviewApply and of PatchSeen for
 * the selected changes: the digests that the app showed. A selected
 * folder selects the changes in it too, so they get items as well. The
 * daemon refuses a change whose digests are not the same any more.
 */
export function expectFor(changes: readonly api.ReviewChange[], paths: readonly string[]): api.ReviewExpect[] {
  return changes
    .filter((c) => paths.some((p) => c.path === p || c.path.startsWith(`${p}/`)))
    .map((c) => {
      const e: api.ReviewExpect = { path: c.path };
      if (c.old_digest) {
        e.old_digest = c.old_digest;
      }
      if (c.new_digest) {
        e.new_digest = c.new_digest;
      }
      return e;
    });
}

/** applyRequest returns the ReviewApply of the selected changes. */
export function applyRequest(changes: readonly api.ReviewChange[], paths: readonly string[], opts: { discard?: boolean; overwrite?: boolean; merge?: boolean } = {}): api.ReviewApply {
  const req: api.ReviewApply = { paths: [...paths], expect: expectFor(changes, paths) };
  if (opts.discard) {
    req.discard = true;
  }
  if (opts.overwrite) {
    req.overwrite = true;
  }
  if (opts.merge) {
    req.merge = true;
  }
  return req;
}

/** maxHiddenPaths is the largest number of ignored paths in a note. */
const maxHiddenPaths = 3;

/**
 * hiddenNotes returns the notes about the changes that are not in the list:
 * the Git data of the sandbox, and the changes in paths that .gitignore
 * ignores. The paths come from the guest, so the notes have cleaned text.
 */
export function hiddenNotes(diff: api.ReviewDiff | null | undefined): string[] {
  const out: string[] = [];
  const git = diff?.git;
  if (git) {
    const has: string[] = [];
    if (git.commits > 0) {
      has.push(`${git.commits_unknown ? "at least " : ""}${plural(git.commits, "commit", "commits")}`);
    } else if (git.commits_unknown) {
      has.push("new Git data");
    }
    if (git.stash) {
      has.push("a Git stash");
    }
    if (has.length > 0) {
      out.push(`The sandbox has ${has.join(" and ")} in its private .git folder. Sandpit never copies Git data to the host.`);
    }
  }
  const ignored = diff?.ignored;
  if (ignored && ignored.changes > 0) {
    const all = ignored.paths ?? [];
    const paths = all.slice(0, maxHiddenPaths).map((p) => cleanText(p.path, 80));
    const more = all.length - paths.length + ignored.more_paths;
    out.push(
      `${plural(ignored.changes, "change", "changes")} in ignored paths (${paths.join(", ")}${more > 0 ? ` and ${more} more` : ""}) ` +
        `${ignored.changes === 1 ? "is" : "are"} not in the list. To see them, run sandpit diff with --ignored in a terminal on the host.`,
    );
  }
  return out;
}

/** PatchLine is one line of a patch, as text, with its style. */
export interface PatchLine {
  cls: "meta" | "hunk" | "add" | "del" | "ctx";
  text: string;
}

/** classify returns the style of a patch line. */
export function classify(line: string): PatchLine["cls"] {
  if (line.startsWith("+++ ") || line.startsWith("--- ") || line.startsWith("diff ") || line.startsWith("index ") || line.startsWith("Binary files ")) {
    return "meta";
  }
  if (line.startsWith("@@")) {
    return "hunk";
  }
  if (line.startsWith("+")) {
    return "add";
  }
  if (line.startsWith("-")) {
    return "del";
  }
  return "ctx";
}

/**
 * patchLines splits a patch into lines for the screen. Each line is
 * cleaned text: control and bidi characters become U+FFFD, tabs stay, and
 * a long line is cut. At most maxLines lines come back; more tells how
 * many lines the screen does not show.
 */
export function patchLines(text: string, maxLines = MaxPatchLines): { lines: PatchLine[]; more: number } {
  if (typeof text !== "string" || text === "") {
    return { lines: [], more: 0 };
  }
  const raw = text.split("\n");
  if (raw.length > 0 && raw[raw.length - 1] === "") {
    raw.pop();
  }
  const lines: PatchLine[] = [];
  for (const r of raw.slice(0, maxLines)) {
    const line = r.endsWith("\r") ? r.slice(0, -1) : r;
    lines.push({ cls: classify(line), text: cleanText(line, { max: MaxPatchLine, multiline: true }) });
  }
  return { lines, more: Math.max(0, raw.length - maxLines) };
}

/** applySummary returns the line that tells the result of an apply or a discard. */
export function applySummary(res: api.ReviewApplyResult, discard: boolean): string {
  const parts: string[] = [];
  // For a discard, applied is the number of discarded changes.
  const done = res.applied;
  parts.push(discard ? `Discarded ${done} ${done === 1 ? "change" : "changes"}` : `Applied ${done} ${done === 1 ? "change" : "changes"}`);
  if (res.refused > 0) {
    parts.push(`${res.refused} refused`);
  }
  if (res.conflicts > 0) {
    parts.push(`${res.conflicts} in conflict`);
  }
  const skipped = (res.items ?? []).filter((i) => i.status === ("skipped" as api.ReviewApplyItemStatus)).length;
  if (skipped > 0) {
    parts.push(`${skipped} skipped`);
  }
  return parts.join(", ") + ".";
}

/** problemItems returns the items of an apply that the daemon did not apply. */
export function problemItems(res: api.ReviewApplyResult): api.ReviewApplyItem[] {
  return (res.items ?? []).filter((i) => i.status !== ("applied" as api.ReviewApplyItemStatus) && i.status !== ("planned" as api.ReviewApplyItemStatus));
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
