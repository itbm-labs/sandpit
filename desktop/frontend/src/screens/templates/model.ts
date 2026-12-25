// The logic of the Templates screen that needs no React: the split of the
// list into pulled and saved templates, the checks of the forms, and the
// parse and join of the build output. Template data and build output come
// from the daemon, from registries and from builder sandboxes: show them
// only through cleanText or <Untrusted>.

import { cleanText, Limits } from "../../lib/text.ts";
import type { api, BuildInfo, BuildRequest } from "../../lib/services.ts";

/** OfficialTemplates are the agent templates that the CLI can build (templates/embed.go). */
export const OfficialTemplates = ["claude-code", "codex", "copilot", "docker-agent", "gemini", "kiro", "opencode"] as const;

/** BaseLabel is the label of a saved template: the reference of its base. */
export const BaseLabel = "org.opencontainers.image.base.name";

/** MaxBuildLines is the number of output lines that the screen keeps (services.MaxBuildLines). */
export const MaxBuildLines = 10000;

/** MaxBuildArgs is the most build arguments of one build. */
export const MaxBuildArgs = 64;

/** MaxExclude is the most paths that a save leaves out. */
export const MaxExclude = 64;

/** MaxRef is the longest template reference. */
export const MaxRef = 1024;

const maxArgValue = 4096;
const maxExcludePath = 4096;
const buildArgKey = /^[A-Za-z_][A-Za-z0-9_]{0,127}$/;
// Control characters, white space and format characters cannot be in a
// reference or a path.
const badRefChar = /[\s\p{Cc}\p{Cf}]/u;
const badPathChar = /[\p{Cc}\p{Cf}]/u;

/** baseOf returns the base reference of a saved template, or "". */
export function baseOf(t: api.Template): string {
  const v = t.labels?.[BaseLabel];
  return typeof v === "string" ? v : "";
}

/** splitTemplates splits the templates into pulled and saved templates, each sorted by reference. */
export function splitTemplates(list: readonly api.Template[]): { pulled: api.Template[]; saved: api.Template[] } {
  const sorted = [...list].sort((a, b) => a.ref.localeCompare(b.ref, "en"));
  return {
    pulled: sorted.filter((t) => baseOf(t) === ""),
    saved: sorted.filter((t) => baseOf(t) !== ""),
  };
}

/**
 * spaceOf returns the disk space of a template, and the part of it that
 * other templates also use. A removal frees the difference. An older daemon
 * gives only the sizes of the root file system and the base disk.
 */
export function spaceOf(t: api.Template): { disk: number; shared: number } {
  if (typeof t.disk_bytes !== "number") {
    return { disk: t.size_bytes + (t.base_disk_bytes ?? 0), shared: 0 };
  }
  return { disk: t.disk_bytes, shared: Math.min(t.shared_bytes ?? 0, t.disk_bytes) };
}

/** shortDigest returns the first 12 hex characters of a digest. */
export function shortDigest(digest: string | null | undefined): string {
  if (!digest) {
    return "";
  }
  const hex = digest.includes(":") ? digest.slice(digest.indexOf(":") + 1) : digest;
  return hex.slice(0, 12);
}

/**
 * refProblem returns why a template reference is not valid, or "". The
 * daemon checks the full grammar: this check finds only the common
 * mistakes.
 */
export function refProblem(ref: string): string {
  const r = ref.trim();
  if (r === "") {
    return "Type a template name, for example my-template:1.";
  }
  if (r.length > MaxRef) {
    return "The name is too long.";
  }
  if (badRefChar.test(r)) {
    return "The name must not have spaces or control characters.";
  }
  if (r.startsWith("-")) {
    return "The name must not start with a hyphen.";
  }
  return "";
}

/** splitLines returns the lines of a text with no white space at the ends, and no empty lines. */
export function splitLines(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l !== "");
}

