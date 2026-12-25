// The rules of the Sandbox detail screen that do not need React.

import { describe, expect, it } from "vitest";
import type { DaemonEvent } from "../../lib/events.ts";
import type { api } from "../../lib/services.ts";
import {
  applyRequest,
  applySummary,
  canSaveWorkspace,
  canStart,
  classify,
  expectFor,
  hasDisplay,
  hostIPProblem,
  isLoopback,
  isMcpCall,
  isMcpRecord,
  isOfSandbox,
  isTab,
  kindLabel,
  newestFirst,
  hiddenNotes,
  noteLabel,
  parsePort,
  patchLines,
  prependRecord,
  problemItems,
  mcpCallText,
  recordFromEvent,
  recordRule,
  RefPattern,
  ruleTarget,
  sandboxRules,
  sandboxSecrets,
  visibleTabs,
} from "./model.ts";

function sandbox(over: Partial<api.Sandbox> = {}): api.Sandbox {
  return {
    id: "sb-1",
    name: "claude-one",
    agent: "claude",
    backend: "gvisor",
    created_at: "2026-01-01T00:00:00Z",
    mode: "direct" as api.WorkspaceMode,
    mounts: [],
    resources: {},
    started_at: null,
    state: "running" as api.SandboxState,
    template: { ref: "t:1" } as api.TemplateRef,
    ...over,
  };
}

function event(over: Partial<DaemonEvent> = {}): DaemonEvent {
  return { seq: 1, time: "2026-01-01T00:00:00Z", type: "network.decision", sandbox: "", data: {}, ...over };
}

function record(over: Partial<api.NetworkRecord> = {}): api.NetworkRecord {
  return {
    time: "2026-01-01T00:00:00Z",
    sandbox: "claude-one",
    host: "example.com",
    port: 443,
    decision: "deny" as api.NetworkRecordDecision,
    path_type: "transparent" as api.PathType,
    rule_id: "builtin:default",
    ...over,
  };
}

describe("tabs", () => {
  it("knows the tabs", () => {
    expect(isTab("terminal")).toBe(true);
    expect(isTab("diff")).toBe(true);
    expect(isTab("logs")).toBe(false);
    expect(isTab(undefined)).toBe(false);
  });

  it("shows the Changes tab only in review mode and while the daemon has the review API", () => {
    expect(visibleTabs(sandbox(), true)).toEqual(["terminal", "network", "settings"]);
    const review = sandbox({ mode: "review" as api.WorkspaceMode });
    expect(visibleTabs(review, true)).toEqual(["terminal", "network", "diff", "settings"]);
    expect(visibleTabs(review, false)).toEqual(["terminal", "network", "settings"]);
    expect(visibleTabs(null, true)).toEqual(["terminal", "network", "settings"]);
  });

  it("shows the Display tab only for a sandbox with a display", () => {
    expect(isTab("display")).toBe(true);
    const display = sandbox({ display: { width: 1280, height: 800 } });
    expect(hasDisplay(display)).toBe(true);
    expect(visibleTabs(display, true)).toEqual(["terminal", "display", "network", "settings"]);
    expect(visibleTabs({ ...display, mode: "review" as api.WorkspaceMode }, true)).toEqual(["terminal", "display", "network", "diff", "settings"]);
    expect(hasDisplay(sandbox())).toBe(false);
    expect(hasDisplay(null)).toBe(false);
    for (const d of [{ width: 0, height: 800 }, { width: 1280, height: -1 }, { width: 1280.5, height: 800 }, { width: Number.NaN, height: 800 }]) {
      expect(hasDisplay(sandbox({ display: d })), JSON.stringify(d)).toBe(false);
    }
  });

  it("starts only a stopped or failed sandbox", () => {
    expect(canStart(sandbox({ state: "stopped" as api.SandboxState }))).toBe(true);
    expect(canStart(sandbox({ state: "error" as api.SandboxState }))).toBe(true);
    expect(canStart(sandbox())).toBe(false);
    expect(canStart(sandbox({ state: "starting" as api.SandboxState }))).toBe(false);
    expect(canStart(null)).toBe(false);
  });
});

