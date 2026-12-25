// The rules of the Sandboxes screen.

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import type { api, SandboxRow } from "../../lib/services.ts";
import type { DaemonEvent } from "../../lib/events.ts";
import { Agents, BaseTemplates, canDo, canOpenOverSSH, defaultName, editorTitle, hostFolder, isTransitional, listChanges, sortRows, startOrStop, summary } from "./model.ts";

// repo is the root folder of the Sandpit repository.
const repo = join(__dirname, "..", "..", "..", "..", "..");

// Loose lets a test give the states and modes as plain strings.
type Loose = Partial<Record<keyof api.Sandbox, unknown>>;

function sb(over: Loose): api.Sandbox {
  return { id: "sb-1", name: "one", state: "running", workspace: "/home/u/one", mode: "direct", ...over } as unknown as api.Sandbox;
}

function row(over: Loose): SandboxRow {
  return { sandbox: sb(over), cpu_percent: 0 } as SandboxRow;
}

describe("sandboxes model", () => {
  // The list of "New sandbox" is written by hand. This test reads the
  // table of the built-in agents in internal/agents, so that a new agent
  // cannot be left out of the app.
  it("lists each built-in agent of the daemon", () => {
    const source = readFileSync(join(repo, "internal", "agents", "builtin.go"), "utf8");
    const builtins = [...source.matchAll(/^\t\tName:\s+"([a-z0-9-]+)",$/gm)].map((m) => m[1]);
    expect(builtins).toContain("docker-agent");
    const names = Agents.map((a) => a.name);
    expect([...names].sort()).toEqual([...builtins].sort());
    expect(names[names.length - 1]).toBe("shell");
    for (const a of Agents) {
      expect(a.label).not.toBe("");
    }
  });

  // The base templates are in templates/base.go, in the order of baseNames.
  it("lists each base template of the daemon", () => {
    const source = readFileSync(join(repo, "templates", "base.go"), "utf8");
    const values = new Map([...source.matchAll(/^\t(Base[A-Z][a-z]+)\s+= "([a-z]+)"$/gm)].map((m) => [m[1], m[2]]));
    const names = (/^var baseNames = \[\]string\{(.*)\}$/m.exec(source)?.[1] ?? "").split(", ").map((n) => values.get(n));
    expect(names.length).toBe(3);
    expect(BaseTemplates.map((b) => b.name)).toEqual(names);
  });

  it("finds the host folder", () => {
    expect(hostFolder(sb({}))).toBe("/home/u/one");
    expect(hostFolder(sb({ workspace: "", clone: { source: "/src/repo" } }))).toBe("/src/repo");
    expect(hostFolder(sb({ workspace: "", mode: "mountless" }))).toBe("");
  });

  it("allows the actions that fit the state", () => {
    const running = sb({ state: "running" });
    const stopped = sb({ state: "stopped" });
    expect(canDo("terminal", running, false)).toBe(true);
    expect(canDo("terminal", stopped, false)).toBe(false);
    expect(canDo("stop", running, false)).toBe(true);
    expect(canDo("start", running, false)).toBe(false);
    expect(canDo("start", stopped, false)).toBe(true);
    expect(canDo("start", sb({ state: "error" }), false)).toBe(true);
    expect(canDo("remove", stopped, false)).toBe(true);
    expect(canDo("remove", sb({ state: "creating" }), false)).toBe(false);
    expect(canDo("folder", sb({ workspace: "", mode: "mountless" }), false)).toBe(false);
  });

  it("opens a sandbox with no host folder in an editor only over SSH", () => {
    const noFolder = sb({ workspace: "", mode: "mountless", state: "stopped" });
    expect(canDo("editor", sb({}), false)).toBe(true);
    expect(canDo("editor", sb({}), false, true)).toBe(true);
    expect(canDo("editor", noFolder, false)).toBe(false);
    expect(canDo("editor", noFolder, false, true)).toBe(true);
    expect(canDo("folder", noFolder, false, true)).toBe(false);
    expect(canDo("editor", sb({ workspace: "", state: "starting" }), false, true)).toBe(false);
    expect(canDo("editor", sb({ workspace: "", helper: { kind: "mcp" } }), false, true)).toBe(false);
    expect(canOpenOverSSH(sb({ state: "error" }))).toBe(true);
    expect(canOpenOverSSH(sb({ state: "removing" }))).toBe(false);
    expect(canOpenOverSSH(sb({ helper: { kind: "mcp" } }))).toBe(false);
  });

  it("tells why a sandbox cannot open in an editor", () => {
    expect(editorTitle(sb({}), false)).toBeUndefined();
    expect(editorTitle(sb({ workspace: "" }), true)).toBeUndefined();
    expect(editorTitle(sb({ workspace: "" }), false)).toContain("Settings > App");
    expect(editorTitle(sb({ workspace: "", helper: { kind: "mcp" } }), true)).toContain("helper sandbox");
    expect(editorTitle(sb({ workspace: "", state: "creating" }), true)).toBe("Wait until the sandbox runs or stops");
  });

  it("refuses a second action while an action runs", () => {
    const running = sb({ state: "running" });
    expect(canDo("stop", running, true)).toBe(false);
    expect(canDo("remove", running, true)).toBe(false);
    expect(canDo("terminal", running, true)).toBe(true);
    expect(canDo("folder", running, true)).toBe(true);
  });

  it("selects Start or Stop", () => {
    expect(startOrStop(sb({ state: "running" }))).toBe("stop");
    expect(startOrStop(sb({ state: "starting" }))).toBe("stop");
    expect(startOrStop(sb({ state: "stopped" }))).toBe("start");
    expect(startOrStop(sb({ state: "error" }))).toBe("start");
  });

  it("knows the changing states", () => {
    expect(isTransitional(sb({ state: "starting" }))).toBe(true);
    expect(isTransitional(sb({ state: "running" }))).toBe(false);
  });

  it("sorts by name, then by ID", () => {
    const rows = sortRows([row({ id: "b", name: "zed" }), row({ id: "c", name: "alpha" }), row({ id: "a", name: "alpha" })]);
    expect(rows.map((r) => r.sandbox.id)).toEqual(["a", "c", "b"]);
  });

  it("writes the summary", () => {
    expect(summary([])).toBe("0 sandboxes, 0 running");
    expect(summary([row({ state: "running" })])).toBe("1 sandbox, 1 running");
    expect(summary([row({ state: "running" }), row({ state: "stopped" })])).toBe("2 sandboxes, 1 running");
  });

  it("lists again only after events that can change the list", () => {
    const ev = (type: string, data: Record<string, unknown> = {}): DaemonEvent => ({ seq: 1, time: "", type, sandbox: "sb-1", data });
    expect(listChanges(ev("sandbox.state", { state: "running" }))).toBe(true);
    expect(listChanges(ev("operation", { state: "pending" }))).toBe(true);
    expect(listChanges(ev("operation", { state: "succeeded" }))).toBe(true);
    expect(listChanges(ev("operation", { state: "failed" }))).toBe(true);
    expect(listChanges(ev("operation", {}))).toBe(true);
    // A progress text of a running operation changes nothing in the list.
    expect(listChanges(ev("operation", { state: "running", progress: "pulling the template" }))).toBe(false);
  });

  it("makes the default name", () => {
    expect(defaultName("claude", "/home/u/webapp/")).toBe("claude-webapp");
    expect(defaultName("codex", "C:\\Users\\u\\docs")).toBe("codex-docs");
    expect(defaultName("shell", "")).toBe("shell");
  });
});
