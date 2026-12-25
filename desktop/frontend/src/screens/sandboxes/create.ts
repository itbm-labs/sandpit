// The values of the "New sandbox" dialog, the checks with the limits of the
// daemon (internal/sandbox/create.go) and the create request. The
// daemon has the last word: a check here only shows a mistake before the
// user presses Create.

import { parseSize } from "../../lib/display.ts";
import { parseKitLines } from "../../lib/kits.ts";
import { nameProblem } from "../../lib/names.ts";
import type { api, NetworkAccess } from "../../lib/services.ts";
import { hasUnsafe } from "../../lib/text.ts";
import { BaseFull } from "./model.ts";

/** Limits of the daemon for a new sandbox. */
export const CreateLimits = {
  maxPath: 4096,
  maxMounts: 32,
  maxShadows: 32,
  maxEnv: 256,
  maxEnvName: 256,
  /** maxText is the longest value of a variable, and the longest agent argument, in bytes. */
  maxText: 32 * 1024,
  maxArgs: 256,
  maxBranch: 255,
  maxTemplate: 1024,
  /** minSize is the smallest memory and disk limit. */
  minSize: 64 * 1024 * 1024,
  maxKeys: 16,
} as const;

/** MountRow is one more folder of the sandbox. */
export interface MountRow {
  source: string;
  /** destination is the path in the sandbox. Empty: the path of the source. */
  destination: string;
  readOnly: boolean;
}

/** Form has the values of the dialog, as the user typed them. */
export interface Form {
  agent: string;
  mode: string;
  workspace: string;
  name: string;
  /** base is the short name of a base template, or "" for the settings. */
  base: string;
  backend: string;
  display: string;
  start: boolean;
  template: string;
  kits: string;
  cpus: string;
  memory: string;
  disk: string;
  env: string;
  args: string;
  /** agentConfig tells if the sandbox gets a copy of the user's own configuration of the agent. "": the settings decide. */
  agentConfig: "" | "share" | "off";
  mounts: MountRow[];
  shadows: string;
  worktree: string;
  /** caches are the names of the package caches (lib/caches.ts). */
  caches: string[];
  /** cacheScope tells which sandboxes share the caches. "": those of the project. */
  cacheScope: "" | "all";
  network: "" | "allow-all" | "deny-all";
  sshAgent: boolean;
  sshKeys: string[];
  sshConfirm: boolean;
  mcp: boolean;
}

/** newForm returns the values of a new dialog. */
export function newForm(): Form {
  return {
    agent: "claude",
    mode: "direct",
    workspace: "",
    name: "",
    base: "",
    backend: "",
    display: "",
    start: true,
    template: "",
    kits: "",
    cpus: "",
    memory: "",
    disk: "",
    env: "",
    args: "",
    agentConfig: "",
    mounts: [],
    shadows: "",
    worktree: "",
    caches: [],
    cacheScope: "",
    network: "",
    sshAgent: false,
    sshKeys: [],
    sshConfirm: true,
    mcp: true,
  };
}

/** advancedFields are the fields of the Advanced section, in their order. */
export const advancedFields = [
  "template",
  "kits",
  "cpus",
  "memory",
  "disk",
  "env",
  "args",
  "agentConfig",
  "mounts",
  "shadows",
  "worktree",
  "caches",
  "network",
  "sshAgent",
  "mcp",
] as const satisfies readonly (keyof Form)[];

export type AdvancedField = (typeof advancedFields)[number];

/** Field is a field with a problem of its own. */
export type Field = "workspace" | "name" | "base" | AdvancedField;

/** fieldOrder is the order of the fields on the screen. */
export const fieldOrder: readonly Field[] = ["workspace", "name", "base", ...advancedFields];

/** isAdvanced tells if a field is in the Advanced section. */
export function isAdvanced(f: Field): f is AdvancedField {
  return (advancedFields as readonly string[]).includes(f);
}

