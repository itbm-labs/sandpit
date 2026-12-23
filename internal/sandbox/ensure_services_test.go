package sandbox

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// TestStartEnsuresServices checks that a sandbox of an earlier version,
// with no aws binding, gets one at its next start, and that the
// placeholders that it has do not change.
func TestStartEnsuresServices(t *testing.T) {
	te := newTestEnv(t)
	for name, v := range map[string]string{
		"anthropic": "sk-ant-api03-REALREALREALREAL",
		"aws":       `{"Version":1,"AccessKeyId":"AKIAREALREALREAL1234","SecretAccessKey":"realSECRETrealSECRETrealSECRET/realSECR"}`,
	} {
		if err := te.sec.Set(secrets.ScopeGlobal, name, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "ensure")})

	// Make the state of a phase 1 sandbox: no aws binding, and no aws in
	// the agent state.
	te.mi.mu.Lock()
	e := te.mi.byName[sb.Name]
	var kept []string
	bindings := e.sb.Creds.Bindings[:0:0]
	for _, b := range e.sb.Creds.Bindings {
		if b.Service != "aws" {
			bindings = append(bindings, b)
			kept = append(kept, b.Service+"="+b.Placeholder)
		}
	}
	e.sb.Creds.Bindings = bindings
	e.ag.Services = []string{"anthropic", "github"}
	te.mi.mu.Unlock()
	if err := te.mi.save(e); err != nil {
		t.Fatal(err)
	}
	te.reopen()
	for _, b := range te.get(sb.ID).Creds.Bindings {
		if b.Service == "aws" {
			t.Fatal("the state of the test has an aws binding")
		}
	}

	start := func() map[string]string {
		t.Helper()
		te.mustOp(te.m.Start(context.Background(), sb.ID))
		env := te.drv.spec(sb.ID).Guest.Env
		te.mustOp(te.m.Stop(context.Background(), sb.ID, 0))
		return env
	}
	env := start()
	id, key := env["AWS_ACCESS_KEY_ID"], env["AWS_SECRET_ACCESS_KEY"]
	if !strings.HasPrefix(id, "AKIASANDPIT") || !strings.HasPrefix(key, "sandpit-aws-") {
		t.Fatalf("aws variables after the start: %q, %q", id, key)
	}
	got := te.get(sb.ID)
	var now []string
	for _, b := range got.Creds.Bindings {
		if b.Service != "aws" {
			now = append(now, b.Service+"="+b.Placeholder)
		}
	}
	if !slices.Equal(now, kept) {
		t.Error("the start changed a placeholder that the sandbox had")
	}
	if env["ANTHROPIC_API_KEY"] == "" || !slices.Contains(kept, "anthropic="+env["ANTHROPIC_API_KEY"]) {
		t.Error("the anthropic placeholder changed")
	}
	// The state file has the new binding, so the placeholders stay the
	// same after a restart of the daemon.
	_, ag, err := readState(te.paths.SandboxDataDir(sb.ID), sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ag.Services, []string{"anthropic", "github", "aws"}) {
		t.Errorf("agent services in the state file: %v", ag.Services)
	}
	te.reopen()
	if again := start(); again["AWS_ACCESS_KEY_ID"] != id || again["AWS_SECRET_ACCESS_KEY"] != key || again["ANTHROPIC_API_KEY"] != env["ANTHROPIC_API_KEY"] {
		t.Error("the placeholders changed at the next start")
	}
}
