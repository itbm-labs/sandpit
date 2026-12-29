// The rules of the Sandbox detail screen that do not need React.

import { describe, expect, it } from "vitest";
import type { DaemonEvent } from "../../lib/events.ts";
import type { api } from "../../lib/services.ts";
import {
  canSaveWorkspace,
  canStart,
  hasDisplay,
  hostIPProblem,
  isLoopback,
  isMcpCall,
  isMcpRecord,
  isOfSandbox,
  isTab,
  newestFirst,
  parsePort,
  prependRecord,
  mcpCallText,
  recordFromEvent,
  recordRule,
  RefPattern,
  ruleNow,
  ruleProblem,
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
    expect(isTab("files")).toBe(false);
    expect(isTab(undefined)).toBe(false);
  });

  it("shows the Changes tab only in review mode and while the daemon has the review API", () => {
    expect(visibleTabs(sandbox(), true)).toEqual(["terminal", "overview", "network", "checkpoints", "logs", "settings"]);
    const review = sandbox({ mode: "review" as api.WorkspaceMode });
    expect(visibleTabs(review, true)).toEqual(["terminal", "overview", "network", "diff", "checkpoints", "logs", "settings"]);
    expect(visibleTabs(review, false)).toEqual(["terminal", "overview", "network", "checkpoints", "logs", "settings"]);
    expect(visibleTabs(null, true)).toEqual(["terminal", "overview", "network", "checkpoints", "logs", "settings"]);
  });

  it("shows the Display tab only for a sandbox with a display", () => {
    expect(isTab("display")).toBe(true);
    const display = sandbox({ display: { width: 1280, height: 800 } });
    expect(hasDisplay(display)).toBe(true);
    expect(visibleTabs(display, true)).toEqual(["terminal", "overview", "display", "network", "checkpoints", "logs", "settings"]);
    expect(visibleTabs({ ...display, mode: "review" as api.WorkspaceMode }, true)).toEqual(["terminal", "overview", "display", "network", "diff", "checkpoints", "logs", "settings"]);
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

  it("reads the count of a summary record", () => {
    const data = { host: "*", port: 0, decision: "deny", reason: "4000 more records", count: 4000, since: "2026-01-02T00:00:00Z" };
    const r = recordFromEvent(event({ data }));
    expect(r).toMatchObject({ host: "*", count: 4000, since: "2026-01-02T00:00:00Z" });
    expect(ruleTarget(r!)).toBe("");
    expect(ruleTarget({ ...r!, port: 443 })).toBe("");
    expect(recordFromEvent(event({ data: { ...data, count: "4000", since: 1 } }))).toMatchObject({ count: undefined, since: undefined });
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

describe("ruleProblem", () => {
  const rec = { host: "a.example.com", ip: undefined, port: 443, path_type: "transparent" as api.PathType, kind: undefined };

  it("tells which records a network rule does not change", () => {
    expect(ruleProblem(rec)).toBe("");
    expect(ruleProblem({ ...rec, kind: "mcp-call" })).toContain("MCP call");
    expect(ruleProblem({ ...rec, path_type: "dns" as api.PathType })).toContain("lookup of a name");
    expect(ruleProblem({ ...rec, path_type: "host-port" as api.PathType })).toContain("host port of a kit");
    expect(ruleProblem({ ...rec, path_type: "udp" as api.PathType })).toContain("opens only TCP");
    expect(ruleProblem({ ...rec, path_type: "icmp" as api.PathType })).toContain("opens only TCP");
    expect(ruleProblem({ ...rec, host: "*" })).toContain("more than one host");
    expect(ruleProblem({ ...rec, kind: "credential-misuse" })).toContain("blocked a secret");
    expect(ruleProblem({ ...rec, host: "" })).toContain("no host");
    for (const ip of ["0.0.0.0", "::", "::ffff:0.0.0.0", "0:0:0:0:0:0:0:0"]) {
      expect(ruleProblem({ ...rec, host: ip }), ip).toContain("host.sandpit.internal");
      expect(ruleProblem({ ...rec, host: "", ip }), ip).toContain("host.sandpit.internal");
    }
    expect(ruleProblem({ ...rec, host: "0.0.0.0", path_type: "mcp" as api.PathType })).toContain("127.0.0.1");
    for (const ip of ["10.0.0.0", "::1", "0.0.0.0.example.com"]) {
      expect(ruleProblem({ ...rec, host: ip }), ip).toBe("");
    }
  });
});

describe("ruleNow", () => {
  const sb = { id: "sb-1", name: "web" };
  const rec = { host: "API.example.com", ip: undefined, port: 443 };
  const rule = (decision: string, hosts: string[] | null, over: Record<string, unknown> = {}) =>
    ({ id: "r", kind: "network", source: "user", decision, hosts, ...over }) as unknown as api.PolicyRule;

  it("finds a rule for the exact host, with the port or for all ports", () => {
    expect(ruleNow([rule("allow", ["api.example.com:443"])], sb, rec)).toBe("allow");
    expect(ruleNow([rule("allow", ["x", "api.example.com"])], sb, rec)).toBe("allow");
    expect(ruleNow([rule("allow", ["api.example.com:80"])], sb, rec)).toBe("");
    expect(ruleNow([rule("allow", ["*.example.com"]), rule("deny", null)], sb, rec)).toBe("");
    expect(ruleNow([rule("allow", ["[2001:db8::1]:443"])], sb, { host: "", ip: "2001:db8::1", port: 443 })).toBe("allow");
    expect(ruleNow([rule("allow", [":443"])], sb, { host: "", ip: "", port: 443 })).toBe("");
  });

  it("gives a deny rule the last word", () => {
    expect(ruleNow([rule("allow", ["api.example.com"]), rule("deny", ["api.example.com:443"])], sb, rec)).toBe("deny");
    expect(ruleNow([rule("deny", ["api.example.com:443"]), rule("allow", ["api.example.com"])], sb, rec)).toBe("deny");
  });

  // The choice "Block all hosts" of a new sandbox makes such a rule. An
  // allow rule for one host then has no effect.
  it("knows a deny rule with a pattern", () => {
    for (const host of ["**", "**.example.com", "*.example.com:443", "10.0.0.0/8"]) {
      expect(ruleNow([rule("allow", ["api.example.com:443"]), rule("deny", [host])], sb, { ...rec, ip: "10.1.2.3" }), host).toBe("deny");
    }
    for (const host of ["*.com", "**:80", "11.0.0.0/8", "example.com", "a.*"]) {
      expect(ruleNow([rule("allow", ["api.example.com:443"]), rule("deny", [host])], sb, { ...rec, ip: "10.1.2.3" }), host).toBe("allow");
    }
    // The pattern "**" does not open or close a private address.
    expect(ruleNow([rule("deny", ["**"])], sb, { host: "", ip: "10.1.2.3", port: 22 })).toBe("");
    expect(ruleNow([rule("deny", ["**"], { sandbox: "other" })], sb, rec)).toBe("");
  });

  it("leaves out the rules of other sandboxes, and the rules for some requests", () => {
    expect(ruleNow([rule("allow", ["api.example.com"], { sandbox: "other" })], sb, rec)).toBe("");
    expect(ruleNow([rule("allow", ["api.example.com"], { sandbox: "web" })], sb, rec)).toBe("allow");
    expect(ruleNow([rule("allow", ["api.example.com"], { sandbox: "sb-1" })], sb, rec)).toBe("allow");
    expect(ruleNow([rule("allow", ["api.example.com"], { methods: ["GET"] })], sb, rec)).toBe("");
    expect(ruleNow([rule("allow", ["api.example.com"], { kind: "http" })], sb, rec)).toBe("");
  });
});
