// The commands of the CLI that make the same sandbox as the "New sandbox"
// dialog, for a copy into a terminal or a script. The tests of the CLI
// (internal/cli/desktopcommand_test.go) run the commands of the shared file
// internal/cli/testdata/desktop-create.json, so that the flags stay equal.

import { formatKitLine } from "../../lib/kits.ts";
import { defaultName } from "../../lib/names.ts";
import type { api, NetworkAccess } from "../../lib/services.ts";

export interface CommandOptions {
  request: api.SandboxCreate;
  network: NetworkAccess | "";
  /** host is the value of --host for the daemon of the app, or "" when the CLI needs none. */
  host: string;
  /** windows tells that the terminal of this computer has PowerShell. */
  windows: boolean;
  /** taken are the names of the sandboxes that the daemon has. */
  taken?: readonly string[];
}

export interface Commands {
  /** lines are one text for a shell: a command that fails stops the next ones. */
  lines: string[];
  /** problem tells why the CLI cannot do the same. The lines are then empty. */
  problem: string;
}

// The characters that a shell gives to a program with no change. A comma
// makes a list in PowerShell, and "=" at the start of a word is a command
// name in zsh.
const plainPosix = /^[A-Za-z0-9_@%+:,./-][A-Za-z0-9_@%+=:,./-]*$/;
const plainWindows = /^[A-Za-z0-9_+:./\\-][A-Za-z0-9_+=:./\\-]*$/;

/** quote returns an argument as the shell of the terminal needs it. */
export function quote(arg: string, windows: boolean): string {
  if (windows) {
    return plainWindows.test(arg) ? arg : `'${arg.replaceAll("'", "''")}'`;
  }
  return plainPosix.test(arg) ? arg : `'${arg.replaceAll("'", "'\\''")}'`;
}

/** quotePath is quote, but it leaves "~/" to the shell. The CLI also knows "~/", so a quoted path works too. */
function quotePath(path: string, windows: boolean): string {
  if (windows) {
    return quote(path.replace(/^~\\/, "~/"), true);
  }
  return path.startsWith("~/") && plainPosix.test(path.slice(2)) ? path : quote(path, false);
}

/** sizeArg returns a number of bytes as the CLI reads it, with no loss: "4GiB", "1536MiB". */
export function sizeArg(bytes: number): string {
  for (const [unit, power] of [
    ["TiB", 4],
    ["GiB", 3],
    ["MiB", 2],
    ["KiB", 1],
  ] as const) {
    const n = 1024 ** power;
    if (bytes >= n && bytes % n === 0) {
      return `${bytes / n}${unit}`;
    }
  }
  return String(bytes);
}

/** withoutDrive returns a Windows path without its drive, because the colon of a drive does not end the path. */
function withoutDrive(path: string, windows: boolean): string {
  return windows ? path.replace(/^[A-Za-z]:(?=[\\/])/, "") : path;
}

/** freeName returns a name, or the name with the first number that no other sandbox has. The daemon leaves 5 characters for a suffix. */
function freeName(name: string, taken: readonly string[]): string {
  let free = name;
  for (let i = 2; taken.includes(free); i++) {
    free = `${name}-${i}`;
  }
  return free;
}

/**
 * chain returns the lines of commands that depend on each other. When the
 * create fails, for example because another sandbox has the name, the next
 * commands must not change that sandbox. Windows PowerShell 5 has no "&&".
 */
function chain(commands: readonly string[], windows: boolean): string[] {
  const last = commands.length - 1;
  if (!windows) {
    return commands.map((c, i) => (i < last ? `${c} &&` : c));
  }
  const pad = (n: number) => "  ".repeat(n);
  return [...commands.map((c, i) => pad(i) + (i < last ? `${c}; if ($?) {` : c)), ...commands.slice(1).map((_, i) => `${pad(last - 1 - i)}}`)];
}

/** commandsOf returns the commands for a create request of the dialog. */
export function commandsOf({ request: r, network, host, windows, taken = [] }: CommandOptions): Commands {
  const q = (s: string) => quote(s, windows);
  const sandpit = host ? ["sandpit", "--host", q(host)] : ["sandpit"];
  const mode = r.mode || "direct";
  const folder = mode === "mountless" ? "" : (r.workspace ?? "");
  const words = [...sandpit, "create", q(r.agent)];
  if (folder !== "") {
    words.push(quotePath(folder, windows));
  }
  if (mode !== "direct") {
    words.push("--mode", q(mode));
  }
  // A rule needs the name of the sandbox. The name must be free, because the
  // daemon adds a suffix only to a name that it makes itself.
  const name = r.name || (network ? freeName(defaultName(r.agent, folder), taken) : "");
  const flag = (f: string, v: string | null | undefined) => {
    if (v) {
      words.push(f, q(v));
    }
  };
  flag("--name", name);
  flag("--template", r.template);
  for (const k of r.kits ?? []) {
    flag("--kit", formatKitLine(k));
  }
  flag("--backend", r.backend);
  if (r.resources?.cpus) {
    words.push("--cpus", String(r.resources.cpus));
  }
  if (r.resources?.memory_bytes) {
    words.push("--memory", sizeArg(r.resources.memory_bytes));
  }
  if (r.resources?.disk_bytes) {
    words.push("--disk", sizeArg(r.resources.disk_bytes));
  }
  for (const k of Object.keys(r.env ?? {}).sort()) {
    flag("--env", `${k}=${r.env?.[k] ?? ""}`);
  }
  for (const m of r.mounts ?? []) {
    if (withoutDrive(m.source, windows).includes(":") || m.destination.includes(":")) {
      return { lines: [], problem: "The command line cannot use an extra folder with a colon in its path." };
    }
    words.push("--mount", quotePath(m.source + (m.destination ? `:${m.destination}` : "") + (m.read_only ? ":ro" : ""), windows));
  }
  for (const s of r.shadows ?? []) {
    flag("--shadow", s);
  }
  flag("--worktree", r.worktree);
  if (r.caches?.length) {
    // PowerShell makes a list of a word with a comma, so the flag repeats.
    for (const c of r.caches) {
      flag("--cache", c);
    }
    flag("--cache-scope", r.cache_scope);
  }
  if (r.ssh_agent?.enabled) {
    words.push("--ssh-agent");
    for (const k of r.ssh_agent.keys ?? []) {
      flag("--ssh-key", k);
    }
    if (r.ssh_agent.confirm === false) {
      words.push("--ssh-confirm=false");
    }
  }
  if (typeof r.agent_config === "boolean") {
    words.push(r.agent_config ? "--agent-config" : "--agent-config=false");
  }
  if (r.mcp === false) {
    words.push("--no-mcp");
  }
  if (r.display) {
    words.push(`--display=${r.display.width}x${r.display.height}`);
  }
  // The rule must be there before the first start.
  if (r.start === false || network) {
    words.push("--no-start");
  }
  if (r.agent_args?.length) {
    words.push("--", ...r.agent_args.map(q));
  }
  const commands = [words.join(" ")];
  if (network) {
    commands.push([...sandpit, "policy", network === "allow-all" ? "allow" : "deny", "network", q("**"), "--sandbox", q(name)].join(" "));
    if (r.start !== false) {
      commands.push([...sandpit, "start", q(name)].join(" "));
    }
  }
  return { lines: chain(commands, windows), problem: "" };
}
