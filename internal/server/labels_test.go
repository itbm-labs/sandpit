package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// labelQuery returns the list path with a label parameter for each item.
func labelQuery(items ...string) string {
	v := url.Values{}
	for _, it := range items {
		v.Add("label", it)
	}
	return "/v1/sandboxes?" + v.Encode()
}

// sandboxNames returns the names of a list.
func sandboxNames(list []api.Sandbox) []string {
	out := []string{}
	for _, sb := range list {
		out = append(out, sb.Name)
	}
	return out
}

func TestSandboxLabelsAPI(t *testing.T) {
	e := newRealEnv(t)
	const file = "/home/me/proj/sandpit.yaml"
	web := map[string]string{"io.sandpit.env.file": file, "io.sandpit.env.key": "web"}
	db := map[string]string{"io.sandpit.env.file": file, "io.sandpit.env.key": "db"}

	create := func(name string, labels map[string]string) api.Sandbox {
		t.Helper()
		body := map[string]any{"agent": "claude", "name": name, "start": false}
		if labels != nil {
			body["labels"] = labels
		}
		var op api.Operation
		e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", body, &op)
		op = e.waitOp(op)
		if op.Sandbox == nil {
			t.Fatalf("operation %+v has no sandbox", op)
		}
		return *op.Sandbox
	}
	sb := create("web", web)
	if sb.Labels == nil || !maps.Equal(*sb.Labels, web) {
		t.Fatalf("operation sandbox labels %v, want %v", sb.Labels, web)
	}
	create("db", db)
	plain := create("plain", nil)
	if plain.Labels != nil {
		t.Errorf("a sandbox with no labels has the labels %v", *plain.Labels)
	}
	var got api.Sandbox
	e.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes/web", nil, &got)
	if got.Labels == nil || !maps.Equal(*got.Labels, web) {
		t.Fatalf("GET labels %v, want %v", got.Labels, web)
	}

	// The list filter: all labels must match.
	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/v1/sandboxes", []string{"db", "plain", "web"}},
		{labelQuery("io.sandpit.env.file=" + file), []string{"db", "web"}},
		{labelQuery("io.sandpit.env.file="+file, "io.sandpit.env.key=db"), []string{"db"}},
		{labelQuery("io.sandpit.env.key=web") + "&agent=claude", []string{"web"}},
		{labelQuery("io.sandpit.env.key=web") + "&agent=codex", []string{}},
		{labelQuery("io.sandpit.env.key=nosuch"), []string{}},
		{labelQuery("io.sandpit.env.key="), []string{}},
		// The same key with two values matches no sandbox.
		{labelQuery("io.sandpit.env.key=web", "io.sandpit.env.key=db"), []string{}},
		// The same label twice is the same filter.
		{labelQuery("io.sandpit.env.key=web", "io.sandpit.env.key=web"), []string{"web"}},
	} {
		var list []api.Sandbox
		e.expect(http.StatusOK, http.MethodGet, tc.path, nil, &list)
		if names := sandboxNames(list); !slices.Equal(names, tc.want) {
			t.Errorf("GET %s: %v, want %v", tc.path, names, tc.want)
		}
	}

	// A label filter that is not valid gives 400, never the list.
	many := make([]string, 33)
	for i := range many {
		many[i] = fmt.Sprintf("k%d=v", i)
	}
	for _, tc := range []struct {
		path, want string
	}{
		{"/v1/sandboxes?label=", "a label filter must be key=value"},
		{labelQuery("io.sandpit.env.key"), "a label filter must be key=value"},
		{labelQuery("=web"), "a label filter must be key=value"},
		{labelQuery("Team=a"), `bad label key "Team"`},
		{labelQuery("team=a\nb"), "the value of the label team is not printable text"},
		{labelQuery(many...), "too many label filters: 33"},
		// A filter that matches no sandbox does not skip the check of
		// the other filters.
		{labelQuery("io.sandpit.env.key=web", "io.sandpit.env.key=db") + "&workspace=proj", "the workspace filter must be an absolute path"},
	} {
		if ae := e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodGet, tc.path, nil); !strings.Contains(ae.Message, tc.want) {
			t.Errorf("GET %s: %q, want %q", tc.path, ae.Message, tc.want)
		}
	}

	// Labels that are not valid make no sandbox.
	for _, tc := range []struct {
		labels map[string]string
		want   string
	}{
		{map[string]string{"Bad": "x"}, `bad label key "Bad"`},
		{map[string]string{"io.sandpit.env.key-": "x"}, "bad label key"},
		{map[string]string{"ok": strings.Repeat("x", 513)}, "longer than 512 bytes"},
		{map[string]string{"ok": "a\u202eb"}, "not printable text"},
	} {
		ae := e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/sandboxes",
			map[string]any{"agent": "claude", "name": "bad", "labels": tc.labels})
		if !strings.Contains(ae.Message, tc.want) {
			t.Errorf("create with %v: %q, want %q", tc.labels, ae.Message, tc.want)
		}
	}
	e.expectError(http.StatusNotFound, "not_found", http.MethodGet, "/v1/sandboxes/bad", nil)

	// The labels are fixed at create.
	var op api.Operation
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "name": "web", "labels": web, "start": false}, &op)
	if op = e.waitOp(op); op.Sandbox == nil || op.Sandbox.Id != sb.Id {
		t.Errorf("create again with the same labels: %+v, want %s", op.Sandbox, sb.Id)
	}
	ae := e.expectError(http.StatusConflict, "conflict", http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "name": "web", "labels": db})
	if !strings.Contains(ae.Message, "sandbox web exists with other labels") || ae.Hint == nil || !strings.Contains(*ae.Hint, "sandpit rm web") {
		t.Errorf("conflict %+v", ae)
	}
}