/** parseBuildArgs reads build arguments, one KEY=VALUE on each line. */
export function parseBuildArgs(text: string): { args: string[]; problem: string } {
  const args = splitLines(text);
  if (args.length > MaxBuildArgs) {
    return { args: [], problem: `Give at most ${MaxBuildArgs} build arguments.` };
  }
  for (const a of args) {
    const eq = a.indexOf("=");
    const key = eq < 0 ? a : a.slice(0, eq);
    if (eq < 0 || !buildArgKey.test(key)) {
      return { args: [], problem: `Write each build argument as KEY=VALUE: ${cleanText(a, 60)}` };
    }
    const value = a.slice(eq + 1);
    if (value.length > maxArgValue || badPathChar.test(value)) {
      return { args: [], problem: `The value of ${key} is not valid.` };
    }
  }
  return { args, problem: "" };
}

/**
 * parseExclude reads the guest paths that a save leaves out, one on each
 * line: absolute paths, or paths that start with "~/".
 */
export function parseExclude(text: string): { paths: string[]; problem: string } {
  const paths = splitLines(text);
  if (paths.length > MaxExclude) {
    return { paths: [], problem: `Give at most ${MaxExclude} paths.` };
  }
  for (const p of paths) {
    if (!validExcludePath(p)) {
      return { paths: [], problem: `Give absolute guest paths, or paths that start with "~/": ${cleanText(p, 60)}` };
    }
  }
  return { paths, problem: "" };
}

function validExcludePath(p: string): boolean {
  if (p.length > maxExcludePath || badPathChar.test(p)) {
    return false;
  }
  let rest: string;
  if (p.startsWith("~/")) {
    rest = p.slice(2);
  } else if (p.startsWith("/") && p !== "/") {
    rest = p.slice(1);
  } else {
    return false;
  }
  // A clean path: no empty, "." or ".." parts, and no slash at the end.
  return rest !== "" && rest.split("/").every((part) => part !== "" && part !== "." && part !== "..");
}

/** canIncludeWorkspace tells if a save can include the workspace of a sandbox. */
export function canIncludeWorkspace(sb: api.Sandbox | null | undefined): boolean {
  const mode = String(sb?.mode ?? "");
  return mode === "mountless" || mode === "clone";
}

/** isRunning tells if a save of the sandbox must stop it first. */
export function isRunning(sb: api.Sandbox | null | undefined): boolean {
  const st = String(sb?.state ?? "");
  return st === "running" || st === "starting" || st === "stopping";
}

/** suggestRef returns a template name for a save of the sandbox name. */
export function suggestRef(name: string): string {
  const base = name
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, "-")
    .replace(/^[^a-z0-9]+|[^a-z0-9]+$/g, "");
  return `${base || "my-template"}:1`;
}

/** suggestTag returns a template name for a build of the folder path. */
export function suggestTag(path: string): string {
  const parts = path.split(/[\\/]/).filter((p) => p !== "");
  return suggestRef(parts[parts.length - 1] ?? "");
}

/** BuildState is the state of a build that the screen shows. */
export type BuildState = "running" | "succeeded" | "failed" | "cancelled";

/** buildState returns the state of a build. */
export function buildState(info: BuildInfo): BuildState {
  if (!info.done) {
    return "running";
  }
  if (info.cancelled) {
    return "cancelled";
  }
  return info.exit_code === 0 && !info.error ? "succeeded" : "failed";
}

/** BuildStateText are the labels of the build states. */
export const BuildStateText: Record<BuildState, string> = {
  running: "Running",
  succeeded: "Done",
  failed: "Failed",
  cancelled: "Cancelled",
};

/** buildTitle returns the name of a build: its tag, or the official template. */
export function buildTitle(req: BuildRequest | null | undefined): string {
  if (!req) {
    return "";
  }
  if (req.tag) {
    return req.tag;
  }
  if (req.official) {
    return req.official;
  }
  return req.context;
}

/** BuildEventData is a parsed "sandpit:build" event (services.BuildEvent). */
export interface BuildEventData {
  id: string;
  lines: string[];
  /** first is the index of the first line of lines, or -1 when the event has none. */
  first: number;
  done: boolean;
  exitCode: number;
  error: string;
}

/**
 * parseBuildEvent reads the data of a "sandpit:build" event. It returns
 * null when the data is not a build event. It keeps at most MaxBuildLines
 * lines, and only lines that are strings.
 */
