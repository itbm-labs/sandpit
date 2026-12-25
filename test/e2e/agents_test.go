//go:build e2e

package e2e

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The formats of the placeholders of the services of the agents of
// TestAgents. placeholderRE is the format of the anthropic placeholder.
var (
	githubPlaceholderRE  = regexp.MustCompile(`^ghp_sandpit[A-Za-z0-9]{32}$`)
	copilotPlaceholderRE = regexp.MustCompile(`^github_pat_sandpit[A-Za-z0-9]{32}$`)
	kiroPlaceholderRE    = regexp.MustCompile(`^ksk_sandpit[A-Za-z0-9]{32}$`)
	openaiPlaceholderRE  = regexp.MustCompile(`^sk-sandpit-[A-Za-z0-9]{32}$`)
	cursorPlaceholderRE  = regexp.MustCompile(`^crsr_sandpit[A-Za-z0-9]{32}$`)
	factoryPlaceholderRE = regexp.MustCompile(`^fk-sandpit[A-Za-z0-9]{32}$`)
)

// The hosts of the agents that FakeNet serves (see fakeNames).
const (
	copilotAPIHost = "api.individual.githubcopilot.com"
	kiroAPIHost    = "q.us-east-1.amazonaws.com"
	catalogueHost  = "models.opencode.ai"
	zenHost        = "opencode.ai"
	cursorAPIHost  = "api2.cursor.sh"
	factoryAPIHost = "api.factory.ai"
)

// agentWant is what a sandbox of an agent gets on the test template. The
// test template has no labels, so the values come from the adapter.
type agentWant struct {
	agent string
	// withSecret are the credential services of the adapter that have a
	// secret in the test, sorted.
	withSecret []string
	// vars are the guest variables of the services that have a secret in
	// the test, with the format of their placeholders.
	vars map[string]*regexp.Regexp
	// noVars are guest variables that the sandbox must not have: the
	// variables of a service with no secret, and of a service that the
	// agent does not use.
	noVars []string
	// env is the environment of the adapter.
	env map[string]string
	// rules are the template rules of the adapter.
	rules []string
	// allowed are destinations that only the template rules allow with
	// the deny-all preset. intercepted are the destinations of allowed
	// that a service with a secret binds.
	allowed, intercepted []string
	// open is a URL of a FakeNet host that the template rules open.
	open string
	// mcpFile is the file in the home folder with the entry of the MCP
	// gateway, or "" when the test does not check it.
	mcpFile string
}

// The services with no secret in the test of an agent that works with each
// model provider, and the variables of the services with a secret.
var (
	providerNoVars = []string{
		"GEMINI_API_KEY", "GOOGLE_API_KEY", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "OPENROUTER_API_KEY",
		"GROQ_API_KEY", "MISTRAL_API_KEY", "XAI_API_KEY", "COPILOT_GITHUB_TOKEN", "KIRO_API_KEY", "CURSOR_API_KEY", "FACTORY_API_KEY",
	}
	providerVars = map[string]*regexp.Regexp{
		"ANTHROPIC_API_KEY": placeholderRE,
		"OPENAI_API_KEY":    openaiPlaceholderRE,
		"GH_TOKEN":          githubPlaceholderRE,
	}
	providerRules = []string{
		"api.anthropic.com:443", "api.openai.com:443", "generativelanguage.googleapis.com:443",
		"openrouter.ai:443", "api.groq.com:443", "api.mistral.ai:443", "api.x.ai:443",
	}
)

// testAgents are the agents of TestAgents: each built-in agent, but not
// Claude Code, Codex and Gemini CLI.
var testAgents = []agentWant{
	{
		agent:      "copilot",
		withSecret: []string{"copilot", "github"},
		vars: map[string]*regexp.Regexp{
			"COPILOT_GITHUB_TOKEN": copilotPlaceholderRE,
			"GH_TOKEN":             githubPlaceholderRE,
			"GITHUB_TOKEN":         githubPlaceholderRE,
		},
		noVars: []string{"KIRO_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY"},
		env: map[string]string{
			"COPILOT_ALLOW_ALL":          "true",
			"COPILOT_AUTO_UPDATE":        "false",
			"COPILOT_TELEMETRY_DISABLED": "true",
		},
		rules: []string{"api.github.com:443", "**.githubcopilot.com:443", "copilot-proxy.githubusercontent.com:443"},
		allowed: []string{
			"https://api.github.com/copilot_internal/user", "https://" + copilotAPIHost + "/chat/completions",
			"https://api.githubcopilot.com/mcp", "https://copilot-proxy.githubusercontent.com/v1",
		},
		intercepted: []string{"https://" + copilotAPIHost + "/chat/completions", "https://copilot-proxy.githubusercontent.com/v1"},
		open:        "https://" + copilotAPIHost + "/models",
	},
	{
		agent:      "opencode",
		withSecret: []string{"anthropic", "github", "openai"},
		vars: map[string]*regexp.Regexp{
			"ANTHROPIC_API_KEY": placeholderRE,
			"OPENAI_API_KEY":    openaiPlaceholderRE,
			"GH_TOKEN":          githubPlaceholderRE,
		},
		noVars: []string{
			"GEMINI_API_KEY", "GOOGLE_API_KEY", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "OPENROUTER_API_KEY",
			"GROQ_API_KEY", "MISTRAL_API_KEY", "XAI_API_KEY", "COPILOT_GITHUB_TOKEN", "KIRO_API_KEY",
		},
		env: map[string]string{"OPENCODE_DISABLE_AUTOUPDATE": "1"},
		rules: []string{
			"models.opencode.ai:443", "opencode.ai:443",
			"api.anthropic.com:443", "api.openai.com:443", "generativelanguage.googleapis.com:443",
			"openrouter.ai:443", "api.groq.com:443", "api.mistral.ai:443", "api.x.ai:443",
		},
		allowed: []string{
			"https://" + catalogueHost + "/api.json", "https://" + zenHost + "/zen/v1/models",
			"https://api.openai.com/v1/models", "https://api.x.ai/v1/models",
		},
		intercepted: []string{"https://api.openai.com/v1/models"},
		open:        "https://" + catalogueHost + "/api.json",
	},
	{
		agent:      "kiro",
		withSecret: []string{"github", "kiro"},
		vars: map[string]*regexp.Regexp{
			"KIRO_API_KEY": kiroPlaceholderRE,
			"GH_TOKEN":     githubPlaceholderRE,
		},
		noVars: []string{"COPILOT_GITHUB_TOKEN", "ANTHROPIC_API_KEY"},
		env:    map[string]string{"KIRO_DEFAULT_SETTINGS": "/etc/kiro-cli/defaults.json"},
		rules: []string{
			"q.us-east-1.amazonaws.com:443", "q.eu-central-1.amazonaws.com:443",
			"runtime.us-east-1.kiro.dev:443", "runtime.eu-central-1.kiro.dev:443",
			"management.us-east-1.kiro.dev:443", "management.eu-central-1.kiro.dev:443",
		},
		allowed: []string{
			"https://" + kiroAPIHost + "/", "https://q.eu-central-1.amazonaws.com/",
			"https://runtime.us-east-1.kiro.dev/", "https://management.eu-central-1.kiro.dev/",
		},
		intercepted: []string{"https://" + kiroAPIHost + "/", "https://runtime.us-east-1.kiro.dev/"},
		open:        "https://" + kiroAPIHost + "/getProfile",
	},
	{
		agent:      "docker-agent",
		withSecret: []string{"anthropic", "github", "openai"},
		vars: map[string]*regexp.Regexp{
			"ANTHROPIC_API_KEY": placeholderRE,
			"OPENAI_API_KEY":    openaiPlaceholderRE,
			"GH_TOKEN":          githubPlaceholderRE,
			"GITHUB_TOKEN":      githubPlaceholderRE,
		},
		noVars: []string{
			"GEMINI_API_KEY", "GOOGLE_API_KEY", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "OPENROUTER_API_KEY",
			"GROQ_API_KEY", "MISTRAL_API_KEY", "XAI_API_KEY", "COPILOT_GITHUB_TOKEN", "KIRO_API_KEY",
		},
		env: map[string]string{
			"TELEMETRY_ENABLED":                  "false",
			"DOCKER_AGENT_HIDE_TELEMETRY_BANNER": "1",
			"DOCKER_AGENT_NO_TOUR":               "1",
		},
		rules: []string{
			"api.anthropic.com:443", "api.openai.com:443", "generativelanguage.googleapis.com:443",
			"openrouter.ai:443", "api.groq.com:443", "api.mistral.ai:443", "api.x.ai:443",
			"models.dev:443",
		},
		allowed: []string{
			"https://api.openai.com/v1/chat/completions", "https://generativelanguage.googleapis.com/v1beta/models",
			"https://openrouter.ai/api/v1/chat/completions", "https://api.groq.com/openai/v1/chat/completions",
			"https://api.mistral.ai/v1/chat/completions", "https://api.x.ai/v1/chat/completions",
			"https://models.dev/api.json",
		},
		intercepted: []string{"https://api.openai.com/v1/chat/completions"},
		open:        "https://api.openai.com/v1/models",
	},
	{
		agent:      "antigravity",
		withSecret: []string{"github"},
		vars:       map[string]*regexp.Regexp{"GH_TOKEN": githubPlaceholderRE},
		noVars:     []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "ANTHROPIC_API_KEY"},
		env:        map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "1"},
		rules: []string{
			"generativelanguage.googleapis.com:443", "oauth2.googleapis.com:443",
			"cloudcode-pa.googleapis.com:443", "daily-cloudcode-pa.googleapis.com:443",
		},
		allowed: []string{
			"https://generativelanguage.googleapis.com/v1beta/models", "https://oauth2.googleapis.com/token",
			"https://cloudcode-pa.googleapis.com/v1internal:loadCodeAssist",
		},
		open:    "https://cloudcode-pa.googleapis.com/v1internal:loadCodeAssist",
		mcpFile: ".gemini/config/mcp_config.json",
	},
	{
		agent:      "cursor",
		withSecret: []string{"cursor", "github"},
		vars:       map[string]*regexp.Regexp{"CURSOR_API_KEY": cursorPlaceholderRE, "GH_TOKEN": githubPlaceholderRE},
		noVars:     []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "FACTORY_API_KEY"},
		rules:      []string{"api2.cursor.sh:443"},
		allowed:    []string{"https://" + cursorAPIHost + "/auth/exchange_user_api_key"},
		intercepted: []string{
			"https://" + cursorAPIHost + "/auth/exchange_user_api_key",
		},
		open:    "https://" + cursorAPIHost + "/aiserver.v1.DashboardService/GetMe",
		mcpFile: ".cursor/mcp.json",
	},
	{
		agent:       "droid",
		withSecret:  []string{"factory", "github"},
		vars:        map[string]*regexp.Regexp{"FACTORY_API_KEY": factoryPlaceholderRE, "GH_TOKEN": githubPlaceholderRE},
		noVars:      []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "CURSOR_API_KEY"},
		env:         map[string]string{"FACTORY_DROID_AUTO_UPDATE_ENABLED": "false"},
		rules:       []string{"api.factory.ai:443"},
		allowed:     []string{"https://" + factoryAPIHost + "/api/cli/whoami"},
		intercepted: []string{"https://" + factoryAPIHost + "/api/cli/whoami"},
		open:        "https://" + factoryAPIHost + "/api/cli/whoami",
		mcpFile:     ".factory/mcp.json",
	},
	{
		agent:       "goose",
		withSecret:  []string{"anthropic", "github", "openai"},
		vars:        providerVars,
		noVars:      providerNoVars,
		env:         map[string]string{"GOOSE_MODE": "auto", "GOOSE_DISABLE_KEYRING": "1", "GOOSE_TELEMETRY_OFF": "1"},
		rules:       providerRules,
		allowed:     []string{"https://api.openai.com/v1/chat/completions", "https://openrouter.ai/api/v1/chat/completions"},
		intercepted: []string{"https://api.openai.com/v1/chat/completions"},
		open:        "https://api.openai.com/v1/models",
		mcpFile:     ".config/goose/sandpit.json",
	},
	{
		agent:      "grok",
		withSecret: []string{"github"},
		vars:       map[string]*regexp.Regexp{"GH_TOKEN": githubPlaceholderRE},
		noVars:     []string{"XAI_API_KEY", "ANTHROPIC_API_KEY"},
		env:        map[string]string{"GROK_DISABLE_AUTOUPDATER": "1", "GROK_TELEMETRY_ENABLED": "0", "DISABLE_TELEMETRY": "1"},
		rules:      []string{"api.x.ai:443"},
		allowed:    []string{"https://api.x.ai/v1/chat/completions"},
		open:       "https://api.x.ai/v1/models",
		mcpFile:    ".grok/config.toml",
	},
	{
		agent:       "pi",
		withSecret:  []string{"anthropic", "github", "openai"},
		vars:        providerVars,
		noVars:      providerNoVars,
		env:         map[string]string{"PI_SKIP_VERSION_CHECK": "1"},
		rules:       append([]string{"pi.dev:443"}, providerRules...),
		allowed:     []string{"https://api.openai.com/v1/responses", "https://pi.dev/api/models"},
		intercepted: []string{"https://api.openai.com/v1/responses"},
		open:        "https://api.openai.com/v1/models",
		mcpFile:     ".pi/agent/mcp.json",
	},
}

