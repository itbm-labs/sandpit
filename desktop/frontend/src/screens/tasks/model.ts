// The facts and the checks of the Tasks screen that need no page. The names
// of the agents, the errors and the warnings come from a sandbox: show them
// only as cleaned text.

import type { api } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { sizeArg } from "../sandboxes/command.ts";
import { cpusProblem, type Facts, parseBytes, pathProblem, sizeProblem } from "../sandboxes/create.ts";

/** MaxAttempts is the most attempts of a task. */
export const MaxAttempts = 16;

/** MaxPrompt and MaxCheck are the longest texts of a task, in bytes. */
export const MaxPrompt = 32 << 10;
export const MaxCheck = 8 << 10;

/** isEnd tells if an attempt has one of the last states. */
export function isEnd(a: Pick<api.TaskAttempt, "state">): boolean {
  return ["succeeded", "failed", "stopped"].includes(String(a.state));
}

/** Badge is the text and the style of a badge. */
export interface Badge {
  text: string;
  style: string;
}

const styles: Readonly<Record<string, string>> = { succeeded: "ok", failed: "bad", starting: "info", running: "info", saving: "info", checking: "info" };

/** stateName returns the state of an attempt as the daemon names it, cleaned. */
export const stateName = (state: unknown): string => cleanText(state, 32) || "unknown";

/** stateBadge returns the badge of the state of an attempt. */
export function stateBadge(state: unknown): Badge {
  const s = stateName(state);
  return { text: s.charAt(0).toUpperCase() + s.slice(1), style: Object.hasOwn(styles, s) ? styles[s] : "" };
}

/** checkBadge returns the result of the check of an attempt, or null. */
export function checkBadge(c: api.TaskCheck | null | undefined): Badge | null {
  if (!c) {
    return null;
  }
  if (c.passed) {
    return { text: "Passed", style: "ok" };
  }
  return { text: typeof c.exit_code === "number" ? `Failed (${c.exit_code})` : "Did not end", style: "bad" };
}

/** formatSpan returns a time span, for example "4 min 12 s". */
export function formatSpan(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) {
    return "0 s";
  }
  const s = Math.round(ms / 1000);
  if (s < 60) {
    return `${s} s`;
  }
  const min = Math.floor(s / 60);
  if (min < 60) {
    return s % 60 ? `${min} min ${s % 60} s` : `${min} min`;
  }
  return min % 60 ? `${Math.floor(min / 60)} h ${min % 60} min` : `${min / 60} h`;
}

/** agentTime returns how long the agent of an attempt ran until now, or "" before its start. */
export function agentTime(a: api.TaskAttempt, now: number): string {
  const start = Date.parse(a.started_at ?? "");
  if (Number.isNaN(start)) {
    return "";
  }
  const end = Date.parse(a.ended_at ?? a.finished_at ?? "");
  if (Number.isNaN(end)) {
    return isEnd(a) ? "" : formatSpan(now - start);
  }
  return formatSpan(end - start);
}

/** taskSummary returns the states of the attempts of a task, for example "3 succeeded, 1 running". */
export function taskSummary(t: Pick<api.Task, "attempts">): string {
  const counts = new Map<string, number>();
  for (const a of t.attempts ?? []) {
    const s = stateName(a.state);
    counts.set(s, (counts.get(s) ?? 0) + 1);
  }
  return [...counts].map(([s, n]) => `${n} ${s}`).join(", ");
}

/** taskBadge returns the state of a task: it runs, or how many attempts succeeded and passed the check. */
export function taskBadge(t: api.Task): Badge {
  const list = t.attempts ?? [];
  if (t.active) {
    return { text: "Running", style: "info" };
  }
  const good = list.filter((a) => String(a.state) === "succeeded" && (!t.check || a.check?.passed)).length;
  if (good > 0) {
    return { text: good === list.length ? "Succeeded" : `${good} of ${list.length} succeeded`, style: "ok" };
  }
  return list.some((a) => String(a.state) !== "stopped") ? { text: "Failed", style: "bad" } : { text: "Stopped", style: "" };
}

/** agentNames returns the agents of a task, each one time. */
export function agentNames(t: Pick<api.Task, "attempts">): string[] {
  return [...new Set((t.attempts ?? []).map((a) => a.agent))];
}

/** folderOf returns the folder where the agents work. */
export function folderOf(t: Pick<api.Task, "repository" | "folder">): string {
  if (!t.folder) {
    return t.repository;
  }
  const sep = /^[A-Za-z]:\\/.test(t.repository) ? "\\" : "/";
  return t.repository + sep + t.folder.replaceAll("/", sep);
}

/** Times are the time limits that the dialog has, in seconds. */
export const Times: ReadonlyArray<{ value: number; label: string }> = [
  { value: 900, label: "15 minutes" },
  { value: 1800, label: "30 minutes" },
  { value: 3600, label: "1 hour" },
  { value: 7200, label: "2 hours" },
  { value: 14400, label: "4 hours" },
  { value: 28800, label: "8 hours" },
  { value: 86400, label: "24 hours" },
];

/** TaskForm has the values of the dialog "New task", as the user typed them. */
export interface TaskForm {
  folder: string;
  prompt: string;
  agents: string[];
  count: string;
  check: string;
  timeout: number;
  name: string;
  mode: string;
  parallel: string;
  cpus: string;
  memory: string;
  keepRunning: boolean;
}

export type TaskField = "folder" | "prompt" | "agents" | "count" | "check" | "name" | "parallel" | "cpus" | "memory";

/** taskFields has the fields in the order of the dialog. */
export const taskFields: readonly TaskField[] = ["folder", "prompt", "agents", "count", "check", "name", "parallel", "cpus", "memory"];

