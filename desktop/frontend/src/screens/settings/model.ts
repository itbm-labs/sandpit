// The logic of the Settings screen that needs no React: the forms of the
// daemon defaults and the approvals, the editor choice, and the filter of
// the daemon log. Values from the daemon, the log and the doctor are
// untrusted: show them only through cleanText or <Untrusted>.

import type { api, doctor, logs } from "../../lib/services.ts";

export const MiB = 1024 * 1024;
export const GiB = 1024 * MiB;

/** Limits of the daemon defaults, as in the daemon. */
export const SettingsLimits = {
  maxCPUs: 256,
  minMemory: 256 * MiB,
  minDisk: GiB,
  maxSize: 1024 * 1024 * GiB,
} as const;

/** Backends are the backend names that the settings take. */
export const Backends = ["auto", "gvisor", "libkrun", "vz", "microvm", "openvmm"] as const;

/** Limits of the approval timeout in seconds. */
export const TimeoutLimits = { min: 1, max: 86400 } as const;

/** UpdateChannels are the update channels of the app. */
export const UpdateChannels = [
  { value: "stable", label: "Stable", help: "The app looks for new releases." },
  { value: "beta", label: "Beta", help: "The app also looks for test releases." },
  { value: "off", label: "Off", help: "The app does not look for new releases." },
] as const;

/** MaxLogLines is the number of log lines that the log viewer keeps. */
export const MaxLogLines = 5000;

/** gibText returns a size in GiB for a form field: "" for 0 or no value. */
export function gibText(bytes: number | null | undefined): string {
  if (!bytes || bytes <= 0) {
    return "";
  }
  const v = bytes / GiB;
  return Number.isInteger(v) ? String(v) : String(Math.round(v * 100) / 100);
}

/** cpuText returns a CPU count for a form field: "" for 0 or no value. */
export function cpuText(n: number | null | undefined): string {
  return n && n > 0 ? String(n) : "";
}

/**
 * parseSize reads a size in GiB. An empty field is 0, the host default.
 * It returns the size in bytes, or a problem.
 */
export function parseSize(text: string, min: number, what: string): { bytes: number; problem: string } {
  const t = text.trim();
  if (t === "") {
    return { bytes: 0, problem: "" };
  }
  if (!/^\d+(\.\d+)?$/.test(t)) {
    return { bytes: 0, problem: `Type the ${what} in GiB, for example 8.` };
  }
  const bytes = Math.round(Number(t) * GiB);
  if (bytes === 0) {
    return { bytes: 0, problem: "" };
  }
  if (bytes < min || bytes > SettingsLimits.maxSize) {
    return { bytes: 0, problem: `The ${what} must be empty, or from ${sizeName(min)} to 1 PiB.` };
  }
  return { bytes, problem: "" };
}

function sizeName(bytes: number): string {
  return bytes >= GiB ? `${bytes / GiB} GiB` : `${bytes / MiB} MiB`;
}

/** parseCPUs reads a CPU count. An empty field is 0, the host default. */
export function parseCPUs(text: string): { cpus: number; problem: string } {
  const t = text.trim();
  if (t === "") {
    return { cpus: 0, problem: "" };
  }
  if (!/^\d+$/.test(t) || Number(t) > SettingsLimits.maxCPUs) {
    return { cpus: 0, problem: `The CPUs must be empty, or a whole number from 1 to ${SettingsLimits.maxCPUs}.` };
  }
  return { cpus: Number(t), problem: "" };
}

/** DefaultsForm is the form of the daemon defaults. */
export interface DefaultsForm {
  backend: string;
  cpus: string;
  memory: string;
  disk: string;
  /** agentConfig shares the configuration of the user for the agents. */
  agentConfig: boolean;
}

/** defaultsForm makes the form from the settings of the daemon. */
export function defaultsForm(s: api.DaemonSettings): DefaultsForm {
  return {
    backend: s.backend || "auto",
    cpus: cpuText(s.resources?.cpus),
    memory: gibText(s.resources?.memory_bytes),
    disk: gibText(s.resources?.disk_bytes),
    agentConfig: s.agent_config === "share",
  };
}

/**
 * defaultsUpdate checks the form and returns the update with only the
 * fields that changed. update is null when nothing changed.
 */
