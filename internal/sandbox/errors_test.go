package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/templates"
)

func TestAsError(t *testing.T) {
	own := &Error{Code: CodeForbidden, Message: "own"}
	for _, tc := range []struct {
		err  error
		code string
	}{
		{own, CodeForbidden},
		{fmt.Errorf("wrapped: %w", own), CodeForbidden},
		{context.Canceled, CodeUnavailable},
		{fmt.Errorf("x: %w", context.DeadlineExceeded), CodeUnavailable},
		{fmt.Errorf("x: %w", policy.ErrInvalid), CodeInvalid},
		{fmt.Errorf("x: %w", policy.ErrConflict), CodeConflict},
		{fmt.Errorf("x: %w", policy.ErrRuleNotFound), CodeNotFound},
		{fmt.Errorf("x: %w", policy.ErrLocked), CodeForbidden},
		{fmt.Errorf("x: %w", templates.ErrNotFound), CodeNotFound},
		{fmt.Errorf("x: %w", templates.ErrInUse), CodeConflict},
		{fmt.Errorf("x: %w", backend.ErrNotRunning), CodeConflict},
		{errors.New("other"), CodeInternal},
	} {
		got := asError(tc.err, CodeInternal)
		if got == nil || got.Code != tc.code {
			t.Errorf("asError(%v) = %+v, want the code %s", tc.err, got, tc.code)
		}
	}
	if asError(nil, CodeInternal) != nil {
		t.Error("asError(nil) is not nil")
	}
	if got := asError(fmt.Errorf("bad\x1b[2J\u202etext"), CodeInternal); strings.ContainsAny(got.Message, "\x1b\u202e") {
		t.Errorf("asError kept control characters: %q", got.Message)
	}
	if got := asError(errors.New(strings.Repeat("x", 10*maxErrText)), CodeInternal); len(got.Message) > maxErrText+3 {
		t.Errorf("asError did not cut a long text: %d bytes", len(got.Message))
	}
}

// A locked policy error gets the reason org_locked. An Error keeps its
// reason in JSON, and ErrorReason gives it; an Error with no reason has no
// reason key.
func TestErrorReason(t *testing.T) {
	e := asError(fmt.Errorf("remove rule: %w", policy.ErrLocked), CodeInternal)
	if e.Code != CodeForbidden || e.Reason != ReasonOrgLocked || e.ErrorReason() != "org_locked" {
		t.Errorf("locked error %+v", e)
	}
	var nilErr *Error
	if nilErr.ErrorReason() != "" {
		t.Error("a nil Error has a reason")
	}
	if (&Error{Code: CodeInvalid, Message: "m"}).ErrorReason() != "" {
		t.Error("an Error with no reason has a reason")
	}
	var r interface{ ErrorReason() string } = &Error{Reason: ReasonKitInvalid}
	if r.ErrorReason() != ReasonKitInvalid {
		t.Errorf("reason %q", r.ErrorReason())
	}
	b, err := json.Marshal(&Error{Code: CodeForbidden, Message: "m", Reason: ReasonKitApprovalRequired})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"code":"forbidden","message":"m","reason":"kit_approval_required"}` {
		t.Errorf("JSON %s", b)
	}
	if b, _ := json.Marshal(&Error{Code: CodeInvalid, Message: "m"}); strings.Contains(string(b), "reason") {
		t.Errorf("an Error with no reason has a reason key: %s", b)
	}
	for _, c := range []struct{ got, want string }{
		{ReasonKitInvalid, "kit_invalid"},
		{ReasonKitTooLarge, "kit_too_large"},
		{ReasonKitCapabilityUnsupported, "kit_capability_unsupported"},
		{ReasonKitApprovalRequired, "kit_approval_required"},
		{ReasonKitCredentialMissing, "kit_credential_missing"},
		{ReasonOrgLocked, "org_locked"},
		{ReasonOrgPolicyInvalid, "org_policy_invalid"},
		{OpSandboxImport, "sandbox.import"},
		{OpTemplateImport, "template.import"},
		{OpKitPull, "kit.pull"},
		{OpRecreate, "sandbox.recreate"},
		{OpMCPLogin, "mcp.login"},
		{ReasonBuilderLost, "builder_lost"},
		{OpBuilderRelease, "builder.release"},
		{OpTemplatePush, "template.push"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestPruneOps(t *testing.T) {
	now := time.Now()
	done := func(id string, at time.Time) *Operation {
		return &Operation{ID: id, FinishedAt: at.UTC(), ended: at}
	}
	m := &manager{ops: map[string]*Operation{
		"old":     done("old", now.Add(-opKeep-time.Minute)),
		"recent":  done("recent", now.Add(-time.Minute)),
		"running": {ID: "running", State: OpRunning},
		// The clock of the host jumped after the end of the operation.
		"jump": {ID: "jump", FinishedAt: now.UTC().Add(-48 * time.Hour), ended: now.Add(-time.Second)},
	}}
	m.pruneOpsLocked(now)
	if _, ok := m.ops["old"]; ok {
		t.Error("an operation older than 1 hour stays")
	}
	if _, ok := m.ops["recent"]; !ok {
		t.Error("a recent operation was removed")
	}
	if _, ok := m.ops["running"]; !ok {
		t.Error("a running operation was removed")
	}
	if _, ok := m.ops["jump"]; !ok {
		t.Error("an operation went because the clock jumped")
	}

	m.ops = map[string]*Operation{}
	for i := range maxOps + 5 {
		id := fmt.Sprintf("op-%d", i)
		m.ops[id] = done(id, now.Add(time.Duration(i)*time.Millisecond))
	}
	m.ops["running"] = &Operation{ID: "running", State: OpRunning}
	m.pruneOpsLocked(now)
	if len(m.ops) >= maxOps {
		t.Errorf("%d operations stay, want fewer than %d", len(m.ops), maxOps)
	}
	if _, ok := m.ops["op-0"]; ok {
		t.Error("the oldest operation stays")
	}
	if _, ok := m.ops[fmt.Sprintf("op-%d", maxOps+4)]; !ok {
		t.Error("the newest operation was removed")
	}
	if _, ok := m.ops["running"]; !ok {
		t.Error("a running operation was removed")
	}
}
