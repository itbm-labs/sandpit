// Rules of the Sandboxes screen that do not need React.

import { type DaemonEvent, EventTypes } from "../../lib/events.ts";
import type { AgentTemplates, api, SandboxRow } from "../../lib/services.ts";
import { plural } from "../../lib/format.ts";

export { defaultName } from "../../lib/names.ts";

/** Offline tells why an action is not possible while the daemon does not answer. */
export const Offline = "The Sandpit daemon is not reachable";

/** PollInterval is the time between two lists of the sandboxes. */
export const PollInterval = 3000;

/** AgentInfo is a built-in agent. */
export interface AgentInfo {
  name: string;
  label: string;
  /** about tells whose agent it is. */
  about: string;
  /**
   * services are the credential services that give the agent its model, the
   * best one first. The agent needs one of them.
   */
  services: readonly string[];
}

const providers = ["anthropic", "openai", "google", "openrouter", "groq", "mistral", "xai"] as const;

/** Agents are the built-in agents (internal/agents), for "New sandbox". */
export const Agents: readonly AgentInfo[] = [
  { name: "claude", label: "Claude Code", about: "Anthropic", services: ["anthropic"] },
  { name: "codex", label: "Codex CLI", about: "OpenAI", services: ["openai"] },
  { name: "gemini", label: "Gemini CLI", about: "Google", services: ["google"] },
  { name: "copilot", label: "GitHub Copilot CLI", about: "GitHub", services: ["copilot"] },
  { name: "opencode", label: "OpenCode", about: "Any provider", services: providers },
  { name: "kiro", label: "Kiro CLI", about: "AWS", services: ["kiro"] },
  { name: "antigravity", label: "Antigravity CLI", about: "Google", services: ["google"] },
  { name: "cursor", label: "Cursor CLI", about: "Cursor", services: ["cursor"] },
  { name: "pi", label: "Pi", about: "Any provider", services: providers },
  { name: "goose", label: "Goose", about: "Any provider", services: providers },
  { name: "grok", label: "Grok Build", about: "xAI", services: ["xai"] },
  { name: "droid", label: "Factory Droid", about: "Factory", services: ["factory"] },
  { name: "docker-agent", label: "Docker Agent", about: "Any provider", services: providers },
  { name: "shell", label: "Shell", about: "No agent", services: [] },
];

/** AgentReadiness is how a new sandbox of an agent gets its template. */
export interface AgentReadiness {
  /** badge is the text on the card of the agent. */
  badge: string;
  style: "ok" | "info" | "bad";
  /** help tells what happens before the first sandbox. It is "" for an agent that is ready. */
  help: string;
}

/** baseSizes are the downloads of the base images of Sandpit (docs/templates.md). */
const baseSizes: Readonly<Record<string, string>> = {
  "ghcr.io/itbm-labs/sandpit/base:1-slim": "150 MB",
  "ghcr.io/itbm-labs/sandpit/base:1-docker": "260 MB",
  "ghcr.io/itbm-labs/sandpit/base:1": "1.5 GB",
};

/** sizeOf returns the size of the download of a base image, or "" for another image. */
function sizeOf(ref: string): string {
  return Object.hasOwn(baseSizes, ref) ? ` (about ${baseSizes[ref]})` : "";
}

/** agentReadiness returns the state of the template of an agent, or null when it is not known. */
export function agentReadiness(list: AgentTemplates | null | undefined, agent: string): AgentReadiness | null {
  const t = list?.agents?.find((a) => a.agent === agent);
  if (!list || !t) {
    return null;
  }
  switch (String(t.state)) {
    case "ready":
      return { badge: "Ready", style: "ok", help: "" };
    case "build":
      return list.base_ready
        ? {
            badge: "First build",
            style: "info",
            help: "Before the first sandbox, Sandpit builds the template of this agent. This can take some minutes. The next sandboxes start in seconds.",
          }
        : {
            badge: "First download",
            style: "info",
            help: `Before the first sandbox, Sandpit downloads the base image${sizeOf(list.base_image)} and builds the template of this agent. This can take some minutes. The next sandboxes start in seconds.`,
          };
    case "download":
      return {
        badge: "First download",
        style: "info",
        help: `Before the first sandbox, Sandpit downloads the template of this agent${sizeOf(t.ref)}. The next sandboxes start in seconds.`,
      };
    case "unavailable":
      return {
        badge: "Not available",
        style: "bad",
        help: "The settings of the daemon select a template of another version of Sandpit, which this version cannot build. Remove the template of this agent from the settings file.",
      };
    default:
      return null;
  }
}

/** Modes are the workspace modes, for "New sandbox". */
export const Modes: ReadonlyArray<{ mode: string; label: string; help: string }> = [
  { mode: "direct", label: "Direct", help: "The sandbox changes the folder on the host at once." },
  { mode: "review", label: "Review", help: "The changes stay in the sandbox until you apply them." },
  { mode: "clone", label: "Clone", help: "The sandbox works in a private clone of the Git repository." },
  { mode: "mountless", label: "No folder", help: "The sandbox gets no folder of the host." },
];

/** BaseFull is the base template that has the programs of a display. */
export const BaseFull = "full";

/** BaseTemplates are the base templates (templates/base.go), for "New sandbox". */
export const BaseTemplates: ReadonlyArray<{ name: string; label: string; help: string }> = [
  { name: "slim", label: "Slim", help: "The tools that each agent needs, with no Docker Engine. The smallest download." },
  { name: "docker", label: "Docker", help: "The tools of Slim, and Docker Engine to run containers and build images." },
  { name: BaseFull, label: "Full", help: "The tools of Docker, more languages, database servers, a browser and the programs of a display. The largest download." },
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
 * sshStates are the states in which "Open in an editor" can open a sandbox
 * over SSH. The app starts a stopped sandbox first.
 */
const sshStates = new Set(["running", "stopped", "error"]);

/**
 * canOpenOverSSH tells if an editor, for example VS Code, can open the sandbox
 * over SSH. A helper sandbox of the daemon cannot open in an editor.
 */
export function canOpenOverSSH(sb: api.Sandbox): boolean {
  return !sb.helper && sshStates.has(String(sb.state));
}

/**
 * editorTitle returns the reason why "Open in an editor" is not possible,
 * or undefined when it is possible. ssh tells that the preference "Open the
 * editor in the sandbox" is on.
 */
export function editorTitle(sb: api.Sandbox, ssh: boolean): string | undefined {
  if (hostFolder(sb) !== "" || (ssh && canOpenOverSSH(sb))) {
    return undefined;
  }
  if (!ssh) {
    return "The sandbox has no folder on the host. To open it over SSH in VS Code, Cursor or a similar editor, turn on “Open the editor in the sandbox” in Settings > App.";
  }
  if (sb.helper) {
    return "A helper sandbox of the daemon cannot open in an editor";
  }
  return "Wait until the sandbox runs or stops";
}

/**
 * canDo tells if an action is possible for a sandbox. busy tells that an
 * action of the app for this sandbox has not ended. ssh tells that the
 * preference "Open the editor in the sandbox" is on: then a sandbox
 * with no host folder can also open in an editor.
 */
export function canDo(action: Action, sb: api.Sandbox, busy: boolean, ssh = false): boolean {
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
      return hostFolder(sb) !== "";
    case "editor":
      return hostFolder(sb) !== "" || (ssh && canOpenOverSSH(sb));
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
