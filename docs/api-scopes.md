# API token scopes

This page lists the token scope that each operation of the daemon API
needs. The command `make docs` writes this page from the
`x-sandpit-scope` field of each operation in `api/openapi.yaml`.

There are three scopes:

- `read`: read the state of the daemon and of the sandboxes.
- `run`: also make, start, stop and remove sandboxes, run commands
  and copy files.
- `admin`: also change the policy, the secrets, the tokens and the
  daemon settings, and answer approvals.

The order of the scopes is `read`, `run`, `admin`. A token can
use an operation when it has the scope of the operation or a higher scope.
A local request with no token has the `admin` scope. Some operations
also check their arguments. For example, a `run` token can publish a
port on a loopback address only.

| Operation | Method | Path | Scope |
|---|---|---|---|
| `listAgents` | GET | `/v1/agents` | `read` |
| `addAgent` | POST | `/v1/agents` | `admin` |
| `removeAgent` | DELETE | `/v1/agents/{name}` | `admin` |
| `getAgent` | GET | `/v1/agents/{name}` | `read` |
| `updateAgent` | POST | `/v1/agents/{name}/update` | `admin` |
| `listApprovals` | GET | `/v1/approvals` | `read` |
| `answerApproval` | POST | `/v1/approvals/{id}` | `admin` |
| `listPackageCaches` | GET | `/v1/caches` | `read` |
| `removePackageCache` | DELETE | `/v1/caches/{cache}` | `run` |
| `getEvents` | GET | `/v1/events` | `read` |
| `getExec` | GET | `/v1/execs/{id}` | `read` |
| `attachExec` | GET | `/v1/execs/{id}/attach` | `run` |
| `listGuardAlerts` | GET | `/v1/guard/alerts` | `read` |
| `deleteGuardAlert` | DELETE | `/v1/guard/alerts/{id}` | `admin` |
| `getGuardAlert` | GET | `/v1/guard/alerts/{id}` | `run` |
| `acceptGuardAlert` | POST | `/v1/guard/alerts/{id}/accept` | `admin` |
| `restoreGuardAlert` | POST | `/v1/guard/alerts/{id}/restore` | `admin` |
| `listHistory` | GET | `/v1/history` | `run` |
| `removeHistory` | DELETE | `/v1/history/{id}` | `run` |
| `getHistoryFiles` | GET | `/v1/history/{id}/files` | `run` |
| `restoreHistory` | POST | `/v1/history/{id}/restore` | `run` |
| `getHistoryTranscript` | GET | `/v1/history/{id}/transcript` | `run` |
| `listKits` | GET | `/v1/kits` | `read` |
| `listKitGrants` | GET | `/v1/kits/grants` | `read` |
| `putKitGrant` | PUT | `/v1/kits/grants` | `admin` |
| `deleteKitGrant` | DELETE | `/v1/kits/grants/{id}` | `admin` |
| `listHostMounts` | GET | `/v1/kits/host-mounts` | `read` |
| `removeHostMount` | DELETE | `/v1/kits/host-mounts/{id}` | `run` |
| `inspectKit` | POST | `/v1/kits/inspect` | `read` |
| `pullKit` | POST | `/v1/kits/pull` | `run` |
| `removeKit` | DELETE | `/v1/kits/{id}` | `run` |
| `listMcpServers` | GET | `/v1/mcp/servers` | `read` |
| `deleteMcpServer` | DELETE | `/v1/mcp/servers/{scope}/{name}` | `admin` |
| `getMcpServer` | GET | `/v1/mcp/servers/{scope}/{name}` | `read` |
| `putMcpServer` | PUT | `/v1/mcp/servers/{scope}/{name}` | `admin` |
| `approveMcpServer` | POST | `/v1/mcp/servers/{scope}/{name}/approve` | `admin` |
| `deleteMcpLogin` | DELETE | `/v1/mcp/servers/{scope}/{name}/login` | `admin` |
| `startMcpLogin` | POST | `/v1/mcp/servers/{scope}/{name}/login` | `admin` |
| `checkModel` | POST | `/v1/models/check` | `run` |
| `cancelOperation` | DELETE | `/v1/operations/{id}` | `run` |
| `getOperation` | GET | `/v1/operations/{id}` | `read` |
| `submitOperationCode` | POST | `/v1/operations/{id}/code` | `admin` |
| `getPolicy` | GET | `/v1/policy` | `read` |
| `updatePolicy` | PUT | `/v1/policy` | `admin` |
| `checkPolicy` | POST | `/v1/policy/check` | `read` |
| `listPolicyConnections` | GET | `/v1/policy/connections` | `read` |
| `listPolicyGroups` | GET | `/v1/policy/groups` | `read` |
| `getPolicyLog` | GET | `/v1/policy/log` | `read` |
| `getPolicyLogOCSF` | GET | `/v1/policy/log/ocsf` | `read` |
| `getOrgPolicy` | GET | `/v1/policy/org` | `read` |
| `reloadOrgPolicy` | POST | `/v1/policy/org/reload` | `admin` |
| `deletePolicyRules` | DELETE | `/v1/policy/rules` | `admin` |
| `listPolicyRules` | GET | `/v1/policy/rules` | `read` |
| `createPolicyRule` | POST | `/v1/policy/rules` | `admin` |
| `listSandboxes` | GET | `/v1/sandboxes` | `read` |
| `createSandbox` | POST | `/v1/sandboxes` | `run` |
| `importSandbox` | POST | `/v1/sandboxes/import` | `admin` |
| `checkSandboxImport` | POST | `/v1/sandboxes/import/check` | `admin` |
| `deleteSandbox` | DELETE | `/v1/sandboxes/{id}` | `run` |
| `getSandbox` | GET | `/v1/sandboxes/{id}` | `read` |
| `updateSandbox` | PATCH | `/v1/sandboxes/{id}` | `run` |
| `applySandboxChanges` | POST | `/v1/sandboxes/{id}/apply` | `run` |
| `createSandboxBranch` | POST | `/v1/sandboxes/{id}/branch` | `run` |
| `deleteSandboxBudget` | DELETE | `/v1/sandboxes/{id}/budget` | `run` |
| `getSandboxBudget` | GET | `/v1/sandboxes/{id}/budget` | `read` |
| `putSandboxBudget` | PUT | `/v1/sandboxes/{id}/budget` | `run` |
| `listCheckpoints` | GET | `/v1/sandboxes/{id}/checkpoints` | `read` |
| `createCheckpoint` | POST | `/v1/sandboxes/{id}/checkpoints` | `run` |
| `deleteCheckpoint` | DELETE | `/v1/sandboxes/{id}/checkpoints/{checkpoint}` | `run` |
| `getCheckpoint` | GET | `/v1/sandboxes/{id}/checkpoints/{checkpoint}` | `read` |
| `diffCheckpoint` | GET | `/v1/sandboxes/{id}/checkpoints/{checkpoint}/diff` | `run` |
| `restoreCheckpoint` | POST | `/v1/sandboxes/{id}/checkpoints/{checkpoint}/restore` | `run` |
| `checkSandboxClone` | POST | `/v1/sandboxes/{id}/clone/check` | `run` |
| `getSandboxDiff` | GET | `/v1/sandboxes/{id}/diff` | `read` |
| `getSandboxPatch` | GET | `/v1/sandboxes/{id}/diff/patch` | `run` |
| `postSandboxPatch` | POST | `/v1/sandboxes/{id}/diff/patch` | `run` |
| `getSandboxDisplay` | GET | `/v1/sandboxes/{id}/display` | `read` |
| `connectSandboxDisplay` | GET | `/v1/sandboxes/{id}/display/connect` | `run` |
| `createExec` | POST | `/v1/sandboxes/{id}/exec` | `run` |
| `exportSandbox` | GET | `/v1/sandboxes/{id}/export` | `admin` |
| `getSandboxExportManifest` | GET | `/v1/sandboxes/{id}/export/manifest` | `admin` |
| `getFiles` | GET | `/v1/sandboxes/{id}/files` | `run` |
| `putFiles` | PUT | `/v1/sandboxes/{id}/files` | `run` |
| `forkSandbox` | POST | `/v1/sandboxes/{id}/fork` | `run` |
| `checkSandboxGuards` | POST | `/v1/sandboxes/{id}/guard/check` | `run` |
| `connectSandboxPort` | GET | `/v1/sandboxes/{id}/guest-ports/{port}/connect` | `run` |
| `getSandboxKit` | GET | `/v1/sandboxes/{id}/kit` | `read` |
| `renewLease` | POST | `/v1/sandboxes/{id}/lease` | `run` |
| `getSandboxLogs` | GET | `/v1/sandboxes/{id}/logs` | `run` |
| `getSandboxMcp` | GET | `/v1/sandboxes/{id}/mcp` | `read` |
| `unpublishPort` | DELETE | `/v1/sandboxes/{id}/ports` | `run` |
| `listPorts` | GET | `/v1/sandboxes/{id}/ports` | `read` |
| `publishPort` | POST | `/v1/sandboxes/{id}/ports` | `run` |
| `recreateSandbox` | POST | `/v1/sandboxes/{id}/recreate` | `run` |
| `releaseBuilder` | POST | `/v1/sandboxes/{id}/release` | `run` |
| `restartSandbox` | POST | `/v1/sandboxes/{id}/restart` | `run` |
| `getSandboxSSH` | GET | `/v1/sandboxes/{id}/ssh` | `read` |
| `connectSandboxSSH` | GET | `/v1/sandboxes/{id}/ssh/connect` | `run` |
| `startSandbox` | POST | `/v1/sandboxes/{id}/start` | `run` |
| `stopSandbox` | POST | `/v1/sandboxes/{id}/stop` | `run` |
| `listSecretHelpers` | GET | `/v1/secret-helpers` | `read` |
| `listSecretHelperKeys` | GET | `/v1/secret-helpers/{name}/keys` | `admin` |
| `listSecrets` | GET | `/v1/secrets` | `read` |
| `deleteSecret` | DELETE | `/v1/secrets/{scope}/{name}` | `admin` |
| `putSecret` | PUT | `/v1/secrets/{scope}/{name}` | `admin` |
| `putSecretHelper` | PUT | `/v1/secrets/{scope}/{name}/helper` | `admin` |
| `startSecretLogin` | POST | `/v1/secrets/{scope}/{name}/login` | `admin` |
| `verifySecret` | POST | `/v1/secrets/{scope}/{name}/verify` | `admin` |
| `listServices` | GET | `/v1/services` | `read` |
| `listSkills` | GET | `/v1/skills` | `read` |
| `addSkill` | POST | `/v1/skills` | `admin` |
| `deleteSkill` | DELETE | `/v1/skills/{skill}` | `admin` |
| `clearBuildCache` | DELETE | `/v1/system/build-cache` | `admin` |
| `getDiskUsage` | GET | `/v1/system/df` | `read` |
| `getHealth` | GET | `/v1/system/health` | `read` |
| `getSystemInfo` | GET | `/v1/system/info` | `read` |
| `setLogLevel` | PUT | `/v1/system/log-level` | `admin` |
| `clearMirror` | DELETE | `/v1/system/mirror` | `admin` |
| `listDriverPlugins` | GET | `/v1/system/plugins` | `read` |
| `getDaemonProfile` | GET | `/v1/system/profile` | `admin` |
| `reloadDaemon` | POST | `/v1/system/reload` | `admin` |
| `getRemoteAccess` | GET | `/v1/system/remote` | `read` |
| `createTLSClient` | POST | `/v1/system/remote/tls-clients` | `admin` |
| `getDaemonSettings` | GET | `/v1/system/settings` | `read` |
| `updateDaemonSettings` | PUT | `/v1/system/settings` | `admin` |
| `listSettings` | GET | `/v1/system/settings/keys` | `admin` |
| `changeSettings` | PATCH | `/v1/system/settings/keys` | `admin` |
| `shutdownDaemon` | POST | `/v1/system/shutdown` | `admin` |
| `listEventSinks` | GET | `/v1/system/sinks` | `read` |
| `putEventSinkCredential` | PUT | `/v1/system/sinks/{name}/credential` | `admin` |
| `listTasks` | GET | `/v1/tasks` | `read` |
| `createTask` | POST | `/v1/tasks` | `run` |
| `deleteTask` | DELETE | `/v1/tasks/{task}` | `run` |
| `getTask` | GET | `/v1/tasks/{task}` | `read` |
| `getTaskDiff` | GET | `/v1/tasks/{task}/attempts/{attempt}/diff` | `run` |
| `getTaskLog` | GET | `/v1/tasks/{task}/attempts/{attempt}/log` | `run` |
| `pickTaskAttempt` | POST | `/v1/tasks/{task}/attempts/{attempt}/pick` | `run` |
| `stopTask` | POST | `/v1/tasks/{task}/stop` | `run` |
| `listTemplates` | GET | `/v1/templates` | `read` |
| `importTemplate` | POST | `/v1/templates/import` | `run` |
| `pruneTemplates` | POST | `/v1/templates/prune` | `run` |
| `pullTemplate` | POST | `/v1/templates/pull` | `run` |
| `pushTemplate` | POST | `/v1/templates/push` | `admin` |
| `saveTemplate` | POST | `/v1/templates/save` | `run` |
| `deleteTemplate` | DELETE | `/v1/templates/{id}` | `run` |
| `exportTemplate` | GET | `/v1/templates/{id}/archive` | `admin` |
| `listTokens` | GET | `/v1/tokens` | `admin` |
| `createToken` | POST | `/v1/tokens` | `admin` |
| `deleteToken` | DELETE | `/v1/tokens/{id}` | `admin` |
| `getUsage` | GET | `/v1/usage` | `read` |
| `listVolumes` | GET | `/v1/volumes` | `read` |
| `removeVolume` | DELETE | `/v1/volumes/{name}` | `run` |
