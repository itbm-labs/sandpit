// The mock services of the app. Each bound method of every service has a
// mock here, with the demo data of data.ts. "vite --mode mock", Vitest and
// Playwright use it with the mock runtime of runtime.ts. A later screen
// only needs new files: the mock already covers every service, and
// index.test.ts fails when a bound method has no mock.
//
// In a mock build, window.__sandpitMock lets tests send events, read the
// calls and change the state. Select a scenario with "?mock=<name>" in the
// URL: demo (the default), xss, empty or down.

import type { api, ApprovalItem, ApprovalQueue, KitBuildRequest, KitInspection } from "../lib/services.ts";
import { kitApproval, type MockState, type Scenario, scenarios, stateFor } from "./data.ts";
import { MockError, emit, registerMethod, registerStream, setLatency } from "./runtime.ts";

/** Full name of the services package, for the method IDs. */
export const servicesPkg = "github.com/itbm/sandpit/desktop/internal/services";

/** RecordedCall is a call of a mocked method. */
export interface RecordedCall {
  method: string;
  args: unknown[];
}

let state: MockState = stateFor("demo", Date.now());
let calls: RecordedCall[] = [];
const timers = new Set<ReturnType<typeof setTimeout>>();

/** mockState returns the state of the mock. Tests can change it. */
export function mockState(): MockState {
  return state;
}

/** mockCalls returns the calls of mocked methods since the last reset. */
export function mockCalls(method?: string): RecordedCall[] {
  return method ? calls.filter((c) => c.method === method) : [...calls];
}

/**
 * resetMock sets the state of a scenario and forgets the calls. opDelay is
 * the time until an operation ends (0 in unit tests).
 */
export function resetMock(scenario: Scenario = "demo", opts: { opDelay?: number; latency?: number } = {}): MockState {
  for (const t of timers) {
    clearTimeout(t);
  }
  timers.clear();
  state = stateFor(scenario, Date.now());
  if (opts.opDelay !== undefined) {
    state.opDelay = opts.opDelay;
  }
  setLatency(opts.latency ?? 0);
  calls = [];
  return state;
}

function later(ms: number, fn: () => void): void {
  const t = setTimeout(() => {
    timers.delete(t);
    fn();
  }, ms);
  timers.add(t);
}

function nextID(prefix: string): string {
  state.nextID++;
  return `${prefix}-${state.nextID}`;
}

function now(): string {
  return new Date().toISOString();
}

const unavailable = () =>
  new MockError(
    "unavailable",
    "the daemon is not reachable: dial unix /run/user/1000/sandpit/sandpitd.sock: connect: no such file or directory",
    "Start the daemon in Settings, or run: sandpit daemon start",
  );

function needDaemon(): void {
  if (!state.daemonUp) {
    throw unavailable();
  }
}

function findSandbox(key: string): api.Sandbox {
  const sb = state.sandboxes.find((s) => s.id === key || s.name === key);
  if (!sb) {
    throw new MockError("not_found", `sandbox "${key}" not found`);
  }
  return sb;
}

/** sendEvents sends daemon events to the page as one "sandpit:events" batch. */
export function sendEvents(events: Array<{ type: string; sandbox?: string; data?: Record<string, unknown> }>): void {
  emit(
    "sandpit:events",
    events.map((e, i) => ({ seq: Date.now() + i, time: now(), type: e.type, sandbox: e.sandbox ?? "", data: e.data ?? {} })),
  );
}

function setSandboxState(sb: api.Sandbox, st: string): void {
  sb.state = st as api.SandboxState;
  sendEvents([{ type: "sandbox.state", sandbox: sb.id, data: { name: sb.name, state: st } }]);
}

function runOp(kind: string, target: string, steps: () => void, result: Partial<api.Operation> = {}): api.Operation {
  const op: api.Operation = {
    id: nextID("op"),
    kind: kind as api.OperationKind,
    state: "running" as api.OperationState,
    target,
    created_at: now(),
    finished_at: null,
    ...result,
  };
  state.operations.push(op);
  later(state.opDelay, () => {
    if (op.finished_at) {
      // The operation was cancelled.
      return;
    }
    try {
      steps();
      op.state = "succeeded" as api.OperationState;
    } catch (err) {
      op.state = "failed" as api.OperationState;
      op.error = { code: err instanceof MockError ? err.code : "internal", message: err instanceof Error ? err.message : "failed" };
    }
    op.finished_at = now();
    sendEvents([{ type: "operation", data: { id: op.id, kind: op.kind, state: op.state } }]);
  });
  return op;
}

function waitOp(id: string): Promise<api.Operation> {
  const op = state.operations.find((o) => o.id === id);
  if (!op) {
    throw new MockError("not_found", `operation "${id}" not found`);
  }
  return new Promise((resolve, reject) => {
    const check = () => {
      if (op.finished_at) {
        if (op.state === "failed") {
          reject(new MockError(op.error?.code ?? "internal", op.error?.message ?? "the operation failed"));
        } else {
          resolve(op);
        }
        return;
      }
      later(25, check);
    };
    check();
  });
}

function serviceStatus() {
  return { ...state.service, running: state.daemonUp };
}

function daemonState() {
  return state.daemonUp
    ? { connected: true, version: state.info.version, pid: state.info.pid ?? 0, socket: state.socket }
    : { connected: false, socket: state.socket, error: unavailable().message };
}

type Fn = (...args: never[]) => unknown;

function service(name: string, fns: Record<string, Fn>): void {
  for (const [method, fn] of Object.entries(fns)) {
    const full = `${servicesPkg}.${name}.${method}`;
    registerMethod(full, (...args: never[]) => {
      calls.push({ method: `${name}.${method}`, args });
      return fn(...args);
    });
  }
}

function rows() {
  return state.sandboxes.map((sb) => ({
    sandbox: { ...sb, ports: state.ports[sb.id] ?? sb.ports },
    cpu_percent: sb.state === "running" && state.cpu[sb.id] !== undefined ? state.cpu[sb.id] : undefined,
  }));
}

