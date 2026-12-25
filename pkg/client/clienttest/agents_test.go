package clienttest

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestAgents(t *testing.T) {
	ctx := context.Background()
	c, srv := newStubClient(t)
	srv.AgentNewest = map[string]string{"claude": "2.2.0"}
	srv.AgentCheckErrors = map[string]string{"codex": "no answer"}
	byName := func(check bool) map[string]api.AgentInfo {
		t.Helper()
		list, err := c.ListAgents(ctx, check)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]api.AgentInfo{}
		for _, a := range list {
			out[a.Name] = a
		}
		return out
	}
	if a := byName(false)["claude"]; a.LatestVersion != nil || a.CheckedAt != nil || *a.VersionSetting != "pinned" {
		t.Errorf("before the check: %+v", a)
	}
	got := byName(true)
	if a := got["claude"]; a.LatestVersion == nil || *a.LatestVersion != "2.2.0" || a.CheckedAt == nil || a.CheckError != nil {
		t.Errorf("claude after the check: %+v", a)
	}
	if a := got["codex"]; a.CheckError == nil || *a.CheckError != "no answer" {
		t.Errorf("codex after the check: %+v", a)
	}

	op, err := c.UpdateAgent(ctx, "claude", "")
	if err != nil {
		t.Fatal(err)
	}
	if op, err = c.Wait(ctx, op.Id); err != nil || op.Kind != api.OperationKindAgentUpdate || op.Template == nil || *op.Template.AgentVersion != "2.2.0" {
		t.Fatalf("update = %+v, %v", op, err)
	}
	if a := byName(false)["claude"]; *a.Version != "2.2.0" || *a.VersionSetting != "2.2.0" || !a.TemplateReady || *a.TemplateId != op.Template.Id {
		t.Errorf("after the update: %+v", a)
	}

	// The body has a version only when the caller gave one.
	if _, err := c.UpdateAgent(ctx, "codex", "0.99.0"); err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, name := range []string{"claude", "codex"} {
		for _, r := range srv.RequestsTo("POST", "/v1/agents/"+name+"/update") {
			var v map[string]any
			if err := json.Unmarshal(r.Body, &v); err != nil || r.Header.Get("Idempotency-Key") == "" {
				t.Errorf("request %s, headers %v: %v", r.Body, r.Header, err)
			}
			b, _ := json.Marshal(v)
			bodies = append(bodies, string(b))
		}
	}
	if want := []string{`{}`, `{"version":"0.99.0"}`}; !slices.Equal(bodies, want) {
		t.Errorf("bodies = %q", bodies)
	}
	if want := []AgentUpdate{{"claude", ""}, {"codex", "0.99.0"}}; !reflect.DeepEqual(srv.AgentUpdates, want) {
		t.Errorf("updates = %+v", srv.AgentUpdates)
	}

	// A pull of an agent template, with the base image of the settings and
	// with another one.
	for _, base := range []string{"", "docker"} {
		op, err := c.MakeAgentTemplate(ctx, "claude", base)
		if err != nil {
			t.Fatal(err)
		}
		if op, err = c.Wait(ctx, op.Id); err != nil || op.Kind != api.OperationKindTemplatePull || op.Template == nil || *op.Template.Agent != "claude" {
			t.Fatalf("pull = %+v, %v", op, err)
		}
	}
	if want := []string{"claude@", "claude@docker"}; !slices.Equal(srv.Pulls, want) {
		t.Errorf("pulls = %q", srv.Pulls)
	}
	if _, err := c.MakeAgentTemplate(ctx, "shell", ""); err == nil {
		t.Error("an agent with no template of its own has a pull")
	}

	if _, err := c.UpdateAgent(ctx, "shell", ""); err == nil {
		t.Error("an agent with no version has an update")
	}
	if _, err := c.UpdateAgent(ctx, "a/../b", ""); err == nil {
		t.Error("an unknown agent has an update")
	}

	// An older daemon.
	srv.Lock()
	srv.Info.Features = nil
	srv.Unlock()
	if _, err := c.ListAgents(ctx, false); !client.IsNotFound(err) {
		t.Errorf("list of an older daemon: %v", err)
	}
	if _, err := c.UpdateAgent(ctx, "claude", ""); !client.IsNotFound(err) {
		t.Errorf("update of an older daemon: %v", err)
	}
}
