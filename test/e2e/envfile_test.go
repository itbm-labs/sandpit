//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// envOutcome is the JSON result of "sandpit env up" and "sandpit env down".
type envOutcome struct {
	File  string `json:"file"`
	Items []struct {
		Key         string   `json:"key"`
		Name        string   `json:"name"`
		State       string   `json:"state"`
		Action      string   `json:"action"`
		Setup       int      `json:"setup"`
		Warnings    []string `json:"warnings"`
		MCPApproval []string `json:"mcp_approval"`
		Error       string   `json:"error"`
	} `json:"items"`
}

// actions returns "key=action" for each item.
func (o envOutcome) actions() []string {
	var out []string
	for _, it := range o.Items {
		out = append(out, it.Key+"="+it.Action)
	}
	return out
}

// envRun runs "sandpit --format json env ARGS..." and returns the result
// and the JSON output. It fails the test when the exit code is not want.
func (d *Daemon) envRun(t testing.TB, o RunOptions, want int, args ...string) (Result, envOutcome) {
	t.Helper()
	r := d.RunWith(t, o, append([]string{"--format", "json", "env"}, args...)...)
	if r.Code != want {
		t.Fatalf("exit code %d, want %d: %s", r.Code, want, r)
	}
	var out envOutcome
	if strings.TrimSpace(r.Stdout) != "" {
		if err := json.Unmarshal([]byte(r.Stdout), &out); err != nil {
			t.Fatalf("read the JSON output: %v\n%s", err, r)
		}
	}
	return r, out
}

// envRules returns the hosts of the env rules of the sandbox name, one
// item for each rule.
func envRules(t testing.TB, d *Daemon, name string) []string {
	t.Helper()
	rules, err := d.Client().ListPolicyRules(Context(t), &api.ListPolicyRulesParams{Sandbox: &name})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rules {
		if r.Source == api.PolicyRuleSourceEnv && str(r.Sandbox) == name {
			out = append(out, strings.Join(r.Hosts, ","))
		}
	}
	slices.Sort(out)
	return out
}

// envMCP returns the MCP server definitions in the scope of the sandbox
// name, as "name source approved X-Team" for each definition.
func envMCP(t testing.TB, d *Daemon, name string) []string {
	t.Helper()
	list, err := d.Client().ListMCPServers(Context(t), &api.ListMcpServersParams{Scope: ptr("sandbox:" + name)})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range list {
		team := ""
		if m.Headers != nil {
			team = (*m.Headers)["X-Team"]
		}
		out = append(out, fmt.Sprintf("%s %s %t %s", str(m.Name), str((*string)(m.Source)), m.Approved != nil && *m.Approved, team))
	}
	slices.Sort(out)
	return out
}