describe("isOfSandbox", () => {
  const sb = sandbox();
  it("matches the name or the ID of the event", () => {
    expect(isOfSandbox(event({ sandbox: "claude-one" }), sb)).toBe(true);
    expect(isOfSandbox(event({ sandbox: "sb-1" }), sb)).toBe(true);
    expect(isOfSandbox(event({ sandbox: "other" }), sb)).toBe(false);
  });

  it("reads the data when the event has no sandbox", () => {
    expect(isOfSandbox(event({ data: { sandbox: "claude-one" } }), sb)).toBe(true);
    expect(isOfSandbox(event({ data: { name: "sb-1" } }), sb)).toBe(true);
    expect(isOfSandbox(event({ data: { sandbox: 7 } }), sb)).toBe(false);
    expect(isOfSandbox(event(), sb)).toBe(false);
  });

  it("does not take the data when the event names another sandbox", () => {
    expect(isOfSandbox(event({ sandbox: "other", data: { sandbox: "claude-one" } }), sb)).toBe(false);
  });
});

describe("recordFromEvent", () => {
  it("reads an audit record", () => {
    const r = recordFromEvent(
      event({ sandbox: "claude-one", data: { time: "2026-01-02T00:00:00Z", host: "api.example.com", port: 443, decision: "allow", path_type: "intercepted", rule_id: "r-1", method: "GET", path: "/x", status: 200 } }),
    );
    expect(r).toMatchObject({ host: "api.example.com", port: 443, decision: "allow", rule_id: "r-1", method: "GET", path: "/x", status: 200, sandbox: "claude-one" });
  });

  it("refuses data that is not a record", () => {
    expect(recordFromEvent(event({ data: { host: "a", port: 443, decision: "maybe" } }))).toBeNull();
    expect(recordFromEvent(event({ data: { host: "a", port: 70000, decision: "deny" } }))).toBeNull();
    expect(recordFromEvent(event({ data: { host: "a", port: "443", decision: "deny" } }))).toBeNull();
    expect(recordFromEvent(event({ data: { port: 443, decision: "deny" } }))).toBeNull();
  });

  it("takes a record with only an address", () => {
    expect(recordFromEvent(event({ data: { ip: "203.0.113.7", port: 22, decision: "deny" } }))).toMatchObject({ host: "", ip: "203.0.113.7", port: 22 });
  });

  it("reads the server, the method and the tool of an MCP call", () => {
    const r = recordFromEvent(
      event({
        data: {
          host: "stdio:mcp-files",
          port: 0,
          decision: "deny",
          path_type: "mcp",
          kind: "mcp-call",
          rule_id: "mcp:global/files",
          mcp_server: "global/files",
          mcp_method: "tools/call",
          mcp_tool: "write_file",
          reason: "the definition of the MCP server blocks the tool",
        },
      }),
    );
    expect(r).toMatchObject({ host: "stdio:mcp-files", port: 0, mcp_server: "global/files", mcp_method: "tools/call", mcp_tool: "write_file" });
    expect(isMcpRecord(r!)).toBe(true);
    expect(mcpCallText(r!)).toBe("tools/call write_file");
    // A field that is not text is left out.
    expect(recordFromEvent(event({ data: { host: "a", port: 443, decision: "allow", mcp_server: 7 } }))?.mcp_server).toBeUndefined();
  });
});

describe("isMcpRecord", () => {
  it("knows a record of the MCP gateway by its path type or its kind", () => {
    expect(isMcpRecord({ path_type: "mcp" as api.PathType, kind: undefined })).toBe(true);
    expect(isMcpRecord({ path_type: "intercepted" as api.PathType, kind: "mcp-call" })).toBe(true);
    expect(isMcpRecord({ path_type: "intercepted" as api.PathType, kind: "http" })).toBe(false);
    expect(mcpCallText({ mcp_method: "tools/list", mcp_tool: null })).toBe("tools/list");
  });

  it("tells an MCP call from a connection of the gateway", () => {
    expect(isMcpCall({ path_type: "mcp" as api.PathType, kind: "mcp-call", mcp_server: "global/a" })).toBe(true);
    expect(isMcpCall({ path_type: "mcp" as api.PathType, kind: "credential-misuse", mcp_server: "global/a" })).toBe(true);
    expect(isMcpCall({ path_type: "mcp" as api.PathType, kind: "network", mcp_server: null })).toBe(false);
    expect(isMcpCall({ path_type: "mcp" as api.PathType, kind: undefined, mcp_server: "" })).toBe(false);
    expect(isMcpCall({ path_type: "intercepted" as api.PathType, kind: "http", mcp_server: undefined })).toBe(false);
  });
});

