package envfile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
)

// parseText parses text as the file sandpit.yaml in a new folder.
func parseText(t *testing.T, text string) (*File, error) {
	t.Helper()
	return Parse(filepath.Join(t.TempDir(), FileName), []byte(text))
}

// leafErrors returns the *Error values of err, which can be joined.
func leafErrors(t *testing.T, err error) []*Error {
	t.Helper()
	var out []*Error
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
		out = append(out, fe)
	}
	walk(err)
	return out
}

const goodFile = `# The sandboxes of the project.
version: 1
sandboxes:
  web:
    agent: claude
    name: web-dev
    mode: direct
    template: ghcr.io/itbm-labs/sandpit/claude:1
    backend: auto
    resources: {cpus: 2, memory: 4GiB, disk: 20GiB}
    mounts:
      - source: ./data
        target: /data
        read_only: true
    shadows: [node_modules]
    env:
      NODE_ENV: development
    agent_args: ["--verbose"]
    ports: ["8080:3000", "127.0.0.1:9229:9229/tcp"]
    network:
      allow: ["registry.npmjs.org", "*.github.com"]
      deny: ["ads.example.com"]
      http:
        - hosts: ["api.example.com"]
          methods: [GET, POST]
          paths: ["/v1/*"]
        - decision: deny
          hosts: ["admin.example.com"]
          paths: ["/admin/*"]
    secrets:
      require: [github]
      custom:
        stripe-key:
          host: api.stripe.com
          env: [STRIPE_KEY]
          prefix: sk_test_
    ssh_agent:
      keys: ["~/.ssh/id_ed25519.pub"]
    setup:
      - npm ci
      - "make build"
  api:
    agent: codex
    mode: mountless
`

