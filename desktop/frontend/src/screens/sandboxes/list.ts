// The view of the sandbox list: the filter, the order and the selection.
// The view stays while the user goes to another screen and comes back.

import { useSyncExternalStore } from "react";
import type { JobItem } from "../../lib/jobs.ts";
import { jobName } from "../../lib/jobs.ts";
import type { api, SandboxRow } from "../../lib/services.ts";
import { type Action, canDo, hostFolder } from "./model.ts";

/** SortKeys are the columns that can sort the list. */
export type SortKey = "name" | "agent" | "folder" | "backend" | "state" | "cpu" | "memory";

/**
 * columnsFor returns the columns that fit in a table of a width in pixels.
 * In a narrow window the less important columns go away, so that the actions
 * stay in view.
 */
export function columnsFor(width: number): SortKey[] {
  const all: SortKey[] = ["name", "agent", "folder", "backend", "state", "cpu", "memory"];
  return all.filter((c) => {
    switch (c) {
      case "backend":
        return width >= 860;
      case "cpu":
      case "memory":
        return width >= 780;
      case "folder":
        return width >= 670;
      default:
        return true;
    }
  });
}

/** StateFilter selects the sandboxes by their state. */
export type StateFilter = "all" | "running" | "stopped" | "error";

/** StateFilters are the choices of the state filter, in order. */
export const StateFilters: ReadonlyArray<{ value: StateFilter; label: string }> = [
  { value: "all", label: "All states" },
  { value: "running", label: "Running" },
  { value: "stopped", label: "Stopped" },
  { value: "error", label: "Error" },
];

/** ListView is what the user selected for the list. */
export interface ListView {
  query: string;
  state: StateFilter;
  sort: SortKey;
  /** down sorts from Z to A, or from the largest value. */
  down: boolean;
}

/** defaultView shows each sandbox, by name. */
export const defaultView: ListView = { query: "", state: "all", sort: "name", down: false };

/** MaxQuery is the longest text of the filter. */
export const MaxQuery = 200;

let view = defaultView;
const listeners = new Set<() => void>();

/** setListView changes a part of the view. */
export function setListView(change: Partial<ListView>): void {
  view = { ...view, ...change };
  for (const l of listeners) {
    l();
  }
}

/** resetListView shows each sandbox again, by name. Tests use it. */
export function resetListView(): void {
  setListView(defaultView);
}

function subscribe(cb: () => void): () => void {
  listeners.add(cb);
  return () => listeners.delete(cb);
}

/** useListView returns the view of the list. */
export function useListView(): ListView {
  return useSyncExternalStore(
    subscribe,
    () => view,
    () => defaultView,
  );
}

/** isFiltered tells if the view can hide a sandbox. */
export function isFiltered(v: ListView): boolean {
  return v.query.trim() !== "" || v.state !== "all";
}

/** stateOf returns the choice of the state filter that has a sandbox, or null. */
function stateOf(sb: api.Sandbox): StateFilter | null {
  switch (String(sb.state)) {
    case "running":
    case "starting":
    case "creating":
      return "running";
    case "stopped":
    case "stopping":
      return "stopped";
    case "error":
      return "error";
    default:
      return null;
  }
}

/** countStates returns the number of sandboxes of each choice of the state filter. */
export function countStates(rows: readonly SandboxRow[]): Record<StateFilter, number> {
  const n: Record<StateFilter, number> = { all: rows.length, running: 0, stopped: 0, error: 0 };
  for (const r of rows) {
    const s = stateOf(r.sandbox);
    if (s) {
      n[s]++;
    }
  }
  return n;
}

// Each word of the query must be in one of the texts, in any order.
function hasWords(texts: readonly unknown[], query: string): boolean {
  const all = texts.map((t) => (typeof t === "string" ? t.toLowerCase() : "")).join("\n");
  return query
    .toLowerCase()
    .split(/\s+/)
    .every((w) => all.includes(w));
}