describe("rows", () => {
  it("sorts the newest first and keeps at most max", () => {
    const a = record({ time: "2026-01-01T00:00:01Z", host: "a" });
    const b = record({ time: "2026-01-01T00:00:03Z", host: "b" });
    const c = record({ time: "2026-01-01T00:00:02Z", host: "c" });
    expect(newestFirst([a, b, c]).map((r) => r.host)).toEqual(["b", "c", "a"]);
    expect(newestFirst([a, b, c], 2).map((r) => r.host)).toEqual(["b", "c"]);
  });

  it("adds a live row before the others", () => {
    const rows = [record({ host: "a" }), record({ host: "b" })];
    expect(prependRecord(rows, record({ host: "n" }), 2).map((r) => r.host)).toEqual(["n", "a"]);
  });
});

describe("ruleTarget", () => {
  it("is the exact host and port", () => {
    expect(ruleTarget({ host: "api.example.com", port: 443 })).toBe("api.example.com:443");
  });

  it("is the address and port when the record has no host", () => {
    expect(ruleTarget({ host: "", ip: "203.0.113.7", port: 22 })).toBe("203.0.113.7:22");
    expect(ruleTarget({ host: "", ip: "2001:db8::1", port: 22 })).toBe("[2001:db8::1]:22");
  });

  it("is empty when the record has no destination or no port", () => {
    expect(ruleTarget({ host: "", port: 443 })).toBe("");
    expect(ruleTarget({ host: "a", port: 0 })).toBe("");
  });

  it("sends the exact host to the Go side, never a pattern", () => {
    const sb = sandbox();
    expect(recordRule(sb, record({ host: "a.example.com", port: 8443 }), "allow", "sandbox")).toEqual({
      sandbox: "sb-1",
      host: "a.example.com",
      ip: "",
      port: 8443,
      path_type: "transparent",
      kind: "",
      decision: "allow",
      scope: "sandbox",
    });
    expect(recordRule(sb, record({ host: "", ip: "203.0.113.7", port: 22, path_type: "tcp" as api.PathType }), "deny", "global")).toEqual({
      sandbox: "sb-1",
      host: "",
      ip: "203.0.113.7",
      port: 22,
      path_type: "tcp",
      kind: "",
      decision: "deny",
      scope: "global",
    });
  });

  it("sends the path type and the kind, so that RuleForRecord can refuse a row that a rule cannot change", () => {
    const sb = sandbox();
    const req = recordRule(sb, record({ host: "mcp.example.com", path_type: "mcp" as api.PathType, kind: "mcp-call" }), "deny", "sandbox");
    expect(req.path_type).toBe("mcp");
    expect(req.kind).toBe("mcp-call");
  });
});

