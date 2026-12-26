// Demo data of the mock: the state of a daemon with a few sandboxes,
// rules, approvals, secrets and templates. The scenario "xss" puts the
// probes of probes.ts into every text field that comes from the daemon or
// a guest. The scenario "org" adds an organisation policy that is in use.

import type { AgentChoice, Computer, Folder, api, ApprovalItem, DaemonStart, doctor, Job, KitGrant, logs, McpServer, McpStatus, McpTool, prefs, SandboxKit, TranscriptItem, update, UsagePoint } from "../lib/services.ts";
import { demoCaches, demoCheckpoints } from "./checkpoints.ts";
import { demoHistory, demoTranscript, xssHistory } from "./history.ts";
import { demoLogs, xssLogs } from "./logs.ts";
import { probes, probeText } from "./probes.ts";
import { demoReview } from "./review.ts";
import type { RFBInput } from "./rfb.ts";
import { demoSettingKeys } from "./settingkeys.ts";
import { demoTasks, type MockTasks, xssTasks } from "./tasks.ts";
import { demoUsageRows, type UsageRow, xssUsageRows } from "./usage.ts";

/** Scenario names of the mock. Select one with "?mock=<name>" in the URL. */
export type Scenario = "demo" | "xss" | "empty" | "down" | "org";

export const scenarios: readonly Scenario[] = ["demo", "xss", "empty", "down", "org"];

/** MockState is the state of the mock daemon and of the app helpers. */
export interface MockState {
  scenario: Scenario;
  daemonUp: boolean;
  socket: string;
  sandboxes: api.Sandbox[];
  /** agents are the agents of the daemon (SandboxService.Agents). */
  agents: AgentChoice[];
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
  /** computer is what the app knows about the computer (AppService.Computer). */
  computer: Computer;
  /** recentFolders are the folders of the last new sandboxes of the app. */
  recentFolders: string[];
  /**
   * folders sets what AppService.CheckFolder tells about a folder. A folder
   * with no entry is the top folder of a Git repository.
   */
  folders: Record<string, Partial<Folder>>;
  service: { kind: string; installed: boolean; enabled: boolean; running: boolean; path?: string; detail?: string };
  logLines: logs.Line[];
  doctor: doctor.Check[];
  prefs: prefs.Prefs;
  prefsPath: string;
  builds: Array<{ info: BuildInfoLike; lines: string[] }>;
  diffs: Record<string, api.ReviewDiff>;
  /** patches are the patches of each sandbox in review mode, by sandbox ID and then by path. */
  patches: Record<string, Record<string, string>>;
  ports: Record<string, api.Port[]>;
  /** checkpoints are the checkpoints of each sandbox, by sandbox ID, the oldest first. */
  checkpoints: Record<string, api.Checkpoint[]>;
  /** beforeApply are the changes of a review before an apply, by the ID of the checkpoint of the apply. */
  beforeApply: Record<string, api.ReviewDiff>;
  /** caches are the package caches. */
  caches: api.PackageCache[];
  /** conversation tells that the agents have an earlier conversation (TerminalService.Continue). */
  conversation: boolean;
  /** usage are the samples of SandboxService.Usage, by sandbox ID. */
  usage: Record<string, UsagePoint[]>;
  /** opened are the published ports that the user opened in the browser, as "ID host:port". */
  opened: string[];
  /** clipboard is the text that TerminalService.Paste gives. "" is a cancel. */
  clipboard: string;
  execs: Record<string, { sandbox: string; kind: string; number?: number; ended?: boolean }>;
  /** displays are the open display sessions (DisplayService.Open), by session ID. */
  displays: Record<string, { sandbox: string; claimed: boolean }>;
  /**
   * displayState sets the state of the display of a running sandbox, by
   * sandbox ID. A sandbox with no entry has the state ready.
   */
  displayState: Record<string, { state: "starting" | "failed"; error?: string }>;
  /** budgets are the budgets of the sandboxes themselves, by sandbox ID (UsageService.SetBudget). */
  budgets: Record<string, api.Budget>;
  /** usageRows are the counted requests (UsageService.Report). */
  usageRows: UsageRow[];
  /** history are the saved conversations (HistoryService.List), and transcripts their parts, by ID. */
  history: api.HistoryEntry[];
  transcripts: Record<string, TranscriptItem[]>;
  /** historyOld makes the daemon an old one that keeps no history. */
  historyOld: boolean;
  /** tasks are the tasks (TaskService) and the previews of pull requests. */
  tasks: MockTasks;
  /** sandboxLogs are the lines of SandboxService.Logs, by sandbox ID. */
  sandboxLogs: Record<string, api.SandboxLogEntry[]>;
  /** settingKeys are the settings of SystemService.Settings. */
  settingKeys: api.Setting[];
  /** saveFolder is the folder that the user selects for a new file. "" is a cancel. */
  saveFolder: string;
  /** displayInput are the key and pointer events that the mock VNC servers got. */
  displayInput: RFBInput;
  /**
   * update is the state of the updater (UpdateService.State). The mock
   * takes the channel from prefs.
   */
  update: update.Status;
  /** kits are the kits of the kit store (KitService.List). */
  kits: api.Kit[];
  /** kitCaps are the capabilities of each kit, by kit reference. Inspect composes them. */
  kitCaps: Record<string, api.KitCapability[]>;
  /** kitGrants are the stored kit grants. keys are the kit references of each grant, sorted and joined with "+". */
  kitGrants: Array<KitGrant & { key: string }>;
  /** volumes are the volumes of kits. */
  volumes: api.Volume[];
  /** hostMounts are the host-mount folders of kits. */
  hostMounts: api.HostMount[];
  /** kitBuilds are the kit builds (KitService.Builds). */
  kitBuilds: Array<{ info: BuildInfoLike; lines: string[] }>;
  /** sandboxKits are the kit states of the sandboxes with kits, by sandbox ID (KitService.SandboxKit). */
  sandboxKits: Record<string, SandboxKit>;
  /**
   * mcpServers are the MCP server definitions (McpService.List), in the
   * order of the daemon: the global scope first, then the sandbox scopes.
   */
  mcpServers: McpServer[];
  /**
   * mcpStatus changes the state of MCP servers in a sandbox, by sandbox ID
   * and then by server name. The mock takes the other states from the
   * definitions.
   */
  mcpStatus: Record<string, Record<string, Partial<McpStatus>>>;
  /** mcpTools are the tools of each sandbox, by sandbox ID. */
  mcpTools: Record<string, McpTool[]>;
  /** remote is the remote access of the daemon (SystemService.RemoteAccess). */
  remote: api.RemoteAccess;
  /** tokens are the API tokens of the daemon (SystemService.Tokens). No token has a value. */
  tokens: api.Token[];
  /** orgPolicy is the organisation policy of the daemon (NetworkService.OrgPolicy). */
  orgPolicy: api.OrgPolicy;
  /** sinks are the event sinks of the daemon (SystemService.Sinks). */
  sinks: api.EventSink[];
  /**
   * sinkHeaders are the names of the credential headers of each sink, by
   * sink name. The mock keeps no header value.
   */
  sinkHeaders: Record<string, string[]>;
  /** plugins are the driver plug-ins of the daemon (SystemService.Plugins). */
  plugins: api.DriverPlugin[];
  /** helpers are the credential helpers that the daemon finds (SecretService.Helpers). */
  helpers: api.SecretHelper[];
  /**
   * helperKeys are the keys of each helper, by helper name. A helper with
   * no entry cannot list its keys, as 1password.
   */
  helperKeys: Record<string, api.SecretHelperKey[]>;
  /** jobs are the jobs of the app (JobService.List). */
  jobs: Job[];
  /** jobRequests are the create requests of the jobs that make a sandbox, by job ID. */
  jobRequests: Record<string, { req: api.SandboxCreate; network: string }>;
  /**
   * jobError makes the next job fail in a phase, or in its last phase when
   * it does not have the phase. The job then removes jobError.
   */
  jobError: { phase: "download" | "build" | "create"; code: string; message: string; hint: string } | null;
  /** jobHold keeps each job in the middle of this phase until it changes or the user cancels the job. */
  jobHold: "" | "download" | "build" | "create";
  /** daemonStart is the last start of the daemon by the app (SystemService.State). */
  daemonStart: DaemonStart;
  /** startError makes each start of the daemon fail. */
  startError: { code: string; message: string; hint: string } | null;
  /** opDelay is the time in milliseconds until an operation ends. */
  opDelay: number;
  nextID: number;
}

