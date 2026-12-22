// Demo data of the mock: the state of a daemon with a few sandboxes,
// rules, approvals, secrets and templates. The scenario "xss" puts the
// probes of probes.ts into every text field that comes from the daemon or
// a guest.

import type { api, ApprovalItem, doctor, logs, prefs, update } from "../lib/services.ts";
import { probes, probeText } from "./probes.ts";

/** Scenario names of the mock. Select one with "?mock=<name>" in the URL. */
export type Scenario = "demo" | "xss" | "empty" | "down";

export const scenarios: readonly Scenario[] = ["demo", "xss", "empty", "down"];

/** MockState is the state of the mock daemon and of the app helpers. */
export interface MockState {
  scenario: Scenario;
  daemonUp: boolean;
  socket: string;
  sandboxes: api.Sandbox[];
  /** cpu is the CPU use in percent of each running sandbox. */
  cpu: Record<string, number>;
  operations: api.Operation[];
  policy: api.Policy;
  rules: api.PolicyRule[];
  records: api.NetworkRecord[];
  approvals: api.Approval[];
  /**
   * queue is the rest of the approval queue (ApprovalService.Queue): the
   * alerts and the login prompts. The approvals come from approvals.
   */
  queue: { items: ApprovalItem[]; tray: boolean; notifications: boolean; shown: number };
  secrets: api.Secret[];
  services: api.Service[];
  templates: api.Template[];
  info: api.SystemInfo;
  settings: api.DaemonSettings;
  service: { kind: string; installed: boolean; enabled: boolean; running: boolean; path?: string; detail?: string };
  logLines: logs.Line[];
  doctor: doctor.Check[];
  prefs: prefs.Prefs;
  prefsPath: string;
  builds: Array<{ info: BuildInfoLike; lines: string[] }>;
  diffs: Record<string, api.ReviewDiff>;
  patches: Record<string, string>;
  ports: Record<string, api.Port[]>;
  execs: Record<string, { sandbox: string; kind: string }>;
  /**
   * update is the state of the updater (UpdateService.State). The mock
   * takes the channel from prefs.
   */
  update: update.Status;
  /** opDelay is the time in milliseconds until an operation ends. */
  opDelay: number;
  nextID: number;
}

/** BuildInfoLike is services.BuildInfo. */
export interface BuildInfoLike {
  id: string;
  request: { context: string; dockerfile: string; tag: string; build_args: string[] | null; official: string };
  started_at: string;
  done: boolean;
  exit_code: number;
  error?: string;
  cancelled: boolean;
}

const GiB = 1024 * 1024 * 1024;
const MiB = 1024 * 1024;

function iso(now: number, minutesAgo: number): string {
  return new Date(now - minutesAgo * 60_000).toISOString();
}

function sandbox(now: number, s: Partial<api.Sandbox> & Pick<api.Sandbox, "id" | "name" | "agent">): api.Sandbox {
  return {
    backend: "gvisor",
    created_at: iso(now, 180),
    mode: "direct" as api.WorkspaceMode,
    mounts: [],
    resources: { cpus: 4, memory_bytes: 8 * GiB, disk_bytes: 64 * GiB },
    started_at: iso(now, 42),
    state: "running" as api.SandboxState,
    template: { ref: `ghcr.io/itbm/sandpit-templates/${s.agent}:latest` },
    ...s,
  };
}