/** inMore tells if a field is in the part "More options". */
export const inMore = (f: TaskField): boolean => ["name", "parallel", "cpus", "memory"].includes(f);

/** newTaskForm returns the values for a new task, or for the same work as t. */
export function newTaskForm(t?: api.Task | null): TaskForm {
  const agents = t ? agentNames(t) : ["claude"];
  const all = t?.attempts?.length ?? 1;
  return {
    folder: t ? folderOf(t) : "",
    prompt: t?.prompt ?? "",
    agents,
    count: String(Math.max(1, Math.floor(all / Math.max(1, agents.length)))),
    check: t?.check ?? "",
    timeout: t?.timeout_s || 7200,
    name: "",
    mode: String(t?.mode ?? "") === "review" ? "review" : "clone",
    parallel: t?.parallel ? String(t.parallel) : "",
    // A daemon of an older version does not tell these values.
    cpus: t?.resources?.cpus ? String(t.resources.cpus) : "",
    memory: t?.resources?.memory_bytes ? sizeArg(t.resources.memory_bytes) : "",
    keepRunning: !!t?.keep_running,
  };
}

/** usesMore tells if the part "More options" has a value that is not the default, so that the dialog shows the part. */
export const usesMore = (f: TaskForm): boolean => f.mode !== "clone" || [f.name, f.parallel, f.cpus, f.memory].some((v) => v !== "") || f.keepRunning;

const bytesOf = (s: string) => new TextEncoder().encode(s).length;

/** whole returns the whole number of a field, or null. */
function whole(text: string): number | null {
  return /^[0-9]{1,6}$/.test(text.trim()) ? Number(text.trim()) : null;
}

export interface CheckedTask {
  /** problems are the wrong values, and missing the necessary ones that are empty. */
  problems: Partial<Record<TaskField, string>>;
  missing: Partial<Record<TaskField, string>>;
  /** total is the number of the attempts, or 0 when it is not known. */
  total: number;
  request: api.TaskCreate;
}

/** checkTask checks the values and makes the request. The daemon checks each value again. */
export function checkTask(f: TaskForm, facts: Facts): CheckedTask {
  const problems: CheckedTask["problems"] = {};
  const missing: CheckedTask["missing"] = {};
  const folder = f.folder.trim();
  if (folder === "") {
    missing.folder = "Select a folder.";
  } else {
    const p = pathProblem(folder, "the folder", facts);
    if (p) {
      problems.folder = p;
    }
  }
  const prompt = f.prompt.trim();
  if (prompt === "") {
    missing.prompt = "Type the work for the agents.";
  } else if (prompt.startsWith("-")) {
    problems.prompt = "The text must not start with a hyphen, because an agent can read it as an option.";
  } else if (bytesOf(prompt) > MaxPrompt) {
    problems.prompt = "The text is longer than 32 KiB. Put the long part into a file of the repository, and tell the agent to read it.";
  }
  if (f.agents.length === 0) {
    missing.agents = "Select at least one agent.";
  }
  const count = whole(f.count);
  const total = (count ?? 0) * f.agents.length;
  if (f.count.trim() === "") {
    missing.count = "Type a number.";
  } else if (count === null || count < 1 || count > MaxAttempts) {
    problems.count = `Type a number from 1 to ${MaxAttempts}.`;
  } else if (total > MaxAttempts) {
    problems.count = `A task has at most ${MaxAttempts} attempts. These values give ${total}.`;
  }
  if (bytesOf(f.check.trim()) > MaxCheck) {
    problems.check = "The command is longer than 8 KiB. Put it into a script of the repository.";
  }
  const name = f.name.trim();
  if (name !== "" && !/^[a-z0-9][a-z0-9-]{0,38}[a-z0-9]$/.test(name)) {
    problems.name = "Use 2 to 40 lower case letters, digits and hyphens. Start and end the name with a letter or a digit.";
  }
  const parallel = whole(f.parallel);
  if (f.parallel.trim() !== "" && (parallel === null || parallel < 1 || parallel > MaxAttempts)) {
    problems.parallel = `Type a number from 1 to ${MaxAttempts}, or nothing.`;
  }
  const cpus = f.cpus.trim();
  const memory = f.memory.trim();
  for (const [field, p] of [
    ["cpus", cpus === "" ? "" : cpusProblem(cpus, facts.cpus)],
    ["memory", memory === "" ? "" : sizeProblem(memory)],
  ] as const) {
    if (p) {
      problems[field] = p;
    }
  }
  const request: api.TaskCreate = {
    prompt,
    agents: f.agents,
    count: count ?? 1,
    timeout_s: f.timeout,
    sandbox: {
      agent: f.agents[0] ?? "",
      workspace: folder,
      mode: f.mode as api.WorkspaceMode,
      ...(cpus || memory ? { resources: { ...(cpus ? { cpus: Number(cpus) } : {}), ...(memory ? { memory_bytes: parseBytes(memory) ?? undefined } : {}) } } : {}),
    },
    ...(f.check.trim() ? { check: f.check.trim() } : {}),
    ...(name ? { name } : {}),
    ...(parallel ? { parallel } : {}),
    ...(f.keepRunning ? { keep_running: true } : {}),
  };
  return { problems, missing, total: problems.count ? 0 : total, request };
}

/** patchPath returns the path of a file from the title of its patch, "a/X b/X", or the title for a rename. */
export function patchPath(title: string): string {
  const half = (title.length - 1) / 2;
  if (title.startsWith("a/") && title[half] === " " && title.slice(half + 1, half + 3) === "b/" && title.slice(2, half) === title.slice(half + 3)) {
    return title.slice(2, half);
  }
  return title;
}