/** baseImage is the base image of the official agent templates. The shell uses it. */
export const baseImage = "ghcr.io/itbm-labs/sandpit/base:1";

/** officialNames are the names of the official agent templates, by agent. */
export const officialNames: Readonly<Record<string, string>> = {
  claude: "claude-code",
  codex: "codex",
  gemini: "gemini",
  copilot: "copilot",
  opencode: "opencode",
  kiro: "kiro",
  "docker-agent": "docker-agent",
};

/** officialRef returns the reference of an official agent template, as this version of Sandpit builds it. */
export function officialRef(name: string): string {
  return `sandpit.invalid/${name}:3f1c9a7be204`;
}

/** agentRef returns the reference of the template that a new sandbox of an agent uses. */
export function agentRef(agent: string): string {
  return Object.hasOwn(officialNames, agent) ? officialRef(officialNames[agent]) : baseImage;
}

/** mcpServer returns an MCP server definition with the defaults of the daemon. */
export function mcpServer(now: number, d: Partial<McpServer> & Pick<McpServer, "name">): McpServer {
  return {
    scope: "global",
    source: "user",
    approved: true,
    enabled: true,
    transport: "http",
    url: "",
    command: [],
    image: "",
    headers: [],
    env: [],
    secrets: [],
    network_allow: [],
    auth_secret: "",
    auth_kind: "",
    auth_header: "",
    oauth: false,
    client_id: "",
    scopes: [],
    auth_state: "none",
    tools_allow: [],
    tools_deny: [],
    tool_prefix: "",
    timeout_seconds: 0,
    agents: [],
    forward: [],
    created_at: iso(now, 60 * 24 * 3),
    ...d,
  };
}

