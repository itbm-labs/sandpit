package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guardstore"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func guardAlert(id string) sandbox.GuardAlert {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return sandbox.GuardAlert{
		Alert: guardstore.Alert{ID: id, SandboxID: "0123456789ab", Sandbox: "web", Kind: "git-hook-restored", Action: "removed", Path: "/repo/.git/hooks/pre-push",
			Message: "removed", State: "open", FirstAt: at, LastAt: at, Count: 2},
		Restorable: true, Copy: "/state/guard/" + id + "/copy", Command: "sandpit guard restore " + id,
	}
}

func TestGuardAlerts(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	m.guard = []sandbox.GuardAlert{guardAlert("g-00000001"), guardAlert("g-00000002")}
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "web", State: sandbox.StateRunning, Guard: &sandbox.GuardInfo{Open: 30, Alerts: m.guard}})

	var sb api.Sandbox
	h.expect(http.StatusOK, http.MethodGet, "/v1/sandboxes/web", nil, &sb)
	if sb.Guard == nil || sb.Guard.Open != 30 || len(sb.Guard.Alerts) != 2 {
		t.Fatalf("guard of the sandbox %+v", sb.Guard)
	}
	var list []api.GuardAlert
	h.expect(http.StatusOK, http.MethodGet, "/v1/guard/alerts?sandbox=web&closed=true", nil, &list)
	if len(list) != 2 || list[0].Id != "g-00000001" || !list[0].Restorable || deref(list[0].Command) != "sandpit guard restore g-00000001" || list[0].Key != nil || list[0].Count != 2 {
		t.Fatalf("list %+v", list)
	}
	if m.guardArgs != "web true" {
		t.Errorf("the manager got %q", m.guardArgs)
	}
	h.expect(http.StatusOK, http.MethodPost, "/v1/sandboxes/web/guard/check", nil, &list)
	if len(list) != 2 {
		t.Errorf("check %+v", list)
	}
	h.expectError(http.StatusNotFound, "not_found", http.MethodPost, "/v1/sandboxes/none/guard/check", nil)
	var ch api.GuardChange
	h.expect(http.StatusOK, http.MethodGet, "/v1/guard/alerts/g-00000001", nil, &ch)
	if ch.Alert.Id != "g-00000001" || !strings.Contains(ch.Diff, "+x") {
		t.Errorf("change %+v", ch)
	}
	var a api.GuardAlert
	h.expect(http.StatusOK, http.MethodPost, "/v1/guard/alerts/g-00000001/restore", nil, &a)
	if a.State != "restored" {
		t.Errorf("restore %+v", a)
	}
	h.expect(http.StatusOK, http.MethodPost, "/v1/guard/alerts/g-00000002/accept", nil, &a)
	if a.State != "accepted" {
		t.Errorf("accept %+v", a)
	}
	h.expect(http.StatusNoContent, http.MethodDelete, "/v1/guard/alerts/g-00000002", nil, nil)
	for _, c := range [][2]string{{http.MethodGet, ""}, {http.MethodDelete, ""}, {http.MethodPost, "/restore"}, {http.MethodPost, "/accept"}} {
		h.expectError(http.StatusNotFound, "not_found", c[0], "/v1/guard/alerts/g-00000002"+c[1], nil)
	}
}