service("SandboxService", {
  List: () => {
    needDaemon();
    return rows();
  },
  Get: (id: string) => {
    needDaemon();
    return findSandbox(id);
  },
  Create: (req: api.SandboxCreate) => {
    needDaemon();
    if (!req.agent) {
      throw new MockError("invalid_argument", "the agent is not set");
    }
    const mode = (req.mode || "direct") as api.WorkspaceMode;
    if (mode !== "mountless" && !req.workspace) {
      throw new MockError("invalid_argument", "the workspace is not set", "Select a folder, or use the mode mountless.");
    }
    const base = req.workspace ? req.workspace.split(/[\\/]/).filter(Boolean).pop() : "scratch";
    const name = req.name || `${req.agent}-${base}`;
    if (state.sandboxes.some((s) => s.name === name)) {
      throw new MockError("conflict", `a sandbox with the name "${name}" exists`);
    }
    const sb: api.Sandbox = {
      id: nextID("sb"),
      name,
      agent: req.agent,
      backend: req.backend && req.backend !== "auto" ? req.backend : state.info.default_backend,
      created_at: now(),
      mode,
      mounts: [],
      resources: req.resources ?? { cpus: 4, memory_bytes: 8 << 30 },
      started_at: null,
      state: "creating" as api.SandboxState,
      template: { ref: req.template || `ghcr.io/itbm/sandpit-templates/${req.agent}:latest` },
      workspace: req.workspace ?? "",
    };
    state.sandboxes.push(sb);
    return runOp("sandbox.create", sb.id, () => {
      if (req.start === false) {
        setSandboxState(sb, "stopped");
      } else {
        sb.started_at = now();
        state.cpu[sb.id] = 1.5;
        sb.memory_usage_bytes = 300 << 20;
        setSandboxState(sb, "running");
      }
    });
  },
  Start: (id: string) => {
    needDaemon();
    const sb = findSandbox(id);
    setSandboxState(sb, "starting");
    return runOp("sandbox.start", sb.id, () => {
      sb.started_at = now();
      sb.error = undefined;
      state.cpu[sb.id] = 4.2;
      sb.memory_usage_bytes = 512 << 20;
      setSandboxState(sb, "running");
    });
  },
  Stop: (id: string) => {
    needDaemon();
    const sb = findSandbox(id);
    setSandboxState(sb, "stopping");
    return runOp("sandbox.stop", sb.id, () => {
      sb.started_at = null;
      sb.memory_usage_bytes = undefined;
      delete state.cpu[sb.id];
      setSandboxState(sb, "stopped");
    });
  },
  Remove: (id: string, force: boolean) => {
    needDaemon();
    const sb = findSandbox(id);
    if (sb.state === "running" && !force) {
      throw new MockError("conflict", `the sandbox "${sb.name}" is running`, "Stop it first, or remove it with force.");
    }
    setSandboxState(sb, "removing");
    return runOp("sandbox.remove", sb.id, () => {
      state.sandboxes = state.sandboxes.filter((s) => s !== sb);
      sendEvents([{ type: "sandbox.state", sandbox: sb.id, data: { name: sb.name, state: "removed" } }]);
    });
  },
  Wait: (opID: string) => {
    needDaemon();
    return waitOp(opID);
  },
  OpenFolder: (id: string) => {
    needDaemon();
    const sb = findSandbox(id);
    if (!sb.workspace && !sb.clone?.source) {
      throw new MockError("invalid_argument", `the sandbox "${sb.name}" has no host folder`);
    }
  },
  OpenInEditor: (id: string) => {
    needDaemon();
    const sb = findSandbox(id);
    if (!sb.workspace && !sb.clone?.source) {
      throw new MockError("invalid_argument", `the sandbox "${sb.name}" has no host folder`);
    }
  },
  Ports: (id: string) => {
    needDaemon();
    return state.ports[findSandbox(id).id] ?? [];
  },
  PublishPort: (id: string, p: api.Port) => {
    needDaemon();
    const sb = findSandbox(id);
    const port: api.Port = { ...p, host_port: p.host_port || p.guest_port, host_ip: p.host_ip || "127.0.0.1", state: "listening" as api.PortState, sandbox: sb.id };
    state.ports[sb.id] = [...(state.ports[sb.id] ?? []), port];
    return port;
  },
  UnpublishPort: (id: string, hostIP: string, hostPort: number) => {
    needDaemon();
    const sb = findSandbox(id);
    state.ports[sb.id] = (state.ports[sb.id] ?? []).filter((p) => !(p.host_port === hostPort && (!hostIP || p.host_ip === hostIP)));
  },
  Diff: (id: string) => {
    needDaemon();
    const sb = findSandbox(id);
    const d = state.diffs[sb.id];
    if (!d) {
      throw new MockError("invalid_argument", `the sandbox "${sb.name}" is not in review mode`);
    }
    return d;
  },
  Patch: (id: string) => {
    needDaemon();
    const sb = findSandbox(id);
    const p = state.patches[sb.id];
    if (p === undefined) {
      throw new MockError("invalid_argument", `the sandbox "${sb.name}" is not in review mode`);
    }
    return { text: p, truncated: false };
  },
  PatchSeen: (id: string, paths: string[] | null, expect: api.ReviewExpect[] | null) => {
    needDaemon();
    const sb = findSandbox(id);
    const p = state.patches[sb.id];
    const d = state.diffs[sb.id];
    if (p === undefined || !d) {
      throw new MockError("invalid_argument", `the sandbox "${sb.name}" is not in review mode`);
    }
    // As the daemon: each selected change must have an expect item with
    // the same digests, and each item must name a selected change.
    const sel = (path: string) => !paths || paths.length === 0 || paths.some((q) => path === q || path.startsWith(`${q}/`));
    const left = new Map((expect ?? []).map((e) => [e.path, e]));
    if (left.size > 0) {
      for (const c of (d.changes ?? []).filter((c) => sel(c.path))) {
        const e = left.get(c.path);
        if (!e || (e.old_digest ?? "") !== (c.old_digest ?? "") || (e.new_digest ?? "") !== (c.new_digest ?? "")) {
          throw new MockError("conflict", "the changes are not the changes of the diff that you saw", "Load the changes again.");
        }
        left.delete(c.path);
      }
      if (left.size > 0) {
        throw new MockError("conflict", "the changes are not the changes of the diff that you saw", "Load the changes again.");
      }
    }
    return { text: p, truncated: false };
  },
  Apply: (id: string, req: api.ReviewApply) => {
    needDaemon();
    const sb = findSandbox(id);
    const d = state.diffs[sb.id];
    if (!d) {
      throw new MockError("invalid_argument", `the sandbox "${sb.name}" is not in review mode`);
    }
    const chosen = (d.changes ?? []).filter((c) => !req.paths || req.paths.length === 0 || req.paths.includes(c.path));
    const items = chosen.map((c) => ({
      path: c.path,
      action: (req.discard ? "discard" : c.kind === "deleted" ? "delete" : "write") as api.ReviewApplyItemAction,
      status: (req.dry_run ? "planned" : "applied") as api.ReviewApplyItemStatus,
    }));
    if (!req.dry_run) {
      d.changes = (d.changes ?? []).filter((c) => !chosen.includes(c));
      d.totals = { ...d.totals, files: d.changes.length };
      if (sb.review) {
        sb.review.pending = d.changes.length;
      }
      sendEvents([{ type: "review", sandbox: sb.id, data: { action: req.discard ? "discard" : "apply", applied: items.length } }]);
    }
    return { items, dry_run: !!req.dry_run, applied: req.dry_run ? 0 : items.length, refused: 0, conflicts: 0 };
  },
});

