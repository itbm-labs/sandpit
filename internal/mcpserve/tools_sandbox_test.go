package mcpserve

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestSandboxList(t *testing.T) {
	h := newHarness(t, Options{Scope: ScopeRead})
	h.fake.AddSandbox(api.Sandbox{Name: "b-sb", Agent: "claude", Labels: &map[string]string{"team": "x"}})
	h.fake.AddSandbox(api.Sandbox{Name: "a-sb", Agent: "shell", Mode: api.Mountless, Error: ptr("bad\x1b[2Jthing\nhappened")})
	var out sandboxListOut
	h.call("sandbox_list", map[string]any{}, &out)
	if len(out.Sandboxes) != 2 || out.Sandboxes[0].Name != "a-sb" || out.Sandboxes[1].Name != "b-sb" {
		t.Fatalf("sandboxes = %+v", out.Sandboxes)
	}
	if got := out.Sandboxes[0].Error; strings.ContainsAny(got, "\x1b\n") {
		t.Errorf("error text %q has control characters", got)
	}
	if out.Sandboxes[1].Labels["team"] != "x" || out.Sandboxes[1].State != "running" {
		t.Errorf("sandbox = %+v", out.Sandboxes[1])
	}
	h.call("sandbox_list", map[string]any{"labels": []string{"team=x"}}, &out)
	if len(out.Sandboxes) != 1 || out.Sandboxes[0].Name != "b-sb" {
		t.Errorf("label filter: %+v", out.Sandboxes)
	}
	h.call("sandbox_list", map[string]any{"agent": "shell"}, &out)
	if len(out.Sandboxes) != 1 || out.Sandboxes[0].Name != "a-sb" {
		t.Errorf("agent filter: %+v", out.Sandboxes)
	}
}

func TestSandboxListLimit(t *testing.T) {
	h := newHarness(t, Options{Scope: ScopeRead})
	for i := range maxList + 5 {
		h.fake.AddSandbox(api.Sandbox{Name: fmt.Sprintf("sb-%03d", i), Agent: "shell"})
	}
	var out sandboxListOut
	h.call("sandbox_list", map[string]any{}, &out)
	if len(out.Sandboxes) != maxList || out.Omitted != 5 {
		t.Errorf("got %d sandboxes and %d omitted, want %d and 5", len(out.Sandboxes), out.Omitted, maxList)
	}
}

func TestSandboxGet(t *testing.T) {
	h := newHarness(t, Options{Scope: ScopeRead})
	h.fake.AddSandbox(api.Sandbox{
		Name:      "sb",
		Agent:     "claude",
		Mode:      api.Review,
		Workspace: ptr("/home/u/proj"),
		Workdir:   ptr("/home/u/proj"),
		Mounts:    []api.Mount{{Source: "/home/u/proj", Destination: "/home/u/proj", ReadOnly: ptr(true)}},
		Resources: api.Resources{Cpus: ptr(2), MemoryBytes: ptr(int64(4 << 30))},
		Review:    &api.ReviewInfo{Pending: 3, Unchecked: ptr(true)},
		Clone:     &api.CloneInfo{Remote: "sandpit-sb", Branch: ptr("a\x1bb"), UnfetchedCommits: ptr(2), UncommittedFiles: ptr(1), Unchecked: ptr(true)},
		Warnings:  &[]string{"one\u202ewarning"},
		Guard:     &api.GuardInfo{Open: 1, Alerts: []api.GuardAlert{{Id: "g-1a2b3c4d", Message: "the hook\x1b[2J changed"}}},
		Helper:    &api.SandboxHelper{Parent: "parent", Server: "github"},
	})
	var out sandboxDetail
	h.call("sandbox_get", map[string]any{"name": "sb"}, &out)
	if out.Name != "sb" || out.Mode != "review" || out.Workspace != "/home/u/proj" || out.Workdir != "/home/u/proj" {
		t.Errorf("detail = %+v", out)
	}
	if len(out.Mounts) != 1 || !out.Mounts[0].ReadOnly || out.Resources.CPUs != 2 || out.Resources.MemoryBytes != 4<<30 {
		t.Errorf("mounts or resources = %+v %+v", out.Mounts, out.Resources)
	}
	if out.Review == nil || out.Review.Pending != 3 || !out.Review.Unchecked {
		t.Errorf("review = %+v", out.Review)
	}
	if len(out.Warnings) != 1 || strings.ContainsRune(out.Warnings[0], '\u202e') {
		t.Errorf("warnings = %q", out.Warnings)
	}
	if len(out.Alerts) != 1 || !strings.HasPrefix(out.Alerts[0], "g-1a2b3c4d: the hook") || strings.Contains(out.Alerts[0], "\x1b") {
		t.Errorf("alerts = %q", out.Alerts)
	}
	if c := out.Clone; c == nil || c.Remote != "sandpit-sb" || strings.Contains(c.Branch, "\x1b") || c.UnfetchedCommits != 2 || c.UncommittedFiles != 1 || !c.Unchecked {
		t.Errorf("clone = %+v", c)
	}
	if out.Helper == nil || out.Helper.Parent != "parent" {
		t.Errorf("helper = %+v", out.Helper)
	}
	msg := h.callErr("sandbox_get", map[string]any{"name": "gone"})
	if !strings.Contains(msg, "not found") {
		t.Errorf("error = %q", msg)
	}
	if msg := h.callErr("sandbox_get", map[string]any{"name": "a/b"}); !strings.Contains(msg, "bad character") {
		t.Errorf("error = %q", msg)
	}
}

