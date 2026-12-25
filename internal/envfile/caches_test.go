package envfile

import (
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestPlanCaches(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, `version: 1
sandboxes:
  web:
    agent: claude
    caches: [npm, go]
`)
	it := e.plan(t, f).Item("web")
	if c := it.Request.Caches; c == nil || !slices.Equal(*c, []api.PackageCacheName{"npm", "go"}) || it.Request.CacheScope != nil {
		t.Errorf("request = %+v, scope %v", c, it.Request.CacheScope)
	}
	var texts []string
	for _, c := range it.Changes() {
		texts = append(texts, c.Text)
	}
	if got := strings.Join(texts, "\n"); !strings.Contains(got, "with the package caches of the project for npm, go") {
		t.Errorf("changes = %q", got)
	}
}
