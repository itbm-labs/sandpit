// The agents of "New sandbox": the built-in agents that the app knows, and
// the agents of the daemon (SandboxService.Agents). The daemon also has the
// agent files of the user, which can come from the internet.

import type { AgentChoice } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { Agents } from "./model.ts";

/** AgentOption is an agent in the list of "New sandbox". The texts are clean. */
export interface AgentOption {
  name: string;
  label: string;
  /** about tells whose agent it is, or is "". */
  about: string;
  /** help is the line below the list when the agent is selected, or "". */
  help: string;
  /** problem tells why a sandbox cannot use the agent, or "". */
  problem: string;
}

/** AgentOptions are the two groups of the list. */
export interface AgentOptions {
  builtin: AgentOption[];
  own: AgentOption[];
}

const byName = (a: AgentOption, b: AgentOption) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0);

/**
 * agentOptions joins the built-in agents of the app with the agents of the
 * daemon. The list of the daemon is empty before the first answer and for an
 * older daemon. An agent of a newer daemon that the app does not know shows
 * with its name.
 */
export function agentOptions(list: ReadonlyArray<AgentChoice>): AgentOptions {
  const known = new Map(list.map((a) => [a.name, a]));
  const problemOf = (a: AgentChoice) => (a.error ? `The agent file of ${a.name} is not valid: ${cleanText(a.error, Limits.message)}` : "");
  const helpOf = (a: AgentChoice) => cleanText(a.description);
  const builtin = Agents.map(({ name, label, about }): AgentOption => {
    const a = known.get(name);
    if (!a?.own) {
      return { name, label, about, help: "", problem: "" };
    }
    return {
      name,
      label: a.error ? `${label} (the agent file is not valid)` : `${label} (changed)`,
      about,
      help: "Your agent file changes this agent.",
      problem: problemOf(a),
    };
  });
  const names = new Set(Agents.map((a) => a.name));
  const rest = list.filter((a) => !names.has(a.name));
  const newer = rest.filter((a) => !a.own).map((a): AgentOption => ({ name: a.name, label: a.name, about: "", help: helpOf(a), problem: "" }));
  const own = rest
    .filter((a) => a.own)
    .map((a): AgentOption => ({
      name: a.name,
      label: a.error ? `${a.name} (the agent file is not valid)` : a.name,
      about: "Your agent",
      help: helpOf(a),
      problem: problemOf(a),
    }));
  return { builtin: [...builtin, ...newer.sort(byName)], own: own.sort(byName) };
}

/** findAgent returns the agent with a name, or undefined. */
export function findAgent(options: AgentOptions, name: string): AgentOption | undefined {
  return [...options.builtin, ...options.own].find((a) => a.name === name);
}
