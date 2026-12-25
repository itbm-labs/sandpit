import { describe, expect, it } from "vitest";
import type { api } from "../../lib/services.ts";
import { demoTasks } from "../../mock/tasks.ts";
import { agentTime, checkBadge, checkTask, folderOf, formatSpan, newTaskForm, patchPath, stateBadge, taskBadge, taskSummary, usesMore } from "./model.ts";

const facts = { windows: false, cpus: 8 };
const now = Date.parse("2026-01-31T12:00:00Z");
const [login, dark] = demoTasks(now).list;

describe("tasks", () => {
  it("names the states", () => {
    expect(taskSummary(login)).toBe("3 succeeded, 1 running");
    expect(taskBadge(login)).toEqual({ text: "Running", style: "info" });
    expect(taskBadge(dark)).toEqual({ text: "1 of 2 succeeded", style: "ok" });
    // An attempt whose check failed is not a good one.
    expect(taskBadge({ ...login, active: false }).text).toBe("2 of 4 succeeded");
    expect(taskBadge({ ...dark, attempts: [{ ...dark.attempts![1], state: "stopped" as api.TaskState }] }).text).toBe("Stopped");
    expect(stateBadge("constructor")).toEqual({ text: "Constructor", style: "" });
    expect(checkBadge({ passed: false, duration_ms: 5 })).toEqual({ text: "Did not end", style: "bad" });
    expect(checkBadge({ passed: false, exit_code: 2, duration_ms: 5 })?.text).toBe("Failed (2)");
  });

  it("tells how long the agent ran", () => {
    expect([0, 59_400, 60_000, 252_000, 3_600_000, 5_430_000, -5, Number.NaN].map(formatSpan)).toEqual(["0 s", "59 s", "1 min", "4 min 12 s", "1 h", "1 h 30 min", "0 s", "0 s"]);
    expect(login.attempts!.map((a) => agentTime(a, now))).toEqual(["4 min 12 s", "3 min 6 s", "6 min 42 s", "2 min 48 s"]);
    expect(agentTime({ number: 1, agent: "claude", sandbox: "x", state: "queued" as api.TaskState }, now)).toBe("");
  });

  it("makes the values for the same work again", () => {
    expect(newTaskForm(login)).toMatchObject({ folder: "/home/dev/src/webapp", agents: ["claude", "codex"], count: "2", check: "npm ci && npm test", timeout: 7200, mode: "clone", name: "" });
    expect(newTaskForm(dark)).toMatchObject({ folder: "/home/dev/src/docs/site", mode: "review", parallel: "1", cpus: "2", memory: "1536MiB", keepRunning: true });
    expect(checkTask(newTaskForm(dark), facts).request).toMatchObject({ keep_running: true, sandbox: { resources: dark.resources } });
    // The values of the part "More options" show, and a daemon of an older version does not tell them.
    expect([newTaskForm(), newTaskForm(login), newTaskForm(dark)].map(usesMore)).toEqual([false, false, true]);
    expect(newTaskForm({ ...dark, resources: undefined, keep_running: undefined })).toMatchObject({ cpus: "", memory: "", keepRunning: false });
    expect(folderOf({ repository: "C:\\src\\app", folder: "web/site" })).toBe("C:\\src\\app\\web\\site");
  });

  it("makes the request, and leaves out the empty values", () => {
    const form = { ...newTaskForm(), folder: "~/src/app", prompt: "  Fix it.  " };
    const r = checkTask(form, facts);
    expect([r.problems, r.missing, r.total]).toEqual([{}, {}, 1]);
    expect(r.request).toEqual({ prompt: "Fix it.", agents: ["claude"], count: 1, timeout_s: 7200, sandbox: { agent: "claude", workspace: "~/src/app", mode: "clone" } });
    const full = checkTask({ ...form, agents: ["codex", "claude"], count: "3", check: " make test ", name: "fix-it", parallel: "2", cpus: "4", memory: "4g", keepRunning: true }, facts);
    expect(full.total).toBe(6);
    expect(full.request).toMatchObject({ check: "make test", name: "fix-it", parallel: 2, keep_running: true, sandbox: { agent: "codex", resources: { cpus: 4, memory_bytes: 4 * 1024 ** 3 } } });
  });

  it("finds the wrong values", () => {
    const empty = checkTask({ ...newTaskForm(), agents: [], count: "" }, facts);
    expect(Object.keys(empty.missing).sort()).toEqual(["agents", "count", "folder", "prompt"]);
    const bad = checkTask({ ...newTaskForm(), folder: "src", prompt: "-n 5", agents: ["claude", "codex"], count: "9", name: "Fix it", parallel: "0", cpus: "99", memory: "much", check: "x".repeat(9000) }, facts);
    expect(Object.keys(bad.problems).sort()).toEqual(["check", "count", "cpus", "folder", "memory", "name", "parallel", "prompt"]);
    expect(bad.problems.count).toBe("A task has at most 16 attempts. These values give 18.");
    expect(checkTask({ ...newTaskForm(), prompt: "é".repeat(17_000) }, facts).problems.prompt).toContain("longer than 32 KiB");
  });

  it("reads the path of a file from its patch", () => {
    expect(patchPath("a/src/a b/c.js b/src/a b/c.js")).toBe("src/a b/c.js");
    expect(patchPath("a/old.js b/new.js")).toBe("a/old.js b/new.js");
    expect(patchPath("")).toBe("");
  });
});