/** changedAdvanced counts the options of the Advanced section that are not the default. */
export function changedAdvanced(f: Form): number {
  const d = newForm();
  const applies = appliesTo(f.mode);
  return advancedFields.filter((k) => {
    if (((k === "shadows" || k === "worktree") && !applies[k]) || (k === "agentConfig" && !hasConfig(f.agent))) {
      return false;
    }
    const v = f[k];
    return Array.isArray(v) ? v.length > 0 : typeof v === "string" ? v.trim() !== "" : v !== d[k];
  }).length;
}

/** hasConfig tells if an agent can have configuration files of the user: a shell has none. */
export function hasConfig(agent: string): boolean {
  return agent !== "shell";
}

/** appliesTo tells which options a workspace mode has. */
export function appliesTo(mode: string): { folder: boolean; shadows: boolean; worktree: boolean; writableMounts: boolean } {
  const direct = mode === "direct" || mode === "review";
  return { folder: mode !== "mountless", shadows: direct, worktree: direct, writableMounts: mode !== "review" };
}

/** Facts are what the dialog knows about the computer. */
export interface Facts {
  /** windows tells that the app runs on Windows. */
  windows: boolean;
  /** cpus is the number of CPUs of the computer, or 0 when it is not known. */
  cpus: number;
}

/** Problems has the text for each field with a mistake. */
export type Problems = Partial<Record<Field, string>>;

/** Checked is the result of checkForm. */
export interface Checked {
  problems: Problems;
  /** missing are the fields that the user must still fill. Their text shows after Create. */
  missing: Problems;
  request: api.SandboxCreate;
  network: NetworkAccess;
}

const encoder = new TextEncoder();

function bytesOf(s: string): number {
  return encoder.encode(s).length;
}

/** lines returns the lines of a text with no space around them, and no empty lines. */
function lines(text: string): string[] {
  return text
    .split("\n")
    .map((l) => l.trim())
    .filter((l) => l !== "");
}

/** pathProblem checks a host path. what starts the text, for example "The folder". */
export function pathProblem(path: string, what: string, facts: Facts): string {
  if (hasUnsafe(path)) {
    return `Remove the control characters and the invisible characters from ${what}.`;
  }
  if (bytesOf(path) > CreateLimits.maxPath) {
    return `Use a path of at most ${CreateLimits.maxPath} bytes for ${what}.`;
  }
  const home = path === "~" || path.startsWith("~/") || (facts.windows && path.startsWith("~\\"));
  if (home || (facts.windows ? /^([A-Za-z]:[\\/]|\\\\)/.test(path) : path.startsWith("/"))) {
    return "";
  }
  return facts.windows ? `Start ${what} with a drive, for example C:\\, or with ~\\.` : `Start ${what} with / or ~/.`;
}

const systemPaths = ["/proc", "/sys", "/dev", "/.sandpit", "/run/sandpit", "/etc/resolv.conf", "/etc/hosts"];

function within(p: string, dir: string): boolean {
  return p === dir || p.startsWith(`${dir}/`);
}

/** cleanGuestPath removes empty parts, "." and ".." from an absolute path of the sandbox. */
function cleanGuestPath(p: string): string {
  const out: string[] = [];
  for (const part of p.split("/")) {
    if (part === "..") {
      out.pop();
    } else if (part !== "" && part !== ".") {
      out.push(part);
    }
  }
  return `/${out.join("/")}`;
}

/** guestPathProblem checks the path of a mount in the sandbox. */
function guestPathProblem(p: string): string {
  if (hasUnsafe(p) || bytesOf(p) > CreateLimits.maxPath) {
    return "The path in the sandbox is not valid.";
  }
  const c = cleanGuestPath(p);
  if (!p.startsWith("/") || c === "/") {
    return "The path in the sandbox must start with /, and must not be only /.";
  }
  const system = systemPaths.find((s) => within(c, s) || within(s, c));
  return system ? `The sandbox needs its system path ${system}. Use another path in the sandbox.` : "";
}

