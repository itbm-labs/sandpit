// The mock services of the app. Each bound method of every service has a
// mock here, with the demo data of data.ts. "vite --mode mock", Vitest and
// Playwright use it with the mock runtime of runtime.ts. A later screen
// only needs new files: the mock already covers every service, and
// index.test.ts fails when a bound method has no mock.
//
// In a mock build, window.__sandpitMock lets tests send events, read the
// calls and change the state. Select a scenario with "?mock=<name>" in the
// URL: demo (the default), xss, empty, down or org.

import { defaultName } from "../lib/names.ts";
import type { api, ApprovalItem, ApprovalQueue, Job, KitBuildRequest, KitInspection, McpRemoteRequest, McpServer, McpStatus, SinkHeader } from "../lib/services.ts";
import { demoCheckpointDiff } from "./checkpoints.ts";
import { agentRef, baseImage, kitApproval, mcpServer, type MockState, officialNames, type Scenario, scenarios, stateFor } from "./data.ts";
import { historyService } from "./history.ts";
import { hasTemplate, jobService } from "./jobs.ts";
import { logsOf } from "./logs.ts";
import { probeText } from "./probes.ts";
import { filesOf, isFolder, totalsOf } from "./review.ts";
import { FakeRFBServer } from "./rfb.ts";
import { MockError, emit, registerMethod, registerStream, setLatency } from "./runtime.ts";
import { changeSettingKeys } from "./settingkeys.ts";
import { pullRequests, taskService } from "./tasks.ts";
import { usageService } from "./usage.ts";

/** Full name of the services package, for the method IDs. */
export const servicesPkg = "github.com/itbm-labs/sandpit/desktop/internal/services";

/** RecordedCall is a call of a mocked method. */
export interface RecordedCall {
  method: string;
  args: unknown[];
}

let state: MockState = stateFor("demo", Date.now());
let calls: RecordedCall[] = [];
/** sshEditors are the editors that open a sandbox over SSH. */
const sshEditors = ["code", "cursor", "code-insiders", "codium", "windsurf"];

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
  // The numbers of the IDs go on after a reset. A late call of an earlier
  // test, such as the Close of its display, then cannot hit the new object
  // of the next test.
  const { nextID: last } = state;
  state = stateFor(scenario, Date.now());
  state.nextID = Math.max(state.nextID, last);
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

function checkpointsOf(sb: api.Sandbox): api.Checkpoint[] {
  return (state.checkpoints[sb.id] ??= []);
}

/** findCheckpoint finds a checkpoint by its ID, its name or "latest". */
function findCheckpoint(sb: api.Sandbox, key: string): api.Checkpoint {
  const list = checkpointsOf(sb);
  const cp = key === "latest" ? list.at(-1) : list.find((c) => c.id === key || c.name === key);
  if (!cp) {
    throw new MockError("not_found", `sandbox "${sb.name}" has no checkpoint "${key}"`);
  }
  return cp;
}

function addCheckpoint(sb: api.Sandbox, reason: string, name?: string | null, parts?: api.CheckpointPart[] | null): api.Checkpoint {
  const has = (part: string) => !parts?.length || parts.some((p) => String(p) === part);
  const cp: api.Checkpoint = {
    id: nextID("cp"),
    created_at: now(),
    disk: has("disk") ? { bytes: 64 << 20 } : undefined,
    reason: reason as api.CheckpointReason,
    sandbox: sb.name,
    sandbox_id: sb.id,
  };
  if (name) {
    cp.name = name;
  }
  if (sb.workspace && sb.mode !== "clone" && has("workspace")) {
    cp.workspace = { path: sb.workspace, files: 12, bytes: 48 << 10 };
  }
  sb.checkpoints = checkpointsOf(sb).push(cp);
  return cp;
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
    ? { connected: true, version: state.info.version, pid: state.info.pid ?? 0, socket: state.socket, start: state.daemonStart }
    : { connected: false, socket: state.socket, error: unavailable().message, start: state.daemonStart };
}

function setDaemonStart(st: MockState["daemonStart"]): void {
  state.daemonStart = st;
  emit("sandpit:daemon-start", st);
}

/** expandHome returns the absolute path of a path that can start with "~". */
function expandHome(path: string): string {
  const p = path.replace(/^~(?=\/|$)/, "/home/dev");
  if (!p.startsWith("/")) {
    throw new MockError("invalid_argument", `the path "${path}" is not an absolute path`, "Start the path with / or ~/.");
  }
  return p.replace(/(.)\/+$/, "$1");
}

/** addNetworkRule adds the rule for the network access of a new sandbox, as JobService does. */
function addNetworkRule(sb: api.Sandbox, network: string): void {
  state.rules.push({
    id: nextID("rule"),
    kind: "network" as api.RuleKind,
    decision: (network === "allow-all" ? "allow" : "deny") as api.RuleDecision,
    hosts: ["**"],
    sandbox: sb.name,
    source: "user" as api.PolicyRuleSource,
  });
}

/** newSandbox checks a create request and returns the new sandbox. */
function newSandbox(req: api.SandboxCreate): api.Sandbox {
  if (!req.agent) {
    throw new MockError("invalid_argument", "the agent is not set");
  }
  const mode = (req.mode || "direct") as api.WorkspaceMode;
  if (mode !== "mountless" && !req.workspace) {
    throw new MockError("invalid_argument", "the workspace is not set", "Select a folder, or use the mode mountless.");
  }
  const name = req.name || defaultName(req.agent, req.workspace ?? "");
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
    mounts: req.mounts ?? [],
    shadows: req.shadows ?? undefined,
    resources: { ...state.settings.resources, ...req.resources },
    started_at: null,
    state: "creating" as api.SandboxState,
    template: { ref: req.template || agentRef(req.agent) },
    workspace: req.workspace ?? "",
  };
  if (req.ssh_agent) {
    sb.ssh_agent = req.ssh_agent;
  }
  if (req.display) {
    const { width, height } = req.display;
    if (!Number.isInteger(width) || !Number.isInteger(height) || width < 640 || height < 480 || width > 3840 || height > 2160) {
      throw new MockError("invalid_argument", `the display size ${width}x${height} is not valid`, "Use a size from 640x480 to 3840x2160.");
    }
    sb.display = { width, height };
  }
  return sb;
}

