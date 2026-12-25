package cli

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestCreateCaches(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.mustRun(0, "create", "shell", ws, "--name", "box", "--cache", "npm,go", "--cache", "npm")
	var req api.SandboxCreate
	h.body(http.MethodPost, "/v1/sandboxes", &req)
	if req.Caches == nil || !slices.Equal(*req.Caches, []api.PackageCacheName{"npm", "go"}) || req.CacheScope != nil {
		t.Errorf("request = %+v, scope %v", req.Caches, req.CacheScope)
	}
	h.mustRun(0, "inspect", "box")
	wantTexts(t, "inspect", h.out(), "Package caches:", "npm, go (project ")

	h.mustRun(0, "create", "shell", ws, "--name", "all", "--cache", "uv", "--cache-scope", "all")
	h.mustRun(0, "inspect", "all")
	wantTexts(t, "inspect", h.out(), "uv (shared with sandboxes of all projects)")

	for _, args := range [][]string{
		{"--cache", "yarn"},
		{"--cache-scope", "all"},
		{"--cache", "npm", "--cache-scope", "team"},
	} {
		h.mustRun(125, append([]string{"create", "shell", ws, "--name", "bad"}, args...)...)
	}
}

func newCacheHarness(t *testing.T) *harness {
	h := newHarness(t)
	now := time.Now()
	pc := func(id string, name api.PackageCacheName, age time.Duration, size int64, inUse bool, boxes ...string) api.PackageCache {
		return api.PackageCache{Id: id, Name: name, Scope: api.PackageCacheScopeProject, Project: ptr("/src/a\x1b[2Jpp"), SizeBytes: &size,
			InUse: inUse, Sandboxes: append([]string{}, boxes...), CreatedAt: now.Add(-age), UsedAt: now.Add(-age)}
	}
	h.srv.SetPackageCaches(
		pc("npm-1", "npm", time.Hour, 1<<20, true, "running"),
		pc("pip-1", "pip", 48*time.Hour, 2<<20, false, "stopped"),
		pc("go-1", "go", time.Hour, 4<<20, false),
		pc("go-2", "go", 240*time.Hour, 8<<20, false),
	)
	return h
}

func (h *harness) cacheIDs() string {
	var ids []string
	for _, c := range h.srv.PackageCaches() {
		ids = append(ids, c.Id)
	}
	return strings.Join(ids, " ")
}

func TestCacheLsRm(t *testing.T) {
	h := newCacheHarness(t)
	h.mustRun(0, "cache", "ls")
	wantTexts(t, "ls", h.out(), "npm-1", "running", "2.0 MiB")
	if strings.Contains(h.out(), "\x1b") {
		t.Errorf("the output has a control character: %q", h.out())
	}
	h.srv.TaskBytes = 3 << 20
	h.mustRun(0, "df")
	wantTexts(t, "df", h.out(), "package caches", "15.0 MiB", "tasks", "3.0 MiB")
	h.mustRun(0, "__complete", "cache", "rm", "npm-1", "")
	if got := h.out(); strings.Contains(got, "npm-1") || !strings.Contains(got, "pip-1") {
		t.Errorf("completion = %q", got)
	}
	if code := h.run("cache", "rm", "npm-1", "go-1"); code == 0 {
		t.Error("cache rm removed a cache that is in use")
	}
	if got := h.cacheIDs(); got != "npm-1 pip-1 go-2" {
		t.Errorf("caches = %s", got)
	}
}

func TestCachePrune(t *testing.T) {
	h := newCacheHarness(t)
	for _, tc := range []struct{ args, left string }{
		{"--dry-run --all", "npm-1 pip-1 go-1 go-2"},
		{"-f --filter until=7d", "npm-1 pip-1 go-1"},
		{"-f", "npm-1 pip-1"},
		{"-f --all --filter until=24h", "npm-1"},
		{"-f --all", "npm-1"},
	} {
		h.mustRun(0, append([]string{"cache", "prune"}, strings.Fields(tc.args)...)...)
		if got := h.cacheIDs(); got != tc.left {
			t.Errorf("after prune %s: %s, want %s", tc.args, got, tc.left)
		}
	}
	wantTexts(t, "prune", h.errs(), "No package caches to remove.")
	for _, f := range []string{"until=-1h", "until=x", "label=a", "until"} {
		h.mustRun(125, "cache", "prune", "--filter", f)
	}

	// With no terminal, prune asks for -f and removes nothing.
	h = newCacheHarness(t)
	if code := h.run("cache", "prune"); code == 0 || h.cacheIDs() != "npm-1 pip-1 go-1 go-2" {
		t.Errorf("prune with no terminal: exit code %d, caches %s", code, h.cacheIDs())
	}
	wantTexts(t, "stderr", h.errs(), "sandpit cache prune -f")
	h.mustRun(0, "cache", "prune", "-f", "--format", "json")
	var gone []api.PackageCache
	if err := json.Unmarshal([]byte(h.out()), &gone); err != nil || len(gone) != 2 {
		t.Errorf("JSON = %q, %v", h.out(), err)
	}
}

