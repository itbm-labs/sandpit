package server

import (
	"fmt"
	"strings"
	"sync"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The scope of each route. The server reads the extension x-sandpit-scope
// of each operation from the spec that pkg/api embeds. The test
// TestEveryOperationHasScope in package api reads the same spec.

// scopeExtension is the OpenAPI extension that gives the token scope of
// an operation.
const scopeExtension = "x-sandpit-scope"

// scopeTable maps the pattern of each route, as http.ServeMux gives it
// (for example "GET /v1/sandboxes/{id}"), to the scope of its operation.
// A value that is not a valid scope is in the table as "".
type scopeTable map[string]tokens.Scope

// need returns the scope that the route with the pattern needs. A route
// that has no valid scope needs the admin scope, so that a mistake fails
// closed.
func (t scopeTable) need(pattern string) tokens.Scope {
	if sc, ok := t[pattern]; ok && sc.Valid() {
		return sc
	}
	return tokens.ScopeAdmin
}

// loadScopes reads the scope table from the embedded spec once.
var loadScopes = sync.OnceValues(func() (scopeTable, error) {
	doc, err := api.GetSwagger()
	if err != nil {
		return nil, fmt.Errorf("read the embedded API spec: %w", err)
	}
	return buildScopes(doc)
})

// buildScopes makes the scope table of doc. The key of each route is the
// method and the path, as the generated router registers them.
func buildScopes(doc *openapi3.T) (scopeTable, error) {
	if doc == nil || doc.Paths == nil {
		return nil, fmt.Errorf("the API spec has no paths")
	}
	t := scopeTable{}
	for path, item := range doc.Paths.Map() {
		if item == nil {
			continue
		}
		for method, op := range item.Operations() {
			sc := tokens.Scope("")
			if op != nil {
				if v, ok := op.Extensions[scopeExtension].(string); ok {
					if parsed, err := tokens.ParseScope(v); err == nil {
						sc = parsed
					}
				}
			}
			t[strings.ToUpper(method)+" "+path] = sc
		}
	}
	return t, nil
}