describe("review", () => {
  const changes: api.ReviewChange[] = [
    { path: "a.txt", kind: "modified" as api.ReviewChangeKind, old_digest: "sha256:1", new_digest: "sha256:2" },
    { path: "b.txt", kind: "added" as api.ReviewChangeKind, new_digest: "sha256:3" },
    { path: "c.txt", kind: "deleted" as api.ReviewChangeKind, old_digest: "sha256:4" },
  ];

  it("sends the digests that the tab showed", () => {
    expect(expectFor(changes, ["a.txt", "c.txt"])).toEqual([
      { path: "a.txt", old_digest: "sha256:1", new_digest: "sha256:2" },
      { path: "c.txt", old_digest: "sha256:4" },
    ]);
  });

  it("sends the digests of the changes in a selected folder", () => {
    const tree: api.ReviewChange[] = [
      { path: "src", kind: "added" as api.ReviewChangeKind, old_digest: "absent", new_digest: "dir" },
      { path: "src/x.ts", kind: "added" as api.ReviewChangeKind, old_digest: "absent", new_digest: "sha256:5" },
      { path: "srcx", kind: "added" as api.ReviewChangeKind, old_digest: "absent", new_digest: "sha256:6" },
    ];
    expect(expectFor(tree, ["src"])).toEqual([
      { path: "src", old_digest: "absent", new_digest: "dir" },
      { path: "src/x.ts", old_digest: "absent", new_digest: "sha256:5" },
    ]);
  });

  it("makes the apply and the discard requests", () => {
    expect(applyRequest(changes, ["b.txt"])).toEqual({ paths: ["b.txt"], expect: [{ path: "b.txt", new_digest: "sha256:3" }] });
    expect(applyRequest(changes, ["b.txt"], { discard: true })).toMatchObject({ discard: true });
    expect(applyRequest(changes, ["a.txt"], { overwrite: true })).toMatchObject({ overwrite: true });
    expect(applyRequest(changes, ["a.txt"], { merge: true })).toMatchObject({ merge: true });
    expect(applyRequest(changes, [], {})).toEqual({ paths: [], expect: [] });
  });

  it("tells which changes are not in the list", () => {
    const diff = (d: Partial<api.ReviewDiff>) => d as api.ReviewDiff;
    expect(hiddenNotes(null)).toEqual([]);
    expect(hiddenNotes(diff({ git: { changes: 3, commits: 0, commits_unknown: false, stash: false }, ignored: { changes: 0, more_paths: 0, paths: [] } }))).toEqual([]);
    expect(hiddenNotes(diff({ git: { changes: 3, commits: 1, commits_unknown: true, stash: true } }))[0]).toContain(
      "The sandbox has at least 1 commit and a Git stash in its private .git folder.",
    );
    expect(hiddenNotes(diff({ git: { changes: 3, commits: 0, commits_unknown: true, stash: false } }))[0]).toContain("has new Git data in");
    const paths = ["a", "b\u202E", "c", "d"].map((path) => ({ path, changes: 1 }));
    expect(hiddenNotes(diff({ ignored: { changes: 9, more_paths: 2, paths } }))[0]).toContain("9 changes in ignored paths (a, b\uFFFD, c and 3 more) are not in the list.");
    expect(hiddenNotes(diff({ ignored: { changes: 1, more_paths: 0, paths: null } }))[0]).toContain("1 change in ignored paths");
  });

  it("labels the kinds and notes, and cleans unknown ones", () => {
    expect(kindLabel("added")).toBe("Added");
    expect(kindLabel("type_changed")).toBe("Type changed");
    expect(kindLabel("evil\u202Ekind")).toBe("evil\uFFFDkind");
    expect(kindLabel(undefined)).toBe("Changed");
    expect(noteLabel("setuid-dropped")).toBe("Set-ID bit dropped");
    expect(noteLabel("host-edited")).toBe("Host edited it too");
    expect(noteLabel("x\u0007")).toBe("x\uFFFD");
  });

  it("tells the result", () => {
    const res: api.ReviewApplyResult = {
      applied: 2,
      conflicts: 1,
      refused: 1,
      dry_run: false,
      items: [
        { path: "a", action: "write" as api.ReviewApplyItemAction, status: "applied" as api.ReviewApplyItemStatus },
        { path: "b", action: "write" as api.ReviewApplyItemAction, status: "conflict" as api.ReviewApplyItemStatus, reason: "the host file changed" },
        { path: "c", action: "write" as api.ReviewApplyItemAction, status: "skipped" as api.ReviewApplyItemStatus },
      ],
    };
    expect(applySummary(res, false)).toBe("Applied 2 changes, 1 refused, 1 in conflict, 1 skipped.");
    expect(applySummary({ applied: 1, conflicts: 0, refused: 0, dry_run: false, items: null }, true)).toBe("Discarded 1 change.");
    expect(problemItems(res).map((i) => i.path)).toEqual(["b", "c"]);
  });
});