export function parseBuildEvent(data: unknown): BuildEventData | null {
  if (typeof data !== "object" || data === null || Array.isArray(data)) {
    return null;
  }
  const d = data as Record<string, unknown>;
  if (typeof d.id !== "string" || d.id === "" || d.id.length > Limits.short) {
    return null;
  }
  let lines: string[] = [];
  let first = -1;
  if (Array.isArray(d.lines)) {
    let raw = d.lines;
    if (Number.isSafeInteger(d.first) && (d.first as number) >= 0) {
      first = d.first as number;
    }
    if (raw.length > MaxBuildLines) {
      if (first >= 0) {
        first += raw.length - MaxBuildLines;
      }
      raw = raw.slice(raw.length - MaxBuildLines);
    }
    lines = raw.map((l) => (typeof l === "string" ? l : ""));
  }
  return {
    id: d.id,
    lines,
    first,
    done: d.done === true,
    exitCode: Number.isSafeInteger(d.exit_code) ? (d.exit_code as number) : 0,
    error: typeof d.error === "string" ? d.error : "",
  };
}

/** LogView is the output of a build that the screen keeps. */
export interface LogView {
  id: string;
  lines: string[];
  /** first is the index of lines[0] in the output of the build. */
  first: number;
  /**
   * end is the index of the line after the last line of lines. After a
   * gap, end is more than first + lines.length.
   */
  end: number;
  /** gap tells that some lines are missing between the kept lines. */
  gap: boolean;
}

/** logFrom makes a LogView from a BuildLog. */
export function logFrom(id: string, lines: readonly string[] | null | undefined, dropped: number): LogView {
  const first = Math.max(0, dropped);
  const kept = [...(lines ?? [])];
  return capLog({ id, lines: kept, first, end: first + kept.length, gap: false });
}

/**
 * joinLines adds the lines of an event to a log. The line index of the
 * event drops the lines that the log has already. An event with no index
 * adds all its lines.
 */
export function joinLines(log: LogView, ev: BuildEventData): LogView {
  if (ev.lines.length === 0) {
    return log;
  }
  if (ev.first < 0) {
    return capLog({ ...log, lines: [...log.lines, ...ev.lines], end: log.end + ev.lines.length });
  }
  const end = ev.first + ev.lines.length;
  if (end <= log.end) {
    return log;
  }
  if (ev.first > log.end) {
    // The event comes after lines that the log does not have.
    if (log.lines.length === 0) {
      return capLog({ ...log, lines: [...ev.lines], first: ev.first, end, gap: true });
    }
    return capLog({ ...log, lines: [...log.lines, ...ev.lines], end, gap: true });
  }
  return capLog({ ...log, lines: [...log.lines, ...ev.lines.slice(log.end - ev.first)], end });
}

function capLog(log: LogView): LogView {
  const over = log.lines.length - MaxBuildLines;
  if (over <= 0) {
    return log;
  }
  return { ...log, lines: log.lines.slice(over), first: log.first + over };
}

/** OpView is a pull or a save that runs. */
export interface OpView {
  id: string;
  kind: "pull" | "save";
  /** ref is the template reference of the operation. */
  ref: string;
  /** sandbox is the name of the sandbox of a save. */
  sandbox: string;
  progress: string;
  cancelling: boolean;
  /** known are the warnings of the sandbox before a save. */
  known: string[];
}

/**
 * saveWarnings returns the warnings that a save added to its sandbox, for
 * example about entries that the template cannot hold. known are the
 * warnings of the sandbox before the save.
 */
export function saveWarnings(sb: api.Sandbox | null | undefined, known: readonly string[]): string[] {
  return warningList(sb?.warnings).filter((w) => !known.includes(w)).slice(0, 20);
}

/**
 * pullWarnings returns the warnings of a pull, for example that the registry
 * does not have the image and the daemon used another one.
 */
export function pullWarnings(op: api.Operation | null | undefined): string[] {
  return warningList(op?.warnings).slice(0, 20);
}

function warningList(list: unknown): string[] {
  return Array.isArray(list) ? list.filter((w): w is string => typeof w === "string" && w !== "") : [];
}

/** progressOf returns the progress text of an operation event, or "". */
export function progressOf(data: Record<string, unknown>): string {
  return typeof data.progress === "string" ? data.progress : "";
}