// guestVars returns the values of the guest variables names in the
// sandbox, with one exec. A variable that is not set, or that is empty, is
// not in the map.
func (d *Daemon) guestVars(t testing.TB, sandbox string, names ...string) map[string]string {
	t.Helper()
	script := `for v in "$@"; do x="$(printenv "$v")"; [ -n "$x" ] && printf '%s=%s\n' "$v" "$x"; done; exit 0`
	r := d.Exec(t, sandbox, append([]string{"sh", "-c", script, "sh"}, names...)...)
	if r.Code != 0 {
		t.Fatalf("read the guest variables of %s: %s", sandbox, r)
	}
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(r.Stdout), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			out[k] = v
		}
	}
	return out
}

// templateHosts returns the hosts of the template rules of the sandbox,
// sorted.
func (d *Daemon) templateHosts(t testing.TB, sandbox string) []string {
	t.Helper()
	r := d.MustRun(t, "--format", "json", "policy", "ls")
	var rules []api.PolicyRule
	if err := json.Unmarshal([]byte(r.Stdout), &rules); err != nil {
		t.Fatalf("read policy ls: %v\n%s", err, r)
	}
	var hosts []string
	for _, rule := range rules {
		if rule.Source == api.PolicyRuleSourceTemplate && str(rule.Sandbox) == sandbox {
			hosts = append(hosts, rule.Hosts...)
		}
	}
	sort.Strings(hosts)
	return hosts
}

// valueNames gives a name to each real value of a test, so that a failure
// message can say which value a header has without the value itself.
type valueNames struct {
	reals        map[string]string
	placeholders []string
}

// describe says which value h holds: a real value by its name, a
// placeholder, no value or another value.
func (n *valueNames) describe(h string) string {
	if h == "" {
		return "no value"
	}
	for v, name := range n.reals {
		if strings.Contains(h, v) {
			return name
		}
	}
	for _, ph := range n.placeholders {
		if strings.Contains(h, ph) {
			return "a placeholder"
		}
	}
	return fmt.Sprintf("another value of %d characters", len(h))
}

// values returns the real values.
func (n *valueNames) values() []string {
	out := make([]string, 0, len(n.reals))
	for v := range n.reals {
		out = append(out, v)
	}
	return out
}