func TestSandboxCreate(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, Options{WorkspaceRoots: []string{root}})

	var out sandboxCreateOut
	h.call("sandbox_create", map[string]any{"agent": "shell", "workspace": "proj", "labels": map[string]string{"team": "x"}, "cpus": 2, "memory": "512MiB"}, &out)
	if out.Name != "shell-proj" || out.State != "running" || out.Mode != "direct" || out.Workspace != proj {
		t.Errorf("result = %+v", out)
	}
	reqs := h.fake.RequestsTo("POST", "/v1/sandboxes")
	if len(reqs) != 1 {
		t.Fatalf("got %d create requests", len(reqs))
	}
	var req api.SandboxCreate
	if err := json.Unmarshal(reqs[0].Body, &req); err != nil {
		t.Fatal(err)
	}
	if req.Labels == nil || (*req.Labels)[CreatedLabel] != "1" || (*req.Labels)["team"] != "x" {
		t.Errorf("labels = %v", req.Labels)
	}
	if req.Resources == nil || deref(req.Resources.Cpus) != 2 || deref(req.Resources.MemoryBytes) != 512<<20 {
		t.Errorf("resources = %+v", req.Resources)
	}
	if deref(req.Workspace) != proj {
		t.Errorf("workspace = %q, want %q", deref(req.Workspace), proj)
	}

	// No workspace: a mountless sandbox that does not start.
	h.call("sandbox_create", map[string]any{"agent": "shell", "name": "bare", "start": false}, &out)
	if out.Name != "bare" || out.State != "stopped" || out.Mode != "mountless" {
		t.Errorf("result = %+v", out)
	}
	// The label of the server wins over a label of the caller.
	h.call("sandbox_create", map[string]any{"agent": "shell", "name": "lbl", "labels": map[string]string{CreatedLabel: "0"}}, &out)
	if sb, err := h.srv.c.GetSandbox(t.Context(), "lbl"); err != nil || (*sb.Labels)[CreatedLabel] != "1" {
		t.Errorf("sandbox lbl: %v %+v", err, sb)
	}
}