service("TerminalService", {
  Open: (sandbox: string, kind: string, cols: number, rows: number) => {
    needDaemon();
    const sb = findSandbox(sandbox);
    if (kind !== "agent" && kind !== "shell") {
      throw new MockError("invalid_argument", "the kind must be agent or shell");
    }
    if (cols < 1 || rows < 1) {
      throw new MockError("invalid_argument", "the terminal size is not valid");
    }
    if (sb.state !== "running") {
      throw new MockError("conflict", `the sandbox "${sb.name}" is not running`, "Start the sandbox first.");
    }
    const id = nextID("exec");
    state.execs[id] = { sandbox: sb.id, kind };
    return { exec_id: id, sandbox, kind, stream: "sandpit.attach" };
  },
  Close: (execID: string) => {
    delete state.execs[execID];
  },
});

// The terminal stream: the first message is {"exec_id","cols","rows"};
// then each message is a frame of the daemon (pkg/client/attach.go): one
// type byte and the payload. The mock echoes stdin.
registerStream("sandpit.attach", (peer) => {
  const enc = new TextEncoder();
  const frame = (type: number, data: string | Uint8Array) => {
    const body = typeof data === "string" ? enc.encode(data) : data;
    const out = new Uint8Array(body.length + 1);
    out[0] = type;
    out.set(body, 1);
    peer.send(out);
  };
  let exec = "";
  let line = "";
  peer.onmessage = (data) => {
    if (!exec) {
      let hello: { exec_id?: unknown };
      try {
        hello = JSON.parse(new TextDecoder().decode(data));
      } catch {
        frame(9, "the first message is not valid");
        peer.close(1008);
        return;
      }
      if (typeof hello.exec_id !== "string" || !state.execs[hello.exec_id]) {
        frame(9, "the terminal session is not known");
        peer.close(1008);
        return;
      }
      exec = hello.exec_id;
      const sb = state.sandboxes.find((s) => s.id === state.execs[exec].sandbox);
      const greeting = state.scenario === "xss" ? `${sb?.name ?? ""}\r\n` : "";
      frame(1, `${greeting}hello from the sandbox\r\n$ `);
      return;
    }
    const type = data[0];
    const body = data.slice(1);
    if (type === 0) {
      const text = new TextDecoder().decode(body);
      for (const ch of text) {
        if (ch === "\r") {
          frame(1, "\r\n");
          if (line.trim() === "exit") {
            frame(4, JSON.stringify({ exit_code: 0 }));
            peer.close();
            return;
          }
          if (line.trim() !== "") {
            frame(1, `${line}\r\n`);
          }
          frame(1, "$ ");
          line = "";
        } else if (ch === "\u007f") {
          if (line.length > 0) {
            line = line.slice(0, -1);
            frame(1, "\b \b");
          }
        } else {
          line += ch;
          frame(1, ch);
        }
      }
    }
  };
});

service("NetworkService", {
  Policy: () => {
    needDaemon();
    return state.policy;
  },
  SetPreset: (preset: string) => {
    needDaemon();
    if (!["allow-all", "balanced", "deny-all"].includes(preset)) {
      throw new MockError("invalid_argument", `the preset "${preset}" is not known`);
    }
    state.policy.default = preset as api.Preset;
    return state.policy;
  },
  SetApprovals: (enabled: boolean, timeoutSeconds: number) => {
    needDaemon();
    state.policy.approvals = { enabled, timeout_seconds: timeoutSeconds };
    return state.policy;
  },
  Rules: (sandbox: string, includePreset: boolean) => {
    needDaemon();
    return state.rules.filter((r) => (includePreset || r.source !== "preset") && (!sandbox || !r.sandbox || r.sandbox === sandbox));
  },
  AddRule: (r: api.PolicyRuleCreate) => {
    needDaemon();
    if (!r.hosts || r.hosts.length === 0) {
      throw new MockError("invalid_argument", "a rule needs at least one host");
    }
    const rule: api.PolicyRule = { ...r, id: nextID("rule"), source: (r.source ?? "user") as unknown as api.PolicyRuleSource };
    state.rules.push(rule);
    return rule;
  },
  RemoveRule: (id: string) => {
    needDaemon();
    const r = state.rules.find((x) => x.id === id);
    if (!r) {
      throw new MockError("not_found", `rule "${id}" not found`);
    }
    if (r.locked) {
      throw new MockError("forbidden", `the rule "${id}" is locked`);
    }
    state.rules = state.rules.filter((x) => x !== r);
  },
  Check: (req: api.PolicyCheckRequest) => {
    needDaemon();
    let host = req.host ?? "";
    let port = req.port ?? 443;
    if (req.url) {
      try {
        const u = new URL(req.url);
        host = u.hostname;
        port = u.port ? Number(u.port) : u.protocol === "http:" ? 80 : 443;
      } catch {
        throw new MockError("invalid_argument", "the URL is not valid");
      }
    }
    const rule = state.rules.find((r) => (r.hosts ?? []).some((h) => h === host || (h.startsWith("*.") && host.endsWith(h.slice(1)))));
    return {
      decision: (rule ? rule.decision : state.policy.approvals.enabled ? "ask" : "deny") as api.PolicyCheckResultDecision,
      host,
      port,
      intercept: !!rule && rule.kind === "http",
      reason: rule ? `the rule ${rule.id} matches` : "no rule matches the host",
      rule: rule ?? null,
      rule_id: rule?.id ?? "builtin:default",
    };
  },
  Log: (p: api.GetPolicyLogParams) => {
    needDaemon();
    return state.records.filter((r) => (!p.sandbox || r.sandbox === p.sandbox) && (!p.decision || r.decision === (p.decision as string))).slice(0, p.limit ?? 200);
  },
  RuleForRecord: (r: { sandbox: string; host: string; ip: string; port: number; decision: string; scope: string }) => {
    needDaemon();
    if (r.decision !== "allow" && r.decision !== "deny") {
      throw new MockError("invalid_argument", "the decision must be allow or deny");
    }
    const host = r.host || `${r.ip}:${r.port}`;
    const rule: api.PolicyRule = {
      id: nextID("rule"),
      kind: "network" as api.RuleKind,
      decision: r.decision as api.RuleDecision,
      hosts: [host],
      sandbox: r.scope === "sandbox" ? r.sandbox : undefined,
      source: "user" as api.PolicyRuleSource,
    };
    state.rules.push(rule);
    return rule;
  },
});

