// Rules of the Sandboxes screen that do not need React.

import { type DaemonEvent, EventTypes } from "../../lib/events.ts";
import type { api, SandboxRow } from "../../lib/services.ts";
import { plural } from "../../lib/format.ts";

/** PollInterval is the time between two lists of the sandboxes. */
export const PollInterval = 3000;

/** Agents are the built-in agents (internal/agents), for "New sandbox". */
export const Agents: ReadonlyArray<{ name: string; label: string }> = [
  { name: "claude", label: "Claude Code" },
  { name: "codex", label: "Codex CLI" },
  { name: "gemini", label: "Gemini CLI" },
  { name: "copilot", label: "GitHub Copilot CLI" },
  { name: "opencode", label: "OpenCode" },
  { name: "kiro", label: "Kiro CLI" },
  { name: "shell", label: "Shell (no agent)" },
];

/** Modes are the workspace modes, for "New sandbox". */
export const Modes: ReadonlyArray<{ mode: string; label: string; help: string }> = [
  { mode: "direct", label: "Direct", help: "The sandbox changes the folder on the host at once." },
  { mode: "review", label: "Review", help: "The changes stay in the sandbox until you apply them." },
  { mode: "clone", label: "Clone", help: "The sandbox works in a private clone of the Git repository." },
  { mode: "mountless", label: "No folder", help: "The sandbox gets no folder of the host." },
];

/** Action is an action of a row. */
export type Action = "terminal" | "start" | "stop" | "remove" | "folder" | "editor";

const transitional = new Set(["starting", "stopping", "creating", "removing"]);

/** hostFolder returns the host folder of a sandbox, or "". */
export function hostFolder(sb: api.Sandbox): string {
  if (sb.workspace) {
    return sb.workspace;
  }
  return sb.clone?.source ?? "";
}

/** isRunning tells if a sandbox runs. */
export function isRunning(sb: api.Sandbox): boolean {
  return sb.state === "running";
}

/**
 * canDo tells if an action is possible for a sandbox. busy tells that an
 * action of the app for this sandbox has not ended.
 */
export function canDo(action: Action, sb: api.Sandbox, busy: boolean): boolean {
  if (busy && action !== "folder" && action !== "editor" && action !== "terminal") {
    return false;
  }
  const st = String(sb.state);
  switch (action) {
    case "terminal":
      return st === "running";
    case "stop":
      return st === "running" || st === "starting";
    case "start":
      return st === "stopped" || st === "error";
    case "remove":
      return st !== "removing" && st !== "creating";
    case "folder":
    case "editor":
      return hostFolder(sb) !== "";
  }
}

/** startOrStop returns the action of the Start/Stop button of a row. */
export function startOrStop(sb: api.Sandbox): "start" | "stop" {
  const st = String(sb.state);
  return st === "stopped" || st === "error" ? "start" : "stop";
}

/** isTransitional tells if a sandbox changes its state now. */
export function isTransitional(sb: api.Sandbox): boolean {
  return transitional.has(String(sb.state));
}

/**
 * listChanges tells if a daemon event can change the list of the
 * sandboxes. A running operation sends an event for each new progress
 * text, and such an event changes nothing in the list.
 */
export function listChanges(ev: DaemonEvent): boolean {
  return !(ev.type === EventTypes.operation && ev.data.state === "running");
}

/** sortRows sorts the rows by name, then by ID. */
export function sortRows(rows: readonly SandboxRow[]): SandboxRow[] {
  return [...rows].sort((a, b) => {
    const n = a.sandbox.name.localeCompare(b.sandbox.name, "en");
    return n !== 0 ? n : a.sandbox.id.localeCompare(b.sandbox.id, "en");
  });
}

/** summary returns the line under the title, for example "3 sandboxes, 2 running". */
export function summary(rows: readonly SandboxRow[]): string {
  const running = rows.filter((r) => isRunning(r.sandbox)).length;
  return `${plural(rows.length, "sandbox", "sandboxes")}, ${running} running`;
}

/** defaultName returns the name that the daemon gives: <agent>-<folder name>. */
export function defaultName(agent: string, workspace: string): string {
  const base = workspace.split(/[\\/]/).filter(Boolean).pop() ?? "";
  return base ? `${agent}-${base}` : agent;
}