function mountsProblem(mounts: readonly MountRow[], facts: Facts): string {
  if (mounts.length > CreateLimits.maxMounts) {
    return `Give at most ${CreateLimits.maxMounts} folders.`;
  }
  const many = mounts.length > 1;
  for (let i = 0; i < mounts.length; i++) {
    const source = mounts[i].source.trim();
    const destination = mounts[i].destination.trim();
    const what = many ? `folder ${i + 1}` : "the folder";
    const p = source === "" ? `Select ${what}, or remove the row.` : pathProblem(source, what, facts) || (destination === "" ? "" : guestPathProblem(destination));
    if (p !== "") {
      return many && !p.includes(what) ? `Folder ${i + 1}: ${p}` : p;
    }
  }
  return "";
}

function shadowsProblem(list: readonly string[]): string {
  if (list.length > CreateLimits.maxShadows) {
    return `Give at most ${CreateLimits.maxShadows} shadow folders.`;
  }
  const seen = new Set<string>();
  for (const s of list) {
    if (hasUnsafe(s) || bytesOf(s) > CreateLimits.maxPath) {
      return "A shadow folder is not valid.";
    }
    const parts = s.split("/").filter((p) => p !== "" && p !== ".");
    if (s.startsWith("/") || s.startsWith("~") || parts.length === 0 || parts.includes("..")) {
      return `“${s}” is not a path in the workspace. Give a relative path, for example node_modules.`;
    }
    const key = parts.join("/");
    if (seen.has(key)) {
      return `“${key}” is in the list two times.`;
    }
    seen.add(key);
  }
  return "";
}