/**
 * approvalQueue returns the approval queue as ApprovalService.Queue does:
 * the approvals that wait and the other items, oldest first. A browser
 * request keeps its full URL, because the user must see it.
 */
function approvalQueue(): ApprovalQueue {
  const items: ApprovalItem[] = state.approvals
    .filter((a) => a.state === "pending")
    .map((a) => ({
      id: a.id,
      kind: a.kind || "network",
      sandbox: a.sandbox,
      time: a.created_at,
      window: true,
      approval: { ...a, browser: a.browser ? { ...a.browser } : a.browser },
    }));
  items.push(...state.queue.items);
  items.sort((x, y) => Date.parse(x.time) - Date.parse(y.time));
  return { items, tray: state.queue.tray, notifications: state.queue.notifications, shown: state.queue.shown };
}

/** queueChanged sends the queue to the page, as the Go side does. */
function queueChanged(): void {
  emit("sandpit:approvals", approvalQueue());
}

function queueItem(id: string, kind: string): ApprovalItem {
  const it = state.queue.items.find((i) => i.id === id && (kind === "" || i.kind === kind));
  if (!it) {
    throw new MockError("not_found", "no alert or login page with this ID waits");
  }
  return it;
}

service("ApprovalService", {
  List: () => {
    needDaemon();
    return state.approvals.filter((a) => a.state === "pending");
  },
  Answer: (id: string, decision: string, scope: string) => {
    needDaemon();
    const ap = state.approvals.find((a) => a.id === id);
    if (!ap || ap.state !== "pending") {
      throw new MockError("not_found", `approval "${id}" not found`);
    }
    if (decision === "deny" && scope !== "once" && scope !== "") {
      throw new MockError("invalid_argument", "a deny is only for once");
    }
    if (decision === "allow" && scope === "always" && (ap.kind === "ssh-sign" || ap.kind === "browser")) {
      throw new MockError("invalid_argument", "this request can be allowed only once or for this sandbox");
    }
    ap.state = (decision === "allow" ? "allowed" : "denied") as api.ApprovalState;
    sendEvents([{ type: "approval.resolved", sandbox: ap.sandbox, data: { id: ap.id, decision, scope } }]);
    queueChanged();
    return ap;
  },
  Queue: () => approvalQueue(),
  Dismiss: (id: string) => {
    const it = queueItem(id, "");
    state.queue.items = state.queue.items.filter((i) => i !== it);
    queueChanged();
  },
  OpenLogin: (id: string) => {
    const it = queueItem(id, "login");
    state.queue.items = state.queue.items.filter((i) => i !== it);
    queueChanged();
  },
  AnswerKit: (id: string, decision: string, scope: string, reject: string[] | null) => {
    needDaemon();
    const ap = state.approvals.find((a) => a.id === id);
    if (!ap || ap.state !== "pending") {
      throw new MockError("not_found", `approval "${id}" not found`);
    }
    if (ap.kind !== "kit") {
      throw new MockError("invalid_argument", "this approval is not a kit approval");
    }
    if (scope !== "" && scope !== "once" && scope !== "always") {
      throw new MockError("invalid_argument", "a kit approval takes the scope once or always");
    }
    const rejects = reject ?? [];
    if (decision === "deny" && (scope === "always" || rejects.length > 0)) {
      throw new MockError("invalid_argument", "a deny is only for once, with no reject list");
    }
    const optional = new Set((ap.kit?.optional ?? []).map((c) => c.type));
    for (const t of rejects) {
      if (!optional.has(t)) {
        throw new MockError("invalid_argument", "only an optional capability type can be turned off");
      }
    }
    ap.state = (decision === "allow" ? "allowed" : "denied") as api.ApprovalState;
    sendEvents([{ type: "approval.resolved", sandbox: ap.sandbox, data: { id: ap.id, decision, scope } }]);
    queueChanged();
    return ap;
  },
});

/** addKitApproval adds the kit approval of data.ts and sends its event. It returns its ID. */
export function addKitApproval(opts: { id?: string; xss?: boolean } = {}): string {
  const ap = kitApproval(Date.now(), { id: opts.id, xss: opts.xss ?? state.scenario === "xss" });
  state.approvals = state.approvals.filter((a) => a.id !== ap.id);
  state.approvals.push(ap);
  sendEvents([{ type: "approval.requested", sandbox: ap.sandbox, data: { id: ap.id } }]);
  queueChanged();
  return ap.id;
}

function secretKey(scope: string, name: string) {
  return (s: api.Secret) => s.scope === scope && s.name === name;
}