// TestAgents checks the adapters of the agents of testAgents on the test
// template, against FakeNet: the placeholders and the environment of each agent, the
// template rules and policy check with the deny-all preset, the selection
// of one owner for api.github.com (copilot and github), the injection for
// Kiro CLI, OpenCode, Docker Agent, Factory Droid, Goose and Pi, the session
// tokens of Cursor CLI, the blocks for misuse, the warning for a copilot
// sandbox with no copilot secret, the MCP entry of each agent, and that no
// log, record or event has a real value of the new services.
func TestAgents(t *testing.T) {
	d, f := netDaemon(t, nil)
	private := f.servePrivateAddresses(t, "api.github.com", "github.com")
	events := collectEvents(t, d, "alert", "network.decision")

	realGH := fakeSecret("ghp_e2e")
	realCP := fakeSecret("github_pat_e2e_")
	realKiro := fakeSecret("ksk_e2e")
	realAnt := fakeSecret("sk-ant-api03-e2e-")
	realOAI := fakeSecret("sk-proj-e2e-")
	realCursor := fakeSecret("crsr_e2e")
	realFactory := fakeSecret("fk-e2e")
	names := &valueNames{reals: map[string]string{
		realGH: "the github secret", realCP: "the copilot secret", realKiro: "the kiro secret",
		realAnt: "the anthropic secret", realOAI: "the openai secret",
		realCursor: "the cursor secret", realFactory: "the factory secret",
	}}
	d.setSecret(t, "github", realGH)
	d.setSecret(t, "anthropic", realAnt)
	d.setSecret(t, "openai", realOAI)
	d.setSecret(t, "kiro", realKiro)
	d.setSecret(t, "cursor", realCursor)
	d.setSecret(t, "factory", realFactory)

	// A copilot sandbox with a github secret and no copilot secret: create
	// warns, and the guest has no copilot variable.
	nosecret := d.Create(t, "copilot", NewWorkspace(t), "--name", UniqueName("copilot-nosecret"))
	var warnings string
	if nosecret.Warnings != nil {
		warnings = strings.Join(*nosecret.Warnings, "\n")
	}
	if !strings.Contains(warnings, "The copilot service has no secret") || !strings.Contains(warnings, "sandpit secret set copilot") {
		t.Errorf("create of a copilot sandbox with no copilot secret: want the warning about the copilot secret; warnings:\n%s", warnings)
	}
	vars := d.guestVars(t, nosecret.Name, "COPILOT_GITHUB_TOKEN", "GH_TOKEN")
	if _, ok := vars["COPILOT_GITHUB_TOKEN"]; ok {
		t.Errorf("a copilot sandbox with no copilot secret has COPILOT_GITHUB_TOKEN")
	}
	if !githubPlaceholderRE.MatchString(vars["GH_TOKEN"]) {
		t.Errorf("GH_TOKEN in a copilot sandbox is %q, want a placeholder ghp_sandpit<32 characters>", vars["GH_TOKEN"])
	}
	d.MustRun(t, "rm", "-f", nosecret.Name)

	d.setSecret(t, "copilot", realCP)
	sbs := map[string]api.Sandbox{}
	for _, w := range testAgents {
		sb := d.Create(t, w.agent, NewWorkspace(t), "--name", UniqueName(w.agent))
		if sb.Warnings != nil && len(*sb.Warnings) > 0 {
			t.Errorf("create of a %s sandbox: want no warnings, got:\n%s", w.agent, strings.Join(*sb.Warnings, "\n"))
		}
		sbs[w.agent] = sb
	}
	claude := d.Create(t, "claude", NewWorkspace(t), "--name", UniqueName("claude"))

	// The placeholders of each sandbox, for the checks of the requests that
	// the servers got.
	ph := map[string]map[string]string{}
	t.Run("placeholders and environment", func(t *testing.T) {
		for _, w := range testAgents {
			sb := sbs[w.agent]
			var all []string
			for v := range w.vars {
				all = append(all, v)
			}
			got := d.guestVars(t, sb.Name, append(all, w.noVars...)...)
			ph[w.agent] = map[string]string{}
			for v, re := range w.vars {
				if !re.MatchString(got[v]) {
					t.Errorf("%s: %s in the guest is %q, want a placeholder that matches %s", w.agent, v, got[v], re)
				}
				ph[w.agent][v] = got[v]
				names.placeholders = append(names.placeholders, got[v])
			}
			for _, v := range w.noVars {
				if _, ok := got[v]; ok {
					t.Errorf("%s: the guest has %s; the sandbox has no secret for its service", w.agent, v)
				}
			}
			env := d.Sh(t, sb.Name, "env")
			for k, v := range w.env {
				if !slices.Contains(strings.Split(env, "\n"), k+"="+v) {
					t.Errorf("%s: the guest environment does not have %s=%s", w.agent, k, v)
				}
			}
			for _, v := range names.values() {
				if strings.Contains(env, v) {
					t.Errorf("%s: the guest environment has %s", w.agent, names.describe(v))
				}
			}
			if got := strs(d.Inspect(t, sb.Name).Services); !slices.Equal(got, w.withSecret) {
				t.Errorf("%s: the services with a secret of the sandbox are %v, want %v", w.agent, got, w.withSecret)
			}
		}
		// Each sandbox has its own placeholders.
		if a, b := ph["copilot"]["GH_TOKEN"], ph["kiro"]["GH_TOKEN"]; a == b {
			t.Errorf("the copilot and kiro sandboxes have the same github placeholder")
		}
	})
	if t.Failed() {
		t.FailNow()
	}

	t.Run("policy", func(t *testing.T) {
		for _, w := range testAgents {
			want := slices.Clone(w.rules)
			sort.Strings(want)
			if got := d.templateHosts(t, sbs[w.agent].Name); !slices.Equal(got, want) {
				t.Errorf("%s: the template rules have the hosts %v, want %v", w.agent, got, want)
			}
		}
		// With deny-all, only the template rules open the hosts of an
		// agent, and only for the sandboxes of that agent.
		d.MustRun(t, "policy", "init", "--preset", "deny-all")
		defer d.MustRun(t, "policy", "init", "--preset", "balanced")
		for _, w := range testAgents {
			sb := sbs[w.agent].Name
			for _, dest := range w.allowed {
				res := d.checkPolicy(t, dest, "--sandbox", sb)
				if res.Decision != "allow" || res.Rule == nil || res.Rule.Source != api.PolicyRuleSourceTemplate {
					t.Errorf("%s: policy check %s with deny-all: want an allow by a template rule: %+v", w.agent, dest, res)
				}
				if slices.Contains(w.intercepted, dest) && !res.Intercept {
					t.Errorf("%s: policy check %s: want intercept, because a service with a secret binds the host", w.agent, dest)
				}
				d.wantCheck(t, "deny", "preset:default-deny", dest, "--sandbox", claude.Name)
			}
			d.wantStatus(t, sb, fetch{URL: w.open}, http.StatusOK)
			d.wantStatus(t, claude.Name, fetch{URL: w.open}, http.StatusForbidden)
		}
		d.waitRecord(t, claude.Name, recordMatch{Host: catalogueHost, Decision: "deny", RuleID: "preset:default-deny"})
	})

	// call sends a request from the sandbox to a FakeNet host, and returns
	// the request that the server got. It fails the test when the guest
	// does not get HTTP status 200, when the guest gets a real value, and
	// when the server gets a placeholder.
	call := func(t *testing.T, sandbox, host string, fe fetch) SeenRequest {
		t.Helper()
		before := len(f.RequestsTo(host))
		g := d.wantStatus(t, sandbox, fe, http.StatusOK)
		for _, v := range names.values() {
			if strings.Contains(g.Res.Stdout+g.Res.Stderr, v) {
				t.Errorf("%s: the guest got %s in the answer", fe.URL, names.describe(v))
			}
		}
		if _, err := f.ParseEcho(g.Body); err != nil {
			t.Fatal(err)
		}
		reqs := f.RequestsTo(host)
		if len(reqs) != before+1 {
			t.Fatalf("%s: the server got %d new requests, want 1", fe.URL, len(reqs)-before)
		}
		req := reqs[len(reqs)-1]
		all := headerValues(req.Header) + req.Path + req.Body
		for _, p := range names.placeholders {
			if strings.Contains(all, p) {
				t.Errorf("%s: the server got a placeholder", fe.URL)
			}
		}
		return req
	}
	// wantHeader fails the test when the header of the request at the
	// server is not want.
	wantHeader := func(t *testing.T, what string, req SeenRequest, header, want string) {
		t.Helper()
		if got := req.Header.Get(header); got != want {
			t.Errorf("%s: %s at the server has %s, want %s", what, header, names.describe(got), names.describe(want))
		}
	}
	// wantMisuse fails the test when a request is not blocked as a misuse
	// of the service.
	wantMisuse := func(t *testing.T, sandbox, service string, fe fetch) {
		t.Helper()
		if g := d.Get(t, sandbox, fe); g.Status != http.StatusForbidden {
			t.Errorf("%s with a placeholder of %s: want HTTP status 403: %s", fe.URL, service, g)
		}
		u, err := url.Parse(fe.URL)
		if err != nil {
			t.Fatal(err)
		}
		d.waitRecord(t, sandbox, recordMatch{Host: u.Hostname(), Decision: "deny", RuleID: "builtin:credential-misuse", Kind: "credential-misuse", Path: u.Path})
		Poll(t, recordTimeout, "an alert for the misuse of "+service, func() error {
			evs, _ := events.events()
			for _, ev := range evs {
				det, _ := ev.Data["details"].(map[string]any)
				if ev.Sandbox != nil && *ev.Sandbox == sandbox && ev.Type == "alert" &&
					ev.Data["kind"] == "credential-misuse" && det["service"] == service {
					return nil
				}
			}
			return fmt.Errorf("no alert yet")
		})
	}

	// After the policy subtest: its checks use only the template rules.
	d.allowAddresses(t, private)

	t.Run("copilot", func(t *testing.T) {
		sb := sbs["copilot"].Name
		bearerCP, bearerGH := "Bearer "+realCP, "Bearer "+realGH
		// The copilot and github services both bind api.github.com. The
		// placeholder in the request selects the owner. With no
		// placeholder, the owner is github, the first service of the
		// adapter.
		for _, tc := range []struct {
			what, host string
			fe         fetch
			want       string
		}{
			{"copilot placeholder on api.github.com", "api.github.com",
				fetch{URL: "https://api.github.com/copilot_internal/user", Headers: []string{"Authorization: Bearer $COPILOT_GITHUB_TOKEN"}}, bearerCP},
			{"copilot placeholder as a token, transparent", "api.github.com",
				fetch{URL: "https://api.github.com/copilot_internal/user?path=transparent", Direct: true, Headers: []string{"Authorization: token $COPILOT_GITHUB_TOKEN"}}, bearerCP},
			{"copilot placeholder in Basic auth", "api.github.com",
				fetch{URL: "https://api.github.com/copilot_internal/user?path=basic", ShellHeader: "Authorization",
					Shell: `printf 'Basic %s' "$(printf 'x:%s' "$COPILOT_GITHUB_TOKEN" | base64 | tr -d '\n')"`}, bearerCP},
			{"github placeholder on api.github.com", "api.github.com",
				fetch{URL: "https://api.github.com/user", Headers: []string{"Authorization: Bearer $GH_TOKEN"}}, bearerGH},
			{"GITHUB_TOKEN placeholder, transparent", "api.github.com",
				fetch{URL: "https://api.github.com/user?path=transparent", Direct: true, Headers: []string{"Authorization: token $GITHUB_TOKEN"}}, bearerGH},
			{"no placeholder on api.github.com", "api.github.com",
				fetch{URL: "https://api.github.com/rate_limit"}, bearerGH},
			{"copilot placeholder on the Copilot API", copilotAPIHost,
				fetch{URL: "https://" + copilotAPIHost + "/chat/completions", Headers: []string{"Authorization: Bearer $COPILOT_GITHUB_TOKEN"}}, bearerCP},
			{"no placeholder on the Copilot API, transparent", copilotAPIHost,
				fetch{URL: "https://" + copilotAPIHost + "/models", Direct: true}, bearerCP},
		} {
			req := call(t, sb, tc.host, tc.fe)
			wantHeader(t, tc.what, req, "Authorization", tc.want)
		}
		d.waitRecord(t, sb, recordMatch{Host: copilotAPIHost, Decision: "allow", PathType: "forward", Path: "/chat/completions", Status: 200})

		// The github placeholder does not go to the Copilot API, and the
		// copilot placeholder does not go to github.com.
		wantMisuse(t, sb, "github", fetch{URL: "https://" + copilotAPIHost + "/chat/completions", Headers: []string{"Authorization: Bearer $GH_TOKEN"}})
		wantMisuse(t, sb, "copilot", fetch{URL: "https://github.com/e2e/repo.git/info/refs", Headers: []string{"Authorization: Bearer $COPILOT_GITHUB_TOKEN"}})
		for _, r := range f.RequestsTo("github.com") {
			if all := headerValues(r.Header) + r.Path; strings.Contains(all, ph["copilot"]["COPILOT_GITHUB_TOKEN"]) || strings.Contains(all, realCP) {
				t.Errorf("github.com got the copilot placeholder or the copilot secret")
			}
		}

		// With no copilot secret, a request with the copilot placeholder
		// still has the owner copilot: it never gets the github secret.
		// The guest variables stay until the next start, so the request
		// has the placeholder itself.
		d.MustRun(t, "secret", "rm", "copilot")
		before := len(f.RequestsTo("api.github.com"))
		d.wantStatus(t, sb, fetch{URL: "https://api.github.com/copilot_internal/user?path=no-secret",
			Headers: []string{"Authorization: Bearer " + ph["copilot"]["COPILOT_GITHUB_TOKEN"]}}, http.StatusOK)
		reqs := f.RequestsTo("api.github.com")
		if len(reqs) != before+1 {
			t.Fatalf("api.github.com got %d new requests, want 1", len(reqs)-before)
		}
		if got := reqs[len(reqs)-1].Header.Get("Authorization"); got != "Bearer "+ph["copilot"]["COPILOT_GITHUB_TOKEN"] {
			t.Errorf("a request with the copilot placeholder and no copilot secret: Authorization at the server has %s, want the placeholder as the guest sent it", names.describe(got))
		}
		// A new copilot secret has an effect at once.
		d.setSecret(t, "copilot", realCP)
		req := call(t, sb, "api.github.com", fetch{URL: "https://api.github.com/copilot_internal/user?path=secret-again", Headers: []string{"Authorization: Bearer $COPILOT_GITHUB_TOKEN"}})
		wantHeader(t, "copilot placeholder after a new copilot secret", req, "Authorization", bearerCP)
	})

	t.Run("kiro", func(t *testing.T) {
		sb := sbs["kiro"].Name
		// Kiro CLI sends the API key as a bearer token, with the header
		// "TokenType: API_KEY", which the proxy does not change.
		for _, tc := range []struct {
			what string
			fe   fetch
		}{
			{"forward", fetch{URL: "https://" + kiroAPIHost + "/getProfile?origin=CLI", Headers: []string{"Authorization: Bearer $KIRO_API_KEY", "TokenType: API_KEY"}}},
			{"transparent", fetch{URL: "https://" + kiroAPIHost + "/", Direct: true, PostData: "origin=CLI",
				Headers: []string{"Authorization: Bearer $KIRO_API_KEY", "TokenType: API_KEY", "Content-Type: application/x-amz-json-1.0"}}},
		} {
			req := call(t, sb, kiroAPIHost, tc.fe)
			wantHeader(t, "kiro "+tc.what, req, "Authorization", "Bearer "+realKiro)
			if got := req.Header.Get("Tokentype"); got != "API_KEY" {
				t.Errorf("kiro %s: TokenType at the server is %q, want API_KEY", tc.what, got)
			}
		}
		d.waitRecord(t, sb, recordMatch{Host: kiroAPIHost, Decision: "allow", PathType: "intercepted", Method: "POST", Path: "/", Status: 200})
		// The github service of the kiro sandbox is the only owner of
		// api.github.com.
		req := call(t, sb, "api.github.com", fetch{URL: "https://api.github.com/user?agent=kiro", Headers: []string{"Authorization: Bearer $GH_TOKEN"}})
		wantHeader(t, "github placeholder in a kiro sandbox", req, "Authorization", "Bearer "+realGH)
		wantMisuse(t, sb, "kiro", fetch{URL: "https://api.github.com/kiro-misuse", Headers: []string{"Authorization: Bearer $KIRO_API_KEY"}})
	})

	t.Run("opencode", func(t *testing.T) {
		sb := sbs["opencode"].Name
		req := call(t, sb, "api.anthropic.com", fetch{URL: "https://api.anthropic.com/v1/messages?agent=opencode",
			Headers: []string{"x-api-key: $ANTHROPIC_API_KEY", "anthropic-version: 2023-06-01"}})
		wantHeader(t, "anthropic placeholder in an opencode sandbox", req, "X-Api-Key", realAnt)
		req = call(t, sb, "api.openai.com", fetch{URL: "https://api.openai.com/v1/models?agent=opencode", Direct: true,
			Headers: []string{"Authorization: Bearer $OPENAI_API_KEY"}})
		wantHeader(t, "openai placeholder in an opencode sandbox", req, "Authorization", "Bearer "+realOAI)
		// No service binds the model catalogue.
		req = call(t, sb, catalogueHost, fetch{URL: "https://" + catalogueHost + "/api.json"})
		wantHeader(t, "the model catalogue", req, "Authorization", "")
		wantMisuse(t, sb, "anthropic", fetch{URL: "https://" + zenHost + "/zen/v1/messages", Headers: []string{"x-api-key: $ANTHROPIC_API_KEY"}})
		if n := len(f.RequestsTo(zenHost)); n != 0 {
			t.Errorf("%s got %d requests; the gateway must block the misuse", zenHost, n)
		}
	})

	t.Run("docker-agent", func(t *testing.T) {
		sb := sbs["docker-agent"].Name
		req := call(t, sb, "api.openai.com", fetch{URL: "https://api.openai.com/v1/chat/completions", Direct: true,
			PostData: "agent=docker-agent", Headers: []string{"Authorization: Bearer $OPENAI_API_KEY"}})
		wantHeader(t, "openai placeholder in a docker-agent sandbox", req, "Authorization", "Bearer "+realOAI)
		req = call(t, sb, "api.anthropic.com", fetch{URL: "https://api.anthropic.com/v1/messages?agent=docker-agent", Direct: true,
			Headers: []string{"x-api-key: $ANTHROPIC_API_KEY", "anthropic-version: 2023-06-01"}})
		wantHeader(t, "anthropic placeholder in a docker-agent sandbox", req, "X-Api-Key", realAnt)
		d.waitRecord(t, sb, recordMatch{Host: "api.openai.com", Decision: "allow", PathType: "intercepted", Method: "POST", Path: "/v1/chat/completions", Status: 200})
		// The anthropic placeholder does not go to the OpenAI API.
		before := len(f.RequestsTo("api.openai.com"))
		wantMisuse(t, sb, "anthropic", fetch{URL: "https://api.openai.com/v1/messages", Headers: []string{"x-api-key: $ANTHROPIC_API_KEY"}})
		if n := len(f.RequestsTo("api.openai.com")) - before; n != 0 {
			t.Errorf("api.openai.com got %d requests with the anthropic placeholder; the gateway must block the misuse", n)
		}

		// Docker Agent has no MCP adapter: the agent file of its
		// official template reads the two MCP variables of the guest.
		// The guest agent writes no MCP file for it.
		vars := d.guestVars(t, sb, agents.GuestEnvMCPURL, agents.GuestEnvMCPToken)
		if u := vars[agents.GuestEnvMCPURL]; !strings.HasPrefix(u, "http://mcp.sandpit.internal:") {
			t.Errorf("%s in a docker-agent sandbox is %q, want the URL of the MCP gateway", agents.GuestEnvMCPURL, u)
		}
		if vars[agents.GuestEnvMCPToken] == "" {
			t.Errorf("a docker-agent sandbox has no %s", agents.GuestEnvMCPToken)
		}
		if r := d.Sh(t, sb, `grep -rl mcp-gateway "$HOME" 2>/dev/null; exit 0`); strings.TrimSpace(r) != "" {
			t.Errorf("the guest agent wrote an MCP entry for docker-agent: %s", r)
		}
	})

	t.Run("droid", func(t *testing.T) {
		sb := sbs["droid"].Name
		req := call(t, sb, factoryAPIHost, fetch{URL: "https://" + factoryAPIHost + "/api/cli/whoami", Direct: true,
			Headers: []string{"Authorization: Bearer $FACTORY_API_KEY"}})
		wantHeader(t, "factory placeholder in a droid sandbox", req, "Authorization", "Bearer "+realFactory)
		wantMisuse(t, sb, "factory", fetch{URL: "https://api.github.com/droid-misuse", Headers: []string{"Authorization: Bearer $FACTORY_API_KEY"}})
	})

	t.Run("goose and pi", func(t *testing.T) {
		for _, name := range []string{"goose", "pi"} {
			sb := sbs[name].Name
			req := call(t, sb, "api.anthropic.com", fetch{URL: "https://api.anthropic.com/v1/messages?agent=" + name,
				Headers: []string{"x-api-key: $ANTHROPIC_API_KEY", "anthropic-version: 2023-06-01"}})
			wantHeader(t, "anthropic placeholder in a "+name+" sandbox", req, "X-Api-Key", realAnt)
			req = call(t, sb, "api.openai.com", fetch{URL: "https://api.openai.com/v1/models?agent=" + name, Direct: true,
				Headers: []string{"Authorization: Bearer $OPENAI_API_KEY"}})
			wantHeader(t, "openai placeholder in a "+name+" sandbox", req, "Authorization", "Bearer "+realOAI)
		}
	})

	// Cursor CLI exchanges its API key for session tokens. The guest gets
	// sealed copies of them, and the server gets the real ones.
	t.Run("cursor", func(t *testing.T) {
		sb := sbs["cursor"].Name
		realAccess, realRefresh := fakeSecret("e2e-cursor-access-"), fakeSecret("e2e-cursor-refresh-")
		names.reals[realAccess], names.reals[realRefresh] = "the access token of Cursor", "the refresh token of Cursor"
		var keys []string
		var mu sync.Mutex
		f.Handle(cursorAPIHost, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			keys = append(keys, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": realAccess, "refreshToken": realRefresh, "apiKey": realCursor})
		}))
		g := d.wantStatus(t, sb, fetch{URL: "https://" + cursorAPIHost + "/auth/exchange_user_api_key", Direct: true,
			PostData: "{}", Headers: []string{"Authorization: Bearer $CURSOR_API_KEY", "Content-Type: application/json"}}, http.StatusOK)
		// The echo handler answers the next requests.
		f.Handle(cursorAPIHost, nil)
		mu.Lock()
		if len(keys) != 1 || keys[0] != "POST /auth/exchange_user_api_key Bearer "+realCursor {
			t.Errorf("the server got %d requests, want one exchange with the cursor secret", len(keys))
		}
		mu.Unlock()
		var tok struct{ AccessToken, RefreshToken, APIKey string }
		if err := json.Unmarshal([]byte(g.Body), &tok); err != nil {
			t.Fatalf("the answer of the exchange is not JSON: %v", err)
		}
		if tok.AccessToken == "" || tok.RefreshToken == "" || tok.APIKey != "" {
			t.Errorf("the guest got the fields access token %t, refresh token %t, API key %t; want only the two tokens", tok.AccessToken != "", tok.RefreshToken != "", tok.APIKey != "")
		}
		for _, v := range names.values() {
			if strings.Contains(g.Body, v) {
				t.Errorf("the guest got %s in the answer of the exchange", names.describe(v))
			}
		}
		names.placeholders = append(names.placeholders, tok.AccessToken, tok.RefreshToken)
		req := call(t, sb, cursorAPIHost, fetch{URL: "https://" + cursorAPIHost + "/aiserver.v1.DashboardService/GetMe", Direct: true,
			Headers: []string{"Authorization: Bearer " + tok.AccessToken}})
		wantHeader(t, "session token in a cursor sandbox", req, "Authorization", "Bearer "+realAccess)
		// The API key is only for the exchange, and a session token is only
		// for the host of the service.
		wantMisuse(t, sb, "cursor", fetch{URL: "https://api.github.com/cursor-misuse", Headers: []string{"Authorization: Bearer $CURSOR_API_KEY"}})
	})

	// The guest agent writes the entry of the MCP gateway into the
	// configuration file of the agent, and into no other file.
	t.Run("MCP entry", func(t *testing.T) {
		for _, w := range testAgents {
			if w.mcpFile == "" {
				continue
			}
			got := strings.TrimSpace(d.Sh(t, sbs[w.agent].Name, `cd "$HOME" && grep -rl mcp-gateway . 2>/dev/null; exit 0`))
			if got != "./"+w.mcpFile {
				t.Errorf("%s: the files with the MCP entry are %q, want ./%s", w.agent, got, w.mcpFile)
			}
		}
	})

	t.Run("no secret in logs", func(t *testing.T) {
		check := func(what, s string) {
			t.Helper()
			for _, v := range names.values() {
				if strings.Contains(s, v) {
					t.Errorf("%s has %s", what, names.describe(v))
				}
			}
		}
		check("the daemon log", readFile(t, d.LogPath))
		check("the audit log", readFile(t, d.Paths.AuditLog()))
		check("policy log --format json", d.MustRun(t, "--format", "json", "policy", "log", "--limit", "5000").Stdout)
		check("policy log", d.MustRun(t, "policy", "log", "--limit", "5000").Stdout)
		for _, sb := range sbs {
			check("sandpit inspect "+sb.Name, d.MustRun(t, "--format", "json", "inspect", sb.Name).Stdout)
		}
		check("secret ls", d.MustRun(t, "--format", "json", "secret", "ls").Stdout)
		_, raw := events.events()
		check("the events", strings.Join(raw, "\n"))
		roots := []string{d.Paths.StateDir, d.Paths.DataDir, d.Paths.RuntimeDir, d.Paths.ConfigDir}
		if hits := filesWith(roots, notDaemonFiles, names.values()...); len(hits) > 0 {
			t.Errorf("these files of the daemon have a real secret value: %v", hits)
		}
	})
}