/** demoMcp returns the MCP server definitions, states and tools of the demo. */
function demoMcp(now: number): Pick<MockState, "mcpServers" | "mcpStatus" | "mcpTools"> {
  return {
    mcpServers: [
      mcpServer(now, {
        name: "github",
        url: "https://api.githubcopilot.com/mcp/",
        auth_secret: "github",
        auth_kind: "bearer",
        auth_state: "secret",
        tools_deny: ["delete_*"],
      }),
      mcpServer(now, { name: "linear", url: "https://mcp.linear.app/mcp", oauth: true, scopes: ["read", "write"], auth_state: "login_needed" }),
      mcpServer(now, { name: "sentry", transport: "sse", url: "https://mcp.sentry.dev/sse", headers: ["X-Sentry-Org"] }),
      mcpServer(now, {
        name: "files",
        scope: "claude-sandpit",
        source: "env",
        approved: false,
        transport: "stdio",
        command: ["npx", "-y", "@modelcontextprotocol/server-filesystem", "/workspace"],
        env: ["LOG_LEVEL"],
        secrets: ["API_TOKEN=files-token"],
        network_allow: ["registry.npmjs.org"],
        forward: ["sampling"],
        created_at: iso(now, 30),
      }),
      mcpServer(now, {
        name: "github",
        scope: "codex-webapp",
        enabled: false,
        url: "https://api.githubcopilot.com/mcp/",
        auth_secret: "github",
        auth_kind: "bearer",
        auth_state: "secret",
        tools_deny: ["delete_*"],
        created_at: iso(now, 60),
      }),
    ],
    mcpStatus: {
      "sb-7f3a9c": {
        github: { tools: 3, last_call_at: iso(now, 0.5) },
        sentry: { state: "failed", tools: 0, error: "the server answered with the status 502 Bad Gateway" },
        files: { state: "stopped", last_result: { state: "ready", tools: 4, error: "", at: iso(now, 42) } },
      },
    },
    mcpTools: {
      "sb-7f3a9c": [
        { name: "search_code", server: "global/github", upstream_name: "search_code", allowed: true, description: "Search for code in the repositories of GitHub." },
        { name: "create_issue", server: "global/github", upstream_name: "create_issue", allowed: true, description: "Open a new issue in a repository.\nGive the title and the body." },
        { name: "delete_repository", server: "global/github", upstream_name: "delete_repository", allowed: false, description: "Delete a repository." },
      ],
    },
  };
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

// shared returns the disk space of a template that shares its base image
// with the other templates.
function shared(gib: number) {
  return { disk_bytes: Math.round(gib * GiB), shared_bytes: 500 * MiB, shares: [{ id: "base", bytes: 500 * MiB }] };
}

function iso(now: number, minutesAgo: number): string {
  return new Date(now - minutesAgo * 60_000).toISOString();
}

/** kitType returns a capability type in full form. */
function kitType(short: string): string {
  return `com.docker.sandbox/${short}`;
}

/** demoKitCaps returns the capabilities of the demo kits, by reference. */
function demoKitCaps(): Record<string, api.KitCapability[]> {
  const cap = (kit: string, short: string, name: string, description: string, optional = false): api.KitCapability => ({
    claimed: true,
    kit,
    type: kitType(short),
    name,
    description,
    optional,
  });
  return {
    "ghcr.io/acme/kits/node-tools:1.4": [
      cap("ghcr.io/acme/kits/node-tools:1.4", "volume@1", "npm cache", "Keeps the npm cache between starts."),
      cap("ghcr.io/acme/kits/node-tools:1.4", "network-policy@2", "npm registry", "Allows registry.npmjs.org."),
      cap("ghcr.io/acme/kits/node-tools:1.4", "lifecycle@1", "install", "Installs Node.js and npm."),
    ],
    "ghcr.io/acme/kits/docker:2": [
      cap("ghcr.io/acme/kits/docker:2", "dockerd@1", "engine", "Runs a Docker engine in the sandbox."),
      cap("ghcr.io/acme/kits/docker:2", "port@1", "registry port", "Publishes port 5000 of the sandbox.", true),
    ],
    "ghcr.io/acme/kits/gh-cli:1": [
      cap("ghcr.io/acme/kits/gh-cli:1", "credential@1", "GitHub token", "Gives gh a placeholder for the GitHub token."),
      cap("ghcr.io/acme/kits/gh-cli:1", "open-url@1", "browser", "Opens login pages on the host.", true),
    ],
  };
}

/**
 * kitApproval returns a kit approval that waits: two kits with new
 * permissions, an optional capability and two kept volumes. With xss, the
 * probes are in every text field. Tests add it to approvals.
 */
export function kitApproval(now: number, opts: { id?: string; sandbox?: string; xss?: boolean } = {}): api.Approval {
  const x = opts.xss === true;
  return {
    id: opts.id ?? "ap-kit",
    kind: "kit" as api.ApprovalKind,
    sandbox: opts.sandbox ?? (x ? probes.bidi : "node-app"),
    host: "",
    port: 0,
    state: "pending" as api.ApprovalState,
    created_at: iso(now, 0.1),
    expires_at: new Date(now + 55_000).toISOString(),
    warning: x ? probes.script : "The kits ask for 3 new permissions.",
    kit: {
      identity: x ? probes.img : "sha256:9c1e5a0d7b3f2e8a",
      display_name: x ? probes.iframe : "Node tools + Docker engine",
      refs: x ? [probes.bidi, probes.link] : ["ghcr.io/acme/kits/node-tools:1.4", "ghcr.io/acme/kits/docker:2"],
      widenings: [
        { kind: "storage", type: "volume@1", detail: x ? probes.img : "/home/agent/.npm" },
        { kind: "network.runtime.allow", type: "network-policy@2", detail: x ? probes.bidi : "registry.npmjs.org:443" },
        {
          kind: "privileged",
          type: "dockerd@1",
          detail: x ? probes.svg : "Docker engine",
          warning: x ? probeText : "The Docker engine runs as root in the sandbox. Code in a container can reach all files of the sandbox.",
        },
      ],
      optional: [
        {
          claimed: true,
          type: kitType("port@1"),
          name: x ? probes.control : "registry port",
          description: x ? probes.zeroWidth : "Publishes port 5000 of the sandbox.",
          optional: true,
        },
      ],
      retained_volumes: [
        { name: "0123456789abcdef", path: x ? probes.iframe : "/home/agent/.npm", used_bytes: Math.round(1.5 * GiB) },
        { name: "fedcba9876543210", path: x ? probes.isolate : "/var/lib/docker" },
      ],
    },
  };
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
    template: { ref: agentRef(s.agent) },
    ...s,
  };
}

/** demoUsage returns 20 minutes of samples that end near the given values. */
function demoUsage(now: number, cpu: number, memory: number): UsagePoint[] {
  const n = 240;
  return Array.from({ length: n }, (_, i) => {
    const wave = Math.sin(i / 9) * 0.35 + Math.sin(i / 3.7) * 0.2;
    return {
      time: now - (n - 1 - i) * 5000,
      cpu_percent: Math.max(0.4, Math.min(100, cpu * (1 + wave * (1 - i / n)))),
      memory_bytes: Math.round(memory * (0.55 + (0.45 * i) / (n - 1) + Math.sin(i / 14) * 0.02 * (1 - i / n))),
      disk_bytes: Math.round((3.1 + (0.4 * i) / n) * GiB),
    };
  });
}

