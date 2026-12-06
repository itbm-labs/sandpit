package server

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/itbm/sandpit/internal/sandbox"
	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
	"github.com/itbm/sandpit/pkg/client/clienttest"
)

// Sandbox labels and the env rule source are not available yet. A list
// with a label filter, a create with labels and a rule with the source env
// answer 501 not_implemented. A list with a label filter never gives the
// list of all sandboxes. The usage parameter of the list is ignored.
func TestLabelsNotImplemented(t *testing.T) {
	const (
		wantLabels = "Sandbox labelling comes in phase 3 of the Sandpit roadmap."
		wantEnv    = "The env rule source comes in phase 3 of the Sandpit roadmap."
	)
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Agent: "shell", State: sandbox.StateRunning})

	for _, tc := range []struct {
		method, path string
		body         any
		want         string
	}{
		{"GET", "/v1/sandboxes?label=io.sandpit.env.key%3Dweb", nil, wantLabels},
		{"GET", "/v1/sandboxes?label=a%3Db&label=c%3Dd&usage=true", nil, wantLabels},
		{"GET", "/v1/sandboxes?label=", nil, wantLabels},
		{"POST", "/v1/sandboxes", map[string]any{"agent": "shell", "labels": map[string]string{"team": "a"}}, wantLabels},
		{"POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"example.com"}, "sandbox": "box", "source": "env"}, wantEnv},
	} {
		if e := h.expectError(http.StatusNotImplemented, "not_implemented", tc.method, tc.path, tc.body); e.Message != tc.want {
			t.Errorf("%s %s: message %q, want %q", tc.method, tc.path, e.Message, tc.want)
		}
	}
	mgr.mu.Lock()
	creates := mgr.creates
	mgr.mu.Unlock()
	if creates != 0 {
		t.Errorf("the manager got %d creates", creates)
	}

	// Without the gated features, the requests work.
	var list []api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes?usage=true", nil, &list)
	if len(list) != 1 {
		t.Errorf("list with usage: %+v", list)
	}
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "shell", "name": "empty", "labels": map[string]string{}}, nil)
	var rule api.PolicyRule
	h.expect(http.StatusCreated, "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"example.com"}, "source": "user"}, &rule)
	if rule.Source != api.PolicyRuleSourceUser {
		t.Errorf("rule source %q", rule.Source)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"example.org"}, "source": "preset"})

	// The SDK gives a *client.Error, and the fake daemon answers the same.
	fake := clienttest.New(t)
	fake.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	fc, err := client.New(fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i, c := range []*client.Client{serveUnix(t, h), fc} {
		check := func(call, want string, err error) {
			t.Helper()
			var e *client.Error
			if !errors.As(err, &e) || e.Status != http.StatusNotImplemented || e.Code != client.CodeNotImplemented || e.Message != want {
				t.Errorf("client %d, %s: error %#v, want a *client.Error with 501, not_implemented and %q", i, call, err, want)
			}
		}
		_, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Label: &[]string{"a=b"}})
		check("ListSandboxes", wantLabels, err)
		_, err = c.CreateSandbox(ctx, api.SandboxCreate{Agent: "shell", Labels: &map[string]string{"a": "b"}})
		check("CreateSandbox", wantLabels, err)
		env := api.PolicyRuleCreateSourceEnv
		sb := "box"
		_, err = c.CreatePolicyRule(ctx, api.PolicyRuleCreate{Decision: api.RuleDecisionAllow, Kind: api.Network,
			Hosts: []string{"example.com"}, Sandbox: &sb, Source: &env})
		check("CreatePolicyRule", wantEnv, err)
		usage := true
		if list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Usage: &usage}); err != nil || len(list) == 0 {
			t.Errorf("client %d: list with usage %+v, %v", i, list, err)
		}
	}
}
