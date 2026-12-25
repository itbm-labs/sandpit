package envfile

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// FuzzLoad checks that Parse never panics, that each error is an *Error
// with text that is safe for a terminal, and that an accepted file is valid
// and has a stable digest.
func FuzzLoad(f *testing.F) {
	f.Add([]byte(goodFile))
	f.Add([]byte(applyFile))
	f.Add([]byte(webFile))
	f.Add([]byte("version: 1\nsandboxes:\n  web: &a {agent: claude}\n  api: *a\n"))
	f.Add([]byte("version: 1\n---\nversion: 1\n"))
	f.Add([]byte("version: !!binary AQ==\n"))
	f.Add([]byte("version: 1\nsandboxes:\n  web:\n    env: {A: \"x\\u202ey\"}\n    ports: [\"0.0.0.0:80:80/tcp\", \"[::1]:81:81\"]\n"))
	f.Add([]byte("version: 1\nsandboxes:\n  \"a\\u001bb\": {name: x}\n  \"c\": {name: x}\n"))
	f.Add([]byte("version: 1\nsandboxes:\n  web:\n    secrets: {custom: {a.b: {host: \"h:1\", env: [A_B], prefix: \"\"}}}\n"))
	f.Add([]byte("{version: 1, sandboxes: {web: {mounts: [{source: a, target: /a, read_only: true}], mode: review}}}\n"))
	f.Add([]byte(mcpGoodFile))
	f.Add([]byte(mcpPlanFile))
	f.Add([]byte("version: 1\nsandboxes:\n  web:\n    ports: [3000, \"0:80\", \"localhost:8000-8003:9000-9003\", \"[::1]::81\"]\n"))
	f.Add([]byte("version: 1\nmcp:\n  servers:\n    - {name: docs, url: \"https://docs.example.com/mcp\"}\n    - {name: files, command: npx, args: [\"-y\", \"@modelcontextprotocol/server-filesystem\", /work]}\nsandboxes: {web: {agent: claude}}\n"))
	f.Add([]byte("version: 1\nmcp: {servers: [{name: a, url: \"https://a.example\", command: \"b\\u001b\", args: [\"\\u202e\"]}]}\nsandboxes: {web: {mcp: [a, b]}}\n"))
	f.Add([]byte("version: 1\nmcp: {servers: [{name: a, command: uvx, timeout: 1h, resources: {memory: 64MiB, disk: 1TiB}, secrets: {A_B: c}, env: {X: \"y\"}}]}\nsandboxes: {web: {mcp: [a]}, api: {agent: codex, mcp: []}}\n"))
	f.Add([]byte("version: 1\nmcp: {servers: [{name: s, url: \"https://[::1]:8443/mcp\", transport: sse, headers: {X-A: b}, auth: {secret: k, kind: basic-password}, tools: {allow: [\"a*\"], deny: [\"[\"]}, forward: [elicitation, sampling], agents: [claude]}]}\nsandboxes: {web: {}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		file, err := Parse("/fuzz/project/"+FileName, data)
		if err != nil {
			if file != nil {
				t.Fatal("Parse returned a file and an error")
			}
			checkFuzzError(t, err)
			return
		}
		if err := file.Validate(); err != nil {
			t.Fatalf("Validate of an accepted file: %v", err)
		}
		if a, b := file.Digest(), file.Digest(); a != b {
			t.Fatalf("the digest is not stable: %s, then %s", a, b)
		}
		if len(file.Sandboxes) == 0 || len(file.Sandboxes) > MaxSandboxes {
			t.Fatalf("%d sandboxes", len(file.Sandboxes))
		}
		for _, k := range file.Keys() {
			if file.Position(join("sandboxes", k)).Line == 0 {
				t.Fatalf("no position for the entry %q", k)
			}
			s := file.Lookup(k)
			for _, p := range desiredPorts(s) {
				m := p.Mapping()
				if m.HostPort == 0 {
					// The daemon selects a free host port.
					m.HostPort = 1
				}
				if _, err := m.Validate(); err != nil {
					t.Fatalf("accepted port %v: %v", p, err)
				}
			}
			// The plan texts of an accepted entry are safe for a terminal.
			req := apiRequestForFuzz(file, s)
			for _, x := range file.sensitive(s, req, requestPaths(req)) {
				checkSafe(t, x)
			}
			for _, m := range file.mcpServers(s) {
				if file.LookupMCP(m.Name) != m {
					t.Fatalf("the entry %q selects a server that is not in the file", k)
				}
			}
		}
		// Each accepted MCP server is valid for the daemon, and its put
		// request gives the same definition back, so that a second Apply
		// does not put it again.
		for _, m := range file.MCP.Servers {
			d := m.def()
			d.Scope = "web-dev"
			if err := mcpdef.Validate(d); err != nil {
				t.Fatalf("the daemon refuses the accepted MCP server %q: %v", m.Name, err)
			}
			b, err := json.Marshal(mcpSpecOf(d))
			if err != nil {
				t.Fatal(err)
			}
			var srv api.McpServer
			if err := json.Unmarshal(b, &srv); err != nil {
				t.Fatal(err)
			}
			if !liveDef(srv).SameSpec(d) {
				t.Fatalf("the put request of the MCP server %q does not give the same definition: %s", m.Name, b)
			}
			checkSafe(t, mcpSensitive(d))
		}
	})
}

// apiRequestForFuzz returns the create request of an entry, or an empty
// request when the workspace does not exist.
func apiRequestForFuzz(f *File, s *Spec) api.SandboxCreate {
	r, _ := f.request(s)
	return r
}

func checkFuzzError(t *testing.T, err error) {
	t.Helper()
	var walk func(error)
	walk = func(e error) {
		if j, ok := e.(interface{ Unwrap() []error }); ok {
			for _, x := range j.Unwrap() {
				walk(x)
			}
			return
		}
		var fe *Error
		if !errors.As(e, &fe) {
			t.Fatalf("error %T %q is not an *Error", e, e)
		}
		if fe.Msg == "" {
			t.Fatal("an error with no message")
		}
		checkSafe(t, fe.Error())
	}
	walk(err)
}

// checkSafe fails when s has text that can change a terminal.
func checkSafe(t *testing.T, s string) {
	t.Helper()
	if !utf8.ValidString(s) {
		t.Fatalf("text %q is not UTF-8", s)
	}
	if i := strings.IndexFunc(s, func(r rune) bool { return badRune(r, utf8.RuneLen(r)) }); i >= 0 {
		t.Fatalf("text %q has a control character at byte %d", s, i)
	}
}
