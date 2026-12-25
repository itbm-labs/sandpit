// The filter, the order and the selection of the sandbox list.

import { describe, expect, it } from "vitest";
import type { JobItem } from "../../lib/jobs.ts";
import type { api, SandboxRow } from "../../lib/services.ts";
import { applyView, bulkTargets, columnsFor, countStates, defaultView, eachAtOnce, isFiltered, jobMatches, type ListView, nextSort, toggleRange } from "./list.ts";

function row(name: string, over: Record<string, unknown> = {}, cpu?: number): SandboxRow {
  return {
    sandbox: { id: `id-${name}`, name, agent: "claude", state: "running", backend: "gvisor", mode: "direct", workspace: `/src/${name}`, ...over },
    cpu_percent: cpu,
  } as unknown as SandboxRow;
}

const rows = [
  row("api", { agent: "codex", memory_usage_bytes: 300 }, 5),
  row("blog", { state: "stopped" }),
  row("docs", { state: "error", workspace: "", clone: { source: "/home/dev/Documents" } }),
  row("web-10", { memory_usage_bytes: 900 }, 80),
  row("web-9", { state: "starting", memory_usage_bytes: 20 }, 12),
];

const names = (v: Partial<ListView>) => applyView(rows, { ...defaultView, ...v }).map((r) => r.sandbox.name);

describe("the view of the sandbox list", () => {
  it("finds a sandbox by its name, agent, folder and state", () => {
    expect(names({})).toEqual(["api", "blog", "docs", "web-9", "web-10"]);
    expect(names({ query: "WEB" })).toEqual(["web-9", "web-10"]);
    expect(names({ query: "codex" })).toEqual(["api"]);
    expect(names({ query: "documents" })).toEqual(["docs"]);
    expect(names({ query: " stopped " })).toEqual(["blog"]);
    expect(names({ query: "src claude 10" })).toEqual(["web-10"]);
    expect(names({ query: "nothing" })).toEqual([]);
    // The query is text, not a pattern.
    expect(names({ query: ".*" })).toEqual([]);
  });

  it("filters by state, and counts the states", () => {
    expect(names({ state: "running" })).toEqual(["api", "web-9", "web-10"]);
    expect(names({ state: "stopped" })).toEqual(["blog"]);
    expect(names({ state: "error" })).toEqual(["docs"]);
    expect(countStates(rows)).toEqual({ all: 5, running: 3, stopped: 1, error: 1 });
    expect(countStates([row("x", { state: "removing" })])).toEqual({ all: 1, running: 0, stopped: 0, error: 0 });
  });

  it("sorts by a column, and rows with no value come last", () => {
    expect(names({ down: true })).toEqual(["web-10", "web-9", "docs", "blog", "api"]);
    expect(names({ sort: "cpu", down: true })).toEqual(["web-10", "web-9", "api", "blog", "docs"]);
    expect(names({ sort: "cpu" })).toEqual(["api", "web-9", "web-10", "blog", "docs"]);
    expect(names({ sort: "memory", down: true })).toEqual(["web-10", "api", "web-9", "blog", "docs"]);
    // Rows with the same value keep the order by name.
    expect(names({ sort: "agent", down: true })).toEqual(["api", "blog", "docs", "web-10", "web-9"]);
  });

  it("turns the order with a second click, and starts numbers from the largest", () => {
    expect(nextSort(defaultView, "name")).toEqual({ sort: "name", down: true });
    expect(nextSort(defaultView, "cpu")).toEqual({ sort: "cpu", down: true });
    expect(nextSort({ ...defaultView, sort: "cpu", down: true }, "agent")).toEqual({ sort: "agent", down: false });
  });

  it("leaves out columns in a narrow window", () => {
    expect(columnsFor(Infinity)).toEqual(["name", "agent", "folder", "backend", "state", "cpu", "memory"]);
    expect(columnsFor(800)).toEqual(["name", "agent", "folder", "state", "cpu", "memory"]);
    expect(columnsFor(700)).toEqual(["name", "agent", "folder", "state"]);
    expect(columnsFor(540)).toEqual(["name", "agent", "state"]);
  });

  it("knows if it can hide a sandbox", () => {
    expect(isFiltered(defaultView)).toBe(false);
    expect(isFiltered({ ...defaultView, query: "  " })).toBe(false);
    expect(isFiltered({ ...defaultView, query: "a" })).toBe(true);
    expect(isFiltered({ ...defaultView, state: "error" })).toBe(true);
  });

  it("filters the rows of the jobs too", () => {
    const job = { kind: "sandbox", name: "new-one", agent: "claude", folder: "/src/new" } as JobItem;
    expect(jobMatches(job, defaultView)).toBe(true);
    expect(jobMatches(job, { ...defaultView, query: "new claude" })).toBe(true);
    expect(jobMatches(job, { ...defaultView, query: "web" })).toBe(false);
    expect(jobMatches(job, { ...defaultView, state: "running" })).toBe(false);
  });

  it("gives an action only the sandboxes that it is possible for", () => {
    const all = rows.map((r) => r.sandbox as api.Sandbox);
    const ids = (a: "start" | "stop" | "remove", busy = {}) => bulkTargets(a, all, busy).map((s) => s.name);
    expect(ids("start")).toEqual(["blog", "docs"]);
    expect(ids("stop")).toEqual(["api", "web-10", "web-9"]);
    expect(ids("remove", { "id-api": "Stopping" })).toEqual(["blog", "docs", "web-10", "web-9"]);
  });

  it("selects a range with the Shift key", () => {
    const order = ["a", "b", "c", "d"];
    expect([...toggleRange(new Set(), order, "b", true, null)]).toEqual(["b"]);
    expect([...toggleRange(new Set(["b"]), order, "d", true, "b")]).toEqual(["b", "c", "d"]);
    expect([...toggleRange(new Set(order), order, "a", false, "c")]).toEqual(["d"]);
    // The last click was on a row that the filter hides now.
    expect([...toggleRange(new Set(), order, "a", true, "gone")]).toEqual(["a"]);
  });

  it("works on some sandboxes at the same time, and on each one", async () => {
    let now = 0;
    let most = 0;
    const done: number[] = [];
    await eachAtOnce([1, 2, 3, 4, 5, 6, 7], 3, async (i) => {
      now++;
      most = Math.max(most, now);
      await new Promise((r) => setTimeout(r, 1));
      now--;
      done.push(i);
    });
    expect(most).toBe(3);
    expect(done.sort()).toEqual([1, 2, 3, 4, 5, 6, 7]);
  });
});
