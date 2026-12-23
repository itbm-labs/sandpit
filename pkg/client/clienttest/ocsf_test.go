package clienttest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

type ocsfTestRecord struct {
	ClassUID int `json:"class_uid"`
	ActionID int `json:"action_id"`
	Metadata struct {
		Sequence int64  `json:"sequence"`
		Version  string `json:"version"`
	} `json:"metadata"`
	DstEndpoint *struct {
		Hostname string `json:"hostname"`
	} `json:"dst_endpoint"`
}

func TestPolicyLogOCSF(t *testing.T) {
	c, srv := newStubClient(t)
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	srv.mu.Lock()
	srv.LogRecords = []api.NetworkRecord{
		{Time: base, Sandbox: "sb1", Host: "a.com", Port: 443, PathType: api.PathType("forward"), Decision: "allow", RuleId: "r-1"},
		{Time: base.Add(time.Minute), Sandbox: "sb1", Host: "b.com", Port: 53, PathType: api.PathType("dns"), Decision: "deny", RuleId: "r-2"},
		{Time: base.Add(2 * time.Minute), Sandbox: "sb2", Host: "c.com", Port: 443, PathType: api.PathType("intercepted"),
			Decision: "allow", RuleId: "r-3", Method: ptrTo("GET"), Path: ptrTo("/x"), Status: ptrTo(200)},
	}
	srv.mu.Unlock()
	ctx := context.Background()
	read := func(p *api.GetPolicyLogOCSFParams) []ocsfTestRecord {
		t.Helper()
		rc, err := c.PolicyLogOCSF(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		var out []ocsfTestRecord
		sc := bufio.NewScanner(rc)
		for sc.Scan() {
			var r ocsfTestRecord
			if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
				t.Fatalf("line %q: %v", sc.Text(), err)
			}
			out = append(out, r)
		}
		return out
	}
	all := read(nil)
	if len(all) != 3 || all[0].ClassUID != 4001 || all[1].ClassUID != 4003 || all[2].ClassUID != 4002 || all[0].Metadata.Version != "1.10.0" {
		t.Fatalf("records %+v", all)
	}
	deny := api.GetPolicyLogOCSFParamsDecisionDeny
	if got := read(&api.GetPolicyLogOCSFParams{Decision: &deny}); len(got) != 1 || got[0].ClassUID != 4003 {
		t.Errorf("deny records %+v", got)
	}
	until := base.Add(time.Minute)
	if got := read(&api.GetPolicyLogOCSFParams{Until: &until}); len(got) != 2 {
		t.Errorf("until: %d records", len(got))
	}
	if got := read(&api.GetPolicyLogOCSFParams{Limit: ptrTo(1)}); len(got) != 1 || got[0].ClassUID != 4002 {
		t.Errorf("limit 1: %+v", got)
	}
	since := base.Add(time.Hour)
	if _, err := c.PolicyLogOCSF(ctx, &api.GetPolicyLogOCSFParams{Since: &since, Until: &until}); !isInvalid(err) {
		t.Errorf("until before since: %v", err)
	}
	if _, err := c.PolicyLogOCSF(ctx, &api.GetPolicyLogOCSFParams{Limit: ptrTo(-1)}); !isInvalid(err) {
		t.Errorf("negative limit: %v", err)
	}
}

func TestOCSFEvents(t *testing.T) {
	c, srv := newStubClient(t)
	srv.Publish("sandbox.state", "box", map[string]any{"id": "1", "name": "box", "state": "running"})
	srv.Publish("unknown.type", "box", map[string]any{"x": 1})
	e3 := srv.Publish("network.decision", "box", map[string]any{"time": time.Now().UTC().Format(time.RFC3339Nano),
		"sandbox": "box", "host": "x.example", "port": 443, "path_type": "forward", "decision": "deny", "rule_id": "r"})
	srv.mu.Lock()
	srv.DropEventsAfter = 1
	srv.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := c.OCSFEvents(ctx, client.EventFilter{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	next := func() ocsfTestRecord {
		t.Helper()
		raw, err := st.Next()
		if err != nil {
			t.Fatal(err)
		}
		var r ocsfTestRecord
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := next(); r.ClassUID != 6002 || r.Metadata.Sequence != 1 {
		t.Fatalf("first record %+v", r)
	}
	// The fake closed the stream after one record: the client connects
	// again with Last-Event-ID, and the unknown type gives no record.
	if r := next(); r.ClassUID != 4001 || r.ActionID != 2 || r.Metadata.Sequence != e3.Seq {
		t.Fatalf("second record %+v", r)
	}
	if st.LastEventID() != strconv.FormatInt(e3.Seq, 10) {
		t.Errorf("LastEventID %q", st.LastEventID())
	}
	srv.mu.Lock()
	ids := append([]string(nil), srv.LastEventIDs...)
	srv.mu.Unlock()
	if len(ids) < 2 || ids[0] != "" || ids[1] != "1" {
		t.Errorf("Last-Event-ID headers %q", ids)
	}
	// A live event.
	e4 := srv.Publish("alert", "box", map[string]any{"kind": "disk-limit", "message": "full"})
	if r := next(); r.ClassUID != 2004 || r.Metadata.Sequence != e4.Seq {
		t.Fatalf("live record %+v", r)
	}
}

func ptrTo[T any](v T) *T { return &v }

// isInvalid tells if err is a client error with the code
// invalid_argument.
func isInvalid(err error) bool {
	var ce *client.Error
	return errors.As(err, &ce) && ce.Code == client.CodeInvalid
}
