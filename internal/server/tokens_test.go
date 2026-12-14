package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/itbm/sandpit/internal/approvals"
	"github.com/itbm/sandpit/internal/events"
	"github.com/itbm/sandpit/internal/sandbox"
	"github.com/itbm/sandpit/pkg/api"
)

func TestTokensStub(t *testing.T) {
	expectStubs(t, "Remote host access", []stubRoute{
		{"GET", "/v1/tokens", nil},
		{"POST", "/v1/tokens", map[string]any{"name": "ci", "scope": "read"}},
		{"DELETE", "/v1/tokens/t1", nil},
	})
}

func TestScopeOf(t *testing.T) {
	r := httptest.NewRequest("GET", "/v1/health", nil)
	if got := scopeOf(r); got != "admin" {
		t.Errorf("scope with no principal %q, want admin", got)
	}
	for _, sc := range []string{"read", "run", "admin"} {
		r := r.WithContext(withPrincipalScope(context.Background(), sc))
		if got := scopeOf(r); got != sc {
			t.Errorf("scope %q, want %q", got, sc)
		}
	}
	if !rootsAllow(r, "/home/u/proj") {
		t.Error("rootsAllow refused a path with no token")
	}
}

func TestTokensHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})

	rec.expect(t, "authorizeCreate", func() {
		h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "workspace": "/home/u/proj"}, nil)
	})
	rec.expect(t, "authorizePublish", func() {
		var p api.Port
		h.expect(http.StatusCreated, "POST", "/v1/sandboxes/box/ports", map[string]any{"host_port": 8080, "guest_port": 3000}, &p)
		if deref(p.HostIp) != "127.0.0.1" || p.HostPort != 8080 {
			t.Errorf("port %+v", p)
		}
	})
	var pull api.Operation
	rec.expect(t, "authorizePull", func() {
		h.expect(http.StatusAccepted, "POST", "/v1/templates/pull", map[string]any{"ref": "ubuntu:24.04"}, &pull)
	})
	rec.expect(t, "redactOperation", func() {
		var op api.Operation
		h.expect(http.StatusOK, "GET", "/v1/operations/"+pull.Id, nil, &op)
		if op.Id != pull.Id || deref(op.Target) != "ubuntu:24.04" {
			t.Errorf("operation %+v", op)
		}
	})
	rec.expect(t, "redactEvent", func() {
		_, ch, _ := openEvents(t, h, "")
		time.Sleep(50 * time.Millisecond)
		e := h.bus.Publish(events.Event{Type: events.TypeAlert, Sandbox: "box", Data: events.Alert{Kind: "disk-limit", Message: "full"}})
		m := nextEvent(t, ch)
		if m.event != "alert" || m.id == "" || e.Seq == 0 {
			t.Errorf("event %+v", m)
		}
	})
	rec.expect(t, "redactApproval", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _, _ = h.appr.AskSignature(ctx, approvals.Request{Sandbox: "box", SSH: &approvals.SSHSign{KeyFingerprint: "SHA256:key", Purpose: "ssh-auth"}})
		}()
		list := h.waitApprovals(1)
		if list[0].Sandbox != "box" || list[0].Ssh == nil {
			t.Errorf("approval %+v", list[0])
		}
		cancel()
		<-done
	})
	rec.expect(t, "fillSystemInfoRemote", func() {
		var info api.SystemInfo
		h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
		if info.DaemonId != nil || info.Client != nil {
			t.Errorf("system info remote fields %v %v", info.DaemonId, info.Client)
		}
	})
}