/** branchProblem checks the branch of a new Git worktree. */
export function branchProblem(b: string): string {
  if (b === "") {
    return "";
  }
  const bad =
    bytesOf(b) > CreateLimits.maxBranch ||
    b.startsWith("-") ||
    b.endsWith(".") ||
    b.includes("..") ||
    /[\s~^:?*[\\]/.test(b) ||
    hasUnsafe(b) ||
    b.split("/").some((p) => p === "" || p.startsWith(".") || p.endsWith(".lock"));
  return bad ? "This is not a valid name of a Git branch, for example feature/login." : "";
}

/** parseBytes reads a size as the CLI does: "4g", "512m", "4GiB". All units are powers of 1024. It returns null for a text that is not a size. */
export function parseBytes(text: string): number | null {
  const m = /^(\d+(?:\.\d+)?)\s*([kmgt]?)(?:i?b)?$/.exec(text.trim().toLowerCase());
  if (!m) {
    return null;
  }
  const power = m[2] === "" ? 0 : "kmgt".indexOf(m[2]) + 1;
  const v = Math.trunc(Number(m[1]) * 1024 ** power);
  return Number.isSafeInteger(v) ? v : null;
}

/** sizeProblem checks a memory or disk limit. */
export function sizeProblem(text: string): string {
  const v = parseBytes(text);
  if (v === null) {
    return "Give a size, for example 8g or 512m.";
  }
  return v < CreateLimits.minSize ? "Give at least 64m." : "";
}

export function cpusProblem(text: string, cpus: number): string {
  if (!/^\d{1,6}$/.test(text) || Number(text) === 0) {
    return "Give a whole number, for example 4.";
  }
  return cpus > 0 && Number(text) > cpus ? `This computer has ${cpus === 1 ? "1 CPU" : `${cpus} CPUs`}.` : "";
}

const envName = /^[A-Za-z_][A-Za-z0-9_]*$/;

/**
 * parseEnv reads NAME=VALUE lines. An empty line and a line that starts with
 * "#" do not count. A value stays as it is, also its spaces and quotes. A
 * problem never has a value, because a value can be private.
 */
export function parseEnv(text: string): { env: Record<string, string>; problem: string } {
  const env: Record<string, string> = {};
  const fail = (n: number, p: string) => ({ env: {}, problem: `Line ${n}: ${p}` });
  const all = text.split("\n");
  for (let i = 0; i < all.length; i++) {
    const line = all[i].replace(/\r$/, "");
    if (line.trim() === "" || line.trimStart().startsWith("#")) {
      continue;
    }
    const eq = line.indexOf("=");
    if (eq < 0) {
      return fail(i + 1, "write NAME=VALUE.");
    }
    const name = line.slice(0, eq).trim();
    const value = line.slice(eq + 1);
    if (!envName.test(name) || name.length > CreateLimits.maxEnvName) {
      return fail(i + 1, "a name has letters, digits and underscores, and does not start with a digit.");
    }
    if (Object.hasOwn(env, name)) {
      return fail(i + 1, `the name ${name} is in the list two times.`);
    }
    if (value.includes("\u0000") || bytesOf(value) > CreateLimits.maxText) {
      return fail(i + 1, `the value of ${name} is not valid or too long.`);
    }
    env[name] = value;
  }
  if (Object.keys(env).length > CreateLimits.maxEnv) {
    return { env: {}, problem: `Give at most ${CreateLimits.maxEnv} variables.` };
  }
  return { env, problem: "" };
}

/**
 * parseArgs splits a text into arguments as a POSIX shell does: spaces
 * separate the arguments, and quotes and backslashes keep a space. It does
 * not replace a variable or a "*".
 */
export function parseArgs(text: string): { args: string[]; problem: string } {
  const args: string[] = [];
  let arg: string | null = null;
  let quote = "";
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (quote === "'") {
      if (c === "'") {
        quote = "";
      } else {
        arg += c;
      }
    } else if (c === "\\") {
      const next = text[i + 1];
      if (next === undefined) {
        return { args: [], problem: "The text ends with a backslash." };
      }
      // In double quotes, a backslash is only before these characters.
      arg = (arg ?? "") + (quote === '"' && !'"\\$`'.includes(next) ? `\\${next}` : next);
      i++;
    } else if (quote === '"') {
      if (c === '"') {
        quote = "";
      } else {
        arg += c;
      }
    } else if (c === "'" || c === '"') {
      quote = c;
      arg ??= "";
    } else if (/\s/.test(c)) {
      if (arg !== null) {
        args.push(arg);
        arg = null;
      }
    } else {
      arg = (arg ?? "") + c;
    }
  }
  if (quote !== "") {
    return { args: [], problem: `Close the quote ${quote}.` };
  }
  if (arg !== null) {
    args.push(arg);
  }
  if (args.length > CreateLimits.maxArgs) {
    return { args: [], problem: `Give at most ${CreateLimits.maxArgs} arguments.` };
  }
  if (args.some((a) => a.includes("\u0000") || bytesOf(a) > CreateLimits.maxText)) {
    return { args: [], problem: "An argument is not valid or too long." };
  }
  return { args, problem: "" };
}

