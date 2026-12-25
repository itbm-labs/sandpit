package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

type signAnswer struct {
	allow bool
	scope string
	err   error
}

func (h *harness) askSignature(ctx context.Context, comment string) chan signAnswer {
	ch := make(chan signAnswer, 1)
	go func() {
		a, sc, err := h.appr.AskSignature(ctx, approvals.Request{
			Sandbox: "sb1",
			Process: &approvals.ProcessInfo{PID: 3, Command: "ssh"},
			SSH: &approvals.SSHSign{
				KeyFingerprint: "SHA256:key",
				KeyType:        "ssh-ed25519",
				KeyComment:     comment,
				Purpose:        "ssh-auth",
				User:           "git",
				ServerHostKey:  "SHA256:host",
			},
		})
		ch <- signAnswer{a, sc, err}
	}()
	return ch
}

func (h *harness) waitApprovals(n int) []api.Approval {
	h.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var list []api.Approval
		h.expect(http.StatusOK, "GET", "/v1/approvals", nil, &list)
		if len(list) == n {
			return list
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("approvals %+v, want %d", list, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func recvSignAnswer(t *testing.T, ch chan signAnswer) signAnswer {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("AskSignature did not return")
		return signAnswer{}
	}
}

func TestSignatureApprovals(t *testing.T) {
	h := newHarness(t)
	const comment = "work-key-comment"
	ch := h.askSignature(context.Background(), comment)
	p := h.waitApprovals(1)[0]
	if p.Kind == nil || *p.Kind != api.ApprovalKindSSHSign || p.Host != "" || p.Port != 0 || p.Ip != nil || p.PathType != nil || p.Sandbox != "sb1" || p.State != api.ApprovalStatePending {
		t.Errorf("approval %+v", p)
	}
	s := p.Ssh
	if s == nil || deref(s.KeyFingerprint) != "SHA256:key" || deref(s.KeyType) != "ssh-ed25519" || deref(s.KeyComment) != comment ||
		deref(s.Purpose) != "ssh-auth" || deref(s.User) != "git" || deref(s.ServerHostKey) != "SHA256:host" || s.Namespace != nil {
		t.Errorf("ssh %+v", s)
	}
	if p.Process == nil || deref(p.Process.Command) != "ssh" {
		t.Errorf("process %+v", p.Process)
	}
	if p.Warning == nil || !strings.Contains(*p.Warning, "Nothing checked it") {
		t.Errorf("warning %v", p.Warning)
	}
	// host and port are required, so they are in the JSON.
	_, raw := h.do("GET", "/v1/approvals", nil)
	if !strings.Contains(string(raw), `"host":""`) || !strings.Contains(string(raw), `"port":0`) || !strings.Contains(string(raw), `"kind":"ssh-sign"`) {
		t.Errorf("JSON %s", raw)
	}

	// "always" is not valid for a signature, and the port check does not
	// apply.
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "allow", "scope": "always"})
	if !strings.Contains(e.Message, "once or sandbox") || e.Hint == nil || !strings.Contains(*e.Hint, `"sandbox"`) {
		t.Errorf("always: %+v", e)
	}
	for _, sc := range []string{"sandbox", "always"} {
		e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "deny", "scope": sc})
		if !strings.Contains(e.Message, "this signature only") || e.Hint == nil || strings.Contains(*e.Hint, "policy deny") {
			t.Errorf("deny %s: %+v", sc, e)
		}
	}
	h.waitApprovals(1)
	var ans api.Approval
	h.expect(http.StatusOK, "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "allow", "scope": "sandbox"}, &ans)
	if ans.State != api.ApprovalStateAllowed || ans.Kind == nil || *ans.Kind != api.ApprovalKindSSHSign || ans.Ssh == nil {
		t.Errorf("answer %+v", ans)
	}
	if r := recvSignAnswer(t, ch); !r.allow || r.scope != approvals.ScopeSandbox || r.err != nil {
		t.Errorf("AskSignature = %+v", r)
	}
	// A signature answer adds no rule.
	if rules := h.pol.Rules("sb1", false); len(rules) != 0 {
		t.Errorf("rules %+v", rules)
	}
	h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "deny"})

	// Once and deny.
	for _, tt := range []struct {
		body  map[string]any
		state api.ApprovalState
		allow bool
	}{
		{map[string]any{"decision": "allow"}, api.ApprovalStateAllowed, true},
		{map[string]any{"decision": "allow", "scope": "once"}, api.ApprovalStateAllowed, true},
		{map[string]any{"decision": "deny"}, api.ApprovalStateDenied, false},
	} {
		ch := h.askSignature(context.Background(), comment)
		p := h.waitApprovals(1)[0]
		h.expect(http.StatusOK, "POST", "/v1/approvals/"+p.Id, tt.body, &ans)
		if ans.State != tt.state {
			t.Errorf("%v: state %s", tt.body, ans.State)
		}
		if r := recvSignAnswer(t, ch); r.allow != tt.allow || r.scope != approvals.ScopeOnce || r.err != nil {
			t.Errorf("%v: AskSignature = %+v", tt.body, r)
		}
	}

	// The log has the kind, and no text of the guest or the host agent.
	logs := h.logs.String()
	if !strings.Contains(logs, `"kind":"ssh-sign"`) {
		t.Errorf("logs have no kind: %s", logs)
	}
	if strings.Contains(logs, comment) || strings.Contains(logs, "SHA256:host") {
		t.Errorf("logs have signature data: %s", logs)
	}
}

