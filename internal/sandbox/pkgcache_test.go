package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// newCacheEnv returns a test environment whose daemon is not root, so that
// the home folder of the agent is the same for each user that runs the test.
func newCacheEnv(t *testing.T) *testEnv {
	te := newTestEnv(t)
	te.mi.uid, te.mi.gid = 1000, 1000
	return te
}

// lastSpec returns the spec of the last start of the sandbox id.
func (te *testEnv) lastSpec(id string) backend.Spec {
	te.t.Helper()
	te.drv.mu.Lock()
	defer te.drv.mu.Unlock()
	s, ok := te.drv.specs[id]
	if !ok {
		te.t.Fatalf("sandbox %s did not start", id)
	}
	return s
}

// cacheMounts returns the mounts of the package caches of a spec: the guest
// path and the host folder.
func (te *testEnv) cacheMounts(id string) map[string]string {
	te.t.Helper()
	out := map[string]string{}
	for _, mt := range te.lastSpec(id).Mounts {
		if within(mt.Source, te.paths.PackageCachesDir()) {
			if mt.ReadOnly {
				te.t.Errorf("the cache at %s is read-only", mt.Destination)
			}
			out[mt.Destination] = mt.Source
		}
	}
	return out
}

func (te *testEnv) caches() []PackageCache {
	te.t.Helper()
	list, err := te.m.PackageCaches(bg)
	if err != nil {
		te.t.Fatal(err)
	}
	return list
}

