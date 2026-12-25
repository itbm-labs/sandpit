import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { api } from "../lib/services.ts";
import { AgentBadge, agentText, agentWaits } from "./AgentBadge.tsx";

function sandbox(state: string, agent?: Record<string, unknown>): api.Sandbox {
  return { id: "sb-1", name: "box", state, agent_status: agent } as unknown as api.Sandbox;
}

describe("AgentBadge", () => {
  it("shows that the agent waits, with its message in the title", () => {
    render(<AgentBadge sandbox={sandbox("running", { state: "waiting-permission", message: "Permission to use Bash\u202e\u0007", guess: false })} />);
    const b = screen.getByTestId("agent-badge");
    expect(b.textContent).toBe("Waits for permission");
    expect(b.className).toContain("warn");
    expect(b.title).toContain("Permission to use Bash");
    expect(b.title.includes("\u202e") || b.title.includes("\u0007")).toBe(false);
  });

  it("shows the time since the state started", () => {
    const since = new Date(Date.now() - 3 * 60_000 - 5000).toISOString();
    render(<AgentBadge sandbox={sandbox("running", { state: "waiting-input", guess: false, since })} since />);
    expect(screen.getByTestId("agent-since").textContent).toBe(" 3 min");
    expect([agentWaits(sandbox("running", { state: "waiting-input" })), agentWaits(sandbox("running", { state: "working" })), agentWaits(sandbox("stopped", { state: "waiting-input" }))]).toEqual([true, false, false]);
  });

  it("marks a guess", () => {
    const t = agentText(sandbox("running", { state: "idle", guess: true, since: "2026-03-04T05:06:07Z" }));
    expect(t?.label).toBe("Idle?");
    expect(t?.title).toContain("guesses");
    expect(t?.title).toContain("Since ");
  });

  it("shows nothing for a state that is not known", () => {
    expect(agentText(sandbox("running"))).toBeNull();
    expect(agentText(sandbox("running", { state: "dreams" }))).toBeNull();
    expect(agentText(sandbox("running", { state: "constructor" }))).toBeNull();
    expect(agentText(sandbox("stopped", { state: "waiting-input" }))).toBeNull();
    render(<AgentBadge sandbox={sandbox("running")} />);
    expect(screen.queryByTestId("agent-badge")).toBeNull();
  });
});