// strs returns the strings of p, or nil.
func strs(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

// offlineNames are hosts of the agents that FakeNet does not serve: API
// hosts and the npm registry. The offlineProxy serves them with the handlers
// of FakeNet, so that FakeNet keeps the records of their requests. Each name
// must resolve on the host, because the gateway resolves and checks each
// name.
var offlineNames = []string{
	"generativelanguage.googleapis.com",
	"runtime.us-east-1.kiro.dev", "management.us-east-1.kiro.dev",
	"runtime.eu-central-1.kiro.dev", "management.eu-central-1.kiro.dev",
	"api.githubcopilot.com",
	"openrouter.ai", "api.groq.com", "api.mistral.ai",
	npmHost,
}

// npmHost is the npm registry. OpenCode installs a package at its start, and
// it sends no prompt to the model before the install ends.
const npmHost = "registry.npmjs.org"

// offlineProxy is the upstream proxy of the gateway in the smoke tests. It
// sends the traffic for the names of FakeNet to the proxy of FakeNet. It
// serves the names of offlineNames on port 443 itself, with a TLS server
// of its own CA and the echo handler of FakeNet. It refuses all other
// traffic, also the blobs of a registry: the daemon of such a test needs
// WithoutTemplate. A real agent then makes no call to the real network, and its
// calls to its API hosts get fake answers.
type offlineProxy struct {
	// URL is the URL of the proxy, for network.upstream_proxy.
	URL string
	// CAFile is a PEM file with the CA certificates of FakeNet and of the
	// TLS server of the proxy, for network.upstream_ca_file.
	CAFile string

	fake     *url.URL
	tlsAddr  string
	outbound *http.Transport

	mu      sync.Mutex
	refused []string
}

// newOfflineProxy starts an offlineProxy in front of f. The cleanup stops
// it.
func newOfflineProxy(t testing.TB, f *FakeNet) *offlineProxy {
	t.Helper()
	fake, err := url.Parse(f.ProxyURL)
	if err != nil {
		t.Fatal(err)
	}
	p := &offlineProxy{fake: fake}
	f.others = offlineNames
	// npm tries again for more than a minute when the connection fails, but
	// not after status 404.
	f.Handle(npmHost, http.NotFoundHandler())
	p.outbound = &http.Transport{Proxy: http.ProxyURL(fake)}
	t.Cleanup(p.outbound.CloseIdleConnections)

	ca, key := newTestCA(t)
	leaf := newLeaf(t, ca, key, offlineNames)
	p.tlsAddr = f.serve(t, &http.Server{
		Handler:   f.handler,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{leaf}, NextProtos: []string{"h2", "http/1.1"}},
	}, true)
	pemData, err := os.ReadFile(f.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	pemData = append(append(pemData, '\n'), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})...)
	p.CAFile = filepath.Join(t.TempDir(), "offline-ca.pem")
	if err := os.WriteFile(p.CAFile, pemData, 0o644); err != nil {
		t.Fatal(err)
	}
	p.URL = "http://" + f.serve(t, &http.Server{Handler: p}, false)
	return p
}