/** demoState returns the state of the scenario "demo". */
export function demoState(now: number): MockState {
  const sandboxes: api.Sandbox[] = [
    sandbox(now, {
      id: "sb-7f3a9c",
      checkpoints: 3,
      caches: { names: ["go" as api.PackageCacheName], scope: "project" as api.PackageCacheScope, project: "/home/dev/src/sandpit" },
      name: "claude-sandpit",
      agent: "claude",
      workspace: "/home/dev/src/sandpit",
      memory_usage_bytes: Math.round(1.4 * GiB),
      cpu_usage_ns: 812_000_000_000,
      services: ["anthropic", "github"],
      kit: { refs: ["ghcr.io/acme/kits/node-tools:1.4", "ghcr.io/acme/kits/docker:2"], phase: "runtime" as api.KitPhase },
      display: { width: 1280, height: 800 },
      agent_status: {
        state: "waiting-permission" as api.AgentState,
        source: "hook" as api.AgentStatusSource,
        guess: false,
        message: "Permission to use Bash",
        since: iso(now, 3),
      },
    }),
    sandbox(now, {
      id: "sb-2b81d0",
      checkpoints: 2,
      name: "codex-webapp",
      agent: "codex",
      backend: "libkrun",
      workspace: "/home/dev/src/webapp",
      mode: "review" as api.WorkspaceMode,
      review: { pending: 6, files: 5, checked_at: iso(now, 2) },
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
      clone: {
        path: "/workspace",
        ready: true,
        remote: "sandpit-gemini-docs",
        source: "/home/dev/src/docs",
        origin: "https://github.com/acme/docs.git",
        checked_at: iso(now, 12),
        unchecked: false,
        unfetched_commits: 0,
        unmerged_commits: 2,
        uncommitted_files: 1,
        stashes: 0,
      },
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
  const review = demoReview("codex-webapp", "/home/dev/src/webapp");
  return {
    scenario: "demo",
    daemonUp: true,
    socket: "unix:///run/user/1000/sandpit/sandpitd.sock",
    sandboxes,
    agents: [
      { name: "claude", description: "Claude Code", own: false, changed: false, error: "" },
      { name: "acme", description: "The agent of the Acme team", own: true, changed: false, error: "" },
    ],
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
      { time: iso(now, 1), sandbox: "sb-7f3a9c", host: "api.anthropic.com", port: 443, decision: "allow" as api.NetworkRecordDecision, path_type: "intercepted" as api.PathType, rule_id: "rule-1", method: "POST", path: "/v1/messages", status: 200, bytes_sent: 48_200, bytes_received: 212_000 },
      { time: iso(now, 2), sandbox: "sb-7f3a9c", host: "github.com", port: 443, decision: "allow" as api.NetworkRecordDecision, path_type: "transparent" as api.PathType, rule_id: "rule-2", bytes_sent: 9_100, bytes_received: 3_400_000 },
      { time: iso(now, 3), sandbox: "sb-2b81d0", host: "telemetry.example.com", port: 443, decision: "deny" as api.NetworkRecordDecision, path_type: "transparent" as api.PathType, rule_id: "rule-4", reason: "a rule denies the host" },
      { time: iso(now, 4), sandbox: "sb-2b81d0", host: "", ip: "203.0.113.7", port: 22, decision: "deny" as api.NetworkRecordDecision, path_type: "tcp" as api.PathType, rule_id: "builtin:default", reason: "no rule allows the address" },
      {
        time: iso(now, 5),
        sandbox: "sb-7f3a9c",
        host: "api.githubcopilot.com",
        port: 443,
        decision: "allow" as api.NetworkRecordDecision,
        path_type: "mcp" as api.PathType,
        rule_id: "mcp:global/github",
        kind: "mcp-call",
        mcp_server: "global/github",
        mcp_method: "tools/call",
        mcp_tool: "search_code",
        status: 200,
      },
      {
        time: iso(now, 4.5),
        sandbox: "sb-7f3a9c",
        host: "api.githubcopilot.com",
        port: 443,
        decision: "deny" as api.NetworkRecordDecision,
        path_type: "mcp" as api.PathType,
        rule_id: "mcp:global/github",
        kind: "mcp-call",
        mcp_server: "global/github",
        mcp_method: "tools/call",
        mcp_tool: "delete_repository",
        reason: "the definition of the MCP server blocks the tool",
      },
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
      { name: "anthropic", env: ["ANTHROPIC_API_KEY"], hosts: ["api.anthropic.com"], available: true, login_methods: ["browser", "manual"] as api.SecretLoginMethod[] },
      { name: "openai", env: ["OPENAI_API_KEY"], hosts: ["api.openai.com"], available: true, login_methods: ["browser", "device"] as api.SecretLoginMethod[] },
      { name: "github", env: ["GH_TOKEN", "GITHUB_TOKEN"], hosts: ["api.github.com", "github.com"], available: true },
    ],
    templates: [
      { id: "tpl-1", ref: agentRef("claude"), digest: "sha256:5f1c0d9e7a2b", agent: "claude", in_use: true, pulled_at: iso(now, 60 * 24), size_bytes: Math.round(1.2 * GiB), ...shared(1.6) },
      { id: "tpl-2", ref: agentRef("codex"), digest: "sha256:93ab21c4e8f0", agent: "codex", in_use: true, pulled_at: iso(now, 60 * 48), size_bytes: Math.round(1.1 * GiB), ...shared(1.5) },
      { id: "tpl-3", ref: baseImage, digest: "sha256:0c7e44d1b9aa", agent: "shell", in_use: false, pulled_at: iso(now, 60 * 72), size_bytes: 640 * MiB, ...shared(0.9) },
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
      features: ["official-templates", "agent-versions", "base-templates", "agent-run", "sensitive-folders", "agent-config", "package-caches"],
      paths: { daemon_log: "/home/dev/.local/state/sandpit/sandpitd.log", config: "/home/dev/.config/sandpit" },
      preset: "balanced" as api.Preset,
      approvals: { enabled: true, timeout_seconds: 60 },
      secret_store: "keychain",
      sandboxes_total: 4,
      sandboxes_running: 2,
      api_address: "unix:///run/user/1000/sandpit/sandpitd.sock",
      mcp: { gateway: true, servers: 5 },
      ssh_agent: {
        available: true,
        socket: "/run/user/1000/ssh-agent.sock",
        source: "SSH_AUTH_SOCK",
        keys: [
          { fingerprint: "SHA256:q2b7Xh0dT1", type: "ssh-ed25519", comment: "dev@laptop" },
          { fingerprint: "SHA256:Zk81mNw4Rs", type: "ecdsa-sha2-nistp256", comment: "deploy" },
        ],
      },
    },
    computer: { host: "", cpus: 8 },
    recentFolders: ["/home/dev/src/new-project"],
    folders: { "/home/dev": { home: true, repo: "" }, "/home/dev/docs": { repo: "" }, "/home/dev/src/webapp/web": { repo: "/home/dev/src/webapp" } },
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
    prefs: { update_channel: "stable", editor: "", editor_remote: true, notifications: true, start_at_login: false, close_to_tray: true, start_daemon: true, theme: "system" },
    prefsPath: "/home/dev/.config/sandpit/desktop.yaml",
    builds: [],
    diffs: { "sb-2b81d0": review.diff },
    patches: { "sb-2b81d0": review.patches },
    checkpoints: demoCheckpoints(now),
    beforeApply: {},
    caches: demoCaches(now),
    ports: {
      "sb-7f3a9c": [{ guest_port: 3000, host_port: 3000, host_ip: "127.0.0.1", protocol: "tcp" as api.PortProtocol, state: "listening" as api.PortState, connections: 1 }],
    },
    usage: { "sb-7f3a9c": demoUsage(now, 23.4, 1.4 * GiB), "sb-2b81d0": demoUsage(now, 61, 2.1 * GiB) },
    opened: [],
    clipboard: "npm test",
    execs: {},
    conversation: false,
    displays: {},
    displayState: {},
    budgets: {
      "sb-7f3a9c": { tokens: 40_000_000, period: "month" as api.BudgetPeriod, action: "alert" as api.BudgetAction },
      "sb-2b81d0": { cost_usd: 5, period: "month" as api.BudgetPeriod, action: "block" as api.BudgetAction },
    },
    usageRows: demoUsageRows(now),
    history: demoHistory(now),
    transcripts: { "3f9a2c41d0be": demoTranscript(now) },
    historyOld: false,
    tasks: demoTasks(now),
    sandboxLogs: demoLogs(now),
    settingKeys: demoSettingKeys(),
    saveFolder: "/home/dev/Documents",
    displayInput: { keys: [], clicks: [], cutText: 0 },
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
      releases_url: "https://github.com/itbm-labs/sandpit/releases",
    },
    kits: [
      {
        id: "kit-1",
        ref: "ghcr.io/acme/kits/node-tools:1.4",
        digest: "sha256:4b8e2f1c9a7d",
        kind: "workload" as api.KitKind,
        display_name: "Node tools",
        version: "1.4.0",
        description: "Node.js, npm and a cache for npm.",
        author: "Acme",
        capabilities: [kitType("volume@1"), kitType("network-policy@2"), kitType("lifecycle@1")],
        in_use: true,
        pulled_at: iso(now, 60 * 20),
        size_bytes: 220 * MiB,
      },
      {
        id: "kit-2",
        ref: "ghcr.io/acme/kits/docker:2",
        digest: "sha256:a91f03d4c2b7",
        kind: "mixin" as api.KitKind,
        display_name: "Docker engine",
        version: "2.0.1",
        capabilities: [kitType("dockerd@1"), kitType("port@1")],
        in_use: true,
        pulled_at: iso(now, 60 * 20),
        size_bytes: 310 * MiB,
      },
      {
        id: "kit-3",
        ref: "ghcr.io/acme/kits/gh-cli:1",
        digest: "sha256:77c0e5b2d9f1",
        kind: "mixin" as api.KitKind,
        capabilities: [kitType("credential@1"), kitType("open-url@1")],
        in_use: false,
        pulled_at: iso(now, 60 * 50),
        size_bytes: 40 * MiB,
      },
    ],
    kitCaps: demoKitCaps(),
    kitGrants: [
      {
        id: "grant-1",
        key: "ghcr.io/acme/kits/docker:2+ghcr.io/acme/kits/node-tools:1.4",
        identity: `ghcr.io/acme/kits/docker@sha256:${"a91f03d4c2b7".padEnd(64, "0")} + ghcr.io/acme/kits/node-tools@sha256:${"4b8e2f1c9a7d".padEnd(64, "0")}`,
        approved_at: iso(now, 60 * 19),
        rejected: [kitType("port@1")],
        surface: ["network.runtime.allow: registry.npmjs.org:443", "privileged: true", "storage: /home/agent/.npm, /var/lib/docker"],
      },
    ],
    volumes: [
      {
        name: "0123456789abcdef",
        sandbox: "claude-sandpit",
        path: "/home/agent/.npm",
        storage: "block" as api.VolumeStorage,
        used_bytes: 380 * MiB,
        size_bytes: 4 * GiB,
        in_use: true,
        owner: "ghcr.io/acme/kits/node-tools:1.4",
        created_at: iso(now, 60 * 19),
      },
      {
        name: "fedcba9876543210",
        sandbox: "old-builder",
        path: "/var/lib/docker",
        storage: "block" as api.VolumeStorage,
        used_bytes: Math.round(2.4 * GiB),
        size_bytes: 16 * GiB,
        in_use: false,
        owner: "ghcr.io/acme/kits/docker:2",
        created_at: iso(now, 60 * 24 * 6),
      },
    ],
    hostMounts: [
      {
        id: "hm-1",
        identity: "ghcr.io/acme/kits/gh-cli",
        path: "/home/agent/.config/gh",
        host_path: "/home/dev/.local/share/sandpit/host-mounts/hm-1",
        in_use: false,
        size_bytes: 12 * 1024,
      },
    ],
    kitBuilds: [],
    sandboxKits: {
      "sb-7f3a9c": {
        refs: ["ghcr.io/acme/kits/node-tools:1.4", "ghcr.io/acme/kits/docker:2"],
        phase: "runtime",
        retained_volumes: [{ name: "0123456789abcdef", path: "/home/agent/.npm", used_bytes: 380 * MiB }],
        surface: ["network.runtime.allow: registry.npmjs.org:443", "privileged: true", "storage: /home/agent/.npm, /var/lib/docker"],
      },
    },
    ...demoMcp(now),
    remote: {
      ssh: { enabled: true, socket: "/run/user/1000/sandpit/sandpitd-remote.sock" },
      tls: {
        enabled: true,
        listen: "0.0.0.0:7443",
        names: ["workstation.example.net", "192.0.2.10"],
        ca_sha256: "5f:3a:9c:12:e4:7b:08:aa:61:d2:4e:90:b3:1f:c7:55:2a:88:e0:6d:94:13:fb:72:0c:5e:a9:3d:47:b6:81:2c",
        server_not_after: new Date(now + 300 * 24 * 3600_000).toISOString(),
        custom: false,
      },
      http: { enabled: true, listen: "127.0.0.1:7780" },
    },
    tokens: [
      {
        id: "tok-1a2b3c",
        name: "laptop",
        scope: "admin" as api.TokenScope,
        description: "The laptop of the developer",
        created_at: iso(now, 60 * 24 * 40),
        last_used_at: iso(now, 12),
      },
      {
        id: "tok-4d5e6f",
        name: "ci-runner",
        scope: "run" as api.TokenScope,
        roots: ["/home/dev/src/webapp"],
        created_at: iso(now, 60 * 24 * 8),
        expires_at: new Date(now + 22 * 24 * 3600_000).toISOString(),
      },
      {
        id: "tok-7a8b9c",
        name: "dashboard",
        scope: "read" as api.TokenScope,
        ephemeral: true,
        created_at: iso(now, 30),
        expires_at: new Date(now - 3600_000).toISOString(),
      },
    ],
    orgPolicy: { state: "none" as api.OrgPolicyState, dir: "/etc/sandpit/org" },
    sinks: demoSinks(now),
    sinkHeaders: { otel: ["Authorization"] },
    plugins: demoPlugins(),
    ...demoHelpers(),
    jobs: [],
    jobRequests: {},
    jobError: null,
    jobHold: "",
    daemonStart: { running: false },
    startError: null,
    opDelay: 400,
    nextID: 100,
  };
}

/** demoSinks returns the event sinks of the demo: a file, an OTLP collector and a SIEM that refuses its credential. */
function demoSinks(now: number): api.EventSink[] {
  return [
    {
      name: "audit-file",
      type: "jsonl" as api.EventSinkType,
      format: "sandpit" as api.EventSinkFormat,
      state: "ok" as api.EventSinkState,
      locked: false,
      delivered: 18234,
      dropped: 0,
      failed: 0,
      queued: 0,
      last_success: iso(now, 0.2),
    },
    {
      name: "otel",
      type: "otlp" as api.EventSinkType,
      protocol: "http/protobuf" as api.EventSinkProtocol,
      format: "ocsf" as api.EventSinkFormat,
      state: "ok" as api.EventSinkState,
      locked: false,
      delivered: 9120,
      dropped: 0,
      failed: 3,
      queued: 2,
      last_success: iso(now, 0.5),
      types: ["network.decision", "approval.resolved", "alert"],
    },
    {
      name: "siem",
      type: "http" as api.EventSinkType,
      format: "ocsf" as api.EventSinkFormat,
      state: "failing" as api.EventSinkState,
      locked: false,
      delivered: 120,
      dropped: 40,
      failed: 14,
      queued: 512,
      last_success: iso(now, 90),
      last_error: "HTTP status 401: the collector refused the credential",
    },
  ];
}

/** demoPlugins returns the driver plug-ins of the demo: one that runs and one that failed. */
function demoPlugins(): api.DriverPlugin[] {
  return [
    {
      name: "firecracker",
      kind: "plugin",
      path: "/usr/local/lib/sandpit/plugins/sandpit-firecracker",
      sha256: "5c1f0d9e7a2b44e1c0d3f8a9b6e2d1c4a7f0e3b9d2c5a8f1e4b7d0c3a6f9e2b5",
      state: "running" as api.DriverPluginState,
      capabilities: ["exec", "ports", "snapshots"],
    },
    {
      name: "chv",
      kind: "plugin",
      path: "/usr/local/lib/sandpit/plugins/sandpit-chv",
      sha256: "93ab21c4e8f07d6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e3f2a",
      state: "failed" as api.DriverPluginState,
      error: "the plug-in stopped: exit status 1",
    },
  ];
}

/** demoHelpers returns the credential helpers of the demo and their keys. */
function demoHelpers(): Pick<MockState, "helpers" | "helperKeys"> {
  return {
    helpers: [
      { name: "1password", path: "/usr/local/bin/sandpit-credential-1password", version: "1.0.0" },
      { name: "pass", path: "/home/dev/.config/sandpit/helpers/sandpit-credential-pass", version: "1.2" },
      { name: "vault", path: "/usr/local/bin/sandpit-credential-vault", version: "1.0.0" },
    ],
    helperKeys: {
      pass: [{ key: "api/anthropic" }, { key: "work/jira", description: "The API token of Jira" }],
      vault: [
        { key: "secret/data/anthropic#api_key", description: "Anthropic API key" },
        { key: "secret/data/jira#token", description: "Jira token" },
      ],
    },
  };
}

/** orgPolicy returns an active organisation policy for the scenario "org". */
export function orgPolicy(now: number): api.OrgPolicy {
  return {
    state: "active" as api.OrgPolicyState,
    dir: "/etc/sandpit/org",
    name: "acme-engineering",
    serial: 7,
    key_id: "RWQf6LRCGA9i53mlYecO4IzT51TGPpvWucNSCh1CBM0QTaLn73Y7GFO3",
    issued: iso(now, 60 * 24 * 30),
    expires: new Date(now + 5 * 24 * 3600_000).toISOString(),
    mode: "closed" as api.OrgPolicyMode,
    max_preset: "balanced" as api.Preset,
    approvals: "off" as api.OrgSwitch,
    decision_hooks: 1,
    rules: [
      { id: "org-1", kind: "network" as api.RuleKind, decision: "allow" as api.RuleDecision, hosts: ["*.acme.example"], source: "org" as api.PolicyRuleSource, locked: true },
      { id: "org-2", kind: "network" as api.RuleKind, decision: "deny" as api.RuleDecision, hosts: ["pastebin.com"], source: "org" as api.PolicyRuleSource, locked: true },
    ],
    constraints: { helpers: ["pass", "vault"] },
  };
}

/**
 * orgState returns the scenario "org": the demo with an active
 * organisation policy. The policy is closed, limits the preset to
 * Balanced, turns the approvals off, adds two locked rules and an event
 * sink, and allows only two credential helpers.
 */
export function orgState(now: number): MockState {
  const s = demoState(now);
  s.scenario = "org";
  s.orgPolicy = orgPolicy(now);
  s.rules = [...(s.orgPolicy.rules ?? []).map((r) => ({ ...r })), ...s.rules];
  s.policy.approvals = { enabled: false, timeout_seconds: s.policy.approvals.timeout_seconds };
  s.sinks.unshift({
    name: "acme-siem",
    type: "http" as api.EventSinkType,
    format: "ocsf" as api.EventSinkFormat,
    state: "ok" as api.EventSinkState,
    locked: true,
    delivered: 2048,
    dropped: 0,
    failed: 0,
    queued: 0,
    last_success: iso(now, 0.1),
  });
  s.helpers = s.helpers.filter((h) => (s.orgPolicy.constraints?.helpers ?? []).includes(h.name));
  return s;
}

/** emptyState returns the scenario "empty": a new daemon with no sandboxes and no templates. */
export function emptyState(now: number): MockState {
  const s = demoState(now);
  s.scenario = "empty";
  s.sandboxes = [];
  s.templates = [];
  s.secrets = [];
  s.agents = [];
  s.cpu = {};
  s.approvals = [];
  s.queue.items = [];
  s.records = [];
  s.info.sandboxes_total = 0;
  s.info.sandboxes_running = 0;
  s.kits = [];
  s.kitGrants = [];
  s.volumes = [];
  s.hostMounts = [];
  s.sandboxKits = {};
  s.mcpServers = [];
  s.mcpStatus = {};
  s.mcpTools = {};
  s.usageRows = [];
  s.history = [];
  s.tasks.list = [];
  s.sandboxLogs = {};
  if (s.info.mcp) {
    s.info.mcp.servers = 0;
  }
  s.remote = { ssh: { enabled: false }, tls: { enabled: false, custom: false }, http: { enabled: false } };
  s.tokens = [];
  s.sinks = [];
  s.sinkHeaders = {};
  s.plugins = [];
  s.helpers = [];
  s.helperKeys = {};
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
  s.agents = [
    { name: "acme", description: probeText, own: true, changed: false, error: "" },
    { name: "broken", description: "", own: true, changed: false, error: probeText },
  ];
  const [a, b, c, d] = s.sandboxes;
  Object.assign(a, { name: probes.img, agent: probes.iframe, workspace: "/home/dev/" + probes.bidi, backend: probes.script });
  Object.assign(b, { name: probes.bidi, agent: probes.svg, workspace: "/home/dev/" + probes.iframe, warnings: [probes.script] });
  // The display of b fails with a message of the guest.
  b.display = { width: 1024, height: 768 };
  s.displayState[b.id] = { state: "failed", error: probeText };
  Object.assign(c, { name: probes.isolate, workspace: probes.control, state: probes.img });
  Object.assign(d, { name: probes.control + " " + probes.zeroWidth, error: probeText, agent: probes.link });
  s.cpu = { [a.id]: 12.5, [b.id]: 3 };
  for (const cp of Object.values(s.checkpoints).flat()) {
    Object.assign(cp, { name: probes.img, reason: probes.bidi, warnings: [probeText] });
  }
  for (const pc of s.caches) {
    Object.assign(pc, { name: probes.script, project: probes.bidi, sandboxes: [probes.img] });
  }
  s.usageRows = xssUsageRows(now);
  s.history = xssHistory(now);
  s.tasks = xssTasks(now);
  s.transcripts = { [s.history[0].id]: Object.values(probes).flatMap((text) => ["user", "agent", "tool", "result", "note"].map((kind) => ({ kind, text, tool: text }))) };
  s.sandboxLogs = xssLogs(now);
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
  const patch = `@@ -1,1 +1,4 @@ ${probes.img}\n-old\n+${probes.iframe}\n+${probes.script}\n+${probes.bidi}\n`;
  s.patches[b.id] = { [probes.img]: patch, [probes.bidi]: patch };
  s.info.version = probes.img;
  s.info.ssh_agent = { available: true, keys: [{ fingerprint: probes.img, type: probes.svg, comment: probes.bidi }, { comment: probes.iframe }] };
  s.recentFolders = ["/home/dev/" + probes.img, "/home/dev/" + probes.isolate];
  s.folders["/home/dev/part"] = { repo: "/home/dev/" + probes.script };
  // The kits, grants and storage of kits, with the probes.
  for (const k of s.kits) {
    k.display_name = probes.img;
    k.description = probeText;
    k.version = probes.bidi;
    k.capabilities = [probes.iframe, probes.control];
  }
  s.kits[2].ref = probes.svg;
  for (const caps of Object.values(s.kitCaps)) {
    for (const c of caps) {
      c.name = probes.script;
      c.description = probes.bidi;
      c.kit = probes.iframe;
    }
  }
  for (const g of s.kitGrants) {
    g.identity = probes.img;
    g.rejected = [probes.bidi];
    g.surface = [probes.iframe, probes.control];
  }
  for (const v of s.volumes) {
    v.path = probes.iframe;
    v.sandbox = probes.bidi;
  }
  for (const m of s.hostMounts) {
    m.path = probes.img;
    m.host_path = probes.bidi;
    m.identity = probes.script;
  }
  a.kit = { refs: [probes.img, probes.bidi], phase: probes.iframe as api.KitPhase };
  s.sandboxKits = {
    [a.id]: {
      refs: [probes.img, probes.bidi],
      phase: probes.iframe,
      retained_volumes: [{ name: probes.svg, path: probes.iframe, used_bytes: 1 }],
      surface: [probes.script, probes.control],
    },
  };
  // The MCP servers, their states and their tools, with the probes.
  for (const m of s.mcpServers) {
    m.url = m.url ? probes.link : "";
    m.command = (m.command ?? []).length > 0 ? [probes.img, probes.bidi] : [];
    m.headers = (m.headers ?? []).length > 0 ? [probes.iframe] : [];
    m.secrets = (m.secrets ?? []).length > 0 ? [probes.script] : [];
    m.client_id = m.oauth ? probes.svg : "";
    m.tools_deny = [probes.control];
  }
  s.mcpServers[3].scope = probes.bidi;
  s.mcpStatus[a.id] = {
    github: { tools: 3, error: probeText, helper: probes.iframe },
    sentry: { state: "failed", error: probes.img },
  };
  s.mcpTools[a.id] = [
    { name: probes.img, server: probes.bidi, upstream_name: probes.svg, allowed: true, description: probeText + "\n" + probes.control },
    { name: probes.script, server: probes.iframe, upstream_name: "", allowed: false, description: probes.link },
  ];
  s.records.push({
    time: iso(now, 7),
    sandbox: a.id,
    host: probes.iframe,
    port: 443,
    decision: "allow" as api.NetworkRecordDecision,
    path_type: "mcp" as api.PathType,
    rule_id: probes.svg,
    kind: "mcp-call",
    mcp_server: probes.bidi,
    mcp_method: probes.script,
    mcp_tool: probes.img,
  });
  s.update = {
    ...s.update,
    current: probes.script,
    message: probes.iframe,
    release: { version: probes.img, channel: probes.svg, notes: probeText + "\n" + probes.control, published_at: probes.bidi, size: 1 },
    can_install: false,
    install_note: probes.bidi,
    releases_url: probes.link,
  };
  s.remote = {
    ssh: { enabled: true, socket: probes.img },
    tls: { enabled: true, listen: probes.iframe, names: [probes.script, probes.bidi], ca_sha256: probes.svg, server_not_after: probes.control, custom: true },
    http: { enabled: true, listen: probes.img },
  };
  s.tokens = [
    { id: "tok-x1", name: probes.img, scope: probes.script as api.TokenScope, description: probeText, created_at: probes.bidi, expires_at: probes.iframe, roots: [probes.svg] },
    { id: "tok-x2", name: probes.isolate, scope: "admin" as api.TokenScope, description: probes.control, created_at: iso(now, 5), last_used_at: probes.link },
  ];
  // An organisation policy that has expired, with the probes in its text.
  s.orgPolicy = {
    state: "expired" as api.OrgPolicyState,
    dir: probes.img,
    name: probes.bidi,
    error: probeText,
    key_id: probes.iframe,
    expires: probes.script,
    serial: 3,
  };
  for (const sk of s.sinks) {
    sk.name = sk.name === "otel" ? probes.bidi : sk.name;
    sk.last_error = probeText;
    sk.types = [probes.img];
  }
  s.sinks.push({
    name: probes.img,
    type: probes.iframe as api.EventSinkType,
    format: probes.script as api.EventSinkFormat,
    state: probes.svg as api.EventSinkState,
    locked: true,
    last_error: probes.control,
    last_success: probes.link,
  });
  for (const p of s.plugins) {
    p.path = probes.img;
    p.sha256 = probes.bidi;
    p.error = probeText;
    p.capabilities = [probes.iframe, probes.control];
  }
  s.plugins.push({ name: probes.isolate, path: probes.script, sha256: probes.svg, state: probes.link as api.DriverPluginState });
  for (const h of s.helpers) {
    h.path = probes.iframe;
    h.version = probes.bidi;
  }
  s.helperKeys.pass = [
    { key: probes.img, description: probeText },
    { key: probes.isolate, description: probes.control },
  ];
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
    case "org":
      return orgState(now);
    default:
      return demoState(now);
  }
}