service("SecretService", {
  Services: () => {
    needDaemon();
    return state.services;
  },
  List: () => {
    needDaemon();
    return state.secrets;
  },
  Set: (scope: string, name: string, value: string) => {
    needDaemon();
    if (!value) {
      throw new MockError("invalid_argument", "the value is empty");
    }
    const svc = state.services.find((s) => s.name === name);
    const custom = state.secrets.find((s) => s.kind === "custom" && secretKey(scope, name)(s));
    if (!svc && custom) {
      // As in the daemon: a custom secret keeps its definition, and only
      // the value changes.
      custom.updated_at = now();
      return custom;
    }
    if (!svc) {
      throw new MockError("not_found", `service "${name}" not found`);
    }
    state.secrets = state.secrets.filter((s) => !secretKey(scope, name)(s));
    const sec: api.Secret = { scope, name, kind: "service" as api.SecretKind, env: svc.env, hosts: svc.hosts, store: "keychain", updated_at: now() };
    state.secrets.push(sec);
    return sec;
  },
  SetCustom: (scope: string, name: string, value: string, spec: api.CustomSecretSpec) => {
    needDaemon();
    if (!value) {
      throw new MockError("invalid_argument", "the value is empty");
    }
    state.secrets = state.secrets.filter((s) => !secretKey(scope, name)(s));
    const sec: api.Secret = { scope, name, kind: "custom" as api.SecretKind, env: spec.env, hosts: [spec.host], store: "keychain", updated_at: now() };
    state.secrets.push(sec);
    return sec;
  },
  Remove: (scope: string, name: string) => {
    needDaemon();
    if (!state.secrets.some(secretKey(scope, name))) {
      throw new MockError("not_found", `secret "${scope}/${name}" not found`);
    }
    state.secrets = state.secrets.filter((s) => !secretKey(scope, name)(s));
  },
  Login: (scope: string, svcName: string, method: string) => {
    needDaemon();
    const svc = state.services.find((s) => s.name === svcName);
    if (!svc || !(svc.login_methods ?? []).includes(method as api.SecretLoginMethod)) {
      throw new MockError("invalid_argument", `the service "${svcName}" has no login of the method "${method}"`);
    }
    const login: api.SecretLogin = { method: method as api.SecretLoginMethod, scope, service: svcName };
    if (method === "browser" || method === "manual") {
      login.authorize_url = `https://auth.example.com/oauth/authorize?client_id=sandpit&state=mock`;
    }
    if (method === "device") {
      login.user_code = "WDJB-MJHT";
      login.verification_uri = "https://auth.example.com/device";
    }
    const op: api.Operation = {
      id: nextID("op"),
      kind: "secret.login" as api.OperationKind,
      state: "running" as api.OperationState,
      target: `${scope}/${svcName}`,
      created_at: now(),
      finished_at: null,
      login,
    };
    state.operations.push(op);
    if (method !== "manual") {
      later(Math.max(state.opDelay, 1500), () => {
        if (op.finished_at) {
          return;
        }
        op.state = "succeeded" as api.OperationState;
        op.finished_at = now();
        login.account_email = "dev@example.com";
      });
    }
    return op;
  },
  SubmitLoginCode: (opID: string, code: string) => {
    needDaemon();
    const op = state.operations.find((o) => o.id === opID);
    if (!op || op.kind !== "secret.login" || op.finished_at || op.login?.method !== "manual") {
      throw new MockError("conflict", "the operation does not wait for a code");
    }
    if (!code) {
      throw new MockError("invalid_argument", "the code is empty");
    }
    op.state = "succeeded" as api.OperationState;
    op.finished_at = now();
    return op;
  },
  CancelLogin: (opID: string) => {
    needDaemon();
    const op = state.operations.find((o) => o.id === opID);
    if (!op || op.finished_at) {
      throw new MockError("conflict", "the operation has ended");
    }
    op.state = "failed" as api.OperationState;
    op.error = { code: "conflict", message: "the operation was cancelled" };
    op.finished_at = now();
    return op;
  },
});

service("TemplateService", {
  List: () => {
    needDaemon();
    return state.templates;
  },
  Pull: (ref: string) => {
    needDaemon();
    if (!ref) {
      throw new MockError("invalid_argument", "the reference is empty");
    }
    const op = runOp("template.pull", ref, () => {
      state.templates.push({ id: nextID("tpl"), ref, digest: "sha256:" + "0".repeat(12), in_use: false, pulled_at: now(), size_bytes: 512 << 20 });
    });
    // A pull sends its progress in operation events, as the daemon does.
    later(Math.floor(state.opDelay / 2), () => {
      if (!op.finished_at) {
        op.progress = "downloading layer 2 of 3";
        sendEvents([{ type: "operation", data: { id: op.id, kind: op.kind, state: op.state, target: ref, progress: op.progress } }]);
      }
    });
    return op;
  },
  Remove: (id: string) => {
    needDaemon();
    const t = state.templates.find((x) => x.id === id || x.ref === id);
    if (!t) {
      throw new MockError("not_found", `template "${id}" not found`);
    }
    if (t.in_use) {
      throw new MockError("conflict", `the template "${t.ref}" is in use`);
    }
    state.templates = state.templates.filter((x) => x !== t);
  },
  Save: (req: api.TemplateSave) => {
    needDaemon();
    const sb = findSandbox(req.sandbox);
    const op = runOp("template.save", req.ref, () => {
      // As in the daemon: the operation has the sandbox, whose warnings
      // tell what the template does not have.
      op.sandbox = { ...sb, warnings: [...(sb.warnings ?? [])] };
      state.templates.push({
        id: nextID("tpl"),
        ref: req.ref,
        digest: "sha256:" + "1".repeat(12),
        agent: sb.agent,
        in_use: false,
        pulled_at: now(),
        size_bytes: 900 << 20,
        labels: { "org.opencontainers.image.base.name": sb.template.ref },
      });
    });
    return op;
  },
  CancelSave: (opID: string) => {
    needDaemon();
    const op = state.operations.find((o) => o.id === opID);
    if (!op) {
      throw new MockError("not_found", `operation "${opID}" not found`);
    }
    if (op.kind !== "template.save") {
      throw new MockError("conflict", `the operation "${opID}" is not a template save`);
    }
    if (op.finished_at) {
      throw new MockError("conflict", "the operation has ended");
    }
    op.state = "failed" as api.OperationState;
    op.error = { code: "conflict", message: "the operation was cancelled" };
    op.finished_at = now();
    sendEvents([{ type: "operation", data: { id: op.id, kind: op.kind, state: op.state } }]);
    return op;
  },
  Build: (req: { context: string; dockerfile: string; tag: string; build_args: string[] | null; official: string }) => {
    if (!req.tag && !req.official) {
      throw new MockError("invalid_argument", "the tag is not set");
    }
    const id = nextID("build");
    const b = { info: { id, request: req, started_at: now(), done: false, exit_code: 0, cancelled: false }, lines: [] as string[] };
    state.builds.push(b);
    const steps = ["Step 1/3: FROM ghcr.io/itbm/sandpit-templates/base:latest", "Step 2/3: RUN apt-get install -y ripgrep", "Step 3/3: COPY . /opt/tools", `Built ${req.tag || req.official}`];
    steps.forEach((line, i) => {
      later(200 * (i + 1), () => {
        if (b.info.done) {
          return;
        }
        b.lines.push(line);
        const last = i === steps.length - 1;
        if (last) {
          b.info.done = true;
        }
        emit("sandpit:build", { id, lines: [line], first: b.lines.length - 1, done: last, exit_code: 0 });
      });
    });
    return id;
  },
  CancelBuild: (id: string) => {
    const b = state.builds.find((x) => x.info.id === id);
    if (!b) {
      throw new MockError("not_found", `build "${id}" not found`);
    }
    if (!b.info.done) {
      b.info.done = true;
      b.info.cancelled = true;
      b.info.exit_code = 130;
      b.info.error = "the build was cancelled";
      emit("sandpit:build", { id, first: b.lines.length, done: true, exit_code: 130, error: b.info.error });
    }
  },
  Builds: () => state.builds.map((b) => b.info),
  BuildLog: (id: string) => {
    const b = state.builds.find((x) => x.info.id === id);
    if (!b) {
      throw new MockError("not_found", `build "${id}" not found`);
    }
    return { info: b.info, lines: b.lines, dropped: 0 };
  },
});

