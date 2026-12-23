//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestSandboxLabels checks the labels of a sandbox and the env rule
// source: labels at create, the list filter by labels, the refusals, the
// labels after a daemon restart, a rule of an environment file that
// allows a host for one sandbox only, and the removal of that rule with
// the sandbox.
func TestSandboxLabels(t *testing.T) {
	d, f := netDaemon(t, nil)
	c := d.Client()
	ws := NewWorkspace(t)
	file := filepath.Join(ws, "sandpit.yaml")
	webLabels := map[string]string{"io.sandpit.env.file": file, "io.sandpit.env.key": "web"}
	dbLabels := map[string]string{"io.sandpit.env.file": file, "io.sandpit.env.key": "db"}
	tmpl := Template()

	create := func(req api.SandboxCreate) api.Sandbox {
		t.Helper()
		req.Template = &tmpl
		op, err := c.CreateSandbox(Context(t), req)
		if err != nil {
			t.Fatalf("create %s: %v", str(req.Name), err)
		}
		d.CleanupSandbox(t, str(req.Name))
		op, err = c.Wait(Context(t), op.Id)
		if err != nil {
			t.Fatalf("create %s: %v", str(req.Name), err)
		}
		if op.State != api.OperationStateSucceeded || op.Sandbox == nil {
			t.Fatalf("create %s: %+v", str(req.Name), op)
		}
		return *op.Sandbox
	}
	webName, dbName := UniqueName("web"), UniqueName("db")
	noStart := false
	mountless := api.Mountless
	web := create(api.SandboxCreate{Agent: "shell", Name: &webName, Workspace: &ws, Labels: &webLabels})
	if web.Labels == nil || !maps.Equal(*web.Labels, webLabels) {
		t.Fatalf("the labels of the new sandbox: %v, want %v", web.Labels, webLabels)
	}
	create(api.SandboxCreate{Agent: "shell", Name: &dbName, Mode: &mountless, Start: &noStart, Labels: &dbLabels})
	plain := d.CreateShell(t, "", "--no-start")
	d.WaitState(t, web.Name, api.SandboxStateRunning, stateTimeout)

	// listNames returns the names of the sandboxes with all the labels.
	listNames := func(labels ...string) []string {
		t.Helper()
		list, err := c.ListSandboxes(Context(t), &api.ListSandboxesParams{Label: &labels})
		if err != nil {
			t.Fatalf("list with the labels %v: %v", labels, err)
		}
		names := []string{}
		for _, sb := range list {
			names = append(names, sb.Name)
		}
		slices.Sort(names)
		return names
	}
	checkLists := func(when string) {
		t.Helper()
		both := []string{dbName, webName}
		slices.Sort(both)
		for _, tc := range []struct {
			labels []string
			want   []string
		}{
			{[]string{"io.sandpit.env.file=" + file}, both},
			{[]string{"io.sandpit.env.file=" + file, "io.sandpit.env.key=web"}, []string{webName}},
			{[]string{"io.sandpit.env.key=db"}, []string{dbName}},
			{[]string{"io.sandpit.env.key=nosuch"}, []string{}},
			{[]string{"io.sandpit.env.key=web", "io.sandpit.env.key=db"}, []string{}},
		} {
			if got := listNames(tc.labels...); !slices.Equal(got, tc.want) {
				t.Errorf("%s: list with the labels %v: %v, want %v", when, tc.labels, got, tc.want)
			}
		}
		// The CLI shows the labels in JSON.
		var out []api.Sandbox
		r := d.MustRun(t, "--format", "json", "inspect", webName)
		if err := json.Unmarshal([]byte(r.Stdout), &out); err != nil || len(out) != 1 || out[0].Labels == nil || !maps.Equal(*out[0].Labels, webLabels) {
			t.Errorf("%s: sandpit inspect (%v):\n%s", when, err, r.Stdout)
		}
		if p := d.Inspect(t, plain.Name); p.Labels != nil {
			t.Errorf("%s: the sandbox with no labels has the labels %v", when, *p.Labels)
		}
	}
	checkLists("after the create")

	// The daemon refuses a label filter that is not valid, and labels
	// that are not valid make no sandbox.
	wantInvalid := func(what string, err error, want string) {
		t.Helper()
		var ae *client.Error
		if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest || ae.Code != client.CodeInvalid || !strings.Contains(ae.Message, want) {
			t.Errorf("%s: error %v, want invalid_argument with %q", what, err, want)
		}
	}
	_, err := c.ListSandboxes(Context(t), &api.ListSandboxesParams{Label: &[]string{"io.sandpit.env.key"}})
	wantInvalid("a label filter with no value", err, "a label filter must be key=value")
	_, err = c.ListSandboxes(Context(t), &api.ListSandboxesParams{Label: &[]string{"Team=a"}})
	wantInvalid("a label filter with a bad key", err, `bad label key "Team"`)
	err = createRefused(t, d, api.SandboxCreate{Agent: "shell", Mode: &mountless, Labels: &map[string]string{"Bad Key": "x"}})
	wantInvalid("a bad label key", err, "bad label key")
	err = createRefused(t, d, api.SandboxCreate{Agent: "shell", Mode: &mountless, Labels: &map[string]string{"note": "line\nbreak"}})
	wantInvalid("a label value with a line break", err, "is not printable text")
	err = createRefused(t, d, api.SandboxCreate{Agent: "shell", Mode: &mountless, Labels: &map[string]string{"note": strings.Repeat("x", 513)}})
	wantInvalid("a long label value", err, "longer than 512 bytes")

	// The labels are fixed at create: the same create with other labels
	// gives a conflict, and the same labels give the same sandbox.
	_, err = c.CreateSandbox(Context(t), api.SandboxCreate{Agent: "shell", Name: &webName, Workspace: &ws, Template: &tmpl, Labels: &dbLabels})
	var ae *client.Error
	if !errors.As(err, &ae) || ae.Status != http.StatusConflict || !strings.Contains(ae.Message, "exists with other labels") {
		t.Errorf("a create with other labels: %v, want conflict", err)
	}
	if again := create(api.SandboxCreate{Agent: "shell", Name: &webName, Workspace: &ws, Labels: &webLabels}); again.Id != web.Id {
		t.Errorf("a create with the same labels made the sandbox %s, want %s", again.Id, web.Id)
	}

	// A rule of an environment file needs a sandbox, and allows the host
	// for that sandbox only.
	const url = "https://example.com/env-rule"
	d.wantStatus(t, webName, fetch{URL: url}, http.StatusForbidden)
	env := api.PolicyRuleCreateSourceEnv
	_, err = c.CreatePolicyRule(Context(t), api.PolicyRuleCreate{Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"example.com"}, Source: &env})
	wantInvalid("a global env rule", err, "a rule with the source env must have a sandbox")
	rule, err := c.CreatePolicyRule(Context(t), api.PolicyRuleCreate{Decision: api.RuleDecisionAllow, Kind: api.Network,
		Hosts: []string{"example.com"}, Sandbox: &webName, Source: &env})
	if err != nil {
		t.Fatal(err)
	}
	if rule.Source != api.PolicyRuleSourceEnv || str(rule.Sandbox) != webName {
		t.Fatalf("the env rule: %+v", rule)
	}
	g := d.wantStatus(t, webName, fetch{URL: url}, http.StatusOK)
	if _, err := f.ParseEcho(g.Body); err != nil {
		t.Error(err)
	}
	d.waitRecord(t, webName, recordMatch{Host: "example.com", Decision: "allow", RuleID: rule.Id})
	d.wantCheck(t, "allow", rule.Id, url, "--sandbox", webName)
	d.wantCheck(t, "deny", "preset:default-deny", url, "--sandbox", dbName)
	if file := readFile(t, d.Paths.PolicyFile()); !strings.Contains(file, "    source: env") {
		t.Errorf("the policy file has no env rule:\n%s", file)
	}
	envRule := func(when string) bool {
		t.Helper()
		var rules []api.PolicyRule
		r := d.MustRun(t, "--format", "json", "policy", "ls", "--sandbox", webName)
		if err := json.Unmarshal([]byte(r.Stdout), &rules); err != nil {
			t.Fatalf("%s: policy ls JSON: %v\n%s", when, err, r)
		}
		return slices.ContainsFunc(rules, func(x api.PolicyRule) bool {
			return x.Id == rule.Id && x.Source == api.PolicyRuleSourceEnv && str(x.Sandbox) == webName
		})
	}
	if !envRule("after the add") {
		t.Errorf("policy ls has no env rule %s", rule.Id)
	}

	// After a restart of the daemon, the labels and the env rule stay.
	d.Restart(t)
	d.WaitState(t, webName, api.SandboxStateRunning, stateTimeout)
	checkLists("after a restart")
	if !envRule("after a restart") {
		t.Errorf("the env rule %s is gone after a restart", rule.Id)
	}
	d.wantStatus(t, webName, fetch{URL: url + "-again"}, http.StatusOK)

	// The remove of the sandbox removes its env rule.
	d.MustRun(t, "rm", "-f", webName)
	for _, r := range func() []api.PolicyRule {
		rules, err := c.ListPolicyRules(Context(t), nil)
		if err != nil {
			t.Fatal(err)
		}
		return rules
	}() {
		if r.Id == rule.Id || str(r.Sandbox) == webName {
			t.Errorf("rule %+v stays after the remove of the sandbox", r)
		}
	}
	if got := listNames("io.sandpit.env.file=" + file); !slices.Equal(got, []string{dbName}) {
		t.Errorf("list after the remove: %v, want [%s]", got, dbName)
	}
}
