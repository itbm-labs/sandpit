package server

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestRestartSandbox checks the restart call and its timeout.
func TestRestartSandbox(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	var op api.Operation
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "name": "box"}, &op)
	for query, want := range map[string]time.Duration{"": 10 * time.Second, "?timeout=0": 0, "?timeout=7": 7 * time.Second, "?timeout=999999999": 24 * time.Hour} {
		h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/box/restart"+query, nil, &op)
		if op.Kind != api.OperationKindSandboxRestart || mgr.stopT != want {
			t.Errorf("%q: operation %+v, timeout %v", query, op, mgr.stopT)
		}
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/restart?timeout=-1", nil)
	h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/sandboxes/none/restart", nil)
}

// TestUpdateSandbox checks the conversion and the checks of an update.
func TestUpdateSandbox(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "name": "box",
		"restart_policy": "unless-stopped", "idle_timeout_seconds": 1800, "auto_remove": true}, nil)
	if r := mgr.lastReq; r.RestartPolicy != sandbox.RestartUnlessStopped || r.IdleTimeout != 30*time.Minute || !r.AutoRemove {
		t.Errorf("create request %+v", r)
	}
	h.expect(http.StatusOK, "PATCH", "/v1/sandboxes/box", map[string]any{
		"resources": map[string]any{"cpus": 2, "disk_bytes": 1 << 30}, "env": map[string]string{"A": "1"}, "remove_env": []string{"B"},
		"add_mounts": []map[string]any{{"source": "/data", "destination": "/data", "read_only": true}}, "remove_mounts": []string{"/x"},
		"add_shadows": []string{"dist"}, "remove_shadows": []string{"out"}, "restart_policy": "no", "idle_timeout_seconds": 0, "auto_remove": false,
	}, nil)
	no, zero, off := sandbox.RestartNo, time.Duration(0), false
	want := sandbox.UpdateRequest{
		Resources: backend.Resources{CPUs: 2, DiskBytes: 1 << 30}, Env: map[string]string{"A": "1"}, RemoveEnv: []string{"B"},
		AddMounts: []backend.Mount{{Source: "/data", Destination: "/data", ReadOnly: true}}, RemoveMounts: []string{"/x"},
		AddShadows: []string{"dist"}, RemoveShadows: []string{"out"}, RestartPolicy: &no, IdleTimeout: &zero, AutoRemove: &off,
	}
	if !reflect.DeepEqual(mgr.lastUpdate, want) {
		t.Errorf("update %+v, want %+v", mgr.lastUpdate, want)
	}
	h.expect(http.StatusOK, "PATCH", "/v1/sandboxes/box", map[string]any{}, nil)
	if !reflect.DeepEqual(mgr.lastUpdate, sandbox.UpdateRequest{}) {
		t.Errorf("an empty update changes %+v", mgr.lastUpdate)
	}
	for name, body := range map[string]map[string]any{
		"negative CPUs":  {"resources": map[string]any{"cpus": -1}},
		"relative mount": {"add_mounts": []map[string]any{{"source": "data", "destination": "/data"}}},
		"bad name":       {"env": map[string]string{"A=B": "1"}},
		"negative time":  {"idle_timeout_seconds": -1},
		"huge time":      {"idle_timeout_seconds": int64(1) << 62},
		"unknown field":  {"name": "other"},
	} {
		if e := h.expectError(http.StatusBadRequest, "invalid_argument", "PATCH", "/v1/sandboxes/box", body); e.Message == "" {
			t.Errorf("%s: no message", name)
		}
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "idle_timeout_seconds": -5})
}

// TestAuthorizeUpdate checks that a run token can add only mounts in its
// roots.
func TestAuthorizeUpdate(t *testing.T) {
	s := &server{}
	root, other := t.TempDir(), t.TempDir()
	run := requestAs(runPrincipal(root))
	body := func(sources ...string) *api.SandboxUpdate {
		var list []api.Mount
		for _, src := range sources {
			list = append(list, api.Mount{Source: src, Destination: "/d"})
		}
		return &api.SandboxUpdate{AddMounts: &list}
	}
	if e := s.authorizeUpdate(run, body(root)); e != nil {
		t.Errorf("a mount in the root: %+v", e)
	}
	if e := s.authorizeUpdate(run, &api.SandboxUpdate{}); e != nil {
		t.Errorf("no mount: %+v", e)
	}
	e := s.authorizeUpdate(run, body(root, filepath.Join(other, "x")))
	if e == nil || e.Status != http.StatusForbidden || !strings.HasPrefix(e.Message, "add_mounts[1].source") {
		t.Errorf("a mount outside the roots: %+v", e)
	}
	admin := requestAs(principal{scope: "admin", transport: TransportSSH, token: true})
	if e := s.authorizeUpdate(admin, body(other)); e != nil {
		t.Errorf("admin: %+v", e)
	}
}

