// Rules of the History screen that do not need React: the search, the texts
// of a conversation, and the sandboxes that can go on with it. All texts
// come from a sandbox or from the daemon: the screen shows them only as
// cleaned text.

import type { api, TranscriptItem } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";

/** PartLimit is the number of the parts of a conversation that show first, and with each click. */
export const PartLimit = 200;

/** TextLimit is the longest text of a part that shows at once, in characters and in lines. */
export const TextLimit = { chars: 1500, lines: 24 } as const;

/** titleOf returns the title of a conversation. */
export function titleOf(e: api.HistoryEntry, max = 120): string {
  return cleanText(e.title, max).trim() || "Conversation with no title";
}

/** agentsOf returns the agents of the conversations, in the order of their names. */
export function agentsOf(list: readonly api.HistoryEntry[]): string[] {
  return [...new Set(list.map((e) => e.agent))].sort((a, b) => a.localeCompare(b, "en"));
}

/** filterHistory returns the conversations of an agent ("" for all) that have each word of the query in the title, the folder, the agent or the sandbox. */
export function filterHistory(list: readonly api.HistoryEntry[], query: string, agent: string): api.HistoryEntry[] {
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  return list.filter((e) => {
    if (agent !== "" && e.agent !== agent) {
      return false;
    }
    const text = [e.title, e.workspace, e.agent, e.sandbox, e.id].map((t) => (typeof t === "string" ? t.toLowerCase() : "")).join("\n");
    return words.every((w) => text.includes(w));
  });
}

/** sizeOf returns the size of some conversations in bytes. */
export function sizeOf(list: readonly api.HistoryEntry[]): number {
  return list.reduce((n, e) => n + (e.size_bytes > 0 ? e.size_bytes : 0), 0);
}

/** Part is what the page shows as one block: a message, a note, or a tool call with its result. */
export interface Part {
  kind: "user" | "agent" | "tool" | "note";
  time: string;
  tool: string;
  text: string;
  cut: number;
  /** result is the result of a tool call. */
  result: TranscriptItem | null;
}

/** partsOf joins each result to the tool call before it. A kind that is not known shows as a note. */
export function partsOf(items: readonly TranscriptItem[]): Part[] {
  const out: Part[] = [];
  for (const it of items) {
    const last = out.at(-1);
    if (it.kind === "result") {
      if (last?.kind === "tool" && !last.result) {
        last.result = it;
      } else {
        out.push({ kind: "tool", time: it.time ?? "", tool: it.tool ?? "", text: "", cut: 0, result: it });
      }
      continue;
    }
    const kind = it.kind === "user" || it.kind === "agent" || it.kind === "tool" ? it.kind : "note";
    out.push({ kind, time: it.time ?? "", tool: it.tool ?? "", text: it.text, cut: it.cut ?? 0, result: null });
  }
  return out;
}

/** shortText returns the start of a long text, or null when the text is not long. */
export function shortText(text: string): string | null {
  let end = Math.min(text.length, TextLimit.chars);
  let at = -1;
  for (let i = 0; i < TextLimit.lines; i++) {
    at = text.indexOf("\n", at + 1);
    if (at < 0) {
      break;
    }
  }
  if (at >= 0) {
    end = Math.min(end, at);
  }
  // A little more than the limit is not worth a click.
  return text.length - end > 200 || (at >= 0 && text.slice(end).split("\n").length > 4) ? text.slice(0, end) : null;
}

/** canStartNew tells if a new sandbox can go on with a conversation, as "sandpit run --continue" does. */
export function canStartNew(e: api.HistoryEntry): boolean {
  return e.can_continue && !!e.workspace;
}

/**
 * targetsOf returns the sandboxes that can get a conversation: with the same
 * agent and no kits. The sandboxes of the same folder come first.
 */
export function targetsOf(e: api.HistoryEntry, sandboxes: readonly api.Sandbox[]): api.Sandbox[] {
  const states = ["running", "stopped", "error"];
  const near = (sb: api.Sandbox) => (e.workspace && (sb.workspace === e.workspace || sb.clone?.source === e.workspace) ? 0 : 1);
  return sandboxes
    .filter((sb) => sb.agent === e.agent && !sb.kit && !sb.helper && states.includes(String(sb.state)))
    .sort((a, b) => near(a) - near(b) || a.name.localeCompare(b.name, "en", { numeric: true }));
}