export function defaultsUpdate(s: api.DaemonSettings, f: DefaultsForm): { update: api.DaemonSettingsUpdate | null; problem: string } {
  if (!(Backends as readonly string[]).includes(f.backend)) {
    return { update: null, problem: "Select a backend." };
  }
  const cpus = parseCPUs(f.cpus);
  const mem = parseSize(f.memory, SettingsLimits.minMemory, "memory");
  const disk = parseSize(f.disk, SettingsLimits.minDisk, "disk size");
  const problem = cpus.problem || mem.problem || disk.problem;
  if (problem) {
    return { update: null, problem };
  }
  const u: api.DaemonSettingsUpdate = {};
  if (f.backend !== (s.backend || "auto")) {
    u.backend = f.backend;
  }
  if (f.agentConfig !== (s.agent_config === "share")) {
    u.agent_config = (f.agentConfig ? "share" : "off") as api.DaemonSettingsUpdateAgentConfig;
  }
  const r: api.Resources = {};
  if (cpus.cpus !== (s.resources?.cpus ?? 0)) {
    r.cpus = cpus.cpus;
  }
  // A size that the form shows rounded does not change when the field
  // does not change.
  if (f.memory.trim() !== gibText(s.resources?.memory_bytes)) {
    r.memory_bytes = mem.bytes;
  }
  if (f.disk.trim() !== gibText(s.resources?.disk_bytes)) {
    r.disk_bytes = disk.bytes;
  }
  if (Object.keys(r).length > 0) {
    u.resources = r;
  }
  return { update: Object.keys(u).length > 0 ? u : null, problem: "" };
}

/** BackendOption is a choice of the backend field. */
export interface BackendOption {
  value: string;
  label: string;
  available: boolean;
  reason: string;
}

/** backendOptions returns the choices of the backend field. */
export function backendOptions(info: api.SystemInfo | null, current: string): BackendOption[] {
  const out: BackendOption[] = [{ value: "auto", label: "Automatic", available: true, reason: "" }];
  const listed = new Map((info?.backends ?? []).map((b) => [b.name, b]));
  for (const name of Backends) {
    if (name === "auto") {
      continue;
    }
    const b = listed.get(name);
    if (!b && name !== current) {
      continue;
    }
    out.push({
      value: name,
      label: name,
      available: b?.available ?? false,
      reason: b ? (b.available ? "" : (b.reason ?? "")) : "The daemon does not report this backend.",
    });
  }
  return out;
}

/** parseTimeout reads the approval timeout in seconds. */
export function parseTimeout(text: string): { seconds: number; problem: string } {
  const t = text.trim();
  if (!/^\d+$/.test(t) || Number(t) < TimeoutLimits.min || Number(t) > TimeoutLimits.max) {
    return { seconds: 0, problem: `The timeout must be a whole number of seconds from ${TimeoutLimits.min} to ${TimeoutLimits.max}.` };
  }
  return { seconds: Number(t), problem: "" };
}

/**
 * otherPrograms are the program files of editors whose name is different
 * from the name of the editor, as in the table of the Go package editor.
 */
const otherPrograms = new Map([
  ["code - insiders.exe", "code-insiders"],
  ["vscodium.exe", "codium"],
  ["devin.exe", "windsurf"],
  ["devin-desktop", "windsurf"],
]);

/** editorBase returns the editor name of an editor path, as the Go side does. */
export function editorBase(path: string): string {
  const base = path.slice(Math.max(path.lastIndexOf("/"), path.lastIndexOf("\\")) + 1);
  const exe = /\.exe$/i.test(base);
  return otherPrograms.get(exe ? base.toLowerCase() : base) ?? (exe ? base.slice(0, -4).toLowerCase() : base);
}

/**
 * editorProblem checks a program that the user selected for the editor:
 * its file name must be one of the editors.
 */
export function editorProblem(path: string, names: readonly string[]): string {
  if (!/^(\/|[A-Za-z]:\\)/.test(path)) {
    return "Select a program file.";
  }
  if (!names.includes(editorBase(path))) {
    return `Select the program of one of these editors: ${names.join(", ")}.`;
  }
  return "";
}

/** LogLevel is a level filter of the log viewer. */
export type LogLevel = "all" | "info" | "warn" | "error";

const levelRank: Record<string, number> = { DEBUG: 0, INFO: 1, WARN: 2, ERROR: 3 };
const filterRank: Record<LogLevel, number> = { all: 0, info: 1, warn: 2, error: 3 };

/**
 * passes tells if a log line passes the filter. A line with no level is
 * not a JSON record, for example a crash: it always passes.
 */