// TestEnvFile checks "sandpit env up" and "sandpit env down" with a
// sandpit.yaml file of two sandboxes against the real daemon:
//   - a new file asks before the first up (--no-input gives exit code 125),
//     and the terminal asks for the custom secret value with no echo;
//   - up makes the sandboxes with the labels, the env rules (the same host
//     in two forms makes one rule), the port, the custom secret and the
//     setup line, and the rule and the secret work in the sandbox;
//   - a second up changes nothing, and the setup runs one time only, also
//     after down and up;
//   - a changed file asks again; up then adds the new rule;
//   - a user rule with the other decision for the same host gives a
//     conflict;
//   - a changed create-time field gives a drift warning;
//   - the MCP server of the file becomes a definition with the source env
//     in the scope of web only. It waits for an approval, keeps the
//     approval while the file does not change it, and waits again after
//     a change;
//   - down stops the sandboxes and keeps the MCP server definitions, and
//     down --rm removes the sandboxes with their env rules, the secrets
//     of their scope and their MCP server definitions.
func TestEnvFile(t *testing.T) {
	d, f := netDaemon(t, nil)
	c := d.Client()
	ws := NewWorkspace(t)
	file := filepath.Join(ws, "sandpit.yaml")
	webName, dbName := UniqueName("envweb"), UniqueName("envdb")
	d.CleanupSandbox(t, webName)
	d.CleanupSandbox(t, dbName)
	hostPort := freeHostPort(t, "127.0.0.1")
	secret := fakeSecret("e2e-env-")
	setupFile := filepath.Join(ws, "setup-runs.txt")
	// mcpTeam is the value of the header X-Team of the MCP server of the
	// file. A change of it changes the definition.
	mcpTeam := "web"

	// write writes the file with the allow hosts of web and an extra key
	// of web.
	write := func(allow, extra string) {
		t.Helper()
		writeFile(t, file, fmt.Sprintf(`version: 1
mcp:
  servers:
    - name: tracker
      url: https://mcp.example.test/mcp
      headers: {X-Team: %s}
sandboxes:
  web:
    agent: shell
    name: %s
    template: %q
    ports: ["%d:8000"]
    network:
      allow: [%s]
    secrets:
      custom:
        tok: {host: example.com, env: [TOK]}
    setup:
      - echo ran >> setup-runs.txt
%s  db:
    agent: shell
    name: %s
    template: %q
    mode: mountless
    mcp: []
`, mcpTeam, webName, Template(), hostPort, allow, extra, dbName, Template()))
	}
	setupRuns := func() int {
		t.Helper()
		return strings.Count(readFile(t, setupFile), "ran\n")
	}
	write(`example.com, "Example.COM."`, "")

	// A new file: with no terminal, up shows the plan, stops with exit
	// code 125 and changes nothing.
	r, _ := d.envRun(t, RunOptions{}, 125, "up", "--no-input", "-f", file)
	for _, want := range []string{"Plan for " + file + " (you did not accept this file before)", "web: create the sandbox " + webName,
		`! define the custom secret tok for the host "example.com"`, "sandpit env up --yes -f " + file,
		"! define the MCP server tracker (new; it waits for an approval with sandpit mcp approve)",
		"! MCP server tracker: connects to https://mcp.example.test"} {
		if !strings.Contains(r.Stderr, want) {
			t.Errorf("no %q in stderr:\n%s", want, r.Stderr)
		}
	}
	labels := []string{"io.sandpit.env.file=" + file}
	if list, err := c.ListSandboxes(Context(t), &api.ListSandboxesParams{Label: &labels}); err != nil || len(list) != 0 {
		t.Fatalf("sandboxes after an up with no answer: %v %v", list, err)
	}

	// In a terminal, up asks to trust the file, and asks for the value of
	// the custom secret with no echo.
	tm := d.StartTerm(t, "env", "up", "-f", file)
	tm.Expect("Apply this plan, and trust this version of the file? [y/N] ", time.Minute)
	tm.Send("y\n")
	tm.Expect(`Value of the custom secret tok for the host "example.com" (entry web) (no echo): `, time.Minute)
	tm.Send(secret + "\n")
	if code := tm.Wait(5 * time.Minute); code != 0 {
		t.Fatalf("env up in a terminal: exit code %d\n%s", code, tm.Output())
	}
	if strings.Contains(tm.Output(), secret) {
		t.Fatalf("the terminal shows the secret value:\n%s", tm.Output())
	}
	for _, want := range []string{"web: Running setup line 1 of 1", "created",
		"the MCP server tracker waits for an approval. Check it and approve it with: sandpit mcp approve tracker --sandbox " + webName} {
		if !strings.Contains(tm.Output(), want) {
			t.Errorf("no %q in the output of env up:\n%s", want, tm.Output())
		}
	}

	// The sandboxes, labels, rules, port, secret and setup.
	web := d.Inspect(t, webName)
	if web.State != api.SandboxStateRunning || web.Labels == nil || (*web.Labels)["io.sandpit.env.file"] != file || (*web.Labels)["io.sandpit.env.key"] != "web" {
		t.Fatalf("sandbox web: state %s, labels %v", web.State, web.Labels)
	}
	db := d.Inspect(t, dbName)
	if db.State != api.SandboxStateRunning || db.Mode != api.Mountless || db.Labels == nil || (*db.Labels)["io.sandpit.env.key"] != "db" {
		t.Fatalf("sandbox db: state %s, mode %s, labels %v", db.State, db.Mode, db.Labels)
	}
	if got := envRules(t, d, webName); !slices.Equal(got, []string{"example.com"}) {
		t.Errorf("env rules of web: %v, want one rule for example.com", got)
	}
	if p := findPort(d.portList(t, webName), hostPort); p == nil || p.GuestPort != 8000 {
		t.Errorf("published port %d of web: %+v", hostPort, p)
	}
	if n := setupRuns(); n != 1 {
		t.Errorf("the setup ran %d times, want 1", n)
	}
	secrets, err := c.ListSecrets(Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(secrets, func(s api.Secret) bool {
		return s.Scope == webName && s.Name == "tok" && s.Kind == api.SecretKindCustom
	}) {
		t.Errorf("no custom secret tok in the scope %s: %+v", webName, secrets)
	}
	// The env rule allows example.com for web only, and the gateway puts
	// the value of the secret in place of the placeholder.
	before := len(f.RequestsTo("example.com"))
	d.wantStatus(t, webName, fetch{URL: "https://example.com/env-file", Headers: []string{"Authorization: Bearer $TOK"}}, http.StatusOK)
	seen := f.RequestsTo("example.com")
	if len(seen) <= before || seen[len(seen)-1].Header.Get("Authorization") != "Bearer "+secret {
		t.Errorf("FakeNet did not get the secret value from web (%d requests)", len(seen)-before)
	}
	d.wantStatus(t, dbName, fetch{URL: "https://example.com/env-file-db"}, http.StatusForbidden)

	// The MCP server is a definition with the source env in the scope of
	// web, and it waits for an approval. db selects no MCP server.
	if got := envMCP(t, d, webName); !slices.Equal(got, []string{"tracker env false web"}) {
		t.Errorf("MCP servers of web: %v", got)
	}
	if got := envMCP(t, d, dbName); len(got) != 0 {
		t.Errorf("MCP servers of db: %v", got)
	}

	// A second up (from the folder of the file, with no -f) asks nothing
	// and changes nothing, with and without --yes. The MCP server still
	// waits for an approval.
	for _, args := range [][]string{{"up", "--yes"}, {"up"}} {
		_, out := d.envRun(t, RunOptions{Dir: ws}, 0, args...)
		if got := out.actions(); !slices.Equal(got, []string{"web=unchanged", "db=unchanged"}) || out.File != file ||
			!slices.Equal(out.Items[0].MCPApproval, []string{"tracker"}) {
			t.Errorf("%v again: %v (file %s) %+v", args, got, out.File, out.Items)
		}
	}
	if n := setupRuns(); n != 1 {
		t.Errorf("the setup ran %d times after the second up, want 1", n)
	}

	// After the approval, up keeps the definition and its approval.
	if _, err := c.ApproveMCPServer(Context(t), webName, "tracker"); err != nil {
		t.Fatal(err)
	}
	_, out := d.envRun(t, RunOptions{}, 0, "up", "-f", file)
	if got := out.actions(); !slices.Equal(got, []string{"web=unchanged", "db=unchanged"}) || len(out.Items[0].MCPApproval) != 0 {
		t.Errorf("up after the approval: %v %+v", got, out.Items)
	}
	if got := envMCP(t, d, webName); !slices.Equal(got, []string{"tracker env true web"}) {
		t.Errorf("MCP servers of web after the approval: %v", got)
	}

	// A changed file asks again. A change of the MCP server needs a new
	// approval.
	mcpTeam = "api"
	write(`example.com, "Example.COM.", example.net`, "")
	r, _ = d.envRun(t, RunOptions{}, 125, "up", "-f", file)
	for _, want := range []string{"(the file changed after you accepted it)", `! add the env rule: allow network "example.net"`,
		"! define the MCP server tracker (changed; it waits for an approval with sandpit mcp approve)"} {
		if !strings.Contains(r.Stderr, want) {
			t.Errorf("no %q in the stderr of the changed file:\n%s", want, r.Stderr)
		}
	}
	if got := envRules(t, d, webName); !slices.Equal(got, []string{"example.com"}) {
		t.Errorf("the rules changed with no answer: %v", got)
	}
	if got := envMCP(t, d, webName); !slices.Equal(got, []string{"tracker env true web"}) {
		t.Errorf("the MCP servers changed with no answer: %v", got)
	}
	_, out = d.envRun(t, RunOptions{}, 0, "up", "--yes", "-f", file)
	if got := out.actions(); !slices.Equal(got, []string{"web=updated", "db=unchanged"}) ||
		!slices.Equal(out.Items[0].MCPApproval, []string{"tracker"}) {
		t.Errorf("up of the changed file: %v %+v", got, out.Items)
	}
	if got := envRules(t, d, webName); !slices.Equal(got, []string{"example.com", "example.net"}) {
		t.Errorf("env rules after the change: %v", got)
	}
	if got := envMCP(t, d, webName); !slices.Equal(got, []string{"tracker env false api"}) {
		t.Errorf("MCP servers of web after the change: %v", got)
	}

	// A user rule that denies a host of the file in the same scope gives a
	// conflict. After the removal of the user rule, up adds the env rule.
	deny, err := c.CreatePolicyRule(Context(t), api.PolicyRuleCreate{Decision: api.RuleDecisionDeny, Kind: api.Network, Hosts: []string{"blocked.example"}, Sandbox: &webName})
	if err != nil {
		t.Fatal(err)
	}
	write(`example.com, example.net, blocked.example`, "")
	r, out = d.envRun(t, RunOptions{}, 125, "up", "--yes", "-f", file)
	if !strings.Contains(r.Stderr, "remove that rule first") || len(out.Items) != 2 || out.Items[0].Action != "failed" {
		t.Errorf("up with a conflict: %v\n%s", out.actions(), r.Stderr)
	}
	if err := c.DeletePolicyRules(Context(t), api.DeletePolicyRulesParams{Id: &deny.Id}); err != nil {
		t.Fatal(err)
	}
	_, out = d.envRun(t, RunOptions{}, 0, "up", "-f", file)
	if got := out.actions(); !slices.Equal(got, []string{"web=updated", "db=unchanged"}) {
		t.Errorf("up after the removal of the user rule: %v", got)
	}
	if got := envRules(t, d, webName); !slices.Equal(got, []string{"blocked.example", "example.com", "example.net"}) {
		t.Errorf("env rules after the conflict: %v", got)
	}

	// A create-time field that is not the same gives a drift warning.
	write(`example.com, example.net, blocked.example`, "    shadows: [node_modules]\n")
	r, out = d.envRun(t, RunOptions{}, 0, "up", "--yes", "-f", file)
	if !strings.Contains(r.Stderr, "drift: shadows is none in the sandbox, and node_modules in the file. Recreate the sandbox to change it") {
		t.Errorf("no drift warning:\n%s", r.Stderr)
	}
	if got := out.actions(); !slices.Equal(got, []string{"web=unchanged", "db=unchanged"}) || len(out.Items[0].Warnings) == 0 {
		t.Errorf("up with drift: %v %+v", got, out.Items)
	}

	// Down stops the sandboxes, and keeps the MCP server definitions. Up
	// starts them again, and the setup does not run again.
	_, out = d.envRun(t, RunOptions{}, 0, "down", "-f", file)
	if got := out.actions(); !slices.Equal(got, []string{"web=stopped", "db=stopped"}) {
		t.Errorf("down: %v", got)
	}
	for _, name := range []string{webName, dbName} {
		if sb := d.Inspect(t, name); sb.State != api.SandboxStateStopped {
			t.Errorf("sandbox %s is %s after down", name, sb.State)
		}
	}
	if got := envMCP(t, d, webName); !slices.Equal(got, []string{"tracker env false api"}) {
		t.Errorf("MCP servers of web after down: %v", got)
	}
	_, out = d.envRun(t, RunOptions{}, 0, "up", "-f", file)
	if got := out.actions(); !slices.Equal(got, []string{"web=started", "db=started"}) {
		t.Errorf("up after down: %v", got)
	}
	if n := setupRuns(); n != 1 {
		t.Errorf("the setup ran %d times after down and up, want 1", n)
	}

	// Down --rm asks. Then it removes the sandboxes, and the daemon
	// removes their env rules and the secrets of their scope.
	r, _ = d.envRun(t, RunOptions{}, 125, "down", "--rm", "--no-input", "-f", file)
	if !strings.Contains(r.Stderr, "sandpit env down --rm --yes") {
		t.Errorf("stderr of down --rm with no answer:\n%s", r.Stderr)
	}
	if sb := d.Inspect(t, webName); sb.Id != web.Id {
		t.Fatalf("down --rm with no answer changed web: %+v", sb)
	}
	_, out = d.envRun(t, RunOptions{}, 0, "down", "--rm", "--yes", "-f", file)
	if got := out.actions(); !slices.Equal(got, []string{"web=removed", "db=removed"}) {
		t.Errorf("down --rm: %v", got)
	}
	if list, err := c.ListSandboxes(Context(t), &api.ListSandboxesParams{Label: &labels}); err != nil || len(list) != 0 {
		t.Errorf("sandboxes after down --rm: %v %v", list, err)
	}
	if got := envRules(t, d, webName); len(got) != 0 {
		t.Errorf("env rules after down --rm: %v", got)
	}
	if got := envMCP(t, d, webName); len(got) != 0 {
		t.Errorf("MCP servers of web after down --rm: %v", got)
	}
	if secrets, err = c.ListSecrets(Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, s := range secrets {
		if s.Scope == webName {
			t.Errorf("secret %s of the scope %s stays after down --rm", s.Name, webName)
		}
	}
	_, out = d.envRun(t, RunOptions{}, 0, "down", "-f", file)
	if got := out.actions(); !slices.Equal(got, []string{"web=missing", "db=missing"}) {
		t.Errorf("down with no sandboxes: %v", got)
	}

	// No log has the secret value.
	if strings.Contains(d.Log(), secret) {
		t.Error("the daemon log has the secret value")
	}
	if b, err := os.ReadFile(d.Paths.EnvTrustFile()); err == nil && strings.Contains(string(b), secret) {
		t.Error("the trust store has the secret value")
	}
}
