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
  /** host is the value of --host for the daemon of the app, or "" for the local daemon. */
  host: string;
  /** windows tells that the terminal of this computer has PowerShell. */
  windows: boolean;
}

export interface Commands {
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

/** commandsOf returns the commands for a create request of the dialog. */
export function commandsOf({ request: r, network, host, windows }: CommandOptions): Commands {
  const q = (s: string) => quote(s, windows);
  const remote = host !== "";
  const sandpit = remote ? ["sandpit", "--host", q(host)] : ["sandpit"];
  const mode = r.mode || "direct";
  const folder = mode === "mountless" ? "" : (r.workspace ?? "");
  const words = [...sandpit, "create", q(r.agent)];
  if (folder !== "") {
    words.push(quotePath(folder, windows));
  }
  if (mode !== "direct") {
    words.push("--mode", q(mode));
  }
  // A rule needs the name of the sandbox.
  const name = r.name || (network ? defaultName(r.agent, folder) : "");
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
    if (withoutDrive(m.source, windows && !remote).includes(":") || m.destination.includes(":")) {
      return { lines: [], problem: "The command line cannot use an extra folder with a colon in its path." };
    }
    words.push("--mount", quotePath(m.source + (m.destination ? `:${m.destination}` : "") + (m.read_only ? ":ro" : ""), windows));
  }
  for (const s of r.shadows ?? []) {
    flag("--shadow", s);
  }
  flag("--worktree", r.worktree);
  if (r.ssh_agent?.enabled) {
    words.push("--ssh-agent");
    for (const k of r.ssh_agent.keys ?? []) {
      flag("--ssh-key", k);
    }
    if (r.ssh_agent.confirm === false) {
      words.push("--ssh-confirm=false");
    }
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
  const lines = [words.join(" ")];
  if (network) {
    lines.push([...sandpit, "policy", network === "allow-all" ? "allow" : "deny", "network", q("**"), "--sandbox", q(name)].join(" "));
    if (r.start !== false) {
      lines.push([...sandpit, "start", q(name)].join(" "));
    }
  }
  return { lines, problem: "" };
}