func TestEnvRuleSourceAPI(t *testing.T) {
	e := newRealEnv(t)
	var op api.Operation
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/sandboxes", map[string]any{"agent": "claude", "name": "web", "start": false}, &op)
	op = e.waitOp(op)
	id := op.Sandbox.Id

	// The sandbox ID gives the name as the scope.
	var rule api.PolicyRule
	e.expect(http.StatusCreated, http.MethodPost, "/v1/policy/rules",
		map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"registry.npmjs.org"}, "sandbox": id, "source": "env"}, &rule)
	if rule.Source != api.PolicyRuleSourceEnv || rule.Sandbox == nil || *rule.Sandbox != "web" {
		t.Fatalf("env rule %+v", rule)
	}
	var again api.PolicyRule
	e.expect(http.StatusCreated, http.MethodPost, "/v1/policy/rules",
		map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"registry.npmjs.org"}, "sandbox": "web", "source": "env"}, &again)
	if again.Id != rule.Id {
		t.Errorf("the same env rule again has the ID %s, want %s", again.Id, rule.Id)
	}
	// A user rule with the same text is another rule.
	var user api.PolicyRule
	e.expect(http.StatusCreated, http.MethodPost, "/v1/policy/rules",
		map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"registry.npmjs.org"}, "sandbox": "web"}, &user)
	if user.Source != api.PolicyRuleSourceUser || user.Id == rule.Id {
		t.Errorf("user rule %+v", user)
	}
	var rules []api.PolicyRule
	e.expect(http.StatusOK, http.MethodGet, "/v1/policy/rules?sandbox=web", nil, &rules)
	found := false
	for _, r := range rules {
		if r.Id == rule.Id {
			found = r.Source == api.PolicyRuleSourceEnv
		}
	}
	if !found {
		t.Errorf("the rules of the sandbox have no env rule: %+v", rules)
	}
	if got := e.pol.Rules("web", false); !slices.ContainsFunc(got, func(r policy.Rule) bool { return r.ID == rule.Id && r.Source == policy.SourceEnv }) {
		t.Errorf("the engine has no env rule: %+v", got)
	}

	// An env rule must have a sandbox.
	for _, body := range []map[string]any{
		{"decision": "allow", "kind": "network", "hosts": []string{"example.com"}, "source": "env"},
		{"decision": "allow", "kind": "network", "hosts": []string{"example.com"}, "source": "env", "sandbox": ""},
	} {
		ae := e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/policy/rules", body)
		if ae.Message != "a rule with the source env must have a sandbox" || ae.Hint == nil {
			t.Errorf("global env rule: %+v", ae)
		}
	}
	ae := e.expectError(http.StatusBadRequest, "invalid_argument", http.MethodPost, "/v1/policy/rules",
		map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"example.com"}, "source": "preset"})
	if !strings.Contains(ae.Message, `source must be user or env, not "preset"`) {
		t.Errorf("unknown source: %+v", ae)
	}

	// Remove deletes the env rules of the sandbox.
	e.expect(http.StatusAccepted, http.MethodDelete, "/v1/sandboxes/web", nil, &op)
	e.waitOp(op)
	for _, r := range e.pol.Rules("", false) {
		if r.Sandbox == "web" {
			t.Errorf("rule %+v stays after the remove", r)
		}
	}
}