/** demoState returns the state of the scenario "demo". */
export function demoState(now: number): MockState {
  const sandboxes: api.Sandbox[] = [
    sandbox(now, {
      id: "sb-7f3a9c",
      name: "claude-sandpit",
      agent: "claude",
      workspace: "/home/dev/src/sandpit",
      memory_usage_bytes: Math.round(1.4 * GiB),
      cpu_usage_ns: 812_000_000_000,
      services: ["anthropic", "github"],
    }),
    sandbox(now, {
      id: "sb-2b81d0",
      name: "codex-webapp",
      agent: "codex",
      backend: "libkrun",
      workspace: "/home/dev/src/webapp",
      mode: "review" as api.WorkspaceMode,
      review: { pending: 7, checked_at: iso(now, 2) },
      memory_usage_bytes: Math.round(2.1 * GiB),
      cpu_usage_ns: 1_920_000_000_000,
      started_at: iso(now, 95),
    }),
    sandbox(now, {
      id: "sb-c4e512",
      name: "gemini-docs",
      agent: "gemini",
      workspace: "/home/dev/src/docs",
      mode: "clone" as api.WorkspaceMode,
      clone: { path: "/workspace", ready: true, remote: "sandpit-gemini-docs", source: "/home/dev/src/docs" },
      state: "stopped" as api.SandboxState,
      started_at: null,
    }),
    sandbox(now, {
      id: "sb-09aa41",
      name: "shell-scratch",
      agent: "shell",
      mode: "mountless" as api.WorkspaceMode,
      workspace: "",
      state: "error" as api.SandboxState,
      error: "the guest agent did not answer within 30s",
      started_at: null,
      resources: { cpus: 2, memory_bytes: 2 * GiB },
    }),
  ];
  return {
    scenario: "demo",
    daemonUp: true,
    socket: "unix:///run/user/1000/sandpit/sandpitd.sock",
    sandboxes,
    cpu: { "sb-7f3a9c": 23.4, "sb-2b81d0": 61.0 },
    operations: [],
    policy: {
      approvals: { enabled: true, timeout_seconds: 60 },
      default: "balanced" as api.Preset,
      file: "/home/dev/.config/sandpit/policy.yaml",
      preset_version: "2026.11",
    },
    rules: [
      { id: "rule-1", kind: "network" as api.RuleKind, decision: "allow" as api.RuleDecision, hosts: ["api.anthropic.com"], source: "preset" as api.PolicyRuleSource, locked: true },
      { id: "rule-2", kind: "network" as api.RuleKind, decision: "allow" as api.RuleDecision, hosts: ["*.github.com", "github.com"], source: "preset" as api.PolicyRuleSource, locked: true },
      { id: "rule-3", kind: "http" as api.RuleKind, decision: "allow" as api.RuleDecision, hosts: ["registry.npmjs.org"], methods: ["GET"], source: "user" as api.PolicyRuleSource },
      { id: "rule-4", kind: "network" as api.RuleKind, decision: "deny" as api.RuleDecision, hosts: ["telemetry.example.com"], source: "user" as api.PolicyRuleSource },
      { id: "rule-5", kind: "network" as api.RuleKind, decision: "allow" as api.RuleDecision, hosts: ["pypi.org"], sandbox: "sb-7f3a9c", source: "approval" as api.PolicyRuleSource },
    ],
    records: [
      { time: iso(now, 1), sandbox: "sb-7f3a9c", host: "api.anthropic.com", port: 443, decision: "allow" as api.NetworkRecordDecision, path_type: "intercepted" as api.PathType, rule_id: "rule-1", method: "POST", path: "/v1/messages", status: 200 },
      { time: iso(now, 2), sandbox: "sb-7f3a9c", host: "github.com", port: 443, decision: "allow" as api.NetworkRecordDecision, path_type: "transparent" as api.PathType, rule_id: "rule-2" },
      { time: iso(now, 3), sandbox: "sb-2b81d0", host: "telemetry.example.com", port: 443, decision: "deny" as api.NetworkRecordDecision, path_type: "transparent" as api.PathType, rule_id: "rule-4", reason: "a rule denies the host" },
      { time: iso(now, 4), sandbox: "sb-2b81d0", host: "", ip: "203.0.113.7", port: 22, decision: "deny" as api.NetworkRecordDecision, path_type: "tcp" as api.PathType, rule_id: "builtin:default", reason: "no rule allows the address" },
    ],
    approvals: [
      {
        id: "ap-1",
        kind: "network" as api.ApprovalKind,
        sandbox: "sb-7f3a9c",
        host: "files.pythonhosted.org",
        port: 443,
        path_type: "transparent" as api.PathType,
        process: { pid: 4242, command: "pip install requests", user: "agent" },
        state: "pending" as api.ApprovalState,
        created_at: iso(now, 0.2),
        expires_at: new Date(now + 50_000).toISOString(),
      },
    ],
    queue: {
      items: [
        {
          id: "alert-41",
          kind: "credential-misuse",
          sandbox: "codex-webapp",
          time: iso(now, 0.1),
          window: true,
          alert: {
            kind: "credential-misuse",
            message: "Sandpit blocked a request that sent a credential to a host outside its binding.",
            host: "api.example.net",
            service: "openai",
            where: "header",
          },
        },
        {
          id: "login-42",
          kind: "login",
          sandbox: "claude-sandpit",
          time: iso(now, 0.05),
          window: true,
          login: { host: "claude.com", path: "/cai/oauth/authorize", expires_at: new Date(now + 9 * 60_000).toISOString() },
        },
      ],
      tray: true,
      notifications: true,
      shown: 1,
    },
    secrets: [
      { scope: "global", name: "anthropic", kind: "service" as api.SecretKind, env: ["ANTHROPIC_API_KEY"], hosts: ["api.anthropic.com"], store: "keychain", updated_at: iso(now, 60 * 24 * 3) },
      {
        scope: "global",
        name: "openai",
        kind: "service" as api.SecretKind,
        env: ["OPENAI_API_KEY"],
        hosts: ["api.openai.com"],
        store: "keychain",
        updated_at: iso(now, 60 * 30),
        oauth: { provider: "openai", origin: "host" as api.SecretOAuthOrigin, needs_login: false, account_email: "dev@example.com", expires_at: new Date(now + 3_600_000).toISOString() },
      },
      { scope: "global", name: "internal-api", kind: "custom" as api.SecretKind, env: ["INTERNAL_TOKEN"], hosts: ["api.internal.example"], store: "keychain", updated_at: iso(now, 60 * 5) },
    ],
    services: [
      { name: "anthropic", env: ["ANTHROPIC_API_KEY"], hosts: ["api.anthropic.com"], phase: 1, available: true, login_methods: ["browser", "manual"] as api.SecretLoginMethod[] },
      { name: "openai", env: ["OPENAI_API_KEY"], hosts: ["api.openai.com"], phase: 1, available: true, login_methods: ["browser", "device"] as api.SecretLoginMethod[] },
      { name: "github", env: ["GH_TOKEN", "GITHUB_TOKEN"], hosts: ["api.github.com", "github.com"], phase: 1, available: true },
    ],
    templates: [
      { id: "tpl-1", ref: "ghcr.io/itbm/sandpit-templates/claude-code:latest", digest: "sha256:5f1c0d9e7a2b", agent: "claude", in_use: true, pulled_at: iso(now, 60 * 24), size_bytes: Math.round(1.2 * GiB) },
      { id: "tpl-2", ref: "ghcr.io/itbm/sandpit-templates/codex:latest", digest: "sha256:93ab21c4e8f0", agent: "codex", in_use: true, pulled_at: iso(now, 60 * 48), size_bytes: Math.round(1.1 * GiB) },
      { id: "tpl-3", ref: "ghcr.io/itbm/sandpit-templates/shell:latest", digest: "sha256:0c7e44d1b9aa", agent: "shell", in_use: false, pulled_at: iso(now, 60 * 72), size_bytes: 640 * MiB },
    ],
    info: {
      version: "0.3.0",
      commit: "a2d2618",
      os: "linux",
      arch: "amd64",
      pid: 2048,
      uid: 1000,
      backends: [
        { name: "gvisor", kind: "gvisor" as api.BackendInfoKind, available: true },
        { name: "libkrun", kind: "microvm" as api.BackendInfoKind, available: true },
        { name: "vz", kind: "microvm" as api.BackendInfoKind, available: false, reason: "vz runs only on macOS" },
      ],
      default_backend: "gvisor",
      paths: { daemon_log: "/home/dev/.local/state/sandpit/sandpitd.log", config: "/home/dev/.config/sandpit" },
      preset: "balanced" as api.Preset,
      approvals: { enabled: true, timeout_seconds: 60 },
      secret_store: "keychain",
      sandboxes_total: 4,
      sandboxes_running: 2,
      api_address: "unix:///run/user/1000/sandpit/sandpitd.sock",
    },
    settings: { backend: "auto", file: "/home/dev/.config/sandpit/settings.yaml", resources: { cpus: 4, memory_bytes: 8 * GiB, disk_bytes: 64 * GiB } },
    service: { kind: "systemd", installed: true, enabled: true, running: true, path: "/home/dev/.config/systemd/user/sandpitd.service" },
    logLines: [
      { time: iso(now, 5), level: "INFO", message: "daemon started", fields: [{ key: "version", value: "0.3.0" }] },
      { time: iso(now, 4), level: "INFO", message: "sandbox started", fields: [{ key: "sandbox", value: "claude-sandpit" }] },
      { time: iso(now, 3), level: "WARN", message: "network connection denied", fields: [{ key: "host", value: "telemetry.example.com" }] },
      { time: iso(now, 1), level: "ERROR", message: "sandbox failed", fields: [{ key: "sandbox", value: "shell-scratch" }] },
    ],
    doctor: [
      { name: "daemon", status: "ok", message: "The daemon runs (version 0.3.0)." },
      { name: "runsc", status: "ok", message: "runsc is installed." },
      { name: "kvm", status: "warn", message: "/dev/kvm is not available.", hint: "Turn on virtualisation in the firmware settings." },
      { name: "ssh-agent", status: "info", message: "The SSH agent has 1 key.", keys: [{ fingerprint: "SHA256:q2b7Xh0dT1", type: "ssh-ed25519", comment: "dev@laptop" }] },
    ],
    prefs: { update_channel: "stable", editor: "", notifications: true, start_at_login: false, close_to_tray: true },
    prefsPath: "/home/dev/.config/sandpit/desktop.yaml",
    builds: [],
    diffs: {
      "sb-2b81d0": {
        sandbox: "sb-2b81d0",
        workspace: "/home/dev/src/webapp",
        changes: [
          { path: "src/app.ts", kind: "modified" as api.ReviewChangeKind, lines_added: 12, lines_deleted: 3, old_digest: "sha256:aa01", new_digest: "sha256:bb02" },
          { path: "src/new-feature.ts", kind: "added" as api.ReviewChangeKind, lines_added: 40, lines_deleted: 0, new_digest: "sha256:cc03" },
          { path: "old/legacy.js", kind: "deleted" as api.ReviewChangeKind, lines_added: 0, lines_deleted: 88, old_digest: "sha256:dd04" },
        ],
        totals: { files: 3, added: 1, modified: 1, deleted: 1, type_changed: 0, conflicts: 0, refused: 0, lines_added: 52, lines_deleted: 91 },
      },
    },
    patches: {
      "sb-2b81d0": [
        "--- a/src/app.ts",
        "+++ b/src/app.ts",
        "@@ -1,3 +1,4 @@",
        " import { start } from './start';",
        "-start();",
        "+const port = 8080;",
        "+start(port);",
        "",
      ].join("\n"),
    },
    ports: {
      "sb-7f3a9c": [{ guest_port: 3000, host_port: 3000, host_ip: "127.0.0.1", protocol: "tcp" as api.PortProtocol, state: "listening" as api.PortState, connections: 1 }],
    },
    execs: {},
    update: {
      enabled: true,
      state: "available",
      channel: "stable",
      current: "0.3.0",
      release: {
        version: "0.4.0",
        channel: "stable",
        notes: "Sandpit 0.4.0\n\n- The app can install its own updates.\n- The Settings screen has an Updates part.",
        published_at: iso(now, 60 * 24 * 2),
        size: 48 * MiB,
      },
      can_install: true,
      checked_at: iso(now, 30),
      releases_url: "https://github.com/itbm/sandpit/releases",
    },
    opDelay: 400,
    nextID: 100,
  };
}