/** checkForm checks the values of the dialog and makes the create request. */
export function checkForm(f: Form, facts: Facts): Checked {
  const problems: Problems = {};
  const missing: Problems = {};
  const applies = appliesTo(f.mode);
  const set = (field: Field, problem: string) => {
    if (problem !== "") {
      problems[field] = problem;
    }
  };
  const req: api.SandboxCreate = { agent: f.agent, mode: f.mode as api.WorkspaceMode, start: f.start };

  if (applies.folder) {
    const workspace = f.workspace.trim();
    if (workspace === "") {
      missing.workspace = "Select the workspace folder.";
    } else {
      set("workspace", pathProblem(workspace, "the folder", facts));
      req.workspace = workspace;
    }
  }
  const name = f.name.trim();
  if (name !== "") {
    set("name", nameProblem(name));
    req.name = name;
  }
  if (f.backend !== "") {
    req.backend = f.backend;
  }
  const size = parseSize(f.display);
  if (size) {
    req.display = size;
  }

  const kits = parseKitLines(f.kits);
  if (f.kits.trim() !== "") {
    set("kits", kits.problem);
    req.kits = kits.kits;
  }
  const template = f.template.trim();
  if (template !== "") {
    if (f.kits.trim() !== "") {
      set("template", "The image of a sandbox with kits comes from its first kit. Remove the template or the kits.");
    } else if (template.length > CreateLimits.maxTemplate || /\s/.test(template) || hasUnsafe(template)) {
      set("template", "This is not a valid template reference, for example ghcr.io/acme/agent:1.");
    }
    req.template = template;
  }
  if (f.base !== "") {
    if (f.kits.trim() !== "") {
      set("base", "The image of a sandbox with kits comes from its first kit. Select the default base template, or remove the kits.");
    } else if (template !== "") {
      set("base", "You selected a template and a base template. Select the default base template, or remove the template.");
    } else if (size && f.base !== BaseFull) {
      set("base", "A display needs the base template Full. Select Full or the default base template.");
    }
    req.template ??= f.base;
  }

  const resources: api.Resources = {};
  const cpus = f.cpus.trim();
  if (cpus !== "") {
    set("cpus", cpusProblem(cpus, facts.cpus));
    resources.cpus = Number(cpus);
  }
  for (const [field, key] of [
    ["memory", "memory_bytes"],
    ["disk", "disk_bytes"],
  ] as const) {
    const text = f[field].trim();
    if (text !== "") {
      set(field, sizeProblem(text));
      resources[key] = parseBytes(text) ?? 0;
    }
  }
  if (Object.keys(resources).length > 0) {
    req.resources = resources;
  }

  const env = parseEnv(f.env);
  set("env", env.problem);
  if (Object.keys(env.env).length > 0) {
    req.env = env.env;
  }
  const args = parseArgs(f.args);
  set("args", args.problem);
  if (args.args.length > 0) {
    req.agent_args = args.args;
  }
  if (f.agentConfig !== "" && hasConfig(f.agent)) {
    req.agent_config = f.agentConfig === "share";
  }

  if (f.mounts.length > 0) {
    set("mounts", mountsProblem(f.mounts, facts));
    req.mounts = f.mounts.map((m) => ({
      source: m.source.trim(),
      destination: m.destination.trim(),
      ...(m.readOnly || !applies.writableMounts ? { read_only: true } : {}),
    }));
  }
  if (applies.shadows) {
    const shadows = lines(f.shadows);
    if (shadows.length > 0) {
      set("shadows", shadowsProblem(shadows));
      req.shadows = shadows;
    }
  }
  const worktree = f.worktree.trim();
  if (applies.worktree && worktree !== "") {
    set("worktree", branchProblem(worktree));
    req.worktree = worktree;
  }

  if (f.caches.length > 0) {
    if (f.kits.trim() !== "") {
      set("caches", "A sandbox with kits cannot have package caches. Clear the caches, or remove the kits.");
    } else if (f.mode === "mountless" && f.cacheScope !== "all") {
      set("caches", "A sandbox with no folder has no project. Share the caches between all projects, or clear them.");
    }
    req.caches = f.caches as api.PackageCacheName[];
    if (f.cacheScope !== "") {
      req.cache_scope = f.cacheScope as api.PackageCacheScope;
    }
  }

  if (f.sshAgent) {
    if (f.sshKeys.length === 0) {
      set("sshAgent", "Select at least one key.");
    } else if (f.sshKeys.length > CreateLimits.maxKeys) {
      set("sshAgent", `Select at most ${CreateLimits.maxKeys} keys.`);
    }
    req.ssh_agent = { enabled: true, keys: [...f.sshKeys], confirm: f.sshConfirm };
  }
  if (!f.mcp) {
    req.mcp = false;
  }
  return { problems, missing, request: req, network: f.network as NetworkAccess };
}