export function passes(line: logs.Line, filter: LogLevel): boolean {
  const level = (line.level ?? "").toUpperCase();
  if (level === "" || filter === "all") {
    return true;
  }
  return (levelRank[level] ?? 1) >= filterRank[filter];
}

/** appendLines adds new log lines and keeps the last MaxLogLines. */
export function appendLines(old: readonly logs.Line[], add: readonly logs.Line[] | null | undefined): logs.Line[] {
  const all = add && add.length > 0 ? [...old, ...add] : [...old];
  return all.length > MaxLogLines ? all.slice(all.length - MaxLogLines) : all;
}

/** levelBadge returns the badge class of a log level. */
export function levelBadge(level: string | undefined): string {
  switch ((level ?? "").toUpperCase()) {
    case "ERROR":
      return "bad";
    case "WARN":
      return "warn";
    case "INFO":
      return "info";
    default:
      return "";
  }
}

/** DoctorStatusText are the labels of the doctor states. */
export const DoctorStatusText: Record<string, string> = { ok: "OK", warn: "Warning", fail: "Failed", info: "Info" };

/** doctorBadge returns the badge class of a doctor state. */
export function doctorBadge(status: string): string {
  switch (status) {
    case "ok":
      return "ok";
    case "fail":
      return "bad";
    case "info":
      return "info";
    default:
      return "warn";
  }
}

/** doctorSummary counts the checks by state. */
export function doctorSummary(checks: readonly doctor.Check[]): string {
  const n = (s: string) => checks.filter((c) => c.status === s).length;
  const fail = n("fail");
  const warn = checks.filter((c) => c.status !== "ok" && c.status !== "fail" && c.status !== "info").length;
  const parts = [`${n("ok")} OK`];
  if (warn > 0) {
    parts.push(`${warn} ${warn === 1 ? "warning" : "warnings"}`);
  }
  if (fail > 0) {
    parts.push(`${fail} failed`);
  }
  return parts.join(", ");
}

/** ServiceKindText tells what each kind of service is. */
export const ServiceKindText: Record<string, string> = {
  systemd: "systemd user service",
  launchd: "launchd agent",
  startup: "Windows start-up entry",
  process: "No service manager",
};

/**
 * RemoteCommands are the commands that make access for a client on
 * another computer. The app does not make tokens or client certificates:
 * a token value or a private key never goes into the app.
 */
export const RemoteCommands = {
  token: "sandpit token create NAME --scope SCOPE",
  tlsClient: "sandpit system tls client create NAME --scope SCOPE",
} as const;

/** TokenScopeText tells what each token scope can do. */
export const TokenScopeText: Record<string, string> = {
  read: "Read: list and inspect",
  run: "Run: also make and use sandboxes",
  admin: "Admin: also change the policy, the secrets and the tokens",
};

/** tokenScopeBadge returns the badge class of a token scope. */
export function tokenScopeBadge(scope: string): string {
  switch (scope) {
    case "admin":
      return "warn";
    case "run":
      return "info";
    default:
      return "";
  }
}

/** TokenExpiry is the expiry of a token, as the Remote access part shows it. */
export interface TokenExpiry {
  /** text is the expiry, for example "Never" or a local time. */
  text: string;
  /** expired is true when the time is in the past. */
  expired: boolean;
}

/**
 * tokenExpiry returns the expiry of a token. A token with no expiry or with
 * a time that is not valid shows "Never". Times come from the daemon, so
 * the caller still shows the text through <Untrusted>.
 */
export function tokenExpiry(t: Pick<api.Token, "expires_at">, now: number = Date.now(), format: (iso: string) => string = (s) => s): TokenExpiry {
  const at = t.expires_at ? Date.parse(t.expires_at) : NaN;
  if (!t.expires_at || !Number.isFinite(at)) {
    return { text: "Never", expired: false };
  }
  return { text: format(t.expires_at), expired: at <= now };
}

/**
 * MaxTokenRows is the most tokens that the Remote access part shows. The
 * Go side returns at most 1000.
 */
export const MaxTokenRows = 1000;

/** sortTokens returns the tokens sorted by name and then by ID, at most MaxTokenRows. */
export function sortTokens(tokens: readonly api.Token[] | null | undefined): api.Token[] {
  return [...(tokens ?? [])]
    .sort((a, b) => (a.name ?? "").localeCompare(b.name ?? "", "en") || (a.id ?? "").localeCompare(b.id ?? "", "en"))
    .slice(0, MaxTokenRows);
}