func TestResetRemovesCaches(t *testing.T) {
	h := newCacheHarness(t)
	h.mustRun(0, "reset", "-f")
	if got := h.cacheIDs(); got != "npm-1" {
		t.Errorf("caches after reset = %s", got)
	}
	wantTexts(t, "reset", h.errs(), "Removed 3 package caches.")
}

func TestCacheOldDaemon(t *testing.T) {
	h := newHarness(t)
	a := newApp(h.deps())
	old := &client.Error{Status: http.StatusNotFound, Code: client.CodeNotFound, Message: "no API endpoint GET /v1/caches"}
	_, msg, hint := classify(a.cacheErr(old))
	if msg != "the daemon is older than this CLI and cannot keep package caches" || !strings.Contains(hint, "sandpit daemon restart") {
		t.Errorf("message %q, hint %q", msg, hint)
	}
	gone := &client.Error{Status: http.StatusNotFound, Code: client.CodeNotFound, Message: "no package cache x"}
	if err := a.cacheErr(gone); err != error(gone) {
		t.Errorf("error = %v", err)
	}
}

// An older daemon does not know the fields of --cache and --cache-scope.
func TestCreateCachesOldDaemon(t *testing.T) {
	ws := t.TempDir()
	for _, args := range [][]string{{"--cache", "npm"}, {"--cache", "npm", "--cache-scope", "all"}} {
		h := newHarness(t)
		h.srv.UnknownFields = []string{"cache_scope", "caches"}
		h.mustRun(125, append([]string{"create", "shell", ws, "--name", "box"}, args...)...)
		wantTexts(t, "create", h.errs(), "the daemon is older than this CLI and cannot use --cache", "sandpit daemon restart")
		if strings.Contains(h.errs(), "unknown field") {
			t.Errorf("errors = %s", h.errs())
		}
	}
	// Another refused field is not the package caches.
	h := newHarness(t)
	h.srv.UnknownFields = []string{"workspace"}
	h.mustRun(125, "create", "shell", ws, "--name", "box", "--cache", "npm")
	wantTexts(t, "create", h.errs(), `cannot use the setting "workspace"`)
}

func TestKitVolumesPrune(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	h.srv.AddVolume(api.Volume{Sandbox: "box", Path: "/data", UsedBytes: ptr(int64(512))})
	gone := h.srv.AddVolume(api.Volume{Sandbox: "old", Path: "/data", UsedBytes: ptr(int64(2 << 20))})
	h.srv.AddVolume(api.Volume{Sandbox: "old", Path: "/tmpfs", Storage: api.VolumeStorageTmpfs})

	h.mustRun(0, "kit", "volumes", "prune", "--dry-run")
	wantTexts(t, "dry run", h.out()+h.errs(), "would remove 1 volume and free 2.0 MiB", gone.Name)
	if n := len(h.srv.Volumes()); n != 3 {
		t.Fatalf("the dry run left %d volumes", n)
	}
	if code := h.run("kit", "volumes", "prune"); code == 0 || len(h.srv.Volumes()) != 3 {
		t.Errorf("prune with no terminal: exit code %d, volumes %+v", code, h.srv.Volumes())
	}
	h.mustRun(0, "kit", "volumes", "prune", "-f")
	if h.out() != "old/"+gone.Name+"\n" {
		t.Errorf("stdout = %q", h.out())
	}
	for _, v := range h.srv.Volumes() {
		if v.Name == gone.Name && v.Sandbox == "old" {
			t.Errorf("the volume %+v stays", v)
		}
	}
	h.mustRun(0, "kit", "volumes", "prune", "-f")
	wantTexts(t, "stderr", h.errs(), "No volumes of removed sandboxes.")
}