func TestParseGood(t *testing.T) {
	f, err := parseText(t, goodFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Keys(); strings.Join(got, ",") != "web,api" {
		t.Fatalf("keys %v", got)
	}
	web := f.Lookup("web")
	if web == nil || web.Agent != "claude" || web.Name != "web-dev" || web.Resources.CPUs != 2 || web.Resources.Memory != "4GiB" {
		t.Fatalf("web %+v", web)
	}
	if len(web.Mounts) != 1 || !web.Mounts[0].ReadOnly || web.Mounts[0].Target != "/data" {
		t.Fatalf("mounts %+v", web.Mounts)
	}
	if len(web.Network.HTTP) != 2 || web.Network.HTTP[1].Decision != "deny" {
		t.Fatalf("http %+v", web.Network.HTTP)
	}
	c := web.Secrets.Custom["stripe-key"]
	if c.Host != "api.stripe.com" || c.Prefix == nil || *c.Prefix != "sk_test_" {
		t.Fatalf("custom %+v", c)
	}
	if web.SSHAgent == nil || !web.SSHAgent.Enabled || web.SSHAgent.Confirm != nil {
		t.Fatalf("ssh agent %+v: enabled must be true by default", web.SSHAgent)
	}
	if api := f.Lookup("api"); api.agentOf() != "codex" || api.Mode != "mountless" {
		t.Fatalf("api %+v", api)
	}
	if f.Lookup("nope") != nil {
		t.Fatal("Lookup of a missing key")
	}
	if f.Dir != filepath.Dir(f.Path) || !filepath.IsAbs(f.Path) {
		t.Fatalf("path %q dir %q", f.Path, f.Dir)
	}
	// The positions of the values, from 1.
	for field, want := range map[string]Pos{
		"version":                        {Line: 2, Col: 10},
		"sandboxes.web":                  {Line: 5, Col: 5},
		"sandboxes.web.ports[1]":         {Line: 19, Col: 26},
		"sandboxes.web.mounts[0].target": {Line: 13, Col: 17},
		"sandboxes.api.mode":             {Line: 44, Col: 11},
	} {
		if got := f.Position(field); got != want {
			t.Errorf("Position(%s) = %v, want %v", field, got, want)
		}
	}
}

func TestDigest(t *testing.T) {
	a, err := parseText(t, goodFile)
	if err != nil {
		t.Fatal(err)
	}
	// Comments, the layout and the folder do not change the digest.
	other := strings.ReplaceAll(goodFile, "# The sandboxes of the project.\n", "") + "# end\n"
	other = strings.Replace(other, `ports: ["8080:3000", "127.0.0.1:9229:9229/tcp"]`, "ports:\n      - \"8080:3000\"\n      - 127.0.0.1:9229:9229/tcp", 1)
	b, err := parseText(t, other)
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() != b.Digest() {
		t.Fatal("a change of the layout changed the digest")
	}
	if !digestRE.MatchString(a.Digest()) {
		t.Fatalf("digest %q", a.Digest())
	}
	c, err := parseText(t, strings.Replace(goodFile, "npm ci", "npm install", 1))
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() == c.Digest() {
		t.Fatal("a change of a setup line kept the digest")
	}
	// A file with no mcp key has the normalised form that it had before
	// the key existed, so its digest stays the same.
	if j, err := json.Marshal(a); err != nil || strings.Contains(string(j), "mcp") {
		t.Fatalf("normalised form %s, %v", j, err)
	}
	// The mcp key is in the digest: the trust prompt covers it.
	m, err := parseText(t, mcpGoodFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ from, to string }{
		{"mcp-server-fetch", "mcp-server-fetsh"},
		{"api: {agent: codex, mcp: [fetch]}", "api: {agent: codex}"},
		{"db: {agent: claude, name: db-dev, mcp: []}", "db: {agent: claude, name: db-dev}"},
		{"https://mcp.linear.app/mcp", "https://mcp.linear.app/other"},
	} {
		n, err := parseText(t, strings.Replace(mcpGoodFile, change.from, change.to, 1))
		if err != nil {
			t.Fatal(err)
		}
		if n.Digest() == m.Digest() {
			t.Errorf("the change %q kept the digest", change.to)
		}
	}
}

func TestParseErrors(t *testing.T) {
	entry := func(body string) string {
		return "version: 1\nsandboxes:\n  web:\n" + body
	}
	big := "version: 1\n#" + strings.Repeat("x", MaxFileSize) + "\n"
	many := "version: 1\nsandboxes:\n"
	for i := range MaxSandboxes + 1 {
		many += "  s" + string(rune('a'+i)) + ": {name: n" + string(rune('a'+i)) + "x}\n"
	}
	for _, tc := range []struct {
		name, text string
		// pos is the start of the error text after the file name, for
		// example ":4:5: ". An empty pos is not checked.
		pos, want string
	}{
		{"empty", "", "", "the file is empty"},
		{"comment only", "# nothing\n", "", "the file is empty"},
		{"not a mapping", "- a\n", ":1:1: ", "must be a mapping"},
		{"too large", big, "", "larger than 256 KiB"},
		{"not utf-8", "version: 1\n\xff\n", "", "not UTF-8"},
		{"syntax", "version: 1\nsandboxes:\n  web: [\n", ":3: ", "did not find"},
		{"second document", "version: 1\nsandboxes: {web: {}}\n---\nversion: 1\n", ":3:1: ", "only one YAML document"},
		{"unknown top key", "version: 1\nhooks: x\n", ":2:1: ", `unknown key "hooks"`},
		{"host command", entry("    on_up: [make]\n"), ":4:5: sandboxes.web: ", `unknown key "on_up"`},
		{"secret value", entry("    secrets:\n      custom:\n        tok:\n          host: a.example\n          value: hunter22\n"),
			":8:11: sandboxes.web.secrets.custom.tok: ", `unknown key "value"`},
		{"duplicate key", "version: 1\nversion: 1\n", ":2:1: ", `the key "version" is given more than once`},
		{"duplicate entry", "version: 1\nsandboxes:\n  web: {}\n  web: {}\n", ":4:3: sandboxes: ", `the key "web" is given more than once`},
		{"alias", "version: 1\nsandboxes:\n  web: &a {agent: claude}\n  api: *a\n", ":4:8: ", "YAML aliases are not supported"},
		{"binary tag", "version: !!binary AQ==\n", ":1:10: ", "the YAML tag"},
		{"custom tag", "version: 1\nsandboxes:\n  web: !thing {}\n", ":3:8: ", "the YAML tag"},
		{"version text", "version: \"1\"\nsandboxes: {web: {}}\n", ":1:10: version: ", "must be a whole number"},
		{"version 2", "version: 2\nsandboxes: {web: {}}\n", ":1:10: version: ", "version 2 is not supported"},
		{"no version", "sandboxes: {web: {}}\n", "", "the file has no version"},
		{"no sandboxes", "version: 1\n", "", "the file has no sandboxes"},
		{"too many sandboxes", many, ":3:3: sandboxes: ", "the limit is 16"},
		{"bad key", "version: 1\nsandboxes:\n  Web: {}\n", ":3:8: sandboxes.Web: ", "the key \"Web\" is not valid"},
		{"bad agent", entry("    agent: Claude Code\n"), ":4:12: sandboxes.web.agent: ", "the agent"},
		{"bad name", entry("    name: -x\n"), ":4:11: sandboxes.web.name: ", "not valid"},
		{"reserved name", entry("    name: default\n"), ":4:11: ", "reserved"},
		{"id name", entry("    name: 0123456789ab\n"), ":4:11: ", "looks like a sandbox ID"},
		{"bad mode", entry("    mode: copy\n"), ":4:11: sandboxes.web.mode: ", "unknown mode"},
		{"bad backend", entry("    backend: Docker\n"), ":4:14: ", "unknown backend"},
		{"bad plug-in backend", entry("    backend: 9plug\n"), ":4:14: ", "driver plug-in"},
		{"template space", entry("    template: a b\n"), ":4:15: ", "no spaces"},
		{"cpus", entry("    resources: {cpus: -1}\n"), ":4:23: sandboxes.web.resources.cpus: ", "cpus must be"},
		{"cpus text", entry("    resources: {cpus: two}\n"), ":4:23: ", "must be a whole number"},
		{"memory", entry("    resources: {memory: lots}\n"), ":4:25: ", "bad size"},
		{"memory control", entry("    resources: {memory: \"\\r8GiB\"}\n"), ":4:25: sandboxes.web.resources.memory: ", "control character"},
		{"mount target", entry("    mounts: [{source: ., target: data}]\n"), ":4:34: sandboxes.web.mounts[0].target: ", "absolute guest path"},
		{"mount no source", entry("    mounts: [{target: /data}]\n"), "", "the mount has no source"},
		{"mount twice", entry("    mounts: [{source: a, target: /d}, {source: b, target: /d/}]\n"), "", "another mount has the target"},
		{"mount home twice", entry("    mounts: [{source: a, target: ~/d}, {source: b, target: ~/x/../d}]\n"), "", "another mount has the target"},
		{"mount over the home", entry("    mounts: [{source: a, target: ~/../}]\n"), "", "cannot cover the home folder"},
		{"read_only text", entry("    mounts: [{source: a, target: /d, read_only: yes}]\n"), "", "must be true or false"},
		{"review mount", entry("    mode: review\n    mounts: [{source: a, target: /d}]\n"), ":5:14: sandboxes.web.mounts[0].read_only: ", "only read-only mounts"},
		{"clone shadows", entry("    mode: clone\n    shadows: [node_modules]\n"), ":5:14: ", "shadows do not work in clone mode"},
		{"mountless caches", entry("    mode: mountless\n    caches: [npm]\n"), ":5:13: ", "caches do not work in mountless mode"},
		{"cache name", entry("    caches: [npm, yarn]\n"), ":4:19: ", "unknown cache"},
		{"cache twice", entry("    caches: [npm, npm]\n"), "", "is there two times"},
		{"shadow up", entry("    shadows: [../x]\n"), ":4:15: ", "must be a path in the workspace"},
		{"shadow absolute", entry("    shadows: [/x]\n"), "", "must be a path in the workspace"},
		{"shadow file up", entry("    shadows: [\"../x:file\"]\n"), ":4:15: ", "must be a path in the workspace"},
		{"shadow file with no name", entry("    shadows: [\":file\"]\n"), ":4:15: ", "must be a path in the workspace"},
		{"env name", entry("    env: {1A: x}\n"), "", "the variable name \"1A\" is not valid"},
		{"env list", entry("    env: [A]\n"), ":4:10: ", "must be a mapping"},
		{"env control", entry("    env: {A: \"x\\u001by\"}\n"), ":4:14: sandboxes.web.env.A: ", "control character"},
		{"bidi", entry("    agent_args: [\"a\\u202eb\"]\n"), ":4:18: ", "control character"},
		{"credential env", entry("    env:\n      GH_TOKEN: abc\n    secrets:\n      custom:\n        gh-token: {host: api.github.com}\n"),
			":5:17: sandboxes.web.env.GH_TOKEN: ", "GH_TOKEN is a guest variable of the custom secret gh-token"},
		{"bad port", entry("    ports: [\"99999:80\"]\n"), ":4:13: sandboxes.web.ports[0]: ", "bad port"},
		{"udp port", entry("    ports: [\"80:80/udp\"]\n"), "", "bad port"},
		{"port overlap", entry("    ports: [\"8080:80\", \"8080:81\"]\n"), ":4:24: ", "overlaps"},
		{"port overlap in a range", entry("    ports: [\"8080-8082:80-82\", \"8081:90\"]\n"), ":4:32: ", "overlaps"},
		{"port ranges of two lengths", entry("    ports: [\"8080-8082:80-81\"]\n"), ":4:13: ", "bad port"},
		{"a free host port for a published port", entry("    ports: [\"8080:3000\", \"3000\"]\n"), ":4:26: ", "the guest port 3000 two times"},
		{"two free host ports for a guest port", entry("    ports: [3000, \"0:3000\"]\n"), ":4:19: ", "the guest port 3000 two times"},
		{"too many ports", entry("    ports: [\"8000-8031\", \"9000\"]\n"), "", "the entry has 33 ports; the limit is 32"},
		{"bad pattern", entry("    network: {allow: [\"http://x.example/\"]}\n"), "", "bad host pattern"},
		{"localhost", entry("    network: {allow: [a.example, \"localhost:3000\"]}\n"), ":4:34: sandboxes.web.network.allow[1]: ", "allow host.sandpit.internal:3000"},
		{"http localhost", entry("    network: {http: [{hosts: [localhost]}]}\n"), ":4:31: sandboxes.web.network.http[0].hosts[0]: ", "host.sandpit.internal:PORT"},
		{"unknown group", entry("    network: {groups: [rust, playwrigth]}\n"), ":4:30: sandboxes.web.network.groups[1]: ", "no group \"playwrigth\""},
		{"group control character", entry("    network: {groups: [\"a\\u0007\"]}\n"), ":4:24: sandboxes.web.network.groups[0]: ", "control character"},
		{"github repository", entry("    network: {github_repos: [octo/app, \"octo/app:ro\", octo]}\n"), ":4:55: sandboxes.web.network.github_repos[2]: ", "OWNER/NAME"},
		{"github origin", entry("    network: {github_repos: [origin]}\n"), ":4:30: sandboxes.web.network.github_repos[0]: ", "has no meaning in this file"},
		{"allow and deny", entry("    network: {allow: [a.example], deny: [a.example]}\n"), "", "is in allow and in deny"},
		{"allow and deny canonical", entry("    network: {allow: [a.example], deny: [A.Example.]}\n"), ":4:42: sandboxes.web.network.deny[0]: ", "is in allow and in deny"},
		{"http allow and deny", entry("    network:\n      http:\n        - {hosts: [a.example, b.example], paths: [/a]}\n        - {decision: deny, hosts: [b.example, a.example], paths: [/b]}\n"),
			":7:11: sandboxes.web.network.http[1]: ", "the same hosts as the HTTP rule sandboxes.web.network.http[0]"},
		{"http path segment", entry("    network: {http: [{hosts: [a.example], paths: [/a//b]}]}\n"), "", "has an empty segment"},
		{"http path dots", entry("    network: {http: [{hosts: [a.example], paths: [/a/../b]}]}\n"), "", "must not have . or .. segments"},
		{"http path query", entry("    network: {http: [{hosts: [a.example], paths: [\"/a?b=1\"]}]}\n"), "", "no query string"},
		{"http path space", entry("    network: {http: [{hosts: [a.example], paths: [\"/a b\"]}]}\n"), "", "no space"},
		{"http path stars", entry("    network: {http: [{hosts: [a.example], paths: [\"/a**\"]}]}\n"), "", "only as a full segment"},
		{"http decision", entry("    network: {http: [{decision: maybe, hosts: [a.example]}]}\n"), "", "the decision must be allow or deny"},
		{"http no hosts", entry("    network: {http: [{methods: [GET]}]}\n"), "", "needs at least one host"},
		{"http method", entry("    network: {http: [{hosts: [a.example], methods: [get]}]}\n"), "", "unknown HTTP method"},
		{"http path", entry("    network: {http: [{hosts: [a.example], paths: [v1]}]}\n"), "", "must start with /"},
		{"require name", entry("    secrets: {require: [\"bad name\"]}\n"), "", "the secret name"},
		{"custom no host", entry("    secrets: {custom: {tok: {env: [TOK]}}}\n"), "", "has no host"},
		{"custom host path", entry("    secrets: {custom: {tok: {host: a.example/x}}}\n"), "", "must be one host name"},
		{"custom prefix", entry("    secrets: {custom: {tok: {host: a.example, prefix: \"a b\"}}}\n"), "", "the prefix must have"},
		{"custom env lower case", entry("    secrets: {custom: {tok: {host: a.example, env: [tok]}}}\n"), "", "the guest variable \"tok\" is not valid"},
		{"custom env reserved", entry("    secrets: {custom: {tok: {host: a.example, env: [HTTPS_PROXY]}}}\n"), "", "the guest variable \"HTTPS_PROXY\" is not valid"},
		{"custom default env", entry("    secrets: {custom: {path: {host: a.example}}}\n"), ":4:30: sandboxes.web.secrets.custom.path: ", "does not give a valid guest variable"},
		{"custom env twice", entry("    secrets: {custom: {a-b: {host: a.example}, a.b: {host: b.example}}}\n"), "", "is also a variable of the custom secret"},
		{"ssh no keys", entry("    ssh_agent: {confirm: true}\n"), "", "needs at least one key"},
		{"ssh disabled keys", entry("    ssh_agent: {enabled: false, keys: [a]}\n"), "", "keys and confirm need enabled: true"},
		{"setup empty", entry("    setup: [\"  \"]\n"), ":4:13: sandboxes.web.setup[0]: ", "the setup line is empty"},
		{"setup long", entry("    setup: [\"" + strings.Repeat("x", MaxSetupLine+1) + "\"]\n"), "", "the limit is 4096"},
		{"setup map", entry("    setup: {a: b}\n"), ":4:12: ", "must be a list"},
		{"same identity", "version: 1\nsandboxes:\n  web: {agent: claude}\n  api: {agent: claude, mode: direct}\n", "", "each one needs a name"},
		{"same name", "version: 1\nsandboxes:\n  web: {name: dev}\n  api: {name: dev}\n", ":4:15: ", "the entry \"web\" has the same name \"dev\""},
		{"mcp not a mapping", mcpFile("[a]"), ":2:6: mcp: ", "must be a mapping"},
		{"mcp unknown key", "version: 1\nmcp: {hosts: []}\nsandboxes: {web: {}}\n", ":2:7: mcp: ", `unknown key "hosts"`},
		{"mcp server null", mcpServers("- \n"), ":4:6: mcp.servers[0]: ", "must be an MCP server"},
		{"mcp server unknown key", mcpServers("- {name: a, url: \"https://a.example\", token: x}\n"), ":4:43: mcp.servers[0]: ", `unknown key "token"`},
		{"mcp no name", mcpServers("- {url: \"https://a.example\"}\n"), ":4:7: mcp.servers[0].name: ", "has no name"},
		{"mcp bad name", mcpServers("- {name: GitHub, url: \"https://a.example\"}\n"), ":4:14: mcp.servers[0].name: ", "the name \"GitHub\" is not valid"},
		{"mcp same name", mcpServers("- {name: a, url: \"https://a.example\"}\n    - {name: a, command: uvx}\n"), ":5:14: mcp.servers[1].name: ", "another MCP server has the name"},
		{"mcp no url", mcpServers("- {name: a}\n"), ":4:7: mcp.servers[0]: ", "give the MCP server a url"},
		{"mcp url and command", mcpServers("- {name: a, url: \"https://a.example\", command: uvx}\n"), ":4:7: mcp.servers[0]: ", "not both"},
		{"mcp args no command", mcpServers("- {name: a, url: \"https://a.example\", args: [x]}\n"), ":4:49: mcp.servers[0].args: ", "only a server with a command has args"},
		{"mcp transport url", mcpServers("- {name: a, url: \"https://a.example\", transport: stdio}\n"), ":4:54: mcp.servers[0].transport: ", "use http or sse"},
		{"mcp transport command", mcpServers("- {name: a, command: uvx, transport: sse}\n"), "", "has the transport stdio"},
		{"mcp env for url", mcpServers("- {name: a, url: \"https://a.example\", env: {A: b}}\n"), ":4:48: mcp.servers[0].env: ", "only a server with a command has env"},
		{"mcp network for url", mcpServers("- {name: a, url: \"https://a.example\", network: {allow: [b.example]}}\n"), "", "only a server with a command has network"},
		{"mcp headers for command", mcpServers("- {name: a, command: uvx, headers: {X-A: b}}\n"), "", "only a server with a url has headers"},
		{"mcp auth for command", mcpServers("- {name: a, command: uvx, auth: {oauth: true}}\n"), "", "only a server with a url has auth"},
		{"mcp http host", mcpServers("- {name: a, url: \"http://a.example/mcp\"}\n"), ":4:22: mcp.servers[0].url: ", "use https"},
		{"mcp credential header", mcpServers("- {name: a, url: \"https://a.example\", headers: {Authorization: x}}\n"), "", "mcp.servers[0].headers: "},
		{"mcp credential env", mcpServers("- {name: a, command: uvx, env: {API_TOKEN: x}}\n"), ":4:36: mcp.servers[0].env: ", "looks like a credential"},
		{"mcp bad secret", mcpServers("- {name: a, command: uvx, secrets: {TOKEN: \"bad name\"}}\n"), "", "the secret name"},
		{"mcp auth kind", mcpServers("- {name: a, url: \"https://a.example\", auth: {secret: k, kind: header}}\n"), "", "mcp.servers[0].auth.header: give the header name"},
		{"mcp oauth with http", mcpServers("- {name: a, url: \"http://192.0.2.1/mcp\", auth: {oauth: true}}\n"), "", "an OAuth login needs an https URL"},
		{"mcp oauth text", mcpServers("- {name: a, url: \"https://a.example\", auth: {oauth: yes}}\n"), "", "must be true or false"},
		{"mcp network pattern", mcpServers("- {name: a, command: uvx, network: {allow: [\"http://x/\"]}}\n"), "", "mcp.servers[0].network.allow: host pattern 1 is not valid"},
		{"mcp tools pattern", mcpServers("- {name: a, command: uvx, tools: {deny: [\"a b\"]}}\n"), "", "mcp.servers[0].tools.deny: pattern 1"},
		{"mcp timeout", mcpServers("- {name: a, command: uvx, timeout: 10x}\n"), ":4:40: mcp.servers[0].timeout: ", "use a duration"},
		{"mcp timeout long", mcpServers("- {name: a, command: uvx, timeout: 2h}\n"), "", "from 1s to 1h"},
		{"mcp timeout part", mcpServers("- {name: a, command: uvx, timeout: 1.5s}\n"), "", "whole seconds"},
		{"mcp memory", mcpServers("- {name: a, command: uvx, resources: {memory: 1MiB}}\n"), "", "mcp.servers[0].resources: memory must be 0, or from 64 MiB"},
		{"mcp forward", mcpServers("- {name: a, url: \"https://a.example\", forward: [shell]}\n"), "", "use sampling or elicitation"},
		{"mcp agents", mcpServers("- {name: a, url: \"https://a.example\", agents: [Claude]}\n"), "", "mcp.servers[0].agents: the agent name"},
		{"mcp command control", mcpServers("- {name: a, command: \"uvx\\u001b[2J\"}\n"), ":4:26: mcp.servers[0].command: ", "control character"},
		{"mcp arg bidi", mcpServers("- {name: a, command: uvx, args: [\"a\\u202eb\"]}\n"), ":4:38: mcp.servers[0].args[0]: ", "control character"},
		{"mcp too many", mcpFile("{servers: [" + strings.Repeat("{name: a, command: x}, ", MaxMCPServers+1) + "]}"), "", "the limit is 32"},
		{"mcp select unknown", mcpServers("- {name: a, command: uvx}\n") + "  web2: {agent: codex, mcp: [b]}\n", ":7:30: sandboxes.web2.mcp[0]: ", "the file has no MCP server \"b\""},
		{"mcp select twice", mcpServers("- {name: a, command: uvx}\n") + "  web2: {agent: codex, mcp: [a, a]}\n", "", "is given more than once"},
		{"mcp select null", entry("    mcp:\n"), ":4:9: sandboxes.web.mcp: ", "use [] for none"},
		{"mcp select map", entry("    mcp: {a: b}\n"), ":4:10: sandboxes.web.mcp: ", "must be a list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := parseText(t, tc.text)
			if err == nil {
				t.Fatalf("no error; file %+v", f)
			}
			var hit bool
			for _, e := range leafErrors(t, err) {
				text := e.Error()
				i := strings.Index(text, FileName)
				if i < 0 {
					t.Fatalf("error %q does not name the file", text)
				}
				rest := text[i+len(FileName):]
				if strings.HasPrefix(rest, tc.pos) && strings.Contains(rest, tc.want) {
					hit = true
				}
			}
			if !hit {
				t.Fatalf("error %q: want position %q and text %q", err, tc.pos, tc.want)
			}
		})
	}
}

