package services

import (
	"context"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestNetworkLogSandbox checks that Log finds the records of a sandbox by
// its ID or its name. The records name the sandbox by its name.
func TestNetworkLogSandbox(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	sb := e.srv.AddSandbox(api.Sandbox{Name: "claude-one", Agent: "claude"})
	e.srv.AddSandbox(api.Sandbox{Name: "codex-two", Agent: "codex"})
	now := time.Now().UTC()
	e.srv.Lock()
	e.srv.LogRecords = []api.NetworkRecord{
		{Time: now, Sandbox: "claude-one", Host: "api.example.com", Port: 443, Decision: api.NetworkRecordDecisionAllow},
		{Time: now, Sandbox: "codex-two", Host: "other.example.com", Port: 443, Decision: api.NetworkRecordDecisionDeny},
		{Time: now, Sandbox: "removed-sandbox", Host: "old.example.com", Port: 80, Decision: api.NetworkRecordDecisionDeny},
	}
	e.srv.Unlock()

	for _, key := range []string{sb.Id, "claude-one"} {
		recs, err := e.set.Network.Log(ctx, api.GetPolicyLogParams{Sandbox: ptr(key), Limit: ptr(200)})
		if err != nil {
			t.Fatalf("Log(%s): %v", key, err)
		}
		if len(recs) != 1 || recs[0].Host != "api.example.com" {
			t.Errorf("Log(%s) = %+v, want the record of claude-one", key, recs)
		}
	}

	// The daemon does not know the sandbox any more: Log uses the value
	// as it is, so the records of a removed sandbox still show.
	recs, err := e.set.Network.Log(ctx, api.GetPolicyLogParams{Sandbox: ptr("removed-sandbox")})
	if err != nil || len(recs) != 1 || recs[0].Host != "old.example.com" {
		t.Errorf("Log(removed-sandbox) = %+v, %v", recs, err)
	}

	if recs, err := e.set.Network.Log(ctx, api.GetPolicyLogParams{}); err != nil || len(recs) != 3 {
		t.Errorf("Log() = %+v, %v; want all records", recs, err)
	}

	bad := []api.GetPolicyLogParams{
		{Sandbox: ptr("bad\x00")},
		{Sandbox: ptr("a\u202eb")},
		{Limit: ptr(-1)},
		{Limit: ptr(maxLogLimit + 1)},
	}
	for _, p := range bad {
		if _, err := e.set.Network.Log(ctx, p); errCode(err) != CodeInvalid {
			t.Errorf("Log(%+v) = %v, want invalid_argument", p, err)
		}
	}
}
