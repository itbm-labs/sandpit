package apispec

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/itbm-labs/sandpit/pkg/api/spec"
)

// scopeExtension is the OpenAPI extension that gives the token scope of
// an operation.
const scopeExtension = "x-sandpit-scope"

// scopes are the token scopes, from the lowest to the highest.
var scopes = []string{"read", "run", "admin"}

// wantScopes is the scope of each operation. A new operation must be
// added here and in api/openapi.yaml with the same scope.
var wantScopes = map[string][]string{
	"read": {
		"listSandboxes", "getSandbox", "getExec", "getSandboxDiff", "listPorts", "getOperation",
		"getPolicy", "listPolicyRules", "checkPolicy", "getPolicyLog", "listSecrets", "listServices",
		"listApprovals", "listTemplates", "getEvents", "getSystemInfo", "getHealth", "getDiskUsage",
		"getDaemonSettings",
		"listKits", "inspectKit", "listKitGrants", "listHostMounts", "listVolumes", "getSandboxKit",
		"getRemoteAccess", "listMcpServers", "getMcpServer", "getSandboxMcp", "getSandboxSSH",
		"getOrgPolicy", "getPolicyLogOCSF", "listEventSinks", "listSecretHelpers", "listDriverPlugins",
		"getSandboxDisplay", "listCheckpoints", "getCheckpoint", "listPackageCaches",
		"listTasks", "getTask",
		"listGuardAlerts", "listPolicyConnections", "listPolicyGroups", "listAgents", "getAgent",
		"getUsage", "getSandboxBudget",
		"listSkills",
	},
	"run": {
		"createSandbox", "deleteSandbox", "startSandbox", "stopSandbox", "restartSandbox", "updateSandbox", "checkSandboxClone", "getSandboxLogs", "pruneTemplates", "createExec", "attachExec",
		"getFiles", "putFiles", "getSandboxPatch", "postSandboxPatch", "applySandboxChanges",
		"createCheckpoint", "deleteCheckpoint", "restoreCheckpoint", "diffCheckpoint", "forkSandbox",
		"createSandboxBranch", "createTask", "deleteTask", "stopTask", "getTaskLog", "getTaskDiff", "pickTaskAttempt",
		"publishPort", "unpublishPort", "cancelOperation", "pullTemplate", "saveTemplate",
		"deleteTemplate",
		"pullKit", "removeKit", "removeHostMount", "removeVolume", "removePackageCache", "recreateSandbox", "importTemplate",
		"connectSandboxSSH",
		"connectSandboxDisplay", "connectSandboxPort", "renewLease", "releaseBuilder", "checkModel",
		"checkSandboxGuards", "getGuardAlert",
		"listHistory", "removeHistory", "getHistoryTranscript", "getHistoryFiles", "restoreHistory",
		"putSandboxBudget", "deleteSandboxBudget",
	},
	"admin": {
		"updatePolicy", "createPolicyRule", "deletePolicyRules", "putSecret", "deleteSecret", "verifySecret",
		"startSecretLogin", "submitOperationCode", "answerApproval", "clearMirror",
		"updateDaemonSettings", "shutdownDaemon", "reloadDaemon",
		"listSettings", "changeSettings", "setLogLevel",
		"addSkill", "deleteSkill",
		"putKitGrant", "deleteKitGrant", "listTokens", "createToken", "deleteToken", "createTLSClient",
		"getSandboxExportManifest", "exportSandbox", "checkSandboxImport", "importSandbox",
		"putMcpServer", "deleteMcpServer", "approveMcpServer", "startMcpLogin", "deleteMcpLogin",
		"reloadOrgPolicy", "putEventSinkCredential", "putSecretHelper", "listSecretHelperKeys",
		"getDaemonProfile", "clearBuildCache", "exportTemplate", "pushTemplate",
		"addAgent", "removeAgent", "updateAgent",
		"restoreGuardAlert", "acceptGuardAlert", "deleteGuardAlert",
	},
}