func TestSandboxCreateRefused(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	h := newHarness(t, Options{WorkspaceRoots: []string{root}})
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"agent": ""}, "agent is required"},
		{map[string]any{"agent": "shell", "workspace": outside}, "not in a workspace root"},
		{map[string]any{"agent": "shell", "workspace": "../x"}, "not in a workspace root"},
		{map[string]any{"agent": "shell", "template": "oci-layout:/etc"}, "registry reference"},
		{map[string]any{"agent": "shell", "template": "docker-archive:/tmp/x.tar"}, "registry reference"},
		{map[string]any{"agent": "shell", "template": "/var/lib/image"}, "registry reference"},
		{map[string]any{"agent": "shell", "template": "a b"}, "not a valid image reference"},
		{map[string]any{"agent": "shell", "mode": "wild"}, "mode must be"},
		{map[string]any{"agent": "shell", "memory": "lots"}, "memory must be"},
		{map[string]any{"agent": "shell", "memory": "2TiB"}, "memory must be"},
		{map[string]any{"agent": "shell", "cpus": -1}, "cpus must be"},
		{map[string]any{"agent": "shell", "name": "a/b"}, "bad character"},
	} {
		msg := h.callErr("sandbox_create", tc.args)
		if !strings.Contains(msg, tc.want) {
			t.Errorf("sandbox_create %v: error %q, want %q", tc.args, msg, tc.want)
		}
	}
	labels := map[string]string{}
	for i := range maxLabels {
		labels[fmt.Sprintf("k%d", i)] = "v"
	}
	if msg := h.callErr("sandbox_create", map[string]any{"agent": "shell", "labels": labels}); !strings.Contains(msg, "labels has more than") {
		t.Errorf("error = %q", msg)
	}
	if n := len(h.fake.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("the fake got %d create requests, want 0", n)
	}
}

func TestSandboxCreateNoRoots(t *testing.T) {
	h := newHarness(t, Options{})
	msg := h.callErr("sandbox_create", map[string]any{"agent": "shell", "workspace": t.TempDir()})
	if !strings.Contains(msg, "no workspace roots") {
		t.Errorf("error = %q", msg)
	}
}

func TestSandboxStartStopRemove(t *testing.T) {
	h := newHarness(t, Options{})
	h.addRunning("sb")
	var st stateOut
	h.call("sandbox_stop", map[string]any{"name": "sb", "timeout_s": 5}, &st)
	if st.State != "stopped" {
		t.Errorf("after stop: %+v", st)
	}
	h.call("sandbox_start", map[string]any{"name": "sb"}, &st)
	if st.State != "running" {
		t.Errorf("after start: %+v", st)
	}
	if msg := h.callErr("sandbox_remove", map[string]any{"name": "sb"}); !strings.Contains(msg, "running") {
		t.Errorf("remove of a running sandbox: %q", msg)
	}
	h.call("sandbox_remove", map[string]any{"name": "sb", "force": true}, &st)
	if st.State != "removed" {
		t.Errorf("after remove: %+v", st)
	}
	if msg := h.callErr("sandbox_start", map[string]any{"name": "sb"}); !strings.Contains(msg, "not found") {
		t.Errorf("start of a removed sandbox: %q", msg)
	}
	if msg := h.callErr("sandbox_stop", map[string]any{"name": "sb", "timeout_s": 301}); !strings.Contains(msg, "timeout_s") {
		t.Errorf("stop with a bad timeout: %q", msg)
	}
}

func TestParseSize(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
	}{
		{"1024", 1024},
		{"512k", 512 << 10},
		{"512MiB", 512 << 20},
		{"4g", 4 << 30},
		{"4GB", 4 << 30},
		{"1.5GiB", 3 << 29},
		{" 2 GiB ", 2 << 30},
		{"1t", 1 << 40},
	} {
		got, err := parseSize(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("parseSize(%q) = %d, %v, want %d", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{"", "lots", "-1g", "NaN", "Inf", "1e30g", "g"} {
		if got, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) = %d, want an error", in, got)
		}
	}
}

func TestCheckTemplate(t *testing.T) {
	for _, ref := range []string{"ghcr.io/itbm-labs/sandpit/shell:1", "docker.io/library/alpine:3.20", "registry.local:5000/a/b@sha256:abc"} {
		if err := checkTemplate(ref); err != nil {
			t.Errorf("checkTemplate(%q): %v", ref, err)
		}
	}
	for _, ref := range []string{"oci-layout:/x", "docker-archive:/x.tar", "/abs", "./rel", "~/home", "a\nb", strings.Repeat("a", 513)} {
		if err := checkTemplate(ref); err == nil {
			t.Errorf("checkTemplate(%q) accepted a bad reference", ref)
		}
	}
}
