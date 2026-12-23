package mcpdef

import (
	"slices"
	"testing"
)

// FuzzParseMCPFile checks that ParseFile does not panic, that each
// definition that it returns is valid, and that the format of the Store
// gives the same definitions again.
func FuzzParseMCPFile(f *testing.F) {
	for _, seed := range []string{
		"",
		"version: 1\nservers: []\n",
		"servers:\n  - name: fetch\n    transport: stdio\n    command: [uvx, mcp-server-fetch]\n    env: {LOG_LEVEL: info}\n    secrets: {GITHUB_PERSONAL_ACCESS_TOKEN: github}\n    network_allow: [api.github.com]\n    resources: {cpus: 1, memory_bytes: 1073741824}\n",
		"servers:\n  - name: linear\n    scope: sandbox:web\n    source: env\n    approved: true\n    created_at: 2026-12-14T10:30:00Z\n    transport: http\n    url: https://mcp.linear.app/mcp\n    headers: {X-Client: sandpit}\n    auth: {oauth: true, client_id: abc, scopes: [read]}\n    tools_allow: ['*']\n    tools_deny: [delete_*]\n    tool_prefix: lin_\n    timeout_seconds: 600\n    agents: [claude]\n    enabled: false\n    forward: [sampling]\n",
		"servers: [{name: a, transport: sse, url: 'http://192.0.2.1:8080/sse', auth: {secret: k, kind: header, header: X-Api-Key}}]\n",
		"servers:\n  - &a {name: a}\n  - *a\n",
		"servers: [{name: a, transport: stdio, command: [\"x\", \"caf\\u00e9\", \"\\t\", \"'\\\"\", \"- a\", \"#\", \"null\"]}]\n",
		"servers: [{name: a, transport: stdio, command: [x], env: {A: \"  lead and trail  \", B: \"a  b   c\"}}]\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		servers, err := ParseFile(data)
		if err != nil {
			return
		}
		for _, s := range servers {
			if err := Validate(s); err != nil {
				t.Fatalf("ParseFile returned a definition that is not valid: %v", err)
			}
		}
		out, err := formatFile(servers)
		if err != nil {
			t.Fatalf("formatFile: %v", err)
		}
		if len(out) > MaxFileSize {
			// The format of the Store can be longer than a compact file.
			return
		}
		again, err := ParseFile(out)
		if err != nil {
			t.Fatalf("ParseFile of the format: %v\n%s", err, out)
		}
		if !slices.EqualFunc(servers, again, sameServer) {
			t.Fatalf("the round trip changed the definitions:\n%#v\n%#v\n%s", servers, again, out)
		}
	})
}