// mcpFile returns a file with the value mcp for the key mcp, and one
// entry web.
func mcpFile(mcp string) string {
	return "version: 1\nmcp: " + mcp + "\nsandboxes:\n  web: {agent: claude}\n"
}

// mcpServers returns a file with the list items of mcp.servers, and one
// entry web. The items start at line 4, column 5.
func mcpServers(items string) string {
	return "version: 1\nmcp:\n  servers:\n    " + items + "sandboxes:\n  web: {agent: claude}\n"
}

const mcpGoodFile = `version: 1
mcp:
  servers:
    - {name: linear, url: "https://mcp.linear.app/mcp", auth: {oauth: true, scopes: [read]}}
    - name: search
      url: https://search.example.com/mcp
      transport: sse
      headers: {X-Client: sandpit}
      auth: {secret: search-key, kind: header, header: X-Api-Key}
      tools: {allow: ["search_*"], deny: [search_admin]}
      tool_prefix: s_
      timeout: 90s
      agents: [claude]
      forward: [sampling]
    - name: fetch
      command: uvx
      args: [mcp-server-fetch, --verbose]
      image: ghcr.io/example/fetch:1
      env: {LOG_LEVEL: info}
      secrets: {GITHUB_PERSONAL_ACCESS_TOKEN: github}
      network: {allow: [api.github.com]}
      resources: {cpus: 1, memory: 1GiB}
sandboxes:
  web: {agent: claude, name: web-dev}
  api: {agent: codex, mcp: [fetch]}
  db: {agent: claude, name: db-dev, mcp: []}
`