describe("patchLines", () => {
  it("classifies the lines", () => {
    expect(classify("--- a/x")).toBe("meta");
    expect(classify("+++ b/x")).toBe("meta");
    expect(classify("@@ -1 +1 @@")).toBe("hunk");
    expect(classify("+new")).toBe("add");
    expect(classify("-old")).toBe("del");
    expect(classify(" same")).toBe("ctx");
  });

  it("keeps the text as text and cleans control and bidi characters", () => {
    const lt = "<";
    const { lines, more } = patchLines(`+${lt}img src=x onerror=alert(1)>\r\n-a\u202Eb\n+\u001b[31mred\n+\ttab\n`);
    expect(more).toBe(0);
    expect(lines.map((l) => l.text)).toEqual([`+${lt}img src=x onerror=alert(1)>`, "-a\uFFFDb", "+\uFFFD[31mred", "+\ttab"]);
    expect(lines.map((l) => l.cls)).toEqual(["add", "del", "add", "add"]);
  });

  it("cuts a long patch and a long line", () => {
    const text = Array.from({ length: 12 }, (_, i) => `+${i}`).join("\n");
    const { lines, more } = patchLines(text, 10);
    expect(lines.length).toBe(10);
    expect(more).toBe(2);
    const long = patchLines("+" + "x".repeat(5000)).lines[0].text;
    expect(long.length).toBeLessThanOrEqual(2001);
  });

  it("is empty for no text", () => {
    expect(patchLines("")).toEqual({ lines: [], more: 0 });
  });
});

describe("settings", () => {
  const sb = sandbox();
  it("selects the rules of the sandbox by ID or name", () => {
    const rules = [
      { id: "1", sandbox: "sb-1" },
      { id: "2", sandbox: "claude-one" },
      { id: "3", sandbox: "" },
      { id: "4" },
      { id: "5", sandbox: "other" },
    ] as api.PolicyRule[];
    expect(sandboxRules(rules, sb).map((r) => r.id)).toEqual(["1", "2"]);
  });

  it("selects the secrets of the sandbox scope", () => {
    const secrets = [
      { scope: "global", name: "a" },
      { scope: "claude-one", name: "b" },
      { scope: "sb-1", name: "c" },
    ] as api.Secret[];
    expect(sandboxSecrets(secrets, sb).map((s) => s.name)).toEqual(["b"]);
  });

  it("saves the workspace only for mountless and clone sandboxes", () => {
    expect(canSaveWorkspace(sb)).toBe(false);
    expect(canSaveWorkspace(sandbox({ mode: "mountless" as api.WorkspaceMode }))).toBe(true);
    expect(canSaveWorkspace(sandbox({ mode: "clone" as api.WorkspaceMode }))).toBe(true);
    expect(canSaveWorkspace(sandbox({ mode: "review" as api.WorkspaceMode }))).toBe(false);
  });

  it("checks a template reference roughly", () => {
    expect(RefPattern.test("my-template:1")).toBe(true);
    expect(RefPattern.test("ghcr.io/me/t:2")).toBe(true);
    expect(RefPattern.test("My Template")).toBe(false);
    expect(RefPattern.test("")).toBe(false);
  });

  it("reads a port", () => {
    expect(parsePort("8080")).toBe(8080);
    expect(parsePort(" 22 ")).toBe(22);
    expect(parsePort("0")).toBeNull();
    expect(parsePort("0", true)).toBe(0);
    expect(parsePort("65536")).toBeNull();
    expect(parsePort("1e3")).toBeNull();
    expect(parsePort("")).toBeNull();
  });

  it("checks a host address", () => {
    expect(hostIPProblem("127.0.0.1")).toBe("");
    expect(hostIPProblem("0.0.0.0")).toBe("");
    expect(hostIPProblem("::1")).toBe("");
    expect(hostIPProblem("")).toBe("");
    expect(hostIPProblem("300.1.1.1")).not.toBe("");
    expect(hostIPProblem("localhost")).not.toBe("");
  });

  it("knows the loopback addresses", () => {
    expect(isLoopback("127.0.0.1")).toBe(true);
    expect(isLoopback("127.1.2.3")).toBe(true);
    expect(isLoopback("::1")).toBe(true);
    expect(isLoopback("0:0:0:0:0:0:0:1")).toBe(true);
    expect(isLoopback("")).toBe(true);
    expect(isLoopback("0.0.0.0")).toBe(false);
    expect(isLoopback("192.168.1.10")).toBe(false);
    expect(isLoopback("::")).toBe(false);
  });
});