// scopedOp is one operation of the API and its scope.
type scopedOp struct {
	id, method, path, scope string
}

// readOnlyBodies are the operations that send a request body but change
// no state.
var readOnlyBodies = []string{"checkPolicy", "inspectKit", "checkModel"}

// scopedOps reads the operations from the spec of package spec, the
// same spec that the server uses. The list is sorted by path, then by
// method.
func scopedOps(t *testing.T) []scopedOp {
	t.Helper()
	doc, err := spec.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	return opsOf(t, doc)
}

// lowerFirst returns s with a lowercase first letter. The code generator
// starts each operationId of the embedded spec with an uppercase letter,
// and each operationId of api/openapi.yaml starts with a lowercase letter.
func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToLower(r)) + s[n:]
}

// opsOf returns the operations of doc, sorted by path, then by method.
func opsOf(t *testing.T, doc *openapi3.T) []scopedOp {
	t.Helper()
	var out []scopedOp
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			sc := ""
			if v, ok := op.Extensions[scopeExtension]; ok {
				s, isString := v.(string)
				if !isString {
					t.Errorf("%s %s (%s): %s is %T, not a string", method, path, op.OperationID, scopeExtension, v)
				}
				sc = s
			}
			out = append(out, scopedOp{id: lowerFirst(op.OperationID), method: method, path: path, scope: sc})
		}
	}
	slices.SortFunc(out, func(a, b scopedOp) int {
		if c := strings.Compare(a.path, b.path); c != 0 {
			return c
		}
		return strings.Compare(a.method, b.method)
	})
	return out
}

// TestEveryOperationHasScope checks that each operation has a valid
// x-sandpit-scope, and that the scope agrees with wantScopes.
func TestEveryOperationHasScope(t *testing.T) {
	want := map[string]string{}
	for sc, ids := range wantScopes {
		for _, id := range ids {
			if old, dup := want[id]; dup {
				t.Errorf("wantScopes has %s two times (%s and %s)", id, old, sc)
			}
			want[id] = sc
		}
	}
	seen := map[string]bool{}
	ops := scopedOps(t)
	if len(ops) == 0 {
		t.Fatal("the spec has no operations")
	}
	for _, op := range ops {
		if op.id == "" {
			t.Errorf("%s %s has no operationId", op.method, op.path)
			continue
		}
		seen[op.id] = true
		switch {
		case op.scope == "":
			t.Errorf("%s (%s %s) has no %s", op.id, op.method, op.path, scopeExtension)
		case !slices.Contains(scopes, op.scope):
			t.Errorf("%s (%s %s) has the scope %q, not read, run or admin", op.id, op.method, op.path, op.scope)
		case want[op.id] == "":
			t.Errorf("%s (%s %s) is not in wantScopes", op.id, op.method, op.path)
		case want[op.id] != op.scope:
			t.Errorf("%s (%s %s) has the scope %s, want %s", op.id, op.method, op.path, op.scope, want[op.id])
		}
	}
	for id := range want {
		if !seen[id] {
			t.Errorf("wantScopes has %s, but the spec has no such operation", id)
		}
	}
}

// TestEmbeddedScopes checks that the spec of package spec has the
// operations and the scopes of api/openapi.yaml. A difference means that
// pkg/api/spec/spec.gen.go is out of date: run make generate.
func TestEmbeddedScopes(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData(OpenAPI)
	if err != nil {
		t.Fatal(err)
	}
	file, embedded := opsOf(t, doc), scopedOps(t)
	if !slices.Equal(file, embedded) {
		t.Errorf("the spec in pkg/api/spec differs from api/openapi.yaml: run make generate\nfile:     %v\nembedded: %v", file, embedded)
	}
}