func TestParseMCP(t *testing.T) {
	f, err := parseText(t, mcpGoodFile)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(f.MCP.Servers); n != 3 {
		t.Fatalf("%d MCP servers", n)
	}
	if f.LookupMCP("search") == nil || f.LookupMCP("nope") != nil {
		t.Fatal("LookupMCP")
	}
	// The selection of each entry.
	for key, want := range map[string]string{"web": "linear,search,fetch", "api": "fetch", "db": ""} {
		var got []string
		for _, m := range f.mcpServers(f.Lookup(key)) {
			got = append(got, m.Name)
		}
		if strings.Join(got, ",") != want {
			t.Errorf("servers of %s: %v, want %s", key, got, want)
		}
	}
	if f.Lookup("web").MCP != nil || f.Lookup("db").MCP == nil || len(*f.Lookup("db").MCP) != 0 {
		t.Fatal("the mcp key of an entry: nil is all servers, [] is none")
	}

	// The definitions for the daemon.
	lin := f.LookupMCP("linear").def()
	if lin.Transport != mcpdef.TransportHTTP || lin.URL != "https://mcp.linear.app/mcp" || !lin.Auth.OAuth || lin.Source != mcpdef.SourceEnv || !lin.Enabled {
		t.Fatalf("linear %+v", lin)
	}
	search := f.LookupMCP("search").def()
	if search.Transport != mcpdef.TransportSSE || search.Timeout != 90*time.Second || search.Auth.Kind != mcpdef.AuthHeader ||
		search.ToolPrefix != "s_" || len(search.Tools.Allow) != 1 || search.Forward[0] != mcpdef.ForwardSampling {
		t.Fatalf("search %+v", search)
	}
	fetch := f.LookupMCP("fetch").def()
	if fetch.Transport != mcpdef.TransportStdio || strings.Join(fetch.Command, " ") != "uvx mcp-server-fetch --verbose" ||
		fetch.Resources.MemoryBytes != 1<<30 || fetch.Resources.CPUs != 1 || fetch.Secrets["GITHUB_PERSONAL_ACCESS_TOKEN"] != "github" ||
		fetch.NetworkAllow[0] != "api.github.com" {
		t.Fatalf("fetch %+v", fetch)
	}
	for _, d := range []mcpdef.Server{lin, search, fetch} {
		d.Scope = "web"
		if err := mcpdef.Validate(d); err != nil {
			t.Errorf("%s: %v", d.Name, err)
		}
	}
	// A secret with no kind is bearer, as in the daemon.
	g, err := parseText(t, mcpServers("- {name: a, url: \"https://a.example\", auth: {secret: k}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if d := g.MCP.Servers[0].def(); d.Auth.Kind != mcpdef.AuthBearer {
		t.Fatalf("auth %+v", d.Auth)
	}
	if got := f.Position("mcp.servers[2].args[1]"); got != (Pos{Line: 17, Col: 32}) {
		t.Fatalf("position %v", got)
	}
}

// An sbxenv file has the form {name, url} or {name, command, args}.
func TestParseMCPSbxenv(t *testing.T) {
	f, err := parseText(t, `version: 1
mcp:
  servers:
    - name: docs
      url: https://docs.example.com/mcp
    - name: files
      command: npx
      args: ["-y", "@modelcontextprotocol/server-filesystem", "/work"]
sandboxes:
  web: {agent: claude}
`)
	if err != nil {
		t.Fatal(err)
	}
	if d := f.MCP.Servers[1].def(); d.Transport != mcpdef.TransportStdio || len(d.Command) != 4 {
		t.Fatalf("files %+v", d)
	}
}

// TestParsePluginBackend checks that an entry can name a driver plug-in
// as its backend. The file does not know the plug-ins of the daemon.
func TestParsePluginBackend(t *testing.T) {
	for _, b := range []string{"gvplug", "remote-vm2"} {
		f, err := parseText(t, "version: 1\nsandboxes:\n  web:\n    backend: "+b+"\n")
		if err != nil {
			t.Fatalf("%s: %v", b, err)
		}
		if got := f.Lookup("web").Backend; got != b {
			t.Errorf("backend = %q, want %q", got, b)
		}
	}
}

func TestParseManyErrors(t *testing.T) {
	text := "version: 1\nsandboxes:\n  web:\n    mode: copy\n    ports: [x]\n  api:\n    backend: Docker\n"
	_, err := parseText(t, text)
	errs := leafErrors(t, err)
	if len(errs) != 3 {
		t.Fatalf("got %d errors, want 3: %v", len(errs), err)
	}
	for i := 1; i < len(errs); i++ {
		if errs[i].Pos.Line < errs[i-1].Pos.Line {
			t.Fatalf("errors not in the order of the file: %v", err)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, FileName)
	if err := os.WriteFile(p, []byte(goodFile), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if f.Path != p {
		t.Fatalf("path %q", f.Path)
	}
	if _, err := Load(filepath.Join(dir, "missing.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("folder: %v", err)
	}
	big := filepath.Join(dir, "big.yaml")
	if err := os.WriteFile(big, []byte("version: 1\n#"+strings.Repeat("x", 2*MaxFileSize)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(big); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("large file: %v", err)
	}
}

func TestFind(t *testing.T) {
	root := t.TempDir()
	mk := func(parts ...string) string {
		p := filepath.Join(append([]string{root}, parts...)...)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write := func(dir string) string {
		p := filepath.Join(dir, FileName)
		if err := os.WriteFile(p, []byte(goodFile), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	home := mk("home")
	repo := mk("home", "repo")
	deep := mk("home", "repo", "a", "b")
	mk("home", "repo", ".git")

	// No file: the search stops at the Git work tree.
	write(home)
	if _, err := Find(deep, home); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "Git work tree") {
		t.Fatalf("stop at .git: %v", err)
	}
	// A file in the work tree.
	want := write(repo)
	if got, err := Find(deep, home); err != nil || got != want {
		t.Fatalf("Find = %q, %v; want %q", got, err, want)
	}
	// A file in the folder itself.
	want = write(deep)
	if got, err := Find(deep, home); err != nil || got != want {
		t.Fatalf("Find = %q, %v; want %q", got, err, want)
	}
	// With no .git, the search stops after the home folder.
	other := mk("home", "x", "y")
	if got, err := Find(other, home); err != nil || got != filepath.Join(home, FileName) {
		t.Fatalf("Find = %q, %v", got, err)
	}
	above := mk("top")
	write(root)
	inner := mk("top", "home2", "z")
	if _, err := Find(inner, filepath.Join(above, "home2")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stop at home: %v", err)
	}
	// A folder with the name of the file is an error.
	mk("dirfile", FileName)
	if _, err := Find(filepath.Join(root, "dirfile"), ""); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("folder named %s: %v", FileName, err)
	}
}

func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"plain":           "plain",
		"a\x1b[31mb":      "a [31mb",
		"a\u202eb\nc":     "a b c",
		"bad \xff utf":    "bad   utf",
		"  trim  ":        "trim",
		"line\u2028break": "line break",
	} {
		if got := cleanText(in, 100); got != want {
			t.Errorf("cleanText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := cleanText(strings.Repeat("x", 20), 10); got != "xxxxxxxxxx..." {
		t.Errorf("cut: %q", got)
	}
	if got := quote("a\u202eb", 10); got != `"a\u202eb"` {
		t.Errorf("quote: %s", got)
	}
}

// TestCustomEnvRules compares the rules for the guest variables of a
// custom secret with the rules of the daemon.
func TestCustomEnvRules(t *testing.T) {
	names := []string{
		"STRIPE_KEY", "A", "_X", "X1", "stripe_key", "1A", "A-B", "A.B", "", strings.Repeat("A", 128), strings.Repeat("A", 129),
		"SANDPIT", "SANDPIT_X", "LD_PRELOAD", "LD", "PATHS",
	}
	names = append(names, reservedCustomEnv...)
	for _, name := range names {
		_, err := credentials.ValidateCustom(credentials.Custom{Scope: "global", Name: "x", Hosts: []string{"a.example"}, Env: []string{name}})
		if got, want := validCustomEnv(name), err == nil; got != want {
			t.Errorf("validCustomEnv(%q) = %v; the daemon accepts it: %v (%v)", name, got, want, err)
		}
	}
}

func TestParseDisplay(t *testing.T) {
	for _, tc := range []struct {
		value, want string
	}{
		{"true", "1280x800"},
		{"false", ""},
		{"null", ""},
		{"1024x768", "1024x768"},
		{`"800X600"`, "800X600"},
	} {
		f, err := parseText(t, "version: 1\nsandboxes:\n  web:\n    display: "+tc.value+"\n")
		if err != nil {
			t.Fatalf("%s: %v", tc.value, err)
		}
		if got := f.Lookup("web").Display; got != tc.want {
			t.Errorf("%s: display = %q, want %q", tc.value, got, tc.want)
		}
	}
	for _, tc := range []struct {
		value, want string
	}{
		{"[1280, 800]", "must be true, false or a size WIDTHxHEIGHT"},
		{"{width: 1280}", "must be true, false or a size WIDTHxHEIGHT"},
		{"big", "the display size must have the form WIDTHxHEIGHT"},
		{"100x100", "the display width 100 is not from 640 to 3840"},
		{"4000x3000", "the display width 4000 is not from 640 to 3840"},
	} {
		_, err := parseText(t, "version: 1\nsandboxes:\n  web:\n    display: "+tc.value+"\n")
		if err == nil || !strings.Contains(err.Error(), "sandboxes.web.display") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", tc.value, err, tc.want)
		}
	}
	// A file with no display key keeps its digest.
	a, err := parseText(t, "version: 1\nsandboxes:\n  web: {}\n")
	if err != nil {
		t.Fatal(err)
	}
	b, err := parseText(t, "version: 1\nsandboxes:\n  web:\n    display: false\n")
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest() != b.Digest() {
		t.Error("display: false changed the digest")
	}
}