// TestPackageCacheShared checks that the sandboxes of one project share a
// cache, and that a sandbox of another project does not get it.
func TestPackageCacheShared(t *testing.T) {
	te := newCacheEnv(t)
	ws := workspaceDir(t, "app")
	a := te.create(CreateRequest{Agent: "shell", Name: "sa", Workspace: ws, Caches: []string{"uv", "npm", "npm"}, Start: true})
	b := te.create(CreateRequest{Agent: "shell", Name: "sb", Workspace: ws, Caches: []string{"npm"}, Start: true})
	c := te.create(CreateRequest{Agent: "shell", Name: "sc", Workspace: workspaceDir(t, "other"), Caches: []string{"npm"}, Start: true})
	none := te.create(CreateRequest{Agent: "shell", Name: "none", Workspace: ws, Start: true})

	if a.Caches == nil || !slices.Equal(a.Caches.Names, []string{"npm", "uv"}) || a.Caches.Scope != CacheScopeProject ||
		!slices.Equal(a.Caches.Mounted, []string{"npm", "uv"}) || len(a.Caches.Skipped) != 0 {
		t.Fatalf("caches of a = %+v", a.Caches)
	}
	const npm = "/home/agent/.npm/_cacache"
	ma, mb, mc := te.cacheMounts(a.ID), te.cacheMounts(b.ID), te.cacheMounts(c.ID)
	if len(ma) != 2 || ma[npm] == "" || ma["/home/agent/.cache/uv"] == "" {
		t.Fatalf("cache mounts of a = %v", ma)
	}
	if ma[npm] != mb[npm] {
		t.Errorf("two sandboxes of one project have the caches %s and %s", ma[npm], mb[npm])
	}
	if mc[npm] == "" || mc[npm] == ma[npm] {
		t.Errorf("a sandbox of another project has the cache %s, and the first one %s", mc[npm], ma[npm])
	}
	if m := te.cacheMounts(none.ID); len(m) != 0 || none.Caches != nil {
		t.Errorf("a sandbox with no caches has %v, %+v", m, none.Caches)
	}
	spec := te.lastSpec(a.ID)
	if spec.Guest.Env["UV_LINK_MODE"] != "copy" || !slices.Contains(spec.Guest.MountParents, npm) {
		t.Errorf("guest config: UV_LINK_MODE %q, mount parents %v", spec.Guest.Env["UV_LINK_MODE"], spec.Guest.MountParents)
	}
	if fi, err := os.Stat(ma[npm]); err != nil || fi.Mode().Perm()&0o200 == 0 {
		t.Errorf("the cache folder: %v, %v", fi, err)
	}

	if err := os.WriteFile(filepath.Join(ma[npm], "pkg"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	list := te.caches()
	if len(list) != 3 {
		t.Fatalf("caches = %+v", list)
	}
	i := slices.IndexFunc(list, func(p PackageCache) bool { return p.Name == "npm" && slices.Contains(p.Sandboxes, "sa") })
	if i < 0 {
		t.Fatalf("no npm cache of a: %+v", list)
	}
	got := list[i]
	if !slices.Equal(got.Sandboxes, []string{"sa", "sb"}) || !got.InUse || got.Bytes != 5 || got.Project != a.Caches.Project ||
		got.ID != "npm-"+a.Caches.Key || got.CreatedAt.IsZero() || got.UsedAt.IsZero() {
		t.Errorf("cache = %+v", got)
	}

	// The use of a running sandbox stays after a restart of the daemon.
	te.reopen()
	te.mi.uid, te.mi.gid = 1000, 1000
	err := te.m.RemovePackageCache(bg, got.ID)
	if e := asError(err, ""); err == nil || e.Code != CodeConflict {
		t.Errorf("removal of a used cache: %v", err)
	}
	te.mustOp(te.m.Stop(bg, "sa", 0))
	te.mustOp(te.m.Stop(bg, "sb", 0))
	if err := te.m.RemovePackageCache(bg, got.ID); err != nil {
		t.Fatal(err)
	}
	if len(te.caches()) != 2 {
		t.Errorf("caches after the removal: %+v", te.caches())
	}
	if e := asError(te.m.RemovePackageCache(bg, got.ID), ""); e == nil || e.Code != CodeNotFound {
		t.Errorf("a second removal: %v", e)
	}
	te.mustOp(te.m.Start(bg, "sa"))
	if m := te.cacheMounts(a.ID); m[npm] != ma[npm] {
		t.Errorf("the mounts after the removal of the cache = %v", m)
	} else if _, err := os.Stat(filepath.Join(m[npm], "pkg")); !os.IsNotExist(err) {
		t.Errorf("the new cache has the files of the old one: %v", err)
	}
	if err := te.m.RemovePackageCache(bg, "uv-"+a.Caches.Key); err == nil {
		t.Error("the removal of the uv cache of a running sandbox works")
	}
}

// TestPackageCacheSingle checks a cache that only one running sandbox can
// use.
func TestPackageCacheSingle(t *testing.T) {
	te := newCacheEnv(t)
	ws := workspaceDir(t, "app")
	names := []string{"npm", "gradle"}
	a := te.create(CreateRequest{Agent: "shell", Name: "sa", Workspace: ws, Caches: names, Start: true})
	b := te.create(CreateRequest{Agent: "shell", Name: "sb", Workspace: ws, Caches: names, Start: true})
	if m := te.cacheMounts(a.ID); m["/home/agent/.gradle/caches"] == "" || m["/home/agent/.gradle/wrapper"] == "" || len(m) != 3 {
		t.Errorf("cache mounts of a = %v", m)
	}
	if m := te.cacheMounts(b.ID); len(m) != 1 {
		t.Errorf("cache mounts of b = %v, want only npm", m)
	}
	if w := b.Caches.Warnings(); len(w) != 1 || !strings.Contains(w[0], "package cache gradle") || !strings.Contains(w[0], "sandbox sa uses it now") {
		t.Errorf("warnings of b = %q", w)
	}
	te.mustOp(te.m.Stop(bg, "sa", 0))
	te.mustOp(te.m.Stop(bg, "sb", 0))
	te.mustOp(te.m.Start(bg, "sb"))
	if b = te.get("sb"); len(b.Caches.Skipped) != 0 || len(te.cacheMounts(b.ID)) != 3 {
		t.Errorf("caches of b after the stop of a = %+v", b.Caches)
	}
}

// TestPackageCachePaths checks that a cache follows the environment of the
// sandbox, and that a path that a mount cannot use gives no cache but a start.
func TestPackageCachePaths(t *testing.T) {
	te := newCacheEnv(t)
	host := workspaceDir(t, "m2")
	sb := te.create(CreateRequest{
		Agent: "shell", Name: "sa", Workspace: workspaceDir(t, "app"), Start: true,
		Caches: []string{"npm", "pip", "uv", "go", "cargo", "maven"},
		Env: map[string]string{
			"CARGO_HOME": "/usr/local/cargo", "GOPATH": "/go:/other", "PIP_CACHE_DIR": "/proc/pip",
			"npm_config_cache": "relative", "UV_LINK_MODE": "symlink",
		},
		Mounts: []backend.Mount{{Source: host, Destination: "/home/agent/.m2"}},
	})
	m := te.cacheMounts(sb.ID)
	for _, p := range []string{"/usr/local/cargo/registry", "/usr/local/cargo/git", "/go/pkg/mod/cache/download", "/home/agent/.cache/go-build", "/home/agent/.cache/uv"} {
		if m[p] == "" {
			t.Errorf("no cache at %s: %v", p, m)
		}
	}
	if len(m) != 5 {
		t.Errorf("cache mounts = %v", m)
	}
	var skipped []string
	for _, s := range sb.Caches.Skipped {
		skipped = append(skipped, s.Name)
	}
	if !slices.Equal(skipped, []string{"npm", "pip", "maven"}) {
		t.Errorf("skipped = %+v", sb.Caches.Skipped)
	}
	if w := sb.Caches.Warnings(); !anyHas(w, "the mount at /home/agent/.m2 overlap") {
		t.Errorf("warnings = %q", w)
	}
	if v := te.lastSpec(sb.ID).Guest.Env["UV_LINK_MODE"]; v != "symlink" {
		t.Errorf("UV_LINK_MODE = %q, want the value of the user", v)
	}
}

func TestPackageCacheRequests(t *testing.T) {
	te := newCacheEnv(t)
	ws := workspaceDir(t, "app")
	for name, tc := range map[string]struct {
		req  CreateRequest
		text string
	}{
		"unknown":    {CreateRequest{Workspace: ws, Caches: []string{"yarn"}}, "unknown package cache"},
		"scope":      {CreateRequest{Workspace: ws, Caches: []string{"npm"}, CacheScope: "world"}, "unknown cache scope"},
		"only scope": {CreateRequest{Workspace: ws, CacheScope: CacheScopeAll}, "needs a package cache"},
		"no project": {CreateRequest{Caches: []string{"npm"}}, "has no project"},
	} {
		tc.req.Agent = "shell"
		_, err := te.m.Create(bg, tc.req)
		if e := asError(err, ""); err == nil || e.Code != CodeInvalid || !strings.Contains(e.Message, tc.text) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// All projects, also a sandbox with no workspace.
	a := te.create(CreateRequest{Agent: "shell", Name: "sa", Caches: []string{"npm"}, CacheScope: CacheScopeAll, Start: true})
	b := te.create(CreateRequest{Agent: "shell", Name: "sb", Workspace: ws, Caches: []string{"npm"}, CacheScope: CacheScopeAll, Start: true})
	if a.Caches.Key != b.Caches.Key || a.Caches.Project != "" || !anyHas(b.Warnings, "shared between all projects") {
		t.Errorf("caches = %+v and %+v, warnings %q", a.Caches, b.Caches, b.Warnings)
	}
	// The caches are fixed at create.
	te.create(CreateRequest{Agent: "shell", Name: "sb", Workspace: ws})
	te.create(CreateRequest{Agent: "shell", Name: "sb", Workspace: ws, Caches: []string{"npm"}, CacheScope: CacheScopeAll})
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "sb", Workspace: ws, Caches: []string{"npm"}})
	if e := asError(err, ""); err == nil || e.Code != CodeConflict || !strings.Contains(e.Message, "other package caches") {
		t.Errorf("a create with another scope: %v", err)
	}
}

// TestPackageCacheFork checks that a fork has the caches of its source, and
// that a linked worktree is in the project of its repository.
func TestPackageCacheFork(t *testing.T) {
	te := newSnapEnv(t)
	repo := gitRepo(t, "app")
	src := te.create(CreateRequest{Agent: "shell", Name: "box", Workspace: repo, Caches: []string{"go"}})
	f := te.fork(ForkRequest{Sandbox: "box", Worktree: "try"})
	if f.Workspace == src.Workspace {
		t.Fatalf("the fork has the workspace %s of its source", f.Workspace)
	}
	if f.Caches == nil || f.Caches.Key != src.Caches.Key || !slices.Equal(f.Caches.Names, []string{"go"}) {
		t.Errorf("caches of the fork = %+v, want %+v", f.Caches, src.Caches)
	}
}

// TestCacheProjectForged checks that a sandbox cannot get the caches of
// another project with forged Git files in its workspace.
func TestCacheProjectForged(t *testing.T) {
	victim := gitRepo(t, "victim")
	ws := workspaceDir(t, "evil")
	dir := filepath.Join(victim, ".git", "worktrees", "evil")
	if err := os.WriteFile(filepath.Join(ws, ".git"), []byte("gitdir: "+dir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(ws, "fake")
	if err := os.MkdirAll(fake, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, git := range []string{dir, fake} {
		if err := os.WriteFile(filepath.Join(fake, "commondir"), []byte(filepath.Join(victim, ".git")), 0o600); err != nil {
			t.Fatal(err)
		}
		info := workspace.Info{Path: ws, RealPath: ws, WorkTree: ws, GitDir: git, CommonDir: filepath.Join(victim, ".git")}
		if p := cacheProject(info); p != ws {
			t.Errorf("the project of a forged worktree with the Git directory %s is %s", git, p)
		}
	}
	if out, err := exec.Command("git", "-C", victim, "worktree", "add", "-q", filepath.Join(filepath.Dir(victim), "real")).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v: %s", err, out)
	}
	info, err := workspace.Inspect(filepath.Join(filepath.Dir(victim), "real"))
	if err != nil {
		t.Fatal(err)
	}
	main, err := workspace.Inspect(victim)
	if err != nil {
		t.Fatal(err)
	}
	if p, want := cacheProject(info), cacheProject(main); p != want {
		t.Errorf("the project of a linked worktree is %s, want %s", p, want)
	}
}

// TestPackageCacheBadFiles checks records and folders that are not valid.
func TestPackageCacheBadFiles(t *testing.T) {
	te := newCacheEnv(t)
	req := CreateRequest{Agent: "shell", Name: "sa", Workspace: workspaceDir(t, "app"), Caches: []string{"npm", "pip"}}
	sb := te.create(req)
	dir := filepath.Join(te.paths.PackageCachesDir(), sb.Caches.Key)
	if err := os.MkdirAll(filepath.Join(dir, "pip"), 0o700); err != nil {
		t.Fatal(err)
	}
	for p, text := range map[string]string{
		"npm.json":  `{"version":1,"name":"pip","scope":"all"}`,
		"yarn.json": `{}`,
		"pip/cache": "a file in place of the folder",
	} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(te.paths.PackageCachesDir(), "no-key", "npm"), 0o700); err != nil {
		t.Fatal(err)
	}
	if l := te.caches(); len(l) != 0 {
		t.Errorf("caches = %+v", l)
	}
	te.mustOp(te.m.Start(bg, "sa"))
	sb = te.get("sa")
	if !slices.Equal(sb.Caches.Mounted, []string{"npm"}) || len(sb.Caches.Skipped) != 1 || !strings.Contains(sb.Caches.Skipped[0].Reason, "is not a folder") {
		t.Errorf("caches of the sandbox = %+v", sb.Caches)
	}
	if l := te.caches(); len(l) != 1 || l[0].Name != "npm" {
		t.Errorf("caches after the start = %+v", l)
	}
	for _, id := range []string{"", "npm", "npm-", "npm-../../sandboxes", "yarn-" + sb.Caches.Key, "npm-" + strings.ToUpper(sb.Caches.Key) + "x"} {
		if e := asError(te.m.RemovePackageCache(bg, id), ""); e == nil || e.Code != CodeInvalid {
			t.Errorf("removal of %q: %v", id, e)
		}
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := te.m.PackageCaches(ctx); err == nil {
		t.Error("a list after a cancel gives no error")
	}
}

// TestPackageCacheShareLimit checks the limit of the folders of a microVM.
func TestPackageCacheShareLimit(t *testing.T) {
	te := newCacheEnv(t)
	sb := &Sandbox{Backend: "vm", Caches: &PackageCaches{Key: shortHash("x"), Scope: CacheScopeAll}}
	te.mi.drivers["vm"] = baseDiskDriver{te.drv}
	spec := &backend.Spec{Mounts: make([]backend.Mount, guestproto.MaxBootShares-1), Guest: guestproto.Config{AgentHome: "/home/agent"}}
	for i := range spec.Mounts {
		spec.Mounts[i].Destination = "/m/" + strings.Repeat("x", i+1)
	}
	if _, reason := te.mi.packageCacheMounts(sb, spec, "go", guestEnvLookup(spec), ""); !strings.Contains(reason, "too many mounts") {
		t.Errorf("two folders: %q", reason)
	}
	if _, reason := te.mi.packageCacheMounts(sb, spec, "npm", guestEnvLookup(spec), ""); reason != "" {
		t.Errorf("one folder: %q", reason)
	}
}

type baseDiskDriver struct{ backend.Driver }

func (baseDiskDriver) UsesBaseDisk() bool { return true }

// TestPackageCacheOwner checks the owner and the key of a cache of a root
// daemon.
func TestPackageCacheOwner(t *testing.T) {
	te := newTestEnv(t)
	te.mi.uid = 0
	ws := workspace.Info{RealPath: "/ws", Path: "/ws"}
	root := &Sandbox{Mode: ModeDirect, Mounts: []backend.Mount{{Source: "/"}}}
	none := &Sandbox{Mode: ModeMountless}
	if uid, gid := te.mi.cacheOwner(none); uid != guestproto.DefaultAgentUID || gid != guestproto.DefaultAgentGID {
		t.Errorf("owner for a sandbox with no workspace = %d:%d", uid, gid)
	}
	a := te.mi.newPackageCaches(root, []string{"npm"}, CacheScopeAll, ws)
	b := te.mi.newPackageCaches(none, []string{"npm"}, CacheScopeAll, ws)
	if hostOS != "windows" && a.Key == b.Key {
		t.Error("two agent users share one cache")
	}
}