// A network approval has the kind network in the API, and keeps its port
// check.
func TestNetworkApprovalKind(t *testing.T) {
	h := newHarness(t)
	ch := make(chan policy.Action, 1)
	go func() {
		a, _ := h.appr.Ask(context.Background(), approvals.Request{Sandbox: "sb1", Host: "new.example.com", Port: 0})
		ch <- a
	}()
	p := h.waitApprovals(1)[0]
	if p.Kind == nil || *p.Kind != api.ApprovalKindNetwork || p.Ssh != nil {
		t.Errorf("approval %+v", p)
	}
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "allow", "scope": "sandbox"})
	if !strings.Contains(e.Message, "no port") {
		t.Errorf("port check: %+v", e)
	}
	h.expect(http.StatusOK, "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "deny"}, nil)
	if a := <-ch; a != policy.Deny {
		t.Errorf("Ask = %s", a)
	}
}

// The approval events of a signature carry the kind and the key, as the
// API model does.
func TestSignatureApprovalEvents(t *testing.T) {
	h := newHarness(t)
	evs, unsub := h.bus.Subscribe(events.Filter{Types: []string{events.TypeApprovalRequested, events.TypeApprovalResolved}})
	defer unsub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := h.askSignature(ctx, "event-key")
	h.waitApprovals(1)
	cancel()
	if r := recvSignAnswer(t, ch); r.allow || r.err == nil {
		t.Errorf("AskSignature after the end of ctx = %+v", r)
	}
	h.waitApprovals(0)
	var states []string
	for len(states) < 2 {
		select {
		case ev := <-evs:
			b, err := json.Marshal(ev.Data)
			if err != nil {
				t.Fatal(err)
			}
			var ap api.Approval
			if err := json.Unmarshal(b, &ap); err != nil {
				t.Fatal(err)
			}
			if ap.Kind == nil || *ap.Kind != api.ApprovalKindSSHSign || ap.Ssh == nil || deref(ap.Ssh.KeyComment) != "event-key" {
				t.Errorf("event data %s", b)
			}
			states = append(states, string(ap.State))
		case <-time.After(5 * time.Second):
			t.Fatalf("events %v", states)
		}
	}
	if strings.Join(states, " ") != "pending expired" {
		t.Errorf("states %v", states)
	}
}