/** matches tells if the text of the filter finds a sandbox. */
export function matches(sb: api.Sandbox, query: string): boolean {
  return hasWords([sb.name, sb.agent, hostFolder(sb), sb.backend, sb.state, sb.mode, sb.id], query);
}

/** jobMatches tells if the view shows the row of a job. A job has no state of a sandbox. */
export function jobMatches(job: JobItem, v: ListView): boolean {
  return v.state === "all" && hasWords([jobName(job), job.agent, job.folder], v.query);
}

/** firstDown are the columns that a first click sorts from the largest value. */
const firstDown: ReadonlySet<SortKey> = new Set(["cpu", "memory"]);

/** nextSort returns the order after a click on the header of a column. */
export function nextSort(v: ListView, key: SortKey): Pick<ListView, "sort" | "down"> {
  return v.sort === key ? { sort: key, down: !v.down } : { sort: key, down: firstDown.has(key) };
}

function valueOf(r: SandboxRow, key: SortKey): string | number | null {
  const sb = r.sandbox;
  switch (key) {
    case "name":
      return sb.name;
    case "agent":
      return sb.agent;
    case "folder":
      return hostFolder(sb) || null;
    case "backend":
      return sb.backend;
    case "state":
      return String(sb.state);
    case "cpu":
      return r.cpu_percent ?? null;
    case "memory":
      return sb.memory_usage_bytes ?? null;
  }
}

/** compareRows compares two rows by a column. A row with no value comes last in each order. */
function compareRows(a: SandboxRow, b: SandboxRow, v: ListView): number {
  const x = valueOf(a, v.sort);
  const y = valueOf(b, v.sort);
  if (x === null || y === null) {
    return x === y ? 0 : x === null ? 1 : -1;
  }
  const n = typeof x === "number" && typeof y === "number" ? x - y : String(x).localeCompare(String(y), "en", { numeric: true });
  return v.down ? -n : n;
}

/** applyView returns the rows that the view shows, in its order. rows are in the order of sortRows. */
export function applyView(rows: readonly SandboxRow[], v: ListView): SandboxRow[] {
  const query = v.query.trim();
  return rows
    .filter((r) => (v.state === "all" || stateOf(r.sandbox) === v.state) && (query === "" || matches(r.sandbox, query)))
    .sort((a, b) => compareRows(a, b, v));
}

/** BulkAction is an action on each selected sandbox. */
export type BulkAction = Extract<Action, "start" | "stop" | "remove">;

/** bulkTargets returns the selected sandboxes that an action is possible for. */
export function bulkTargets(action: BulkAction, selected: readonly api.Sandbox[], busy: Readonly<Record<string, string>>): api.Sandbox[] {
  return selected.filter((sb) => canDo(action, sb, busy[sb.id] !== undefined));
}

/**
 * toggleRange returns the selection after a click on the box of a row. With
 * the Shift key, the click also changes the rows between it and the last
 * click, as in a file manager.
 */
export function toggleRange(
  selected: ReadonlySet<string>,
  order: readonly string[],
  id: string,
  on: boolean,
  from: string | null,
): Set<string> {
  const next = new Set(selected);
  const a = from === null ? -1 : order.indexOf(from);
  const b = order.indexOf(id);
  const ids = a >= 0 && b >= 0 ? order.slice(Math.min(a, b), Math.max(a, b) + 1) : [id];
  for (const i of ids) {
    if (on) {
      next.add(i);
    } else {
      next.delete(i);
    }
  }
  return next;
}

/** MaxAtOnce is the most sandboxes that an action on the selection works on at the same time. */
export const MaxAtOnce = 4;

/** eachAtOnce runs fn for each item, at most limit at the same time. fn must not throw. */
export async function eachAtOnce<T>(items: readonly T[], limit: number, fn: (item: T) => Promise<void>): Promise<void> {
  let next = 0;
  const worker = async () => {
    while (next < items.length) {
      await fn(items[next++]);
    }
  };
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker));
}