/** startSandbox sets the values of a new sandbox that runs. */
function startSandbox(sb: api.Sandbox): void {
  sb.started_at = now();
  state.cpu[sb.id] = 1.5;
  sb.memory_usage_bytes = 300 << 20;
  setSandboxState(sb, "running");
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

/** removeSandbox starts the operation that removes a sandbox. */
function removeSandbox(sb: api.Sandbox, force: boolean): api.Operation {
  if (sb.state === "running" && !force) {
    throw new MockError("conflict", `the sandbox "${sb.name}" is running`, "Stop it first, or remove it with force.");
  }
  setSandboxState(sb, "removing");
  return runOp("sandbox.remove", sb.id, () => {
    state.sandboxes = state.sandboxes.filter((s) => s !== sb);
    sendEvents([{ type: "sandbox.state", sandbox: sb.id, data: { name: sb.name, state: "removed" } }]);
  });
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
  Agents: () => {
    needDaemon();
    return state.agents;
  },
  Create: (req: api.SandboxCreate) => {
    needDaemon();
    const sb = newSandbox(req);
    state.sandboxes.push(sb);
    return runOp("sandbox.create", sb.id, () => {
      if (req.start === false) {
        setSandboxState(sb, "stopped");
      } else {
        startSandbox(sb);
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
  StartToContinue: (id: string) => {
    needDaemon();
    const sb = findSandbox(id);
    setSandboxState(sb, "starting");
    return runOp("sandbox.start", sb.id, () => {
      sb.started_at = now();
      sb.error = undefined;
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
    return removeSandbox(findSandbox(id), force);
  },
  RemoveWithWorktree: (id: string, force: boolean) => {
    needDaemon();
    const sb = findSandbox(id);
    if (!sb.worktree) {
      throw new MockError("invalid_argument", `the workspace of the sandbox "${sb.name}" is not a linked Git worktree`, "Remove it without its worktree.");
    }
    return removeSandbox(sb, force);
  },
  Wait: (opID: string) => {
    needDaemon();
    return waitOp(opID);
  },
  Checkpoints: (id: string) => {
    needDaemon();
    return checkpointsOf(findSandbox(id));
  },
  CreateCheckpoint: (id: string, req: api.CheckpointCreate) => {
    needDaemon();
    const sb = findSandbox(id);
    if (req.name && checkpointsOf(sb).some((c) => c.name === req.name)) {
      throw new MockError("conflict", `sandbox "${sb.name}" has a checkpoint with the name "${req.name}"`, "Give another name.");
    }
    const op = runOp("checkpoint.create", sb.id, () => {
      op.checkpoint = addCheckpoint(sb, "manual", req.name, req.parts);
    });
    return op;
  },
  RestoreCheckpoint: (id: string, checkpoint: string, req: api.CheckpointRestore) => {
    needDaemon();
    const sb = findSandbox(id);
    const cp = findCheckpoint(sb, checkpoint);
    const op = runOp("checkpoint.restore", sb.id, () => {
      // As the daemon: the state of now stays in a new checkpoint.
      op.checkpoint = addCheckpoint(sb, "restore", null, req.parts);
      op.sandbox = sb;
      const before = state.beforeApply[cp.id];
      if (before && sb.review) {
        state.diffs[sb.id] = before;
        sb.review.pending = (before.changes ?? []).length;
        sb.review.files = filesOf(before.changes ?? []);
        sendEvents([{ type: "review", sandbox: sb.id }]);
      }
    });
    return op;
  },
  CancelCheckpoint: (id: string) => {
    needDaemon();
    const op = state.operations.find((o) => o.id === id);
    if (!op || op.finished_at) {
      throw new MockError("conflict", `operation ${id} has ended, so it cannot be cancelled`);
    }
    op.state = "failed" as api.OperationState;
    op.error = { code: "conflict", message: "the operation was cancelled" };
    op.finished_at = now();
  },
  RemoveCheckpoint: (id: string, checkpoint: string) => {
    needDaemon();
    const sb = findSandbox(id);
    const cp = findCheckpoint(sb, checkpoint);
    state.checkpoints[sb.id] = checkpointsOf(sb).filter((c) => c !== cp);
    sb.checkpoints = checkpointsOf(sb).length || undefined;
    return cp;
  },
  DiffCheckpoint: (id: string, checkpoint: string, to: string, patch: boolean) => {
    needDaemon();
    const sb = findSandbox(id);
    const from = findCheckpoint(sb, checkpoint);
    const target = to && to !== "current" ? findCheckpoint(sb, to) : null;
    const d: api.CheckpointDiff = {
      from: from.id,
      to: target?.id ?? "current",
      ...demoCheckpointDiff({
        disk: !!from.disk && (!target || !!target.disk),
        workspace: !!from.workspace && (!target || !!target.workspace),
        review: sb.mode === "review" && !!from.disk && (!target || !!target.disk),
        patch,
        xss: state.scenario === "xss",
      }),
    };
    return d;
  },
  Fork: (id: string, req: api.SandboxFork) => {
    needDaemon();
    const src = findSandbox(id);
    const cp = req.checkpoint ? findCheckpoint(src, req.checkpoint) : undefined;
    const name = req.name || `${src.name}-fork`;
    if (state.sandboxes.some((s) => s.name === name)) {
      throw new MockError("conflict", `a sandbox with the name "${name}" exists`);
    }
    const sb: api.Sandbox = {
      ...src,
      id: nextID("sb"),
      name,
      checkpoints: undefined,
      created_at: now(),
      error: undefined,
      forked_from: { id: src.id, name: src.name, checkpoint: cp?.id },
      memory_usage_bytes: undefined,
      ports: undefined,
      started_at: null,
      state: "creating" as api.SandboxState,
      workspace: req.workspace || (req.worktree ? `${src.workspace}.worktrees/${req.worktree}` : src.workspace),
      worktree: req.worktree ? { branch: req.worktree, repository: src.workspace ?? "", new_branch: true } : undefined,
    };
    state.sandboxes.push(sb);
    const op = runOp("sandbox.fork", sb.id, () => {
      if (req.start) {
        sb.started_at = now();
      }
      setSandboxState(sb, req.start ? "running" : "stopped");
      op.sandbox = sb;
    });
    return op;
  },
  Usage: (id: string) => {
    needDaemon();
    return state.usage[findSandbox(id).id] ?? [];
  },
  Logs: (id: string, source: string, tail: number) => {
    needDaemon();
    return logsOf(state.sandboxLogs[findSandbox(id).id] ?? [], source, tail);
  },
  SaveLogs: (id: string) => {
    needDaemon();
    const sb = findSandbox(id);
    return state.saveFolder ? `${state.saveFolder}/${sb.name}.log` : "";
  },
  OpenPort: (id: string, hostIP: string, hostPort: number) => {
    needDaemon();
    const sb = findSandbox(id);
    const p = (state.ports[sb.id] ?? []).find((x) => x.host_port === hostPort && (!hostIP || x.host_ip === hostIP));
    if (!p) {
      throw new MockError("not_found", `the sandbox "${sb.name}" does not publish the host port ${hostPort}`);
    }
    state.opened.push(`${sb.id} ${p.host_ip}:${p.host_port}`);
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
  OpenEditor: (id: string) => {
    needDaemon();
    const sb = findSandbox(id);
    const editor = state.prefs.editor || "code";
    const ssh = state.prefs.editor_remote && sshEditors.includes(editor);
    if (!ssh) {
      if (!sb.workspace && !sb.clone?.source) {
        throw new MockError("invalid_argument", `the sandbox "${sb.name}" has no host folder`);
      }
      return { ssh: false };
    }
    if (sb.helper) {
      throw new MockError("invalid_argument", `the sandbox "${sb.name}" is a helper sandbox`, "Open a sandbox that you made.");
    }
    if (!["running", "stopped", "error"].includes(sb.state)) {
      throw new MockError("conflict", `the sandbox "${sb.name}" is ${sb.state}`, "Wait until the sandbox runs or stops, then try again.");
    }
    if (sb.state !== "running") {
      setSandboxState(sb, "running");
    }
    const title = editor === "cursor" ? "Cursor" : "VS Code";
    const host = editor === "cursor" ? "downloads.cursor.com" : "update.code.visualstudio.com";
    return {
      ssh: true,
      editor: title,
      alias: `${sb.name}.sandpit`,
      notes: [
        `The network policy of the sandbox "${sb.name}" does not allow ${host} on port 443 with no question. ${title} downloads its server from these hosts into the sandbox. Allow the hosts in the Network tab of the sandbox, or run: sandpit policy allow network ${host} --sandbox ${sb.name}.`,
      ],
    };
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
    return { text: Object.values(p).join(""), truncated: false };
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
    const text = (d.changes ?? []).filter((c) => sel(c.path)).map((c) => p[c.path] ?? "");
    return { text: text.join(""), truncated: false };
  },
  Apply: (id: string, req: api.ReviewApply) => {
    needDaemon();
    const sb = findSandbox(id);
    const d = state.diffs[sb.id];
    if (!d) {
      throw new MockError("invalid_argument", `the sandbox "${sb.name}" is not in review mode`);
    }
    const chosen = (d.changes ?? []).filter((c) => !req.paths?.length || req.paths.some((p) => c.path === p || c.path.startsWith(`${p}/`)));
    const items = chosen.map((c) => ({
      path: c.path,
      action: (req.discard ? "discard" : c.kind === "deleted" ? "delete" : "write") as api.ReviewApplyItemAction,
      status: (req.dry_run ? "planned" : "applied") as api.ReviewApplyItemStatus,
    }));
    let checkpoint: string | undefined;
    if (!req.dry_run) {
      if (!req.discard) {
        checkpoint = addCheckpoint(sb, "apply", null, ["workspace" as api.CheckpointPart]).id;
        state.beforeApply[checkpoint] = structuredClone(d);
      }
      // The daemon makes the missing parent folders of a file, so these
      // are not changes any more.
      const made = (c: api.ReviewChange) => !req.discard && isFolder(c) && chosen.some((x) => x.path.startsWith(`${c.path}/`));
      d.changes = (d.changes ?? []).filter((c) => !chosen.includes(c) && !made(c));
      d.totals = totalsOf(d.changes);
      if (sb.review) {
        sb.review.pending = d.changes.length;
        sb.review.files = filesOf(d.changes);
      }
      sendEvents([{ type: "review", sandbox: sb.id, data: { action: req.discard ? "discard" : "apply", applied: items.length } }]);
    }
    return { items, dry_run: !!req.dry_run, applied: req.dry_run ? 0 : items.length, refused: 0, conflicts: 0, checkpoint };
  },
});

/** shellsOf returns the shells of a sandbox, in the order of their numbers. */
function shellsOf(sandbox: string) {
  return Object.entries(state.execs)
    .filter(([, e]) => e.sandbox === sandbox && e.kind === "shell")
    .map(([id, e]) => ({ exec_id: id, sandbox, kind: e.kind, stream: "sandpit.attach", number: e.number ?? 0 }))
    .sort((a, b) => a.number - b.number);
}

/** openTerminal opens a terminal of a running sandbox. */
function openTerminal(sandbox: string, kind: string, cols: number, rows: number, resumed: boolean) {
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
  // As the app: a new shell gets the first number that is free.
  const used = shellsOf(sb.id).map((e) => e.number);
  let number = 1;
  while (used.includes(number)) {
    number++;
  }
  state.execs[id] = { sandbox: sb.id, kind, number: kind === "shell" ? number : undefined };
  return { exec_id: id, sandbox, kind, stream: "sandpit.attach", number: state.execs[id].number, started: kind === "agent", resumed };
}

service("TerminalService", {
  Open: (sandbox: string, kind: string, cols: number, rows: number) => openTerminal(sandbox, kind, cols, rows, false),
  Continue: (sandbox: string, cols: number, rows: number) => openTerminal(sandbox, "agent", cols, rows, state.conversation),
  Shells: (sandbox: string) => {
    needDaemon();
    const sb = findSandbox(sandbox);
    // As the app: the list forgets the shells that ended.
    for (const [id, e] of Object.entries(state.execs)) {
      if (e.ended && e.kind === "shell") {
        delete state.execs[id];
      }
    }
    return shellsOf(sb.id);
  },
  Paste: (execID: string) => {
    if (!state.execs[execID]) {
      throw new MockError("not_found", "the terminal session is not known");
    }
    return state.clipboard;
  },
  End: (execID: string) => {
    if (state.execs[execID]?.kind === "shell") {
      delete state.execs[execID];
    }
  },
  Close: (execID: string) => {
    delete state.execs[execID];
  },
});

// The terminal stream: the first message is {"exec_id","cols","rows"};
// then each message is a frame of the daemon (pkg/client/attach.go): one
// type byte and the payload. The mock echoes stdin. The line "exit" ends
// the command, and "drop" breaks the connection to the daemon.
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
            if (state.execs[exec]) {
              state.execs[exec].ended = true;
            }
            frame(4, JSON.stringify({ exit_code: 0 }));
            peer.close();
            return;
          }
          if (line.trim() === "drop") {
            frame(9, "the connection to the daemon ended");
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

/** MockMaxViewers is the most display viewers of a sandbox, as in the daemon. */
const MockMaxViewers = 4;

/** MockMaxDisplays is the most display sessions of the app (services.MaxDisplays). */
const MockMaxDisplays = 8;

function displayViewers(sb: api.Sandbox): number {
  return Object.values(state.displays).filter((d) => d.sandbox === sb.id).length;
}

service("DisplayService", {
  Status: (sandbox: string) => {
    needDaemon();
    const sb = findSandbox(sandbox);
    if (!sb.display) {
      return { sandbox: sb.name, enabled: false, state: "off", viewers: 0 };
    }
    const running = sb.state === "running";
    const override = running ? state.displayState[sb.id] : undefined;
    return {
      sandbox: sb.name,
      enabled: true,
      width: sb.display.width,
      height: sb.display.height,
      state: running ? (override?.state ?? "ready") : "off",
      server: running ? "Xvnc" : undefined,
      error: override?.error,
      restarts: running ? (override ? 2 : 0) : undefined,
      viewers: running ? displayViewers(sb) : 0,
    };
  },
  Open: (sandbox: string) => {
    needDaemon();
    const sb = findSandbox(sandbox);
    if (!sb.display) {
      throw new MockError("conflict", `sandbox ${sb.name} has no display`, "The display is fixed at create. Make a new sandbox with a display: sandpit run --display");
    }
    if (sb.state !== "running") {
      throw new MockError("conflict", `sandbox ${sb.name} is not running`, `sandpit start ${sb.name}`);
    }
    if (state.displayState[sb.id]) {
      throw new MockError("unavailable", `the VNC server of sandbox ${sb.name} is not ready`, "Wait a moment and try again. Look at the state with: sandpit inspect " + sb.name);
    }
    if (displayViewers(sb) >= MockMaxViewers) {
      throw new MockError("too_many_requests", `sandbox ${sb.name} has ${MockMaxViewers} open display viewers, the limit`, "Close a viewer of the sandbox, and try again.");
    }
    if (Object.keys(state.displays).length >= MockMaxDisplays) {
      throw new MockError("conflict", `the app has ${MockMaxDisplays} open displays; close a display first`);
    }
    const id = `display-${nextID("s")}`;
    state.displays[id] = { sandbox: sb.id, claimed: false };
    return { session_id: id, sandbox, stream: "sandpit.display" };
  },
  Close: (sessionID: string) => {
    delete state.displays[sessionID];
  },
});

// The display stream: the first message is {"session_id"}; then each
// message is a frame (desktop/internal/bridge/display.go): one type byte
// and the payload. A FakeRFBServer (rfb.ts) acts as the VNC server.
registerStream("sandpit.display", (peer) => {
  const frame = (type: number, body: Uint8Array = new Uint8Array(0)) => {
    const out = new Uint8Array(body.length + 1);
    out[0] = type;
    out.set(body, 1);
    peer.send(out);
  };
  const fail = (message: string) => {
    frame(9, new TextEncoder().encode(message));
    peer.close();
  };
  let session = "";
  let server: FakeRFBServer | null = null;
  peer.onmessage = (data) => {
    if (!server) {
      let hello: { session_id?: unknown };
      try {
        hello = JSON.parse(new TextDecoder().decode(data));
      } catch {
        fail("the first frame is not a valid JSON object");
        return;
      }
      const id = typeof hello.session_id === "string" ? hello.session_id : "";
      const d = state.displays[id];
      if (!d || d.claimed) {
        fail("The display session is not known. Connect to the display again.");
        return;
      }
      d.claimed = true;
      session = id;
      const sb = state.sandboxes.find((s) => s.id === d.sandbox);
      const size = sb?.display ?? { width: 1280, height: 800 };
      frame(2);
      server = new FakeRFBServer({
        width: size.width,
        height: size.height,
        name: state.scenario === "xss" ? probeText : `${sb?.name ?? "sandbox"}:99 (sandpit)`,
        input: state.displayInput,
        // The app cuts the output into frames of at most 64 KiB.
        send: (b) => {
          for (let i = 0; i < b.length; i += 64 * 1024) {
            frame(1, b.subarray(i, i + 64 * 1024));
          }
        },
        close: () => fail("The display connection failed: the VNC server ended the connection."),
      });
      server.start();
      return;
    }
    if (data.length < 2 || data[0] !== 0 || data.length - 1 > 64 * 1024) {
      fail("the frame is not a valid input frame");
      return;
    }
    server.receive(data.subarray(1));
  };
  peer.onclose = () => {
    server?.close();
    if (session) {
      delete state.displays[session];
    }
  };
});

// presetRank orders the presets from the narrowest to the widest, as the
// daemon does for the maximum preset of an organisation policy.
const presetRank: Record<string, number> = { "deny-all": 0, balanced: 1, "allow-all": 2 };

const orgLockedHint = "Your organisation policy sets this. Ask your administrator.";

/** activeOrg returns the organisation policy when it is active, else undefined. */
function activeOrg(): api.OrgPolicy | undefined {
  return state.orgPolicy.state === "active" ? state.orgPolicy : undefined;
}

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
    const org = activeOrg();
    if (org?.preset && org.preset !== preset) {
      throw new MockError("forbidden", `the organisation policy sets the preset ${org.preset}`, orgLockedHint);
    }
    if (org?.max_preset && presetRank[preset] > presetRank[org.max_preset]) {
      throw new MockError("forbidden", `the organisation policy allows presets up to ${org.max_preset}, and ${preset} allows more`, orgLockedHint);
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
      org: rule?.source === "org",
    };
  },
  Log: (p: api.GetPolicyLogParams) => {
    needDaemon();
    const since = p.since ? Date.parse(p.since) : 0;
    return state.records
      .filter((r) => (!p.sandbox || r.sandbox === p.sandbox) && (!p.decision || r.decision === (p.decision as string)) && Date.parse(r.time) >= since)
      .slice(0, p.limit ?? 200);
  },
  RuleForRecord: (r: { sandbox: string; host: string; ip: string; port: number; decision: string; scope: string; path_type?: string; kind?: string }) => {
    needDaemon();
    if (r.decision !== "allow" && r.decision !== "deny") {
      throw new MockError("invalid_argument", "the decision must be allow or deny");
    }
    // As internal/recordrule: these records name no host that a network
    // rule can match.
    if (r.path_type === "dns") {
      throw new MockError("invalid_argument", "the record is a DNS query; make the rule from the record of the connection");
    }
    if (r.path_type === "host-port") {
      throw new MockError("invalid_argument", "the record is a connection to a host port of a kit; a network rule does not change it");
    }
    if (r.path_type === "udp" || r.path_type === "icmp") {
      throw new MockError("invalid_argument", "the record is a dropped UDP or ICMP packet; a network rule opens only TCP");
    }
    if (r.kind === "mcp-call") {
      throw new MockError("invalid_argument", "the record is an MCP call; a network rule does not change it. Use the tool rules of the MCP server (sandpit mcp)");
    }
    if (r.kind === "credential-misuse") {
      throw new MockError("invalid_argument", "the record is a blocked secret; a network rule does not change it");
    }
    if (r.host === "*") {
      throw new MockError("invalid_argument", "the record is a summary for more than one host; make the rule from the record of one connection");
    }
    const host = `${r.host || r.ip}:${r.port}`;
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
  OrgPolicy: () => {
    needDaemon();
    return state.orgPolicy;
  },
  ReloadOrgPolicy: () => {
    needDaemon();
    return state.orgPolicy;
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
  return { items, tray: state.queue.tray, notifications: state.queue.notifications, shown: state.queue.shown, limit: 5 };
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
  // A browser cannot change the height of its page.
  FitWindow: () => undefined,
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

/** customHosts returns the hosts of a custom secret definition. An older client gives one host. */
function customHosts(spec: api.CustomSecretSpec): string[] {
  return spec.hosts ?? (spec.host ? [spec.host] : []);
}

/** refuseHelperSecret refuses a value write over a secret that a credential helper gives, as the daemon does. */
function refuseHelperSecret(scope: string, name: string): void {
  const sec = state.secrets.find(secretKey(scope, name));
  if (sec?.helper) {
    throw new MockError(
      "conflict",
      `the secret ${name} in the scope ${scope} gets its value from the credential helper ${sec.helper}, so it takes no value`,
      "To give it a value, remove the secret first.",
    );
  }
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
    refuseHelperSecret(scope, name);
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
    refuseHelperSecret(scope, name);
    state.secrets = state.secrets.filter((s) => !secretKey(scope, name)(s));
    const sec: api.Secret = { scope, name, kind: "custom" as api.SecretKind, env: spec.env, hosts: customHosts(spec), places: spec.places ?? ["header" as api.SecretPlace], store: "keychain", updated_at: now() };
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
  Helpers: () => {
    needDaemon();
    return state.helpers;
  },
  HelperKeys: (name: string) => {
    needDaemon();
    findHelper(name);
    const keys = state.helperKeys[name];
    if (!keys) {
      throw new MockError("invalid_argument", `the credential helper ${name} cannot list its keys`, "Type the key of the value in the helper.");
    }
    return { keys, more: 0 };
  },
  UseHelper: (scope: string, name: string, ref: api.SecretHelperRef) => {
    needDaemon();
    checkHelperRef(ref);
    const svc = state.services.find((s) => s.name === name);
    const old = state.secrets.find(secretKey(scope, name));
    if (!svc && old?.kind !== "custom") {
      throw new MockError(
        "invalid_argument",
        `${name} is not a built-in credential service, and the scope ${scope} has no custom secret with this name`,
      );
    }
    if (old?.oauth && !old.helper) {
      throw new MockError("conflict", `the secret ${name} in the scope ${scope} is an OAuth login`, "Remove the login first.");
    }
    findHelper(ref.helper);
    const sec: api.Secret = {
      scope,
      name,
      kind: (svc ? "service" : "custom") as api.SecretKind,
      env: svc ? svc.env : old?.env,
      hosts: svc ? svc.hosts : old?.hosts,
      helper: ref.helper,
      store: `helper:${ref.helper}`,
      updated_at: now(),
    };
    state.secrets = state.secrets.filter((s) => !secretKey(scope, name)(s));
    state.secrets.push(sec);
    return sec;
  },
  SetCustomHelper: (scope: string, name: string, spec: api.CustomSecretSpec, ref: api.SecretHelperRef) => {
    needDaemon();
    checkHelperRef(ref);
    if (state.secrets.some(secretKey(scope, name))) {
      throw new MockError("conflict", `the scope "${scope}" already has a secret "${name}"`, "To get its value from the helper, use Use a credential helper on its row.");
    }
    if (!spec.host) {
      throw new MockError("invalid_argument", "a custom secret needs a host");
    }
    findHelper(ref.helper);
    const sec: api.Secret = {
      scope,
      name,
      kind: "custom" as api.SecretKind,
      env: spec.env,
      hosts: [spec.host],
      helper: ref.helper,
      store: `helper:${ref.helper}`,
      updated_at: now(),
    };
    state.secrets.push(sec);
    return sec;
  },
});

/** findHelper checks a helper name as the daemon does, and returns the helper. */
function findHelper(name: string): api.SecretHelper {
  if (!/^[a-z0-9][a-z0-9-]{0,31}$/.test(name)) {
    throw new MockError("invalid_argument", "the helper name is not valid");
  }
  const org = activeOrg();
  if (org?.constraints?.helpers && org.constraints.helpers.length > 0 && !org.constraints.helpers.includes(name)) {
    throw new MockError("forbidden", `the organisation policy does not allow the credential helper ${name}`, orgLockedHint);
  }
  const h = state.helpers.find((x) => x.name === name);
  if (!h) {
    throw new MockError("not_found", `the daemon has no credential helper ${name}`, `Install the program sandpit-credential-${name} on the host.`);
  }
  return h;
}

/** checkHelperRef checks the key and the cache time of a helper reference. The error never holds the key. */
function checkHelperRef(ref: api.SecretHelperRef): void {
  if (!ref.key || ref.key.length > 4096) {
    throw new MockError("invalid_argument", "the key must have 1 to 4096 bytes of printable characters");
  }
  const c = ref.cache_seconds ?? 0;
  if (c !== 0 && (c < 10 || c > 86400)) {
    throw new MockError("invalid_argument", "the cache time must be 0, or from 10 to 86400 seconds");
  }
}

// The MCP servers. The mock keeps the definitions with the fields of
// McpService, and it gives the state of a server in a sandbox as the
// daemon does: needs_approval, disabled or needs_login when the
// definition says so, else ready in a sandbox that runs. mcpStatus changes
// a state.

const mcpNameRe = /^[a-z0-9][a-z0-9-]{0,31}$/;

/** mcpKey checks a scope and a name, and returns the normal scope. */
function mcpKey(scope: string, name: string): string {
  if (!mcpNameRe.test(name)) {
    throw new MockError("invalid_argument", "the MCP server name is not valid: use 1 to 32 lower-case letters, digits and -");
  }
  const s = scope.startsWith("sandbox:") ? scope.slice("sandbox:".length) : scope;
  if (s === "" || s === "global") {
    return "global";
  }
  if (!/^[A-Za-z0-9][A-Za-z0-9.-]{0,62}$/.test(s)) {
    throw new MockError("invalid_argument", "scope: the sandbox name is not valid");
  }
  return s;
}

function findMcp(scope: string, name: string): McpServer | undefined {
  return state.mcpServers.find((m) => m.scope === scope && m.name === name);
}

function getMcp(scope: string, name: string): McpServer {
  const m = findMcp(scope, name);
  if (!m) {
    throw new MockError("not_found", `the MCP server ${name} does not exist in the scope ${scope}`);
  }
  return m;
}

/** addMcp adds a definition: the global scope first, then the sandbox scopes. */
function addMcp(m: McpServer): void {
  state.mcpServers.push(m);
  state.mcpServers.sort((a, b) => {
    const ga = a.scope === "global" ? 0 : 1;
    const gb = b.scope === "global" ? 0 : 1;
    return ga - gb || a.scope.localeCompare(b.scope, "en") || a.name.localeCompare(b.name, "en");
  });
}

/** mcpMerged returns the definitions that a sandbox can use. */
function mcpMerged(sb: api.Sandbox): McpServer[] {
  const own = state.mcpServers.filter((m) => m.scope === sb.name);
  const global = state.mcpServers.filter((m) => m.scope === "global" && !own.some((o) => o.name === m.name));
  return [...global, ...own].sort((a, b) => a.name.localeCompare(b.name, "en"));
}

function mcpStatusOf(sb: api.Sandbox, m: McpServer): McpStatus {
  let st = "stopped";
  if (!m.approved) {
    st = "needs_approval";
  } else if (!m.enabled) {
    st = "disabled";
  } else if (m.oauth && m.auth_state !== "oauth") {
    st = "needs_login";
  } else if (sb.state === "running") {
    st = "ready";
  }
  const out: McpStatus = {
    name: m.name,
    scope: m.scope,
    transport: m.transport,
    state: st,
    tools: 0,
    helper: m.transport === "stdio" ? `${sb.name}-mcp-${m.name}` : "",
    error: "",
    last_call_at: "",
  };
  const change = st === "ready" ? state.mcpStatus[sb.id]?.[m.name] : undefined;
  return { ...out, ...change, name: m.name, scope: m.scope, transport: m.transport };
}

function sameMcp(a: McpServer, b: McpServer): boolean {
  const strip = (m: McpServer) => JSON.stringify({ ...m, scope: "", enabled: true, approved: true, source: "", created_at: "", auth_state: "" });
  return strip(a) === strip(b);
}

service("McpService", {
  List: (sandbox: string) => {
    needDaemon();
    const items = sandbox ? mcpMerged(findSandbox(sandbox)) : state.mcpServers;
    return { items, more: 0 };
  },
  Get: (scope: string, name: string) => {
    needDaemon();
    return getMcp(mcpKey(scope, name), name);
  },
  AddRemote: (req: McpRemoteRequest) => {
    needDaemon();
    const scope = mcpKey(req.scope, req.name);
    if (!req.url.startsWith("https://") || req.url.length <= "https://".length) {
      throw new MockError("invalid_argument", "the URL must start with https://");
    }
    if (req.auth === "secret" && !req.secret) {
      throw new MockError("invalid_argument", "give the name of the secret");
    }
    if (findMcp(scope, req.name)) {
      throw new MockError("conflict", `the MCP server ${req.name} exists in the ${scope === "global" ? "global scope" : `scope of sandbox ${scope}`}`, "Use another name, or remove the server first.");
    }
    const oauth = req.auth === "oauth";
    const secret = req.auth === "secret";
    const m = mcpServer(Date.now(), {
      name: req.name,
      scope,
      transport: req.transport || "http",
      url: req.url,
      oauth,
      client_id: oauth ? req.client_id : "",
      scopes: oauth ? (req.scopes ?? []) : [],
      auth_secret: secret ? req.secret : "",
      auth_kind: secret ? req.kind || "bearer" : "",
      auth_header: secret && req.kind === "header" ? req.header : "",
      auth_state: oauth ? "login_needed" : secret ? (state.secrets.some((x) => x.name === req.secret) ? "secret" : "missing") : "none",
      created_at: now(),
    });
    addMcp(m);
    return m;
  },
  Approve: (scope: string, name: string) => {
    needDaemon();
    const m = getMcp(mcpKey(scope, name), name);
    m.approved = true;
    return m;
  },
  SetEnabled: (scope: string, name: string, on: boolean) => {
    needDaemon();
    const sc = mcpKey(scope, name);
    const m = findMcp(sc, name);
    if (!m) {
      const g = sc === "global" ? undefined : findMcp("global", name);
      if (!g) {
        throw new MockError("not_found", `the MCP server ${name} does not exist`);
      }
      if (g.enabled === on) {
        return { server: g, note: `The MCP server ${name} is ${on ? "on" : "off"} for sandbox ${sc} (the global definition).` };
      }
      if (on) {
        throw new MockError("conflict", `the global definition of the MCP server ${name} is off`, "Turn it on for all sandboxes on the MCP servers screen.");
      }
      const copy: McpServer = { ...g, scope: sc, enabled: false, source: "user", created_at: now() };
      addMcp(copy);
      return { server: copy, note: `The MCP server ${name} is off for sandbox ${sc}. Sandpit added a copy of the global definition to the scope of the sandbox, turned off.` };
    }
    if (m.source === "env" && !m.approved) {
      throw new MockError("conflict", `the MCP server ${name} comes from an environment file and waits for an approval`, "Check the definition and approve it first.");
    }
    const g = findMcp("global", name);
    if (on && sc !== "global" && m.source !== "env" && !m.enabled && m.auth_state !== "oauth" && g && sameMcp(m, g)) {
      state.mcpServers = state.mcpServers.filter((x) => x !== m);
      return { server: g, note: `Sandbox ${sc} uses the global definition of the MCP server ${name} again.${g.enabled ? "" : " The global definition is off."}` };
    }
    if (m.enabled === on) {
      return { server: m, note: `The MCP server ${name} is ${on ? "on" : "off"}.` };
    }
    const fromEnv = m.source === "env";
    m.enabled = on;
    m.source = "user";
    return { server: m, note: fromEnv ? "The definition came from an environment file. It now has the source user, so \"sandpit env down\" does not remove it." : "" };
  },
  Remove: (scope: string, name: string) => {
    needDaemon();
    const m = getMcp(mcpKey(scope, name), name);
    state.mcpServers = state.mcpServers.filter((x) => x !== m);
  },
  Login: (scope: string, name: string, method: string) => {
    needDaemon();
    const sc = mcpKey(scope, name);
    const m = getMcp(sc, name);
    if (method !== "browser" && method !== "manual") {
      throw new MockError("invalid_argument", "the login method must be browser or manual");
    }
    if (!m.oauth) {
      throw new MockError("invalid_argument", `the MCP server ${sc}/${name} has no OAuth login: set auth.oauth in its definition`);
    }
    if (!m.approved) {
      throw new MockError("conflict", `the MCP server ${sc}/${name} waits for approval; a login connects the host to the server, so approve the server first`);
    }
    const login: api.SecretLogin = {
      method: method as api.SecretLoginMethod,
      scope: sc,
      service: name,
      authorize_url: "https://auth.example.com/oauth/authorize?client_id=sandpit&state=mock",
      redirect_uri: "http://127.0.0.1:43123/callback",
      expires_at: new Date(Date.now() + 10 * 60_000).toISOString(),
    };
    const op: api.Operation = {
      id: nextID("op"),
      kind: "mcp.login" as api.OperationKind,
      state: "running" as api.OperationState,
      target: `${sc}/${name}`,
      created_at: now(),
      finished_at: null,
      login,
    };
    state.operations.push(op);
    if (method === "browser") {
      later(Math.max(state.opDelay, 1500), () => {
        if (op.finished_at) {
          return;
        }
        op.state = "succeeded" as api.OperationState;
        op.finished_at = now();
        m.auth_state = "oauth";
      });
    }
    return op;
  },
  SubmitLoginCode: (opID: string, code: string) => {
    needDaemon();
    const op = state.operations.find((o) => o.id === opID);
    if (!op || op.kind !== "mcp.login" || op.finished_at || op.login?.method !== "manual") {
      throw new MockError("conflict", "the operation does not wait for a code");
    }
    if (!code.includes("code=") && !/^[^#\s]+#[^#\s]+$/.test(code.trim())) {
      throw new MockError(
        "invalid_argument",
        "the answer is not valid: give the full address that the browser shows after the login (http://127.0.0.1:PORT/callback?code=...&state=...), or its query",
      );
    }
    op.state = "succeeded" as api.OperationState;
    op.finished_at = now();
    const [sc, name] = (op.target ?? "").split("/");
    const m = findMcp(sc, name);
    if (m) {
      m.auth_state = "oauth";
    }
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
  Logout: (scope: string, name: string) => {
    needDaemon();
    const m = getMcp(mcpKey(scope, name), name);
    if (m.oauth) {
      m.auth_state = "login_needed";
    }
  },
  Sandbox: (id: string, tools: boolean) => {
    needDaemon();
    const sb = findSandbox(id);
    const servers = mcpMerged(sb).map((m) => mcpStatusOf(sb, m));
    const ready = new Set(servers.filter((x) => x.state === "ready").map((x) => `${x.scope}/${x.name}`));
    const list = tools && sb.state === "running" ? (state.mcpTools[sb.id] ?? []).filter((t) => ready.has(t.server) || state.scenario === "xss") : [];
    return {
      enabled: state.info.mcp?.gateway !== false,
      gateway_url: "http://mcp.sandpit.internal:8811/mcp",
      servers,
      more_servers: 0,
      tools_listed: tools,
      tools: list,
      more_tools: 0,
    };
  },
});

const jobs = jobService({ state: mockState, later, nextID, now, needDaemon, expandHome, newSandbox, addNetworkRule, setSandboxState, startSandbox });
service("JobService", jobs);

service("TemplateService", {
  List: () => {
    needDaemon();
    return state.templates;
  },
  Agents: () => {
    needDaemon();
    return {
      base_image: baseImage,
      base_ready: hasTemplate(state, baseImage),
      agents: [...Object.keys(officialNames), "shell"].map((agent) => {
        const ref = agentRef(agent);
        const official = officialNames[agent];
        const version = official ? "2.1.0" : undefined;
        return { agent, ref, official, version, state: hasTemplate(state, ref) ? "ready" : official ? "build" : "download" };
      }),
    };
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
    const steps = [`Step 1/3: FROM ${baseImage}`, "Step 2/3: RUN apt-get install -y ripgrep", "Step 3/3: COPY . /opt/tools", `Built ${req.tag || req.official}`];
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
    const saved = (id: string) => (state.checkpoints[id] ?? []).reduce((n, c) => n + (c.disk?.bytes ?? 0) + (c.workspace?.bytes ?? 0), 0);
    const sandboxes = state.sandboxes.map((s, i) => ({ id: s.id, name: s.name, bytes: (i + 1) * 700 * 1024 * 1024, checkpoint_bytes: saved(s.id) || undefined }));
    const caches = state.caches.reduce((n, c) => n + (c.size_bytes ?? 0), 0);
    const shares = new Map(state.templates.flatMap((t) => t.shares ?? []).map((s) => [s.id, s.bytes]));
    const own = state.templates.reduce((n, t) => n + (t.disk_bytes ?? t.size_bytes) - (t.shared_bytes ?? 0), 0);
    const templates = [...shares.values()].reduce((n, b) => n + b, own);
    const volumes = state.volumes.map((v, i) => ({ name: v.name, sandbox: v.sandbox, bytes: (i + 1) * 340 * 1024 * 1024 }));
    const tasks = 3 * 1024 * 1024;
    const total = [...sandboxes, ...volumes].reduce((n, s) => n + s.bytes, templates + caches + tasks) + sandboxes.reduce((n, s) => n + (s.checkpoint_bytes ?? 0), 0);
    return { sandboxes, volumes, templates_bytes: templates, mirror_bytes: 0, package_cache_bytes: caches || undefined, task_bytes: tasks, total_bytes: total };
  },
  PackageCaches: () => {
    needDaemon();
    return state.caches;
  },
  RemovePackageCache: (id: string) => {
    needDaemon();
    const pc = state.caches.find((c) => c.id === id);
    if (!pc) {
      throw new MockError("not_found", `no package cache ${id}`);
    }
    if (pc.in_use) {
      throw new MockError("conflict", `a sandbox uses the package cache ${id}`, "Stop the sandbox first.");
    }
    state.caches = state.caches.filter((c) => c !== pc);
  },
  Settings: () => {
    needDaemon();
    return state.settingKeys;
  },
  ChangeSettings: (set: api.SettingValue[]) => {
    needDaemon();
    state.settingKeys = changeSettingKeys(state.settingKeys, set);
    return state.settingKeys;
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
    if (u.agent_config) {
      state.settings.agent_config = u.agent_config;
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
    setDaemonStart({ running: true });
    if (state.startError) {
      setDaemonStart({ running: false, error: { ...state.startError } });
      throw new MockError(state.startError.code, state.startError.message, state.startError.hint);
    }
    state.daemonUp = true;
    setDaemonStart({ running: false });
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
  RemoteAccess: () => {
    needDaemon();
    return state.remote;
  },
  Tokens: () => {
    needDaemon();
    return state.tokens;
  },
  RevokeToken: (id: string) => {
    needDaemon();
    if (!/^[A-Za-z0-9._-]{1,128}$/.test(id)) {
      throw new MockError("invalid_argument", "the token ID is not valid");
    }
    if (!state.tokens.some((t) => t.id === id)) {
      throw new MockError("not_found", "the token does not exist");
    }
    // The mock has no native dialog: it acts as if the user selected Revoke.
    state.tokens = state.tokens.filter((t) => t.id !== id);
    return true;
  },
  Sinks: () => {
    needDaemon();
    return state.sinks;
  },
  SetSinkCredential: (name: string, headers: SinkHeader[] | null) => {
    needDaemon();
    const sink = findSink(name);
    const list = headers ?? [];
    if (list.length === 0) {
      throw new MockError("invalid_argument", "give at least one header; to remove the credential, use Remove");
    }
    if (list.length > 16) {
      throw new MockError("invalid_argument", `the credential has ${list.length} headers; the limit is 16`);
    }
    for (const h of list) {
      if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(h.name)) {
        throw new MockError("invalid_argument", "a header name is not valid");
      }
      if (!h.value || !/^[\x20-\x7e]+$/.test(h.value)) {
        // The message names the header, never the value.
        throw new MockError("invalid_argument", `the value of the header ${h.name} is not valid`);
      }
    }
    // The mock keeps only the header names, as the daemon shows no value.
    state.sinkHeaders[sink.name] = list.map((h) => h.name);
  },
  RemoveSinkCredential: (name: string) => {
    needDaemon();
    const sink = findSink(name);
    delete state.sinkHeaders[sink.name];
  },
  Plugins: () => {
    needDaemon();
    return state.plugins;
  },
});

/** findSink returns the sink name for a credential call, with the rules of the daemon. */
function findSink(name: string): api.EventSink {
  if (!/^[a-z0-9-]{1,32}$/.test(name)) {
    throw new MockError("invalid_argument", "the sink name must have 1 to 32 lower case letters, digits and \"-\"");
  }
  const sink = state.sinks.find((s) => s.name === name);
  if (!sink) {
    throw new MockError("not_found", `the daemon has no event sink ${name}`);
  }
  if (sink.type !== "otlp" && sink.type !== "http") {
    throw new MockError("invalid_argument", `the sink ${name} has the type ${sink.type}; only otlp and http sinks send credential headers`);
  }
  return sink;
}

service("PrefsService", {
  Get: () => ({ prefs: state.prefs, path: state.prefsPath }),
  Set: (p: MockState["prefs"]) => {
    if (!["stable", "beta", "off"].includes(p.update_channel)) {
      throw new MockError("invalid_argument", "the update channel must be stable, beta or off");
    }
    if (p.editor && ![...sshEditors, "zed", "subl", "idea", "goland"].includes(p.editor) && !p.editor.startsWith("/")) {
      throw new MockError("invalid_argument", "the editor is not in the list");
    }
    state.prefs = { ...p };
    return { prefs: state.prefs, path: state.prefsPath };
  },
  Editors: () => [
    { name: "code", available: true, ssh: true },
    { name: "cursor", available: false, ssh: true },
    { name: "code-insiders", available: false, ssh: true },
    { name: "codium", available: false, ssh: true },
    { name: "windsurf", available: false, ssh: true },
    { name: "zed", available: true, ssh: false },
    { name: "subl", available: false, ssh: false },
    { name: "idea", available: false, ssh: false },
    { name: "goland", available: false, ssh: false },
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
  Computer: () => state.computer,
  CheckFolder: (path: string) => {
    const p = expandHome(path);
    return { path: p, state: "ok", repo: p, home: false, ...state.folders[p] };
  },
  RecentFolders: () => [...new Set([...state.recentFolders, ...state.sandboxes.map((s) => s.workspace ?? "").filter((w) => w.startsWith("/"))])],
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

const taskHost = { state: mockState, needDaemon, findSandbox, nextID, expandHome, later };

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

service("TaskService", taskService(taskHost));
service("SandboxService", pullRequests(taskHost));

service("UsageService", usageService({ state: mockState, needDaemon, findSandbox }));

service("HistoryService", historyService({ state: mockState, needDaemon, findSandbox, startSandbox, createSandbox: jobs.CreateSandbox as unknown as (req: api.SandboxCreate, network: string) => Job }));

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
        "Download the new version from https://github.com/itbm-labs/sandpit/releases",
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
