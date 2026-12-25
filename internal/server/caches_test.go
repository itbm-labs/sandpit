package server

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestAPIPackageCache(t *testing.T) {
	now := time.Now()
	c := apiPackageCache(sandbox.PackageCache{ID: "npm-0123456789abcdef", Name: "npm", Scope: sandbox.CacheScopeAll, Bytes: -1, CreatedAt: now, UsedAt: now})
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Name.Valid() || !c.Scope.Valid() || c.SizeBytes != nil || c.Project != nil || !strings.Contains(string(b), `"sandboxes":[]`) {
		t.Errorf("cache = %s", b)
	}
	c = apiPackageCache(sandbox.PackageCache{Name: "go", Scope: sandbox.CacheScopeProject, Project: "/src/app", Sandboxes: []string{"box"}, InUse: true})
	if c.SizeBytes == nil || *c.SizeBytes != 0 || *c.Project != "/src/app" || !c.InUse || !slices.Equal(c.Sandboxes, []string{"box"}) {
		t.Errorf("cache = %+v", c)
	}
}

// TestPackageCacheEnum checks that the API and the manager have the same
// caches.
func TestPackageCacheEnum(t *testing.T) {
	names := sandbox.PackageCacheNames()
	for _, n := range names {
		if !api.PackageCacheName(n).Valid() {
			t.Errorf("the API does not have the cache %s", n)
		}
	}
	for _, n := range []api.PackageCacheName{api.PackageCacheNpm, api.PackageCachePip, api.PackageCacheUv, api.PackageCacheGo, api.PackageCacheCargo, api.PackageCacheMaven, api.PackageCacheGradle} {
		if !slices.Contains(names, string(n)) {
			t.Errorf("the manager does not have the cache %s", n)
		}
	}
}

func TestSandboxCaches(t *testing.T) {
	sb := &sandbox.Sandbox{Warnings: []string{"first"}, Caches: &sandbox.PackageCaches{
		Names: []string{"npm", "maven"}, Scope: sandbox.CacheScopeProject, Project: "/src/app", Key: "0123456789abcdef",
		Skipped: []sandbox.SkippedCache{{Name: "maven", Reason: "sandbox other uses it now."}},
	}}
	out := apiSandbox(sb)
	if out.Caches == nil || len(out.Caches.Names) != 2 || *out.Caches.Project != "/src/app" || out.Caches.Skipped == nil || (*out.Caches.Skipped)[0].Name != "maven" {
		t.Errorf("caches = %+v", out.Caches)
	}
	if w := *out.Warnings; len(w) != 2 || w[0] != "first" || !strings.Contains(w[1], "without the package cache maven") || len(sb.Warnings) != 1 {
		t.Errorf("warnings = %q, warnings of the manager %q", w, sb.Warnings)
	}
	if out := apiSandbox(&sandbox.Sandbox{}); out.Caches != nil {
		t.Errorf("caches of a sandbox with none = %+v", out.Caches)
	}

	req, err := createRequest(api.SandboxCreate{Agent: "claude", Caches: &[]api.PackageCacheName{"npm", "go"}, CacheScope: ptrTo(api.PackageCacheScopeAll)})
	if err != nil || !slices.Equal(req.Caches, []string{"npm", "go"}) || req.CacheScope != sandbox.CacheScopeAll {
		t.Errorf("request = %+v, %v", req, err)
	}
}

func ptrTo[T any](v T) *T { return &v }
