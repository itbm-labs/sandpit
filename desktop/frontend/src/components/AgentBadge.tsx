// <AgentBadge> shows what the agent of a running sandbox does now, for
// example "Waits for input". It shows nothing when the state is not known:
// an older daemon does not tell it.
//
// The message of the agent is guest text. It shows only in the title, as
// cleaned text.

import type { api } from "../lib/services.ts";
import { cleanText } from "../lib/text.ts";
import { Ago } from "./Ago.tsx";

const states: Readonly<Record<string, { label: string; style: string }>> = {
  starting: { label: "Agent starts", style: "" },
  working: { label: "Working", style: "" },
  "waiting-input": { label: "Waits for input", style: "warn" },
  "waiting-permission": { label: "Waits for permission", style: "warn" },
  finished: { label: "Finished", style: "ok" },
  failed: { label: "Failed", style: "bad" },
  idle: { label: "Idle", style: "" },
};

/** agentText returns the label and the title of the badge, or null. */
export function agentText(sb: api.Sandbox): { state: string; label: string; style: string; title: string } | null {
  const st = sb.agent_status;
  const state = typeof st?.state === "string" ? String(st.state) : "";
  if (!st || sb.state !== "running" || !Object.hasOwn(states, state)) {
    return null;
  }
  const known = states[state];
  const parts: string[] = [];
  const message = cleanText(st.message ?? "", 300);
  if (message !== "") {
    parts.push(message);
  }
  if (st.guess) {
    parts.push("Sandpit guesses this state from the terminal output of the agent.");
  }
  const since = new Date(String(st.since ?? ""));
  if (!Number.isNaN(since.getTime())) {
    parts.push(`Since ${since.toLocaleString()}`);
  }
  return { state, label: st.guess ? `${known.label}?` : known.label, style: known.style, title: parts.join("\n") };
}

/** agentWaits tells if the agent of a sandbox waits for an answer or a permission of the user. */
export function agentWaits(sb: api.Sandbox): boolean {
  const state = agentText(sb)?.state;
  return state === "waiting-permission" || state === "waiting-input";
}

/** AgentBadge shows the state, and with since also the time since it started, for example "3 min". */
export function AgentBadge({ sandbox, since = false }: { sandbox: api.Sandbox; since?: boolean }) {
  const t = agentText(sandbox);
  if (!t) {
    return null;
  }
  return (
    <>
      <span className={`badge ${t.style}`} title={t.title || undefined} data-testid="agent-badge" data-agent-state={t.state}>
        {t.label}
      </span>
      {since ? (
        <span className="muted agent-since" data-testid="agent-since">
          {" "}
          <Ago value={sandbox.agent_status?.since} empty="" bare />
        </span>
      ) : null}
    </>
  );
}
