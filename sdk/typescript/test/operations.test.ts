// This test calls each helper against a test server. It checks the method,
// the path, the query, the headers and the Idempotency-Key of each
// request, and that each operation of the API has a helper or is a stream
// operation.

import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { Sandpit, SandpitError, VERSION, operations, type Operation, type OperationId } from "../src/index.js";
import { json, startServer, type TestServer } from "./server.js";

interface Case {
  op: OperationId;
  status: number;
  call: (sp: Sandpit) => Promise<unknown>;
  path: string;
  query?: string;
  body?: unknown;
}

// The stream operations: events, attach, SSH, display, ports, files and logs. The
// cases below leave them out. The stream tests (streams.test.ts, logs.test.ts
// and others) test them.
const streamOperations: OperationId[] = [
  "attachExec",
  "connectSandboxDisplay",
  "connectSandboxPort",
  "connectSandboxSSH",
  "getEvents",
  "getFiles",
  "getSandboxLogs",
  "putFiles",
];

// readAll reads a stream to the end.
async function readAll(stream: ReadableStream<Uint8Array>): Promise<string> {
  return new Response(stream).text();
}

const tar = new Uint8Array([1, 2, 3, 4]);

// The operations that accept an Idempotency-Key, but whose helper sends
// none, as in the Go SDK: the answer has a secret value, or the body is a
// stream.
const noKey: OperationId[] = ["createToken", "createTLSClient", "importSandbox", "importTemplate"];

