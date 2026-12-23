package mcpgw

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// FuzzSanitizeTools checks the tool checks and the aggregate view with
// tool lists from a server.
func FuzzSanitizeTools(f *testing.F) {
	f.Add([]byte(`{"tools":[{"name":"a","inputSchema":{"type":"object"}}]}`))
	f.Add([]byte(`{"tools":[{"name":"a","inputSchema":{"type":"object"}},{"name":"a"},{"name":"b.c-d_e","description":"x","title":"t"}]}`))
	f.Add([]byte(`{"tools":[{"name":"bad name"},{"name":""},{"name":"read_file","inputSchema":[]},{"name":"x","inputSchema":"s"}]}`))
	f.Add([]byte(`{"tools":[{"name":"denied","annotations":{"title":"T","readOnlyHint":true,"destructiveHint":false}},` +
		`{"name":"ok","outputSchema":{"type":"object"},"icons":[{"src":"data:x"}],"_meta":{"k":1}}]}`))
	f.Add([]byte(`{"tools":[{"name":"` + strings.Repeat("n", 120) + `"},{"name":"\u202ex"},{"name":"a\u0000"}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var r mcp.ListToolsResult
		if err := json.Unmarshal(data, &r); err != nil {
			return
		}
		alpha := def("alpha")
		alpha.Tools = mcpdef.ToolFilter{Deny: []string{"denied", "a*"}}
		beta := def("beta")
		beta.ToolPrefix = "beta_"
		gamma := def("gamma")
		var servers []serverListing
		for _, d := range []mcpdef.Server{alpha, beta, gamma} {
			l := newListing(kindTools)
			l.addTools(d, r.Tools)
			checkListing(t, d, l)
			servers = append(servers, serverListing{def: d, l: l})
		}
		for _, aggregate := range []bool{true, false} {
			v := buildView(kindTools, servers, aggregate)
			checkView(t, v)
		}
	})
}

// checkListing checks the limits of one server on a listing.
func checkListing(t *testing.T, d mcpdef.Server, l *listing) {
	t.Helper()
	if l.allowed > MaxToolsPerServer || l.blocked > MaxToolsPerServer || l.bytes > MaxServerListBytes {
		t.Fatalf("listing over the limits: %d allowed, %d blocked, %d bytes", l.allowed, l.blocked, l.bytes)
	}
	seen := map[string]bool{}
	allowed, blocked, bytes := 0, 0, 0
	for _, it := range l.items {
		if seen[it.key] {
			t.Fatalf("tool %q twice", it.key)
		}
		seen[it.key] = true
		if !validName(it.key) || !validName(d.ToolPrefix+it.key) {
			t.Fatalf("tool name %q is not valid", it.key)
		}
		if it.allowed != d.ToolAllowed(it.key) {
			t.Fatalf("tool %q: allowed = %v", it.key, it.allowed)
		}
		tl := it.tool
		if tl == nil || tl.Name != it.key {
			t.Fatalf("tool %q has no value", it.key)
		}
		if len(tl.Description) > MaxDescriptionSize || len(tl.Title) > MaxTitleSize {
			t.Fatalf("tool %q: text over the limit", it.key)
		}
		if tl.Meta != nil || tl.Icons != nil {
			t.Fatalf("tool %q keeps _meta or icons", it.key)
		}
		if !it.allowed {
			blocked++
			if tl.InputSchema != nil || tl.OutputSchema != nil || tl.Annotations != nil || tl.Title != "" {
				t.Fatalf("blocked tool %q keeps more than its name and description", it.key)
			}
			continue
		}
		allowed++
		bytes += it.size
		for _, schema := range []any{tl.InputSchema, tl.OutputSchema} {
			if schema == nil {
				continue
			}
			raw, ok := schema.(json.RawMessage)
			if !ok {
				t.Fatalf("tool %q: schema of type %T", it.key, schema)
			}
			if len(raw) > MaxSchemaSize || !json.Valid(raw) || raw[0] != '{' {
				t.Fatalf("tool %q: schema %q", it.key, raw)
			}
		}
		if tl.InputSchema == nil {
			t.Fatalf("tool %q has no input schema", it.key)
		}
		if _, err := json.Marshal(tl); err != nil {
			t.Fatalf("tool %q: %v", it.key, err)
		}
	}
	if allowed != l.allowed || blocked != l.blocked || bytes != l.bytes {
		t.Fatalf("counts %d/%d/%d, listing says %d/%d/%d", allowed, blocked, bytes, l.allowed, l.blocked, l.bytes)
	}
}

// checkView checks the limits of a sandbox and the names on a view.
func checkView(t *testing.T, v *view) {
	t.Helper()
	if len(v.items) > MaxToolsPerSandbox {
		t.Fatalf("view has %d tools", len(v.items))
	}
	if len(v.index) != len(v.items) {
		t.Fatalf("index has %d names for %d tools", len(v.index), len(v.items))
	}
	bytes := 0
	for i, it := range v.items {
		if !validName(it.name) {
			t.Fatalf("exposed name %q is not valid", it.name)
		}
		if v.index[it.name] != i {
			t.Fatalf("index of %q = %d, want %d", it.name, v.index[it.name], i)
		}
		if _, ok := v.blocked[it.name]; ok {
			t.Fatalf("name %q is allowed and blocked", it.name)
		}
		tl, ok := it.value.(*mcp.Tool)
		if !ok || tl.Name != it.name {
			t.Fatalf("value of %q = %#v", it.name, it.value)
		}
		bytes += it.size
	}
	if bytes > MaxSandboxListBytes {
		t.Fatalf("view has %d bytes", bytes)
	}
	// The pages cover each item once.
	cursor, n := "", 0
	for {
		items, next, ok := v.page(cursor)
		if !ok {
			t.Fatalf("cursor %q is not valid", cursor)
		}
		if len(items) == 0 && len(v.items) > 0 {
			t.Fatal("empty page")
		}
		for _, it := range items {
			if it.name != v.items[n].name {
				t.Fatalf("page item %q at %d, want %q", it.name, n, v.items[n].name)
			}
			n++
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if n != len(v.items) {
		t.Fatalf("pages gave %d of %d items", n, len(v.items))
	}
}

// FuzzRoutePath checks the parser of request paths.
func FuzzRoutePath(f *testing.F) {
	for _, s := range []string{"/mcp", "/mcp/", "/mcp/github", "/mcp/a-b-1", "/mcpx", "/mcp/%2F",
		"/mcp/Git", "/mcp/-a", "/mcp/a/b", "/mcp/" + strings.Repeat("a", 33), "/", "", "/mcp/a%00"} {
		f.Add(s, "")
		f.Add(s, s)
	}
	f.Add("/mcp//srv", "/mcp/%2Fsrv")
	f.Fuzz(func(t *testing.T, path, rawPath string) {
		rt, ok := parseRoute(path, rawPath)
		if !ok {
			if rt.server != "" {
				t.Fatalf("parseRoute(%q, %q) refused with server %q", path, rawPath, rt.server)
			}
			return
		}
		if rawPath != "" && rawPath != path {
			t.Fatalf("parseRoute(%q, %q) accepted an escaped path", path, rawPath)
		}
		if rt.server == "" {
			if path != routePrefix && path != routePrefix+"/" {
				t.Fatalf("parseRoute(%q) gave the aggregate route", path)
			}
			return
		}
		if !validServerName(rt.server) || len(rt.server) > mcpdef.MaxName {
			t.Fatalf("parseRoute(%q) gave the server name %q", path, rt.server)
		}
		if routePrefix+"/"+rt.server != path {
			t.Fatalf("parseRoute(%q) gave %q, which does not make the path again", path, rt.server)
		}
		again, ok := parseRoute(routePrefix+"/"+rt.server, "")
		if !ok || again != rt {
			t.Fatalf("parseRoute does not give %q again", rt.server)
		}
	})
}