// TestLabelsSDK runs the same SDK calls against the daemon and the fake
// daemon of clienttest, and checks that both answer the same.
func TestLabelsSDK(t *testing.T) {
	e := newRealEnv(t)
	fake := clienttest.New(t)
	fc, err := client.New(fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	web := map[string]string{"io.sandpit.env.file": "/srv/app/sandpit.yaml", "io.sandpit.env.key": "web"}
	for i, c := range []*client.Client{serveLocal(t, e.harness), fc} {
		start := false
		name := "web"
		op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Name: &name, Start: &start, Labels: &web})
		if err != nil {
			t.Fatalf("client %d: create: %v", i, err)
		}
		if op, err = c.Wait(ctx, op.Id); err != nil || op.Sandbox == nil || op.Sandbox.Labels == nil || !maps.Equal(*op.Sandbox.Labels, web) {
			t.Fatalf("client %d: create operation %+v, %v", i, op, err)
		}
		other := "other"
		if op, err = c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Name: &other, Start: &start}); err == nil {
			_, err = c.Wait(ctx, op.Id)
		}
		if err != nil {
			t.Fatalf("client %d: create other: %v", i, err)
		}

		list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Label: &[]string{"io.sandpit.env.key=web", "io.sandpit.env.file=/srv/app/sandpit.yaml"}})
		if err != nil || !slices.Equal(sandboxNames(list), []string{"web"}) || list[0].Labels == nil || !maps.Equal(*list[0].Labels, web) {
			t.Errorf("client %d: list by labels %+v, %v", i, list, err)
		}
		if list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Label: &[]string{"io.sandpit.env.key=db"}}); err != nil || len(list) != 0 {
			t.Errorf("client %d: list with no match %+v, %v", i, list, err)
		}
		if list, err := c.ListSandboxes(ctx, nil); err != nil || len(list) != 2 {
			t.Errorf("client %d: list all %+v, %v", i, list, err)
		}

		check := func(call, want string, err error) {
			t.Helper()
			var ce *client.Error
			if !errors.As(err, &ce) || ce.Status != http.StatusBadRequest || ce.Code != client.CodeInvalid || !strings.Contains(ce.Message, want) {
				t.Errorf("client %d, %s: error %#v, want a *client.Error with 400, invalid_argument and %q", i, call, err, want)
			}
		}
		_, err = c.ListSandboxes(ctx, &api.ListSandboxesParams{Label: &[]string{"no-equals"}})
		check("ListSandboxes", "a label filter must be key=value", err)
		_, err = c.ListSandboxes(ctx, &api.ListSandboxesParams{Label: &[]string{"Bad=x"}})
		check("ListSandboxes", `bad label key "Bad"`, err)
		bad := "bad"
		_, err = c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Name: &bad, Labels: &map[string]string{"ok": "line\nbreak"}})
		check("CreateSandbox", "the value of the label ok is not printable text", err)

		env := api.PolicyRuleCreateSourceEnv
		rule, err := c.CreatePolicyRule(ctx, api.PolicyRuleCreate{Decision: api.RuleDecisionAllow, Kind: api.Network,
			Hosts: []string{"example.com"}, Sandbox: &name, Source: &env})
		if err != nil || rule.Source != api.PolicyRuleSourceEnv {
			t.Errorf("client %d: env rule %+v, %v", i, rule, err)
		}
		_, err = c.CreatePolicyRule(ctx, api.PolicyRuleCreate{Decision: api.RuleDecisionAllow, Kind: api.Network,
			Hosts: []string{"example.com"}, Source: &env})
		check("CreatePolicyRule", "a rule with the source env must have a sandbox", err)
	}
}