const cases: Case[] = [
  { op: "listSandboxes", status: 200, call: (s) => s.listSandboxes({ agent: "claude", label: ["a=b", "c=d"] }), path: "/v1/sandboxes", query: "agent=claude&label=a%3Db&label=c%3Dd" },
  { op: "getSandbox", status: 200, call: (s) => s.getSandbox("a b/c"), path: "/v1/sandboxes/a%20b%2Fc" },
  { op: "createSandbox", status: 202, call: (s) => s.createSandbox({ agent: "shell" }), path: "/v1/sandboxes", body: { agent: "shell" } },
  { op: "startSandbox", status: 202, call: (s) => s.startSandbox("sb1"), path: "/v1/sandboxes/sb1/start" },
  { op: "stopSandbox", status: 202, call: (s) => s.stopSandbox("sb1", { timeout: 7 }), path: "/v1/sandboxes/sb1/stop", query: "timeout=7" },
  { op: "restartSandbox", status: 202, call: (s) => s.restartSandbox("sb1", { timeout: 7 }), path: "/v1/sandboxes/sb1/restart", query: "timeout=7" },
  { op: "updateSandbox", status: 200, call: (s) => s.updateSandbox("sb1", { resources: { cpus: 4 }, remove_env: ["A"] }), path: "/v1/sandboxes/sb1", body: { resources: { cpus: 4 }, remove_env: ["A"] } },
  { op: "deleteSandbox", status: 202, call: (s) => s.removeSandbox("sb1", { force: true, worktree: true }), path: "/v1/sandboxes/sb1", query: "force=true&worktree=true" },
  { op: "checkSandboxClone", status: 200, call: (s) => s.checkSandboxClone("sb1"), path: "/v1/sandboxes/sb1/clone/check" },
  { op: "recreateSandbox", status: 202, call: (s) => s.recreateSandbox("sb1", {}), path: "/v1/sandboxes/sb1/recreate", body: {} },
  { op: "getSandboxKit", status: 200, call: (s) => s.sandboxKit("sb1"), path: "/v1/sandboxes/sb1/kit" },
  { op: "getSandboxMcp", status: 200, call: (s) => s.sandboxMCP("sb1", { tools: true }), path: "/v1/sandboxes/sb1/mcp", query: "tools=true" },
  { op: "getSandboxSSH", status: 200, call: (s) => s.sandboxSSH("sb1"), path: "/v1/sandboxes/sb1/ssh" },
  { op: "getSandboxDisplay", status: 200, call: (s) => s.sandboxDisplay("sb1"), path: "/v1/sandboxes/sb1/display" },
  { op: "getSandboxExportManifest", status: 200, call: (s) => s.exportManifest("sb1"), path: "/v1/sandboxes/sb1/export/manifest" },
  { op: "exportSandbox", status: 200, call: (s) => s.exportSandbox("sb 1", { template: false, disk: "disk-image" }).then(readAll), path: "/v1/sandboxes/sb%201/export", query: "template=false&disk=disk-image" },
  { op: "importSandbox", status: 202, call: (s) => s.importSandbox(tar, { name: "n", workspace: "/w", backend: "gvisor", dropMounts: true, allowSensitiveFolders: true, start: true }), path: "/v1/sandboxes/import", query: "name=n&workspace=%2Fw&backend=gvisor&drop_mounts=true&allow_sensitive_folders=true&start=true" },
  { op: "checkSandboxImport", status: 200, call: (s) => s.checkImport({ manifest: {} as never }), path: "/v1/sandboxes/import/check" },
  { op: "createExec", status: 201, call: (s) => s.createExec("sb1", { cmd: ["true"] }), path: "/v1/sandboxes/sb1/exec", body: { cmd: ["true"] } },
  { op: "getExec", status: 200, call: (s) => s.getExec("ex1"), path: "/v1/execs/ex1" },
  { op: "listPorts", status: 200, call: (s) => s.listPorts("sb1"), path: "/v1/sandboxes/sb1/ports" },
  { op: "publishPort", status: 201, call: (s) => s.publishPort("sb1", { guest_port: 80, host_port: 8080 }), path: "/v1/sandboxes/sb1/ports", body: { guest_port: 80, host_port: 8080 } },
  { op: "unpublishPort", status: 204, call: (s) => s.unpublishPort("sb1", 8080, { hostIP: "::1" }), path: "/v1/sandboxes/sb1/ports", query: "host_port=8080&host_ip=%3A%3A1" },
  { op: "getSandboxDiff", status: 200, call: (s) => s.sandboxDiff("sb1", { paths: ["a", "b c"], stat: true, git: true, ignored: true }), path: "/v1/sandboxes/sb1/diff", query: "path=a&path=b%20c&stat=true&git=true&ignored=true" },
  { op: "getSandboxPatch", status: 200, call: (s) => s.sandboxPatchText("sb1", { paths: ["a"], context: 5, binary: true, ignored: true }), path: "/v1/sandboxes/sb1/diff/patch", query: "path=a&context=5&binary=true&ignored=true" },
  { op: "postSandboxPatch", status: 200, call: (s) => s.sandboxPatchText("sb1", { expect: [{ path: "a", sha256: "x" } as never], context: 1, binary: true, ignored: true }), path: "/v1/sandboxes/sb1/diff/patch", body: { expect: [{ path: "a", sha256: "x" }], context: 1, binary: true, ignored: true } },
  { op: "applySandboxChanges", status: 200, call: (s) => s.applySandboxChanges("sb1", { all: true } as never), path: "/v1/sandboxes/sb1/apply", body: { all: true } },
  { op: "listCheckpoints", status: 200, call: (s) => s.listCheckpoints("sb1"), path: "/v1/sandboxes/sb1/checkpoints" },
  { op: "getCheckpoint", status: 200, call: (s) => s.getCheckpoint("sb1", "a b"), path: "/v1/sandboxes/sb1/checkpoints/a%20b" },
  { op: "createCheckpoint", status: 202, call: (s) => s.createCheckpoint("sb1", { name: "good", parts: ["disk"] }), path: "/v1/sandboxes/sb1/checkpoints", body: { name: "good", parts: ["disk"] } },
  { op: "restoreCheckpoint", status: 202, call: (s) => s.restoreCheckpoint("sb1", "latest"), path: "/v1/sandboxes/sb1/checkpoints/latest/restore", body: {} },
  { op: "deleteCheckpoint", status: 200, call: (s) => s.removeCheckpoint("sb1", "good"), path: "/v1/sandboxes/sb1/checkpoints/good" },
  { op: "diffCheckpoint", status: 200, call: (s) => s.diffCheckpoint("sb1", "good", { to: "latest", parts: ["disk", "workspace"], patch: true }), path: "/v1/sandboxes/sb1/checkpoints/good/diff", query: "to=latest&parts=disk&parts=workspace&patch=true" },
  { op: "forkSandbox", status: 202, call: (s) => s.forkSandbox("sb1", { name: "two", worktree: "try" }), path: "/v1/sandboxes/sb1/fork", body: { name: "two", worktree: "try" } },
  { op: "renewLease", status: 204, call: (s) => s.renewLease("sb1", "abc"), path: "/v1/sandboxes/sb1/lease", body: { lease_id: "abc" } },
  { op: "releaseBuilder", status: 202, call: (s) => s.releaseBuilder("sb1", "abc", { keep: true }), path: "/v1/sandboxes/sb1/release", body: { lease_id: "abc", keep: true } },
  { op: "getOperation", status: 200, call: (s) => s.getOperation("op1"), path: "/v1/operations/op1" },
  { op: "cancelOperation", status: 202, call: (s) => s.cancelOperation("op1"), path: "/v1/operations/op1" },
  { op: "submitOperationCode", status: 200, call: (s) => s.submitOperationCode("op1", "c0de"), path: "/v1/operations/op1/code", body: { code: "c0de" } },
  { op: "getPolicy", status: 200, call: (s) => s.getPolicy(), path: "/v1/policy" },
  { op: "updatePolicy", status: 200, call: (s) => s.updatePolicy({ preset: "standard" } as never), path: "/v1/policy", body: { preset: "standard" } },
  { op: "listPolicyRules", status: 200, call: (s) => s.listPolicyRules({ sandbox: "sb1" }), path: "/v1/policy/rules", query: "sandbox=sb1" },
  { op: "createPolicyRule", status: 201, call: (s) => s.createPolicyRule({ decision: "allow", kind: "network", hosts: ["x.test"] }), path: "/v1/policy/rules" },
  { op: "deletePolicyRules", status: 204, call: (s) => s.deletePolicyRules({ id: "r1" }), path: "/v1/policy/rules", query: "id=r1" },
  { op: "checkPolicy", status: 200, call: (s) => s.checkPolicy({ host: "x.test" } as never), path: "/v1/policy/check", body: { host: "x.test" } },
  { op: "getPolicyLogOCSF", status: 200, call: (s) => s.policyLogOCSF({ sandbox: "sb1", decision: "deny", limit: 2 }).then(readAll), path: "/v1/policy/log/ocsf", query: "sandbox=sb1&decision=deny&limit=2" },
  { op: "getPolicyLog", status: 200, call: (s) => s.policyLog({ limit: 3, host: "x.test", rule: "r1" }), path: "/v1/policy/log", query: "limit=3&host=x.test&rule=r1" },
  { op: "listPolicyGroups", status: 200, call: (s) => s.policyGroups(), path: "/v1/policy/groups" },
  { op: "listPolicyConnections", status: 200, call: (s) => s.policyConnections({ sandbox: "sb1" }), path: "/v1/policy/connections", query: "sandbox=sb1" },
  { op: "listSecrets", status: 200, call: (s) => s.listSecrets(), path: "/v1/secrets" },
  { op: "putSecret", status: 200, call: (s) => s.putSecret("global", "anthropic", "v1"), path: "/v1/secrets/global/anthropic", body: { value: "v1" } },
  { op: "verifySecret", status: 200, call: (s) => s.verifySecret("account_work", "github"), path: "/v1/secrets/account_work/github/verify" },
  { op: "deleteSecret", status: 204, call: (s) => s.deleteSecret("global", "anthropic"), path: "/v1/secrets/global/anthropic" },
  { op: "startSecretLogin", status: 202, call: (s) => s.startSecretLogin("global", "github", {} as never), path: "/v1/secrets/global/github/login" },
  { op: "putSecretHelper", status: 200, call: (s) => s.setSecretHelper("global", "x", { helper: "h", key: "k" } as never), path: "/v1/secrets/global/x/helper" },
  { op: "listSecretHelpers", status: 200, call: (s) => s.secretHelpers(), path: "/v1/secret-helpers" },
  { op: "listSecretHelperKeys", status: 200, call: (s) => s.secretHelperKeys("h1"), path: "/v1/secret-helpers/h1/keys" },
  { op: "listServices", status: 200, call: (s) => s.listServices(), path: "/v1/services" },
  { op: "listApprovals", status: 200, call: (s) => s.listApprovals(), path: "/v1/approvals" },
  { op: "answerApproval", status: 200, call: (s) => s.answerApproval("ap1", { decision: "allow", scope: "once" }), path: "/v1/approvals/ap1" },
  { op: "listAgents", status: 200, call: (s) => s.listAgents({ check: true }), path: "/v1/agents", query: "check=true" },
  { op: "updateAgent", status: 202, call: (s) => s.updateAgent("a/b", { version: "1.2.3" }), path: "/v1/agents/a%2Fb/update", body: { version: "1.2.3" } },
  { op: "listTemplates", status: 200, call: (s) => s.listTemplates(), path: "/v1/templates" },
  { op: "pullTemplate", status: 202, call: (s) => s.pullTemplate("ghcr.io/x/y:1"), path: "/v1/templates/pull", body: { ref: "ghcr.io/x/y:1" } },
  { op: "importTemplate", status: 202, call: (s) => s.importTemplate(tar, { format: "oci-layout", tag: "t:1" }), path: "/v1/templates/import", query: "format=oci-layout&tag=t%3A1" },
  { op: "saveTemplate", status: 202, call: (s) => s.saveTemplate({ sandbox: "sb1", tag: "t:1" } as never), path: "/v1/templates/save" },
  { op: "exportTemplate", status: 200, call: (s) => s.exportTemplate("ghcr.io/x/y:1").then(readAll), path: "/v1/templates/ghcr.io%2Fx%2Fy%3A1/archive" },
  { op: "pushTemplate", status: 202, call: (s) => s.pushTemplate("t:1", "ghcr.io/x/y:1"), path: "/v1/templates/push", body: { template: "t:1", destination: "ghcr.io/x/y:1" } },
  { op: "deleteTemplate", status: 204, call: (s) => s.deleteTemplate("t1"), path: "/v1/templates/t1" },
  { op: "pruneTemplates", status: 200, call: (s) => s.pruneTemplates({ all: true, dryRun: true }), path: "/v1/templates/prune", body: { all: true, dry_run: true } },
  { op: "getSystemInfo", status: 200, call: (s) => s.systemInfo(), path: "/v1/system/info" },
  { op: "getHealth", status: 200, call: (s) => s.health(), path: "/v1/system/health" },
  { op: "getDiskUsage", status: 200, call: (s) => s.diskUsage(), path: "/v1/system/df" },
  { op: "getDaemonProfile", status: 200, call: (s) => s.daemonProfile({ kind: "cpu", seconds: 5 }).then(readAll), path: "/v1/system/profile", query: "kind=cpu&seconds=5" },
  { op: "clearBuildCache", status: 200, call: (s) => s.clearBuildCache(), path: "/v1/system/build-cache" },
  { op: "clearMirror", status: 200, call: (s) => s.clearMirror(), path: "/v1/system/mirror" },
  { op: "getDaemonSettings", status: 200, call: (s) => s.daemonSettings(), path: "/v1/system/settings" },
  { op: "updateDaemonSettings", status: 200, call: (s) => s.updateDaemonSettings({ backend: "gvisor" } as never), path: "/v1/system/settings" },
  { op: "listSettings", status: 200, call: (s) => s.settings(), path: "/v1/system/settings/keys" },
  { op: "changeSettings", status: 200, call: (s) => s.changeSettings({ unset: ["docker"] }), path: "/v1/system/settings/keys" },
  { op: "setLogLevel", status: 200, call: (s) => s.setLogLevel("debug"), path: "/v1/system/log-level" },
  { op: "reloadDaemon", status: 200, call: (s) => s.reloadDaemon(), path: "/v1/system/reload" },
  { op: "shutdownDaemon", status: 202, call: (s) => s.shutdownDaemon(), path: "/v1/system/shutdown" },
  { op: "getRemoteAccess", status: 200, call: (s) => s.remoteAccess(), path: "/v1/system/remote" },
  { op: "createTLSClient", status: 201, call: (s) => s.createTLSClient({ name: "laptop" } as never), path: "/v1/system/remote/tls-clients" },
  { op: "listEventSinks", status: 200, call: (s) => s.eventSinks(), path: "/v1/system/sinks" },
  { op: "putEventSinkCredential", status: 204, call: (s) => s.putEventSinkCredential("otlp", { value: "v" } as never), path: "/v1/system/sinks/otlp/credential" },
  { op: "listDriverPlugins", status: 200, call: (s) => s.driverPlugins(), path: "/v1/system/plugins" },
  { op: "listSkills", status: 200, call: (s) => s.listSkills(), path: "/v1/skills" },
  { op: "addSkill", status: 200, call: (s) => s.addSkill(tar, { source: "/s", scope: "project", workspace: "/w", agents: ["claude", "codex"], replace: true }), path: "/v1/skills", query: "source=%2Fs&scope=project&workspace=%2Fw&agents=claude%2Ccodex&replace=true" },
  { op: "deleteSkill", status: 204, call: (s) => s.removeSkill("pdf", { scope: "project", workspace: "/w" }), path: "/v1/skills/pdf", query: "scope=project&workspace=%2Fw" },
  { op: "getAgent", status: 200, call: (s) => s.agent("claude"), path: "/v1/agents/claude" },
  { op: "addAgent", status: 201, call: (s) => s.addAgent({ definition: "version: 1", replace: true }), path: "/v1/agents", body: { definition: "version: 1", replace: true } },
  { op: "removeAgent", status: 204, call: (s) => s.removeAgent("mine"), path: "/v1/agents/mine" },
  { op: "checkModel", status: 200, call: (s) => s.checkModel({ agent: "claude", model: { provider: "ollama" }, list_only: true }), path: "/v1/models/check", body: { agent: "claude", model: { provider: "ollama" }, list_only: true } },
  { op: "listKits", status: 200, call: (s) => s.listKits(), path: "/v1/kits" },
  { op: "pullKit", status: 202, call: (s) => s.pullKit("ghcr.io/x/kit:1"), path: "/v1/kits/pull", body: { ref: "ghcr.io/x/kit:1" } },
  { op: "inspectKit", status: 200, call: (s) => s.inspectKit({ ref: "k" } as never), path: "/v1/kits/inspect" },
  { op: "removeKit", status: 204, call: (s) => s.removeKit("k1"), path: "/v1/kits/k1" },
  { op: "listKitGrants", status: 200, call: (s) => s.listKitGrants(), path: "/v1/kits/grants" },
  { op: "putKitGrant", status: 200, call: (s) => s.putKitGrant({ kit: "k" } as never), path: "/v1/kits/grants" },
  { op: "deleteKitGrant", status: 204, call: (s) => s.deleteKitGrant("g1"), path: "/v1/kits/grants/g1" },
  { op: "listHostMounts", status: 200, call: (s) => s.listHostMounts({ ref: "k" }), path: "/v1/kits/host-mounts", query: "ref=k" },
  { op: "removeHostMount", status: 204, call: (s) => s.removeHostMount("m1"), path: "/v1/kits/host-mounts/m1" },
  { op: "listVolumes", status: 200, call: (s) => s.listVolumes({ sandbox: "sb1" }), path: "/v1/volumes", query: "sandbox=sb1" },
  { op: "listPackageCaches", status: 200, call: (s) => s.listPackageCaches(), path: "/v1/caches" },
  { op: "createSandboxBranch", status: 202, call: (s) => s.createBranch("sb1", { branch: "fix" }), path: "/v1/sandboxes/sb1/branch", body: { branch: "fix" } },
  { op: "listTasks", status: 200, call: (s) => s.listTasks(), path: "/v1/tasks" },
  { op: "getTask", status: 200, call: (s) => s.getTask("a b"), path: "/v1/tasks/a%20b" },
  { op: "createTask", status: 201, call: (s) => s.createTask({ prompt: "p", count: 2, sandbox: { agent: "claude" } }), path: "/v1/tasks", body: { prompt: "p", count: 2, sandbox: { agent: "claude" } } },
  { op: "stopTask", status: 200, call: (s) => s.stopTask("t1", { attempt: 2 }), path: "/v1/tasks/t1/stop", query: "attempt=2" },
  { op: "deleteTask", status: 204, call: (s) => s.removeTask("t1", { force: true }), path: "/v1/tasks/t1", query: "force=true" },
  { op: "pickTaskAttempt", status: 200, call: (s) => s.pickTaskAttempt("t1", 2, { branch: "fix" }), path: "/v1/tasks/t1/attempts/2/pick", body: { branch: "fix" } },
  { op: "getTaskLog", status: 200, call: (s) => s.taskLog("a b", 2, { check: true, offset: 10 }).then(readAll), path: "/v1/tasks/a%20b/attempts/2/log", query: "check=true&offset=10" },
  { op: "getTaskDiff", status: 200, call: (s) => s.taskDiff("t1", 2, { to: 3 }).then(readAll), path: "/v1/tasks/t1/attempts/2/diff", query: "to=3" },
  { op: "removePackageCache", status: 204, call: (s) => s.removePackageCache("npm-1"), path: "/v1/caches/npm-1" },
  { op: "removeVolume", status: 204, call: (s) => s.removeVolume("v1", { sandbox: "sb1" }), path: "/v1/volumes/v1", query: "sandbox=sb1" },
  { op: "listHistory", status: 200, call: (s) => s.listHistory({ workspace: "/w", agent: "claude" }), path: "/v1/history", query: "workspace=%2Fw&agent=claude" },
  { op: "removeHistory", status: 204, call: (s) => s.removeHistory("h1"), path: "/v1/history/h1" },
  { op: "getHistoryTranscript", status: 200, call: (s) => s.historyTranscript("h 1").then(readAll), path: "/v1/history/h%201/transcript" },
  { op: "getHistoryFiles", status: 200, call: (s) => s.historyFiles("h1").then(readAll), path: "/v1/history/h1/files" },
  { op: "restoreHistory", status: 204, call: (s) => s.restoreHistory("h1", "sb1"), path: "/v1/history/h1/restore", body: { sandbox: "sb1" } },
  { op: "getUsage", status: 200, call: (s) => s.usage({ by: "model", sandbox: "sb1" }), path: "/v1/usage", query: "by=model&sandbox=sb1" },
  { op: "getSandboxBudget", status: 200, call: (s) => s.sandboxBudget("sb1"), path: "/v1/sandboxes/sb1/budget" },
  { op: "putSandboxBudget", status: 200, call: (s) => s.putSandboxBudget("sb1", { tokens: 1000, action: "block" }), path: "/v1/sandboxes/sb1/budget", body: { tokens: 1000, action: "block" } },
  { op: "deleteSandboxBudget", status: 200, call: (s) => s.deleteSandboxBudget("sb1"), path: "/v1/sandboxes/sb1/budget" },
  { op: "checkSandboxGuards", status: 200, call: (s) => s.checkSandboxGuards("sb1"), path: "/v1/sandboxes/sb1/guard/check" },
  { op: "listGuardAlerts", status: 200, call: (s) => s.listGuardAlerts({ sandbox: "sb1", closed: true }), path: "/v1/guard/alerts", query: "sandbox=sb1&closed=true" },
  { op: "getGuardAlert", status: 200, call: (s) => s.guardAlert("g-1"), path: "/v1/guard/alerts/g-1" },
  { op: "restoreGuardAlert", status: 200, call: (s) => s.restoreGuardAlert("g-1"), path: "/v1/guard/alerts/g-1/restore" },
  { op: "acceptGuardAlert", status: 200, call: (s) => s.acceptGuardAlert("g-1"), path: "/v1/guard/alerts/g-1/accept" },
  { op: "deleteGuardAlert", status: 204, call: (s) => s.deleteGuardAlert("g-1"), path: "/v1/guard/alerts/g-1" },
  { op: "listTokens", status: 200, call: (s) => s.listTokens(), path: "/v1/tokens" },
  { op: "createToken", status: 201, call: (s) => s.createToken({ name: "ci", scope: "read" } as never), path: "/v1/tokens" },
  { op: "deleteToken", status: 204, call: (s) => s.deleteToken("ci"), path: "/v1/tokens/ci" },
  { op: "listMcpServers", status: 200, call: (s) => s.listMCPServers({ scope: "global" }), path: "/v1/mcp/servers", query: "scope=global" },
  { op: "getMcpServer", status: 200, call: (s) => s.mcpServer("global", "gh"), path: "/v1/mcp/servers/global/gh" },
  { op: "putMcpServer", status: 200, call: (s) => s.putMCPServer("global", "gh", {} as never), path: "/v1/mcp/servers/global/gh" },
  { op: "deleteMcpServer", status: 204, call: (s) => s.deleteMCPServer("global", "gh"), path: "/v1/mcp/servers/global/gh" },
  { op: "approveMcpServer", status: 200, call: (s) => s.approveMCPServer("global", "gh"), path: "/v1/mcp/servers/global/gh/approve" },
  { op: "startMcpLogin", status: 202, call: (s) => s.startMCPLogin("global", "gh", {} as never), path: "/v1/mcp/servers/global/gh/login" },
  { op: "deleteMcpLogin", status: 204, call: (s) => s.deleteMCPLogin("global", "gh"), path: "/v1/mcp/servers/global/gh/login" },
  { op: "getOrgPolicy", status: 200, call: (s) => s.orgPolicy(), path: "/v1/policy/org" },
  { op: "reloadOrgPolicy", status: 200, call: (s) => s.reloadOrgPolicy(), path: "/v1/policy/org/reload" },
];