/** MaxSinkHeaders is the largest number of credential headers of an event sink (the daemon has the same limit). */
export const MaxSinkHeaders = 16;

/** MaxSinkHeaderValue is the longest value of a credential header in bytes. */
export const MaxSinkHeaderValue = 8 * 1024;

/** MaxSinkHeaderTotal is the largest total size of the names and the values of a credential in bytes. */
export const MaxSinkHeaderTotal = 32 * 1024;

/** SinkCredentialTypes are the types of event sink that send credential headers. */
export const SinkCredentialTypes: readonly string[] = ["otlp", "http"];

/** sinkTakesCredential tells if an event sink can send credential headers. */
export function sinkTakesCredential(s: Pick<api.EventSink, "type">): boolean {
  return SinkCredentialTypes.includes(String(s.type ?? ""));
}

/** SinkStateText are the labels and the badge styles of the states of an event sink. */
export const SinkStateText: Record<string, { label: string; badge: string; help: string }> = {
  ok: { label: "OK", badge: "ok", help: "The sink delivers the events." },
  failing: { label: "Failing", badge: "bad", help: "The last delivery failed. The sink tries again." },
  disabled: { label: "Off", badge: "", help: "The settings turn the sink off." },
};

/** PluginStateText are the labels and the badge styles of the states of a driver plug-in. */
export const PluginStateText: Record<string, { label: string; badge: string }> = {
  running: { label: "Running", badge: "ok" },
  failed: { label: "Failed", badge: "bad" },
  disabled: { label: "Off", badge: "" },
};

/** stateText returns the label and the badge of a state from a table, or the cleaned state for an unknown state. */
export function stateText(table: Record<string, { label: string; badge: string }>, state: unknown): { label: string; badge: string } {
  const s = typeof state === "string" ? state : "";
  return Object.hasOwn(table, s) ? table[s] : { label: s || "Unknown", badge: "warn" };
}

/** sinkReservedHeaders are the headers that the sink sets itself, or that HTTP or gRPC do not allow. They are the same as in the daemon. */
const sinkReservedHeaders = new Set([
  "accept-encoding",
  "connection",
  "content-encoding",
  "content-length",
  "content-type",
  "expect",
  "host",
  "keep-alive",
  "proxy-authenticate",
  "proxy-authorization",
  "proxy-connection",
  "te",
  "trailer",
  "transfer-encoding",
  "upgrade",
  "user-agent",
]);

const sinkHeaderName = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;

/**
 * sinkNamesProblem checks the header names of a sink credential with the
 * rules of the daemon. It returns the problem to show, or "".
 */
export function sinkNamesProblem(names: readonly string[]): string {
  if (names.length === 0) {
    return "Add at least one header.";
  }
  if (names.length > MaxSinkHeaders) {
    return `A credential can have at most ${MaxSinkHeaders} headers.`;
  }
  const seen = new Set<string>();
  for (const raw of names) {
    const n = raw.trim();
    if (!sinkHeaderName.test(n)) {
      return 'Each header name has 1 to 64 letters, digits, "-", "_" and ".", and starts with a letter or a digit.';
    }
    const lower = n.toLowerCase();
    if (sinkReservedHeaders.has(lower) || lower.startsWith("grpc-") || lower.endsWith("-bin")) {
      return `The sink sets the header ${n} itself, or gRPC does not allow it. Use a different header.`;
    }
    if (seen.has(lower)) {
      return `The header ${n} is in the list more than once. Header names do not use case.`;
    }
    seen.add(lower);
  }
  return "";
}

/**
 * sinkValueProblem checks the value of a credential header. It reads the
 * value and keeps nothing. It returns the problem to show, or "".
 */
export function sinkValueProblem(name: string, value: string): string {
  if (value === "") {
    return `Type the value of the header ${name}.`;
  }
  if (value.length > MaxSinkHeaderValue || value.startsWith(" ") || value.endsWith(" ") || !/^[\x20-\x7e]+$/.test(value)) {
    return `The value of the header ${name} must have 1 to ${MaxSinkHeaderValue} printable ASCII characters, with no space at the start or at the end.`;
  }
  return "";
}

/** counterText formats a counter of a sink: "-" for no value. */
export function counterText(n: number | null | undefined): string {
  return typeof n === "number" && Number.isFinite(n) && n >= 0 ? n.toLocaleString("en-GB") : "-";
}