// TestSandboxLifecycleFields checks the lifecycle settings of the API model.
func TestSandboxLifecycleFields(t *testing.T) {
	used := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	mounts := []backend.Mount{{Source: "/w", Destination: "/w"}}
	sb := &sandbox.Sandbox{Name: "box", State: sandbox.StateRunning, Mounts: mounts, Resources: backend.Resources{CPUs: 1, MemoryBytes: 1 << 30, DiskBytes: 1 << 34},
		IdleTimeout: time.Hour, AutoRemove: true, LastUsedAt: used, NetReceived: 10, NetSent: 0,
		Pending: &sandbox.Settings{Resources: backend.Resources{CPUs: 2, MemoryBytes: 1 << 30, DiskBytes: 1 << 34}, Mounts: mounts, EnvNames: []string{"TOKEN"}, Env: map[string]string{"TOKEN": "s3cret"}}}
	got := apiSandbox(sb)
	if *got.RestartPolicy != api.RestartNo || *got.IdleTimeoutSeconds != 3600 || !*got.AutoRemove || !got.LastUsedAt.Equal(used) ||
		*got.NetworkReceivedBytes != 10 || got.NetworkSentBytes == nil {
		t.Errorf("sandbox %+v", got)
	}
	if p := got.Pending; p == nil || *p.Resources.Cpus != 2 || p.Resources.MemoryBytes != nil || p.Resources.DiskBytes != nil || p.Mounts != nil || p.Shadows != nil || !slices.Equal(*p.Env, []string{"TOKEN"}) {
		t.Errorf("pending %+v", got.Pending)
	}
	// Only the limits that change wait.
	if after := client.AfterStart(got).Resources; *after.Cpus != 2 || *after.MemoryBytes != 1<<30 || *after.DiskBytes != 1<<34 {
		t.Errorf("after the start: %+v", after)
	}
	sb.Pending.Resources = sb.Resources
	if p := apiSandbox(sb).Pending; p == nil || p.Resources != nil {
		t.Errorf("pending %+v with the same limits", p)
	}
	sb.State, sb.Pending, sb.IdleTimeout, sb.AutoRemove, sb.LastUsedAt = sandbox.StateStopped, nil, 0, false, time.Time{}
	sb.RestartPolicy = sandbox.RestartUnlessStopped
	got = apiSandbox(sb)
	if *got.RestartPolicy != api.RestartUnlessStopped || got.IdleTimeoutSeconds != nil || got.AutoRemove != nil || got.LastUsedAt != nil ||
		got.NetworkReceivedBytes != nil || got.Pending != nil {
		t.Errorf("sandbox %+v", got)
	}
}

// TestSandboxLogs checks the call for the logs: its parameters, its lines and
// its errors.
func TestSandboxLogs(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "name": "box"}, nil)
	at := time.Date(2026, 5, 1, 12, 0, 0, 5000, time.UTC)
	mgr.mu.Lock()
	mgr.logEntries = [][]sandbox.LogEntry{
		{{Time: at, Source: sandbox.LogAgent, Message: "hello <b>"}, {Source: sandbox.LogHelper, Message: ""}},
		nil, // the connection stays open
		{{Time: at, Source: sandbox.LogAgent, Message: "end"}},
	}
	mgr.mu.Unlock()

	resp, body := h.do("GET", "/v1/sandboxes/box/logs?follow=true&tail=5&source=agent", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/x-ndjson" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("status %d, header %v", resp.StatusCode, resp.Header)
	}
	if want := (sandbox.LogRequest{Source: sandbox.LogAgent, Tail: 5, Follow: true}); mgr.lastLogs != want {
		t.Errorf("request %+v, want %+v", mgr.lastLogs, want)
	}
	var got []api.SandboxLogEntry
	lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	for _, l := range lines {
		var e api.SandboxLogEntry
		if l == "" {
			continue
		}
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		got = append(got, e)
	}
	want := []api.SandboxLogEntry{{Time: &at, Source: "agent", Message: "hello <b>"}, {Source: "helper"}, {Time: &at, Source: "agent", Message: "end"}}
	if len(lines) != 4 || !reflect.DeepEqual(got, want) {
		t.Errorf("lines %q", lines)
	}

	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/logs", nil, nil)
	if want := (sandbox.LogRequest{Tail: -1}); mgr.lastLogs != want {
		t.Errorf("request without parameters %+v, want %+v", mgr.lastLogs, want)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/sandboxes/box/logs?tail=-1", nil)
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/sandboxes/box/logs?tail=x", nil)
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/sandboxes/none/logs", nil)
	mgr.mu.Lock()
	mgr.logEntries, mgr.logErr = nil, &sandbox.Error{Code: sandbox.CodeInvalid, Message: "no such source"}
	mgr.mu.Unlock()
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/sandboxes/box/logs?source=other", nil)
}

// TestPruneTemplatesCall checks the call that removes unused templates.
func TestPruneTemplatesCall(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.tmpls = []sandbox.TemplateInfo{{Template: &templates.Template{ID: "aaa", Ref: "docker.io/library/alpine:3.22", SizeBytes: 1000}}}
	var res api.TemplatePruneResult
	h.expect(http.StatusOK, "POST", "/v1/templates/prune", map[string]any{}, &res)
	if res.Templates == nil || len(res.Templates) != 0 || res.LeftoverBytes != 7 || res.FreedBytes != 7 {
		t.Errorf("prune %+v", res)
	}
	h.expect(http.StatusOK, "POST", "/v1/templates/prune", map[string]any{"all": true, "dry_run": true}, &res)
	if len(res.Templates) != 1 || res.Templates[0].Id != "aaa" || res.FreedBytes != 1007 || len(mgr.Templates()) != 1 {
		t.Errorf("dry run %+v", res)
	}
	h.expect(http.StatusOK, "POST", "/v1/templates/prune", map[string]any{"all": true}, &res)
	if len(mgr.Templates()) != 0 {
		t.Errorf("templates %+v", mgr.Templates())
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/templates/prune", map[string]any{"force": true})
}