// TestScopesOfChanges checks some rules that the scope table must keep:
// each change of the policy, the secrets, the tokens, the agents or the
// daemon settings needs admin, and a read operation never changes state.
func TestScopesOfChanges(t *testing.T) {
	for _, op := range scopedOps(t) {
		change := op.method != "GET" && op.method != "HEAD" && !slices.Contains(readOnlyBodies, op.id)
		for _, prefix := range []string{"/v1/policy", "/v1/secrets", "/v1/tokens", "/v1/system/settings", "/v1/system/shutdown", "/v1/system/remote", "/v1/mcp", "/v1/agents"} {
			if change && strings.HasPrefix(op.path, prefix) && op.scope != "admin" {
				t.Errorf("%s (%s %s) changes state under %s, so it needs admin, not %s", op.id, op.method, op.path, prefix, op.scope)
			}
		}
		if op.scope == "read" && change {
			t.Errorf("%s (%s %s) has the scope read, but its method can change state", op.id, op.method, op.path)
		}
	}
}

// scopeDoc writes docs/api-scopes.md.
func scopeDoc(ops []scopedOp) []byte {
	var b bytes.Buffer
	b.WriteString(`# API token scopes

This page lists the token scope that each operation of the daemon API
needs. The command ` + "`make docs`" + ` writes this page from the
` + "`x-sandpit-scope`" + ` field of each operation in ` + "`api/openapi.yaml`" + `.

There are three scopes:

- ` + "`read`" + `: read the state of the daemon and of the sandboxes.
- ` + "`run`" + `: also make, start, stop and remove sandboxes, run commands
  and copy files.
- ` + "`admin`" + `: also change the policy, the secrets, the tokens and the
  daemon settings, and answer approvals.

The order of the scopes is ` + "`read`" + `, ` + "`run`" + `, ` + "`admin`" + `. A token can
use an operation when it has the scope of the operation or a higher scope.
A local request with no token has the ` + "`admin`" + ` scope. Some operations
also check their arguments. For example, a ` + "`run`" + ` token can publish a
port on a loopback address only.

| Operation | Method | Path | Scope |
|---|---|---|---|
`)
	for _, op := range ops {
		fmt.Fprintf(&b, "| `%s` | %s | `%s` | `%s` |\n", op.id, op.method, op.path, op.scope)
	}
	return b.Bytes()
}

// TestScopeDoc checks that docs/api-scopes.md agrees with the spec. Set
// SANDPIT_UPDATE_DOCS=1 to write the file again (make docs).
func TestScopeDoc(t *testing.T) {
	doc := scopeDoc(scopedOps(t))
	path := filepath.Join("..", "docs", "api-scopes.md")
	if os.Getenv("SANDPIT_UPDATE_DOCS") == "1" {
		if err := os.WriteFile(path, doc, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (run make docs)", path, err)
	}
	if !bytes.Equal(got, doc) {
		t.Fatalf("%s is out of date: run make docs", path)
	}
}

// TestNewWritesTakeIdempotencyKey checks that each POST and PUT of the
// kit, token, remote, move, MCP, organisation, sink and helper routes
// lists the Idempotency-Key parameter, as info.description promises.
func TestNewWritesTakeIdempotencyKey(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData(OpenAPI)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, id := range []string{
		"recreateSandbox", "checkSandboxImport", "importSandbox", "pullKit", "inspectKit",
		"putKitGrant", "createToken", "createTLSClient", "importTemplate", "putMcpServer",
		"approveMcpServer", "startMcpLogin", "reloadOrgPolicy", "putEventSinkCredential",
		"putSecretHelper",
	} {
		want[id] = false
	}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			if _, ok := want[op.OperationID]; !ok {
				continue
			}
			if method != "POST" && method != "PUT" {
				t.Errorf("%s is %s %s, not a POST or a PUT", op.OperationID, method, path)
			}
			for _, p := range op.Parameters {
				if p.Value != nil && p.Value.In == "header" && p.Value.Name == "Idempotency-Key" {
					want[op.OperationID] = true
				}
			}
		}
	}
	for id, ok := range want {
		if !ok {
			t.Errorf("%s does not list the Idempotency-Key parameter", id)
		}
	}
}
