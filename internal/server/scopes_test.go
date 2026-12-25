package server

import (
	"net/http"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// patternRecorder records the patterns that the generated router
// registers.
type patternRecorder struct{ patterns []string }

func (p *patternRecorder) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	p.patterns = append(p.patterns, pattern)
}

func (p *patternRecorder) ServeHTTP(http.ResponseWriter, *http.Request) {}

func TestScopeTableCoversRoutes(t *testing.T) {
	table, err := loadScopes()
	if err != nil {
		t.Fatal(err)
	}
	rec := &patternRecorder{}
	api.HandlerWithOptions(&server{}, api.StdHTTPServerOptions{BaseRouter: rec})
	if len(rec.patterns) < 50 {
		t.Fatalf("only %d routes", len(rec.patterns))
	}
	for _, p := range rec.patterns {
		sc, ok := table[p]
		if !ok || !sc.Valid() {
			t.Errorf("the route %q has no valid scope (%q)", p, sc)
		}
	}
	if len(table) != len(rec.patterns) {
		t.Errorf("the table has %d routes, the router %d", len(table), len(rec.patterns))
	}
	for p, want := range map[string]tokens.Scope{
		"GET /v1/sandboxes":      tokens.ScopeRead,
		"POST /v1/sandboxes":     tokens.ScopeRun,
		"PUT /v1/policy":         tokens.ScopeAdmin,
		"POST /v1/tokens":        tokens.ScopeAdmin,
		"GET /v1/system/info":    tokens.ScopeRead,
		"DELETE /v1/tokens/{id}": tokens.ScopeAdmin,
		// An agent file can name a file of the host, hosts and credentials.
		"GET /v1/agents":           tokens.ScopeRead,
		"POST /v1/agents":          tokens.ScopeAdmin,
		"DELETE /v1/agents/{name}": tokens.ScopeAdmin,
		"POST /v1/models/check":    tokens.ScopeRun,
	} {
		if got := table.need(p); got != want {
			t.Errorf("need(%q) = %q, want %q", p, got, want)
		}
	}
}

func TestScopeNeedFailsClosed(t *testing.T) {
	doc := &openapi3.T{Paths: openapi3.NewPaths()}
	doc.Paths.Set("/v1/a", &openapi3.PathItem{
		Get:  &openapi3.Operation{Extensions: map[string]any{scopeExtension: "read"}},
		Post: &openapi3.Operation{Extensions: map[string]any{scopeExtension: "root"}},
		Put:  &openapi3.Operation{},
	})
	table, err := buildScopes(doc)
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]tokens.Scope{
		"GET /v1/a":    tokens.ScopeRead,
		"POST /v1/a":   tokens.ScopeAdmin,
		"PUT /v1/a":    tokens.ScopeAdmin,
		"DELETE /v1/a": tokens.ScopeAdmin,
		"":             tokens.ScopeAdmin,
	} {
		if got := table.need(p); got != want {
			t.Errorf("need(%q) = %q, want %q", p, got, want)
		}
	}
	if _, err := buildScopes(&openapi3.T{}); err == nil {
		t.Error("a spec with no paths gave no error")
	}
}