describe("helpers", () => {
  let srv: TestServer;
  let sp: Sandpit;
  let status = 200;

  beforeAll(async () => {
    srv = await startServer();
    srv.handler = (req, res) => {
      if (status === 204) {
        res.writeHead(204);
        res.end();
      } else if (req.url.includes("/diff/patch")) {
        res.writeHead(status, { "content-type": "text/x-diff; charset=utf-8" });
        res.end("diff --git a/a b/a\n");
      } else {
        json(res, status, { items: [], freed_bytes: 1 });
      }
    };
    sp = Sandpit.connect({ host: srv.host, token: "sandpit_test" });
  });

  afterAll(async () => {
    await sp?.close();
    await srv?.close();
  });

  it("cover each operation of the API", () => {
    const ids = Object.keys(operations) as OperationId[];
    const covered = new Set(cases.map((c) => c.op));
    expect(covered.size).toBe(cases.length);
    for (const id of ids) {
      expect(covered.has(id) || streamOperations.includes(id), `operation ${id} has no helper`).toBe(true);
    }
    for (const id of streamOperations) {
      expect(covered.has(id)).toBe(false);
      expect(ids).toContain(id);
    }
  });

  for (const c of cases) {
    it(`${c.op} sends ${operations[c.op].method} ${operations[c.op].path}`, async () => {
      status = c.status;
      const before = srv.requests.length;
      await c.call(sp);
      expect(srv.requests.length).toBe(before + 1);
      const req = srv.requests[before];
      const info = operations[c.op];
      expect(req.method).toBe(info.method);
      const [path, query = ""] = req.url.split("?");
      expect(path).toBe(c.path);
      if (c.query !== undefined) {
        expect(query).toBe(c.query);
      }
      if (c.body !== undefined) {
        expect(JSON.parse(req.body)).toEqual(c.body);
      }
      expect(req.headers.authorization).toBe("Bearer sandpit_test");
      expect(req.headers["user-agent"]).toBe(`sandpit-ts/${VERSION}`);
      const key = req.headers["idempotency-key"];
      const wantKey = info.idempotencyKey && !noKey.includes(c.op);
      if (wantKey) {
        expect(key).toMatch(/^[0-9a-f]{32}$/);
      } else {
        expect(key).toBeUndefined();
      }
    });
  }

  it("send the definition of a custom secret, with and without the value", async () => {
    status = 200;
    const before = srv.requests.length;
    await sp.putCustomSecret("global", "x", "v1", { hosts: ["*.example.com"], places: ["header"] });
    await sp.redefineCustomSecret("global", "x", { places: ["body"] });
    const got = srv.requests.slice(before);
    expect(got.map((r) => `${r.method} ${r.url}`)).toEqual(["PUT /v1/secrets/global/x", "PUT /v1/secrets/global/x"]);
    expect(got.map((r) => JSON.parse(r.body) as unknown)).toEqual([
      { value: "v1", custom: { hosts: ["*.example.com"], places: ["header"] } },
      { value: "", keep_value: true, custom: { places: ["body"] } },
    ]);
  });

  it("send a tar stream with its content type", async () => {
    status = 202;
    const before = srv.requests.length;
    const chunks = [new TextEncoder().encode("part one "), new TextEncoder().encode("part two")];
    const body = new ReadableStream<Uint8Array>({
      pull(c) {
        const next = chunks.shift();
        if (next) {
          c.enqueue(next);
        } else {
          c.close();
        }
      },
    });
    const op = await sp.importSandbox(body);
    expect(op).toEqual({ items: [], freed_bytes: 1 });
    const req = srv.requests[before];
    expect(req.url).toBe("/v1/sandboxes/import");
    expect(req.headers["content-type"]).toBe("application/x-tar");
    expect(req.body).toBe("part one part two");
    async function* gen(): AsyncGenerator<Uint8Array> {
      yield new TextEncoder().encode("image");
    }
    await sp.importTemplate(gen(), { format: "docker-archive" });
    expect(srv.requests[before + 1].url).toBe("/v1/templates/import?format=docker-archive");
    expect(srv.requests[before + 1].body).toBe("image");
  });

  it("ask for JSON lines in policyLogOCSF", async () => {
    status = 200;
    const before = srv.requests.length;
    await readAll(await sp.policyLogOCSF());
    expect(srv.requests[before].url).toBe("/v1/policy/log/ocsf");
    expect(srv.requests[before].headers.accept).toBe("application/x-ndjson");
  });

  it("refuse a template import format that is not known, with no request", async () => {
    const before = srv.requests.length;
    const err = await sp.importTemplate(tar, { format: "tar\n" as never }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(TypeError);
    expect((err as Error).message).toBe('the template import format must be docker-archive or oci-layout, not "tar\\n"');
    expect(srv.requests.length).toBe(before);
  });

  it("give the error of a stream operation", async () => {
    status = 409;
    const errs = await Promise.all([
      sp.exportSandbox("sb1").catch((e: unknown) => e),
      sp.importSandbox(tar).catch((e: unknown) => e),
      sp.policyLogOCSF().catch((e: unknown) => e),
    ]);
    for (const err of errs) {
      expect(err).toBeInstanceOf(SandpitError);
      expect((err as SandpitError).status).toBe(409);
    }
  });

  it("send the Idempotency-Key of the caller", async () => {
    status = 202;
    const before = srv.requests.length;
    await sp.startSandbox("sb1", { idempotencyKey: "my-key-1" });
    expect(srv.requests[before].headers["idempotency-key"]).toBe("my-key-1");
  });

  it("send start_agent only when the caller sets it", async () => {
    status = 202;
    const before = srv.requests.length;
    await sp.startSandbox("sb1");
    await sp.startSandbox("sb1", { startAgent: false });
    expect(srv.requests.slice(before).map((r) => r.url.split("?")[1] ?? "")).toEqual(["", "start_agent=false"]);
  });
});

describe("wait", () => {
  let srv: TestServer;

  beforeAll(async () => {
    srv = await startServer();
  });

  afterAll(async () => {
    await srv?.close();
  });

  // answers makes the server give one answer after the other.
  const answers = (list: Partial<Operation>[]) => {
    srv.requests.length = 0;
    srv.handler = (_req, res) => {
      const next = list[Math.min(srv.requests.length, list.length) - 1];
      json(res, 200, { id: "op-1", kind: "sandbox.start", state: "running", created_at: "2026-01-01T00:00:00Z", ...next });
    };
  };

  it("follows the revision of the operation", async () => {
    answers([{ revision: 2 }, { revision: 4, progress: "unpack" }, { revision: 5, state: "succeeded" }]);
    // The poll interval of an hour would stop the test.
    const sp = Sandpit.connect({ host: srv.host, pollInterval: { first: 3_600_000, longest: 3_600_000 } });
    try {
      const seen: string[] = [];
      const op = await sp.wait("op-1", { onProgress: (o) => seen.push(`${o.state} ${o.progress ?? ""}`) });
      expect(op.state).toBe("succeeded");
      expect(seen).toEqual(["running ", "running unpack", "succeeded "]);
      expect(srv.requests.map((r) => r.url.split("?")[1])).toEqual([
        "wait=30&revision=0",
        "wait=30&revision=2",
        "wait=30&revision=4",
      ]);
    } finally {
      await sp.close();
    }
  });

  // An older daemon gives no revision. A daemon that stops answers at once
  // with the same revision.
  it.each([{}, { revision: 1 }])("polls a daemon that does not wait: %o", async (a) => {
    answers([a, a, a, { ...a, state: "succeeded" }]);
    const sp = Sandpit.connect({ host: srv.host, pollInterval: { first: 50, longest: 50 } });
    try {
      const start = performance.now();
      expect((await sp.wait("op-1")).state).toBe("succeeded");
      expect(performance.now() - start).toBeGreaterThanOrEqual(90);
      expect(srv.requests.length).toBe(4);
    } finally {
      await sp.close();
    }
  });
});