/** emptyState returns the scenario "empty": a daemon with no sandboxes. */
export function emptyState(now: number): MockState {
  const s = demoState(now);
  s.scenario = "empty";
  s.sandboxes = [];
  s.cpu = {};
  s.approvals = [];
  s.queue.items = [];
  s.records = [];
  s.info.sandboxes_total = 0;
  s.info.sandboxes_running = 0;
  return s;
}

/** downState returns the scenario "down": the daemon does not answer. */
export function downState(now: number): MockState {
  const s = demoState(now);
  s.scenario = "down";
  s.daemonUp = false;
  s.service = { kind: "systemd", installed: true, enabled: true, running: false, path: s.service.path };
  return s;
}

/**
 * xssState returns the scenario "xss": the probes are in the names,
 * hosts, paths, messages and log lines.
 */
export function xssState(now: number): MockState {
  const s = demoState(now);
  s.scenario = "xss";
  const [a, b, c, d] = s.sandboxes;
  Object.assign(a, { name: probes.img, agent: probes.iframe, workspace: "/home/dev/" + probes.bidi, backend: probes.script });
  Object.assign(b, { name: probes.bidi, agent: probes.svg, workspace: "/home/dev/" + probes.iframe, warnings: [probes.script] });
  Object.assign(c, { name: probes.isolate, workspace: probes.control, state: probes.img });
  Object.assign(d, { name: probes.control + " " + probes.zeroWidth, error: probeText, agent: probes.link });
  s.cpu = { [a.id]: 12.5, [b.id]: 3 };
  for (const r of s.records) {
    r.host = probes.iframe;
    r.reason = probes.img;
    r.path = probes.script;
  }
  for (const ap of s.approvals) {
    ap.host = probes.bidi;
    ap.process = { pid: 1, command: probes.img, user: probes.iframe };
    ap.warning = probes.script;
  }
  const expires = new Date(now + 50_000).toISOString();
  s.approvals.push(
    {
      id: "ap-2",
      kind: "ssh-sign" as api.ApprovalKind,
      sandbox: probes.isolate,
      host: "",
      port: 0,
      state: "pending" as api.ApprovalState,
      created_at: iso(now, 0.15),
      expires_at: expires,
      ssh: { key_fingerprint: probes.img, key_comment: probes.bidi, key_type: probes.svg, purpose: probes.iframe, user: probes.script, namespace: probes.control, server_host_key: probes.zeroWidth },
    },
    {
      id: "ap-3",
      kind: "browser" as api.ApprovalKind,
      sandbox: probes.link,
      host: "",
      port: 0,
      state: "pending" as api.ApprovalState,
      created_at: iso(now, 0.12),
      expires_at: expires,
      browser: { host: probes.bidi, path: probes.img, login: false, url: probes.link },
    },
  );
  const [alert, login] = s.queue.items;
  alert.sandbox = probes.img;
  alert.alert = { kind: "credential-misuse", message: probeText, host: probes.bidi, service: probes.iframe, where: probes.script };
  login.sandbox = probes.iframe;
  login.login = { host: probes.bidi, path: probes.img, expires_at: login.login?.expires_at ?? expires };
  for (const sec of s.secrets) {
    sec.hosts = [probes.iframe];
    sec.env = [probes.img];
  }
  for (const t of s.templates) {
    t.ref = probes.img;
    t.labels = { note: probes.iframe };
  }
  s.rules[3].hosts = [probes.iframe, probes.bidi];
  s.logLines.push({ level: "WARN", message: probeText, fields: [{ key: probes.img, value: probes.iframe }] });
  s.doctor.push({ name: probes.img, status: "fail", message: probes.iframe, hint: probes.bidi });
  s.diffs[b.id].changes = [
    { path: probes.img, kind: "added" as api.ReviewChangeKind, lines_added: 1, lines_deleted: 0 },
    { path: probes.bidi, kind: "modified" as api.ReviewChangeKind, lines_added: 2, lines_deleted: 1 },
  ];
  s.patches[b.id] = `+++ b/x\n+${probes.iframe}\n+${probes.script}\n+${probes.bidi}\n`;
  s.info.version = probes.img;
  s.update = {
    ...s.update,
    current: probes.script,
    message: probes.iframe,
    release: { version: probes.img, channel: probes.svg, notes: probeText + "\n" + probes.control, published_at: probes.bidi, size: 1 },
    can_install: false,
    install_note: probes.bidi,
    releases_url: probes.link,
  };
  return s;
}

/** stateFor returns the state of a scenario. */
export function stateFor(scenario: Scenario, now: number): MockState {
  switch (scenario) {
    case "xss":
      return xssState(now);
    case "empty":
      return emptyState(now);
    case "down":
      return downState(now);
    default:
      return demoState(now);
  }
}