// Settings returns the daemon settings that send the traffic of the
// gateway through the proxy.
func (p *offlineProxy) Settings() map[string]any {
	return map[string]any{"network": map[string]any{
		"upstream_proxy":   p.URL,
		"upstream_ca_file": p.CAFile,
	}}
}

// Refused returns the targets that the proxy refused, for example
// "telemetry.example:443", sorted and with no duplicates.
func (p *offlineProxy) Refused() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := slices.Clone(p.refused)
	sort.Strings(out)
	return slices.Compact(out)
}

func (p *offlineProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	if r.Method != http.MethodConnect && r.URL.IsAbs() {
		target = r.URL.Host
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		host, port = target, "80"
	}
	host = strings.ToLower(host)
	own := slices.Contains(offlineNames, host) && port == "443" && r.Method == http.MethodConnect
	if !own && !slices.Contains(fakeNames, host) {
		p.mu.Lock()
		p.refused = append(p.refused, target)
		p.mu.Unlock()
		http.Error(w, "e2e: the smoke test allows no traffic to the real network", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodConnect {
		out := r.Clone(r.Context())
		out.RequestURI = ""
		resp, err := p.outbound.RoundTrip(out)
		if err != nil {
			http.Error(w, "e2e: "+err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}
	// For a name of FakeNet, send the CONNECT request to FakeNet, which
	// answers it. The answer and the tunnel go back to the gateway
	// unchanged. For a name of offlineNames, the proxy answers and
	// connects the tunnel to its own TLS server.
	addr := p.fake.Host
	if own {
		addr = p.tlsAddr
	}
	up, err := net.DialTimeout("tcp", addr, 20*time.Second)
	if err != nil {
		http.Error(w, "e2e: "+err.Error(), http.StatusBadGateway)
		return
	}
	hello := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	if !own {
		if _, err := io.WriteString(up, hello); err != nil {
			up.Close()
			http.Error(w, "e2e: "+err.Error(), http.StatusBadGateway)
			return
		}
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		http.Error(w, "e2e: no hijack", http.StatusInternalServerError)
		return
	}
	c, brw, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	if own {
		if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
			c.Close()
			up.Close()
			return
		}
	}
	go splice(c, brw.Reader, up)
}

// versionArg matches the ARG line of the pinned agent version in the
// Dockerfile of an official agent template, for example
// "ARG COPILOT_VERSION=1.0.117".
var versionArg = regexp.MustCompile(`(?m)^ARG [A-Z][A-Z0-9_]*_VERSION=(\S+)$`)

// pinnedVersion returns the agent version that the Dockerfile of the
// template pins.
func pinnedVersion(t testing.TB, tmpl officialtemplates.Template) string {
	t.Helper()
	fl, err := tmpl.Files()
	if err != nil {
		t.Fatal(err)
	}
	m := versionArg.FindAllSubmatch(fl[tmpl.Dockerfile()], -1)
	if len(m) != 1 {
		t.Fatalf("the Dockerfile of the %s template has %d ARG lines with a version, want 1", tmpl.Name, len(m))
	}
	return string(m[0][1])
}

// smokeSecretPrefix is the start of the fake secret of each service in the
// smoke test, in the format of a real value of the service.
var smokeSecretPrefix = map[string]string{
	"anthropic":  "sk-ant-api03-e2e-",
	"copilot":    "github_pat_e2e_",
	"cursor":     "crsr_e2e",
	"factory":    "fk-e2e",
	"github":     "ghp_e2e",
	"google":     "AIzaE2E",
	"groq":       "gsk_e2e",
	"kiro":       "ksk_e2e",
	"mistral":    "e2e-mistral-",
	"openai":     "sk-proj-e2e-",
	"openrouter": "sk-or-v1-e2e",
	"xai":        "xai-e2e",
}

// smokeCalls has a non-interactive call of each agent with a prompt, with
// the flags of the adapter that turn off the approval prompts. The agent
// sends the prompt to its API host, which FakeNet or the offlineProxy
// serves. The answer is not a valid answer of the API, so the agent fails
// after the request. OPENCODE_DISABLE_MODELS_FETCH makes OpenCode use the
// model catalogue in its binary, because FakeNet cannot serve a valid
// catalogue. Docker Agent runs the agent file of its template. Goose has no
// default model, so GOOSE_MODEL names one.
var smokeCalls = map[string][]string{
	"claude":       {"claude", "--dangerously-skip-permissions", "-p", "Say hi"},
	"codex":        {"codex", "exec", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "Say hi"},
	"copilot":      {"copilot", "--yolo", "--no-auto-update", "--disable-client-telemetry", "-p", "Say hi"},
	"gemini":       {"gemini", "--yolo", "-p", "Say hi"},
	"kiro":         {"kiro-cli", "chat", "--trust-all-tools", "--no-interactive", "Say hi"},
	"opencode":     {"env", "OPENCODE_DISABLE_MODELS_FETCH=1", "opencode", "run", "Say hi"},
	"docker-agent": {"docker-agent", "run", "--exec", "--yolo", agents.DockerAgentFile, "Say hi"},
	"antigravity":  {"agy", "--dangerously-skip-permissions", "-p", "Say hi"},
	"cursor":       {"cursor-agent", "--force", "--trust", "--approve-mcps", "-p", "Say hi"},
	"droid":        {"droid", "exec", "--skip-permissions-unsafe", "Say hi"},
	"goose":        {"env", "GOOSE_MODEL=e2e-model", "goose", "run", "-t", "Say hi"},
	"grok":         {"grok", "--always-approve", "-p", "Say hi"},
	// Pi selects Amazon Bedrock first, and a signed request does not have
	// the fake secret in a header.
	"pi": {"env", "-u", "AWS_ACCESS_KEY_ID", "-u", "AWS_SECRET_ACCESS_KEY", "pi", "--approve", "-p", "Say hi"},
}

// smokeVersionArgs are the arguments of the agent command that show its
// version, when they are not "--version".
var smokeVersionArgs = map[string][]string{
	"docker-agent": {"version"},
}

// smokeHit is a request that the call of an agent must make: to host,
// with the fake secret of service in header. For the Authorization
// header, the value is "Bearer " and the secret.
type smokeHit struct{ host, header, service string }

// smokeHits are the requests of the call of each agent. The call must make
// one of them, at least.
var smokeHits = map[string][]smokeHit{
	"claude":  {{"api.anthropic.com", "X-Api-Key", "anthropic"}},
	"codex":   {{"api.openai.com", "Authorization", "openai"}},
	"copilot": {{"api.github.com", "Authorization", "copilot"}},
	"gemini":  {{"generativelanguage.googleapis.com", "X-Goog-Api-Key", "google"}},
	"kiro": {
		{"management.us-east-1.kiro.dev", "Authorization", "kiro"},
		{"runtime.us-east-1.kiro.dev", "Authorization", "kiro"},
		{kiroAPIHost, "Authorization", "kiro"},
	},
	// OpenCode selects a provider of the services that have a secret.
	"opencode": {
		{"api.anthropic.com", "X-Api-Key", "anthropic"},
		{"api.openai.com", "Authorization", "openai"},
		{"generativelanguage.googleapis.com", "X-Goog-Api-Key", "google"},
		{"openrouter.ai", "Authorization", "openrouter"},
		{"api.groq.com", "Authorization", "groq"},
		{"api.mistral.ai", "Authorization", "mistral"},
		{"api.x.ai", "Authorization", "xai"},
	},
	// The default agent of Docker Agent uses the first of these
	// providers that has a key.
	"docker-agent": {
		{"api.openai.com", "Authorization", "openai"},
		{"api.anthropic.com", "X-Api-Key", "anthropic"},
		{"generativelanguage.googleapis.com", "X-Goog-Api-Key", "google"},
	},
	"antigravity": {{"generativelanguage.googleapis.com", "X-Goog-Api-Key", "google"}},
	"cursor":      {{cursorAPIHost, "Authorization", "cursor"}},
	"droid":       {{factoryAPIHost, "Authorization", "factory"}},
	// The goose script of the template selects the first provider that has a
	// key.
	"goose": {{"api.anthropic.com", "X-Api-Key", "anthropic"}},
	"grok":  {{"api.x.ai", "Authorization", "xai"}},
	// Pi selects a provider of the services that have a secret.
	"pi": {
		{"api.anthropic.com", "X-Api-Key", "anthropic"},
		{"api.openai.com", "Authorization", "openai"},
		{"generativelanguage.googleapis.com", "X-Goog-Api-Key", "google"},
		{"openrouter.ai", "Authorization", "openrouter"},
		{"api.groq.com", "Authorization", "groq"},
		{"api.mistral.ai", "Authorization", "mistral"},
		{"api.x.ai", "Authorization", "xai"},
	},
}

// smokeDockerAgentMCP checks that Docker Agent starts the entry of the MCP
// gateway in the agent file of its template. Docker Agent does not connect
// to a private address unless the entry allows it, and the gateway has a
// private address. When the entry cannot start, Docker Agent continues
// without it. Only the debug log of Docker Agent tells that the entry
// started. The check shows no line that has the MCP token of the guest.
func smokeDockerAgentMCP(t *testing.T, d *Daemon, name string, sec *smokeSecrets) {
	t.Helper()
	script := `h="$(mktemp -d)" && HOME="$h" timeout ` + callTimeout +
		` docker-agent debug toolsets --debug --log-file "$h/log" "$1" >/dev/null 2>&1; ` +
		`grep -F 'Started MCP toolset successfully' "$h/log" | grep -qF 'server=mcp.sandpit.internal:'; s=$?; ` +
		`if [ "$s" -ne 0 ]; then grep -iF mcp "$h/log" | grep -vF "${` + agents.GuestEnvMCPToken + `:-no token}" | tail -n 20; fi; ` +
		`rm -rf "$h"; exit $s`
	r := d.RunWith(t, RunOptions{Timeout: smokeTimeout}, "exec", name, "--", "sh", "-c", script, "sh", agents.DockerAgentFile)
	if r.Code != 0 {
		t.Errorf("docker-agent did not start the MCP gateway entry of %s:\n%s", agents.DockerAgentFile, sec.redact(r.String()))
	}
}

// smokeTimeout is the longest time for one command of a real agent in the
// smoke test. callTimeout is the time that an agent call can take in the
// guest: an agent can try a failed request again for a long time.
const (
	smokeTimeout = 3 * time.Minute
	callTimeout  = "90"
)

// smokeSecrets are the fake secrets of the smoke test.
type smokeSecrets struct {
	// value is the fake secret of each service, except aws.
	value map[string]string
	// all are all fake values, also the parts of the aws key.
	all []string
}

// redact replaces each fake secret in s with "[fake secret N]", and cuts
// s to 4 KiB, for a test log.
func (sec *smokeSecrets) redact(s string) string {
	for i, v := range sec.all {
		s = strings.ReplaceAll(s, v, fmt.Sprintf("[fake secret %d]", i+1))
	}
	if len(s) > 4<<10 {
		s = s[:4<<10] + "\n[...]"
	}
	return s
}

// TestAgentSmoke runs the real template of each agent that
// SANDPIT_E2E_AGENT_TEMPLATES names, for example the official templates
// that CI builds with templates/docker-bake.hcl. The sandboxes get fake
// secrets for all services of the agents. The gateway sends all traffic to
// an offlineProxy, so the agents make no call to the real network.
//
// For each agent, the test checks that the template is the template of
// the agent, that the agent command starts and shows the version that the
// Dockerfile in templates/ pins, that the guest has placeholders and not
// the secrets, that the guest has the environment of the adapter and the
// CA variables, and that a call of the agent with a prompt reaches its API
// host through the gateway, with the fake secret in place of the
// placeholder. For Docker Agent, it also checks that the agent file of the
// template connects to the MCP gateway. The call checks the CA trust of the agent, its use of the
// proxy and that it accepts the placeholder. At the end, the test checks
// that no log or record has a fake secret.
func TestAgentSmoke(t *testing.T) {
	m, err := parseTemplateRefs(os.Getenv("SANDPIT_E2E_AGENT_TEMPLATES"))
	if err != nil {
		t.Fatalf("SANDPIT_E2E_AGENT_TEMPLATES: %v", err)
	}
	if len(m) == 0 {
		t.Skip("the smoke test needs the real templates of the agents: set SANDPIT_E2E_AGENT_TEMPLATES=AGENT=REF,...")
	}
	requireSuite(t)
	var known []string
	services := map[string]bool{}
	for _, tmpl := range officialtemplates.All() {
		known = append(known, tmpl.Agent)
		ag, ok := agents.Lookup(tmpl.Agent)
		if !ok {
			t.Fatalf("the official template %s is for the agent %s, which has no adapter", tmpl.Name, tmpl.Agent)
		}
		for _, s := range ag.Services {
			services[s] = true
		}
		if _, ok := smokeCalls[tmpl.Agent]; !ok {
			t.Errorf("the smoke test has no call for the agent %s: add it to smokeCalls and smokeHits", tmpl.Agent)
		}
	}
	for a := range m {
		if !slices.Contains(known, a) {
			t.Errorf("SANDPIT_E2E_AGENT_TEMPLATES names %q, which is not an agent with an official template (%s)", a, strings.Join(known, ", "))
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	f := NewFakeNet(t)
	off := newOfflineProxy(t, f)
	d := NewDaemon(t, WithoutTemplate(), WithSettings(off.Settings()))
	allowPrivateAnswers(t, d)

	// A fake secret for each service of the agents.
	sec := &smokeSecrets{value: map[string]string{}}
	for _, s := range slices.Sorted(maps.Keys(services)) {
		svc, ok := credentials.LookupService(s)
		if !ok || !svc.Available() {
			t.Fatalf("the agents use the credential service %s, which is not available", s)
		}
		if s == "aws" {
			key := newFakeAWSKey()
			d.setSecret(t, s, key.json())
			sec.all = append(sec.all, key.parts()...)
			continue
		}
		prefix, ok := smokeSecretPrefix[s]
		if !ok {
			t.Fatalf("the smoke test has no fake secret for the service %s: add it to smokeSecretPrefix", s)
		}
		v := fakeSecret(prefix)
		d.setSecret(t, s, v)
		sec.value[s] = v
		sec.all = append(sec.all, v)
	}

	for _, tmpl := range officialtemplates.All() {
		t.Run(tmpl.Agent, func(t *testing.T) {
			ref := AgentTemplate(t, tmpl.Agent)
			smokeAgent(t, d, f, off, tmpl, ref, sec)
		})
	}

	t.Run("no secret in logs", func(t *testing.T) {
		check := func(what, s string) {
			t.Helper()
			for i, v := range sec.all {
				if strings.Contains(s, v) {
					t.Errorf("%s has fake secret %d", what, i+1)
				}
			}
		}
		check("the daemon log", readFile(t, d.LogPath))
		check("the audit log", readFile(t, d.Paths.AuditLog()))
		check("policy log --format json", d.MustRun(t, "--format", "json", "policy", "log", "--limit", "5000").Stdout)
		roots := []string{d.Paths.StateDir, d.Paths.DataDir, d.Paths.RuntimeDir, d.Paths.ConfigDir}
		if hits := filesWith(roots, notDaemonFiles, sec.all...); len(hits) > 0 {
			t.Errorf("these files of the daemon have a fake secret: %v", hits)
		}
	})
}

// allowPrivateAnswers adds an IP rule for each private address that the
// host gives for an API host of the agents. The gateway resolves a name
// before it sends the name to the upstream proxy, and refuses a private
// answer that no IP rule allows. A host with a local proxy gives such an
// answer: some GitHub runners give 127.0.0.2 for api.github.com. The rules
// are safe: the test proxy refuses each target that it does not fake.
func allowPrivateAnswers(t *testing.T, d *Daemon) {
	t.Helper()
	hosts := map[string]bool{}
	for _, hits := range smokeHits {
		for _, h := range hits {
			hosts[h.host] = true
		}
	}
	seen := map[netip.Addr]bool{}
	for _, h := range slices.Sorted(maps.Keys(hosts)) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		cancel()
		if err != nil {
			t.Logf("the host cannot resolve %s: %v", h, err)
			continue
		}
		for _, a := range addrs {
			a = a.Unmap()
			if !policy.IsPrivate(a) || seen[a] {
				continue
			}
			seen[a] = true
			t.Logf("the host gives the private address %s for %s", a, h)
			d.addRule(t, "allow", "network", netip.AddrPortFrom(a, 443).String())
		}
	}
}

// smokeAgent runs the smoke test of one agent with the template ref.
func smokeAgent(t *testing.T, d *Daemon, f *FakeNet, off *offlineProxy, tmpl officialtemplates.Template, ref string, sec *smokeSecrets) {
	ag, ok := agents.Lookup(tmpl.Agent)
	if !ok || !ag.Available() || len(ag.Command) == 0 {
		t.Fatalf("the agent %s of the template %s is not an available adapter", tmpl.Agent, tmpl.Name)
	}
	version := pinnedVersion(t, tmpl)
	tpl := d.PullTemplateRef(t, ref)
	if tpl.Agent == nil || *tpl.Agent != tmpl.Agent {
		t.Fatalf("the template %s has the agent name label %q, want %s", ref, str(tpl.Agent), tmpl.Agent)
	}

	// The agent session of the sandbox runs the start command of the
	// adapter with --version, so that it stops at once. Docker Agent
	// stops at once too: "run" has no flag --version. A running agent
	// session sends requests to the API hosts of the agent by itself, with
	// the same secrets. The check of the prompt call must see only the
	// requests of the call.
	name := UniqueName(tmpl.Agent)
	sb := d.Create(t, tmpl.Agent, NewWorkspace(t), "--name", name, "--template", ref, "--", "--version")
	if sb.Warnings != nil && len(*sb.Warnings) > 0 {
		t.Errorf("create: want no warnings, got:\n%s", strings.Join(*sb.Warnings, "\n"))
	}
	Poll(t, smokeTimeout, "the end of the agent session", func() error {
		if s := d.Inspect(t, name).AgentSession; s == nil || s.Running || s.ExitCode == nil {
			return fmt.Errorf("the agent session did not stop")
		}
		return nil
	})

	// The agent command starts and shows the pinned version. Each command
	// of the agent runs with a new home folder, as the version check of
	// the Dockerfile does.
	inHome := []string{"exec", name, "--", "sh", "-c", `h="$(mktemp -d)" && HOME="$h" "$@"; s=$?; rm -rf "$h"; exit $s`, "sh"}
	versionArgs, ok := smokeVersionArgs[tmpl.Agent]
	if !ok {
		versionArgs = []string{"--version"}
	}
	r := d.RunWith(t, RunOptions{Timeout: smokeTimeout}, slices.Concat(inHome, []string{ag.Command[0]}, versionArgs)...)
	if r.Code != 0 || !strings.Contains(r.Stdout, version) {
		t.Errorf("%s %s: want exit code 0 and the version %s in the output: %s", ag.Command[0], strings.Join(versionArgs, " "), version, sec.redact(r.String()))
	}

	// The guest has a placeholder for each variable of each service, but not
	// for the variables that the adapter leaves out. It has the environment
	// of the adapter, and the CA variables of the guest agent.
	env := d.Sh(t, name, "env")
	lines := strings.Split(env, "\n")
	for i, v := range sec.all {
		if strings.Contains(env, v) {
			t.Errorf("the guest environment has fake secret %d", i+1)
		}
	}
	var placeholders []string
	for _, s := range ag.Services {
		svc, _ := credentials.LookupService(s)
		for _, v := range svc.EnvVars {
			i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, v+"=") })
			if slices.Contains(ag.OmitEnv, v) {
				if i >= 0 {
					t.Errorf("the guest has the variable %s, which the adapter leaves out", v)
				}
				continue
			}
			if i < 0 || len(lines[i]) <= len(v)+1 {
				t.Errorf("the guest has no placeholder in %s (service %s)", v, s)
				continue
			}
			placeholders = append(placeholders, lines[i][len(v)+1:])
		}
	}
	for k, v := range ag.Env {
		if !slices.Contains(lines, k+"="+v) {
			t.Errorf("the guest environment does not have %s=%s", k, v)
		}
	}
	for _, k := range []string{"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE"} {
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, k+"=/") }) {
			t.Errorf("the guest environment has no %s", k)
		}
	}

	if tmpl.Agent == "docker-agent" {
		smokeDockerAgentMCP(t, d, name, sec)
	}

	// A call with a prompt reaches the API host of the agent with the fake
	// secret. The exit code of the call is not important: the agent
	// cannot read the fake answer.
	before := len(f.Requests())
	refusedBefore := off.Refused()
	r = d.RunWith(t, RunOptions{Timeout: smokeTimeout}, slices.Concat(inHome, []string{"timeout", callTimeout}, smokeCalls[tmpl.Agent])...)
	for i, v := range sec.all {
		if strings.Contains(r.Stdout+r.Stderr, v) {
			t.Errorf("the output of the call has fake secret %d", i+1)
		}
	}
	// The template turns off the refresh of the model list, which Codex
	// sends to a host that gets no API key.
	if out := r.Stdout + r.Stderr; tmpl.Agent == "codex" && (strings.Contains(out, "failed to refresh available models") || strings.Contains(out, policy.RuleCredentialHost)) {
		t.Errorf("codex with an API key asked for its model list:\n%s", sec.redact(r.String()))
	}
	reqs := f.Requests()[before:]
	var reached []string
	hit := false
	for _, q := range reqs {
		reached = append(reached, q.Host+" "+q.Method+" "+sec.redact(q.Path))
		all := headerValues(q.Header) + q.Path + q.Body
		for _, p := range placeholders {
			if strings.Contains(all, p) {
				t.Errorf("%s got a placeholder in a request (%s %s)", q.Host, q.Method, sec.redact(q.Path))
			}
		}
		for _, h := range smokeHits[tmpl.Agent] {
			want := sec.value[h.service]
			if h.header == "Authorization" {
				want = "Bearer " + want
			}
			if q.Host == h.host && q.Header.Get(h.header) == want {
				hit = true
			}
		}
	}
	var refused []string
	for _, x := range off.Refused() {
		if !slices.Contains(refusedBefore, x) {
			refused = append(refused, x)
		}
	}
	if !hit {
		t.Errorf("the call %v did not reach the API host of the agent with the fake secret of its service; want one of %v\n"+
			"requests at the fake servers:\n  %s\nrefused targets: %v\n%s",
			smokeCalls[tmpl.Agent], smokeHits[tmpl.Agent], strings.Join(reached, "\n  "), refused, sec.redact(r.String()))
	} else if len(refused) > 0 {
		t.Logf("the test refused these targets of the real network: %v", refused)
	}

	check := d.MustRun(t, "--format", "json", "inspect", name).Stdout
	for i, v := range sec.all {
		if strings.Contains(check, v) {
			t.Errorf("sandpit inspect has fake secret %d", i+1)
		}
	}

	// Stop the sandbox, so that no process of this agent sends requests
	// while the test checks the next agent. The stop keeps the files of
	// the sandbox for the check of the daemon files.
	d.MustRun(t, "stop", name)
}
