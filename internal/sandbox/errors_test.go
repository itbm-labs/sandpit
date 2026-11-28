package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/itbm/sandpit/internal/backend"
	"github.com/itbm/sandpit/internal/policy"
	"github.com/itbm/sandpit/internal/templates"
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
	if got := asError(fmt.Errorf("bad\x1b[2J‮text"), CodeInternal); strings.ContainsAny(got.Message, "\x1b‮") {
		t.Errorf("asError kept control characters: %q", got.Message)
	}
	if got := asError(errors.New(strings.Repeat("x", 10*maxErrText)), CodeInternal); len(got.Message) > maxErrText+3 {
		t.Errorf("asError did not cut a long text: %d bytes", len(got.Message))
	}
}

func TestPruneOps(t *testing.T) {
	now := time.Now().UTC()
	m := &manager{ops: map[string]*Operation{
		"old":     {ID: "old", FinishedAt: now.Add(-opKeep - time.Minute)},
		"recent":  {ID: "recent", FinishedAt: now.Add(-time.Minute)},
		"running": {ID: "running", State: OpRunning},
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

	m.ops = map[string]*Operation{}
	for i := range maxOps + 5 {
		id := fmt.Sprintf("op-%d", i)
		m.ops[id] = &Operation{ID: id, FinishedAt: now.Add(time.Duration(i) * time.Millisecond)}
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