/** kitKey returns the key of a composition: its references, sorted and joined with "+". */
function kitKey(kits: readonly api.KitRefArgs[]): string {
  return kits
    .map((k) => k.ref)
    .sort()
    .join("+");
}

function kitShort(t: string): string {
  return t.replace(/^com\.docker\.sandbox\//, "");
}

/** composeKits returns the capabilities of a composition, less the rejected types, as the daemon does. */
function composeKits(kits: readonly api.KitRefArgs[] | null, reject: readonly string[]): { kits: api.Kit[]; caps: api.KitCapability[] } {
  if (!kits || kits.length === 0) {
    throw new MockError("invalid_argument", "select at least one kit");
  }
  const found: api.Kit[] = [];
  const caps: api.KitCapability[] = [];
  for (const k of kits) {
    const kit = state.kits.find((x) => x.ref === k.ref || x.id === k.ref);
    if (!kit) {
      throw new MockError("not_found", `kit "${k.ref}" not found`, "Pull the kit first.");
    }
    found.push(kit);
    caps.push(...(state.kitCaps[kit.ref] ?? []));
  }
  for (const t of reject) {
    if (!caps.some((c) => c.type === t && c.optional)) {
      throw new MockError("invalid_argument", "only an optional capability type can be turned off");
    }
  }
  return { kits: found, caps: caps.filter((c) => !reject.includes(c.type)) };
}

function surfaceOf(caps: readonly api.KitCapability[]): string[] {
  return caps.map((c) => `${kitShort(c.type)}: ${c.name ?? ""}`).sort();
}

function wideningsOf(caps: readonly api.KitCapability[]): api.KitWidening[] {
  return caps.map((c) => ({
    kind: kitShort(c.type).replace(/@\d+$/, ""),
    type: kitShort(c.type),
    detail: c.name ?? "",
    warning: kitShort(c.type) === "dockerd@1" ? "The Docker engine runs as root in the sandbox." : undefined,
  }));
}

service("KitService", {
  List: () => {
    needDaemon();
    return state.kits;
  },
  Pull: (ref: string) => {
    needDaemon();
    if (!ref) {
      throw new MockError("invalid_argument", "the kit reference is not set");
    }
    return runOp("kit.pull", ref, () => {
      if (!state.kits.some((k) => k.ref === ref)) {
        state.kits.push({
          id: nextID("kit"),
          ref,
          digest: "sha256:" + "2".repeat(12),
          kind: "mixin" as api.KitKind,
          capabilities: [],
          in_use: false,
          pulled_at: now(),
          size_bytes: 12 << 20,
        });
      }
    });
  },
  Inspect: (req: api.KitInspectRequest): KitInspection => {
    needDaemon();
    const reject = req.reject_capabilities ?? [];
    const { kits, caps } = composeKits(req.kits, reject);
    const all = composeKits(req.kits, []).caps;
    // A stored grant covers all types but the types that it turned off.
    const g = state.kitGrants.find((x) => x.key === kitKey(req.kits ?? []));
    const wide = g ? caps.filter((c) => (g.rejected ?? []).includes(c.type)) : caps;
    return {
      kits,
      capabilities: all,
      widenings: wideningsOf(wide),
      unsupported: [],
      warnings: [],
      surface: surfaceOf(caps),
      more: 0,
    };
  },
  Remove: (id: string) => {
    needDaemon();
    const k = state.kits.find((x) => x.id === id || x.ref === id);
    if (!k) {
      throw new MockError("not_found", `kit "${id}" not found`);
    }
    if (k.in_use) {
      throw new MockError("conflict", `the kit "${k.ref}" is in use`);
    }
    state.kits = state.kits.filter((x) => x !== k);
  },
  Build: (req: KitBuildRequest) => {
    if (!req.folder) {
      throw new MockError("invalid_argument", "select a kit folder");
    }
    const id = nextID("kit-build");
    const names = (req.build_args ?? []).map((a) => a.slice(0, a.indexOf("=")));
    const b = {
      info: { id, request: { context: req.folder, dockerfile: "", tag: req.tag, build_args: names, official: "" }, started_at: now(), done: false, exit_code: 0, cancelled: false },
      lines: [] as string[],
    };
    state.kitBuilds.push(b);
    const tag = req.tag || "kit-" + "3".repeat(8);
    const steps = ["Reading the kit descriptor", "Building the kit image", "Checking the kit layout", `Built ${tag}`];
    steps.forEach((line, i) => {
      later(200 * (i + 1), () => {
        if (b.info.done) {
          return;
        }
        b.lines.push(line);
        const last = i === steps.length - 1;
        if (last) {
          b.info.done = true;
          state.kits.push({
            id: nextID("kit"),
            ref: tag,
            digest: "sha256:" + "3".repeat(12),
            kind: "mixin" as api.KitKind,
            capabilities: [],
            in_use: false,
            pulled_at: now(),
            size_bytes: 8 << 20,
          });
        }
        emit("sandpit:kit-build", { id, lines: [line], first: b.lines.length - 1, done: last, exit_code: 0 });
      });
    });
    return id;
  },
  CancelBuild: (id: string) => {
    const b = state.kitBuilds.find((x) => x.info.id === id);
    if (!b) {
      throw new MockError("not_found", `build "${id}" not found`);
    }
    if (!b.info.done) {
      b.info.done = true;
      b.info.cancelled = true;
      b.info.exit_code = 130;
      b.info.error = "the build was cancelled";
      emit("sandpit:kit-build", { id, first: b.lines.length, done: true, exit_code: 130, error: b.info.error });
    }
  },
  Builds: () => state.kitBuilds.map((b) => b.info),
  BuildLog: (id: string) => {
    const b = state.kitBuilds.find((x) => x.info.id === id);
    if (!b) {
      throw new MockError("not_found", `build "${id}" not found`);
    }
    return { info: b.info, lines: b.lines, dropped: 0 };
  },
  Grants: () => {
    needDaemon();
    return state.kitGrants.map(({ key: _key, ...g }) => g);
  },
  Grant: (req: api.KitGrantRequest) => {
    needDaemon();
    if (!req.accept) {
      throw new MockError("invalid_argument", "the grant must list the capability types that you accept");
    }
    const reject = req.reject_capabilities ?? [];
    const { caps } = composeKits(req.kits, reject);
    if (caps.some((c) => !(req.accept ?? []).includes(c.type))) {
      throw new MockError("conflict", "the kits need a capability type that you did not accept", "Inspect the kits again.");
    }
    const key = kitKey(req.kits ?? []);
    state.kitGrants = state.kitGrants.filter((g) => g.key !== key);
    const g = {
      id: nextID("grant"),
      key,
      identity: (req.kits ?? []).map((k) => k.ref).join(" + "),
      approved_at: now(),
      rejected: [...reject],
      surface: surfaceOf(caps),
    };
    state.kitGrants.push(g);
    const { key: _key, ...out } = g;
    return out;
  },
  Revoke: (id: string) => {
    needDaemon();
    if (!state.kitGrants.some((g) => g.id === id)) {
      throw new MockError("not_found", `grant "${id}" not found`);
    }
    state.kitGrants = state.kitGrants.filter((g) => g.id !== id);
  },
  Volumes: (sandbox: string) => {
    needDaemon();
    return state.volumes.filter((v) => sandbox === "" || v.sandbox === sandbox);
  },
  RemoveVolume: (name: string, sandbox: string) => {
    needDaemon();
    const v = state.volumes.find((x) => x.name === name && (sandbox === "" || x.sandbox === sandbox));
    if (!v) {
      throw new MockError("not_found", `volume "${name}" not found`);
    }
    if (v.in_use) {
      throw new MockError("conflict", `the volume "${name}" is in use`);
    }
    state.volumes = state.volumes.filter((x) => x !== v);
  },
  HostMounts: (ref: string) => {
    needDaemon();
    return state.hostMounts.filter((m) => ref === "" || m.identity.includes(ref));
  },
  RemoveHostMount: (id: string) => {
    needDaemon();
    const m = state.hostMounts.find((x) => x.id === id);
    if (!m) {
      throw new MockError("not_found", `host folder "${id}" not found`);
    }
    if (m.in_use) {
      throw new MockError("conflict", "the host folder is in use");
    }
    state.hostMounts = state.hostMounts.filter((x) => x !== m);
  },
  SandboxKit: (id: string) => {
    needDaemon();
    const sb = findSandbox(id);
    const k = state.sandboxKits[sb.id];
    if (!k) {
      throw new MockError("not_found", `sandbox "${id}" has no kits`);
    }
    return k;
  },
});

service("SystemService", {
  Info: () => {
    needDaemon();
    state.info.sandboxes_total = state.sandboxes.length;
    state.info.sandboxes_running = state.sandboxes.filter((s) => s.state === "running").length;
    return state.info;
  },
  DiskUsage: () => {
    needDaemon();
    const sandboxes = state.sandboxes.map((s, i) => ({ id: s.id, name: s.name, bytes: (i + 1) * 700 * 1024 * 1024 }));
    const templates = state.templates.reduce((n, t) => n + t.size_bytes, 0);
    const total = templates + sandboxes.reduce((n, s) => n + s.bytes, 0);
    return { sandboxes, templates_bytes: templates, mirror_bytes: 0, total_bytes: total };
  },
  DaemonSettings: () => {
    needDaemon();
    return state.settings;
  },
  UpdateDaemonSettings: (u: api.DaemonSettingsUpdate) => {
    needDaemon();
    if (u.backend !== undefined && u.backend !== null) {
      if (!["auto", "gvisor", "libkrun", "vz", "openvmm", "microvm"].includes(u.backend)) {
        throw new MockError("invalid_argument", `the backend "${u.backend}" is not known`);
      }
      state.settings.backend = u.backend;
    }
    if (u.resources) {
      state.settings.resources = { ...state.settings.resources, ...u.resources };
    }
    return state.settings;
  },
  State: () => daemonState(),
  ServiceStatus: () => serviceStatus(),
  InstallService: () => {
    state.service.installed = true;
    state.service.enabled = true;
    return serviceStatus();
  },
  UninstallService: () => {
    state.service.installed = false;
    state.service.enabled = false;
    return serviceStatus();
  },
  StartDaemon: () => {
    state.daemonUp = true;
    const st = daemonState();
    emit("sandpit:daemon", st);
    return st;
  },
  StopDaemon: () => {
    state.daemonUp = false;
    const st = daemonState();
    emit("sandpit:daemon", st);
    return st;
  },
  RestartDaemon: () => {
    state.daemonUp = true;
    const st = daemonState();
    emit("sandpit:daemon", st);
    return st;
  },
  Logs: (tail: number) => {
    const lines = state.logLines.slice(-Math.max(1, Math.min(tail || 200, 1000)));
    return { path: state.info.paths?.daemon_log ?? "", lines, offset: state.logLines.length * 100 };
  },
  LogsAfter: (offset: number) => {
    const from = Math.floor(offset / 100);
    return { path: state.info.paths?.daemon_log ?? "", lines: state.logLines.slice(from), offset: state.logLines.length * 100 };
  },
  Doctor: () => state.doctor,
});

service("PrefsService", {
  Get: () => ({ prefs: state.prefs, path: state.prefsPath }),
  Set: (p: MockState["prefs"]) => {
    if (!["stable", "beta", "off"].includes(p.update_channel)) {
      throw new MockError("invalid_argument", "the update channel must be stable, beta or off");
    }
    if (p.editor && !["code", "cursor", "zed", "subl", "idea", "goland"].includes(p.editor) && !p.editor.startsWith("/")) {
      throw new MockError("invalid_argument", "the editor is not in the list");
    }
    state.prefs = { ...p };
    return { prefs: state.prefs, path: state.prefsPath };
  },
  Editors: () => [
    { name: "code", available: true },
    { name: "cursor", available: false },
    { name: "zed", available: true },
    { name: "subl", available: false },
    { name: "idea", available: false },
    { name: "goland", available: false },
  ],
});

service("AppService", {
  Version: () => ({ version: "0.3.0", commit: "a2d2618", os: "linux", arch: "amd64" }),
  ShowMain: (route: string) => {
    if (!/^[A-Za-z0-9/_-]*$/.test(route)) {
      throw new MockError("invalid_argument", "the route is not valid");
    }
    window.location.hash = "#/" + route.replace(/^\/+/, "");
  },
  PickFolder: () => "/home/dev/src/new-project",
  PickFile: () => "/home/dev/src/new-project/Dockerfile",
  OpenURL: (raw: string) => {
    let u: URL;
    try {
      u = new URL(raw);
    } catch {
      throw new MockError("invalid_argument", "the URL must be an https URL");
    }
    if (u.protocol !== "https:") {
      throw new MockError("invalid_argument", "the URL must be an https URL");
    }
    return true;
  },
});

// UpdateService: the updater of the app. The mock follows the rules of
// package update. Install shows no dialog: the mock takes the answer
// Install. Then the state goes through downloading, verifying and
// installing to ready, one step for each opDelay.
function updateStatus() {
  const u = state.update;
  if (!u.enabled) {
    return { ...u, state: "off", channel: state.prefs.update_channel, can_install: false };
  }
  // An install that the user started goes on when the channel is off.
  if (state.prefs.update_channel === "off" && !["downloading", "verifying", "installing", "ready"].includes(u.state)) {
    return {
      ...u,
      state: "off",
      channel: "off",
      message: "The update channel is off, so the app does not look for updates. To look for updates, select the stable or the beta channel.",
    };
  }
  return { ...u, channel: state.prefs.update_channel };
}

function updateRules(): void {
  if (!state.update.enabled) {
    throw new MockError("not_implemented", "this build has no release key, so updates are off", "Install new versions in the same way that you installed this one.");
  }
  if (state.prefs.update_channel === "off") {
    throw new MockError("conflict", "updates are off", "Select the stable or the beta update channel in Settings, App.");
  }
  if (["checking", "downloading", "verifying", "installing"].includes(state.update.state)) {
    throw new MockError("conflict", "a check or a download of an update runs");
  }
  if (state.update.state === "ready") {
    throw new MockError("conflict", "an update is ready; restart the app to use it");
  }
}

function installStep(steps: Array<() => void>): void {
  const next = steps.shift();
  if (!next) {
    return;
  }
  later(state.opDelay, () => {
    next();
    installStep(steps);
  });
}

service("UpdateService", {
  State: () => updateStatus(),
  Check: () => {
    updateRules();
    const u = state.update;
    u.checked_at = now();
    u.message = undefined;
    u.state = u.release ? "available" : "up-to-date";
    return updateStatus();
  },
  Install: () => {
    updateRules();
    const u = state.update;
    if (!u.can_install) {
      throw new MockError(
        "forbidden",
        "the app cannot replace its own files; install the new version in the same way as this one",
        "Download the new version from https://github.com/itbm/sandpit/releases",
      );
    }
    if (!u.release || (u.state !== "available" && u.state !== "error")) {
      throw new MockError("conflict", "no update is available; check for updates first");
    }
    const total = u.release.size;
    u.message = undefined;
    u.state = "downloading";
    u.progress = { written: 0, total };
    installStep([
      () => (u.progress = { written: Math.floor(total / 2), total }),
      () => (u.progress = { written: total, total }),
      () => (u.state = "verifying"),
      () => (u.state = "installing"),
      () => {
        u.state = "ready";
        u.progress = undefined;
      },
    ]);
    return updateStatus();
  },
  Restart: () => {
    if (state.update.state !== "ready") {
      throw new MockError("conflict", "no update is ready; install the update first");
    }
  },
});

function scenarioFromURL(): Scenario {
  if (typeof window === "undefined") {
    return "demo";
  }
  const s = new URLSearchParams(window.location.search).get("mock") ?? "demo";
  return (scenarios as readonly string[]).includes(s) ? (s as Scenario) : "demo";
}

/** MockControl is window.__sandpitMock in a mock build. */
export interface MockControl {
  emit: typeof emit;
  sendEvents: typeof sendEvents;
  state: typeof mockState;
  calls: typeof mockCalls;
  reset: typeof resetMock;
  /** addKitApproval adds a kit approval that waits (data.ts kitApproval). */
  addKitApproval: typeof addKitApproval;
}

declare global {
  interface Window {
    __sandpitMock?: MockControl;
    __xss?: number;
  }
}

/**
 * installMock sets the scenario of the URL and window.__sandpitMock. The
 * mock build calls it before the app starts.
 */
export function installMock(): void {
  resetMock(scenarioFromURL(), { latency: 30 });
  window.__sandpitMock = { emit, sendEvents, state: mockState, calls: mockCalls, reset: resetMock, addKitApproval };
}
