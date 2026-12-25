import { describe, expect, it } from "vitest";
import type { AgentChoice } from "../../lib/services.ts";
import { agentOptions, findAgent } from "./agents.ts";
import { Agents } from "./model.ts";

function choice(over: Partial<AgentChoice> & { name: string }): AgentChoice {
  return { description: "", own: false, changed: false, error: "", ...over };
}

describe("the agents of New sandbox", () => {
  it("has the built-in agents before the first answer and for an older daemon", () => {
    const o = agentOptions([]);
    expect(o.builtin.map((a) => ({ name: a.name, label: a.label, about: a.about }))).toEqual(
      Agents.map((a) => ({ name: a.name, label: a.label, about: a.about })),
    );
    expect(o.own).toEqual([]);
  });

  it("adds the agents of the user", () => {
    const o = agentOptions([
      choice({ name: "zed", own: true, description: "Last" }),
      choice({ name: "claude" }),
      choice({ name: "acme", own: true, description: "The agent\u202e of the team" }),
    ]);
    expect(o.builtin.length).toBe(Agents.length);
    expect(o.own.map((a) => a.name)).toEqual(["acme", "zed"]);
    expect(o.own[0]).toEqual({ name: "acme", label: "acme", about: "Your agent", help: "The agent\uFFFD of the team", problem: "" });
  });

  it("marks a built-in agent that an agent file changes", () => {
    const o = agentOptions([choice({ name: "claude", own: true, changed: true })]);
    expect(o.own).toEqual([]);
    expect(o.builtin.find((a) => a.name === "claude")).toEqual({
      name: "claude",
      label: "Claude Code (changed)",
      about: "Anthropic",
      help: "Your agent file changes this agent.",
      problem: "",
    });
  });

  it("tells why an agent file is not valid", () => {
    const o = agentOptions([
      choice({ name: "codex", own: true, changed: true, error: "codex.yaml:2:1: no value" }),
      choice({ name: "mine", own: true, error: "mine.yaml:3:1: unknown key" }),
    ]);
    expect(o.own[0].problem).toBe("The agent file of mine is not valid: mine.yaml:3:1: unknown key");
    expect(o.own[0].label).toBe("mine (the agent file is not valid)");
    expect(o.builtin.find((a) => a.name === "codex")?.problem).toContain("codex.yaml:2:1: no value");
  });

  it("finds an agent of the two groups by its name", () => {
    const o = agentOptions([choice({ name: "acme", own: true })]);
    expect(findAgent(o, "acme")?.about).toBe("Your agent");
    expect(findAgent(o, "claude")?.label).toBe("Claude Code");
    expect(findAgent(o, "nope")).toBeUndefined();
  });

  it("shows a built-in agent of a newer daemon with its name", () => {
    const o = agentOptions([choice({ name: "new-agent", description: "New" })]);
    expect(o.builtin.at(-1)).toEqual({ name: "new-agent", label: "new-agent", about: "", help: "New", problem: "" });
  });
});
