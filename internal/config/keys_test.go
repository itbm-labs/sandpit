package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// absPath makes the slash path p absolute on this system: C:/w for /w on
// Windows.
func absPath(p string) string {
	if runtime.GOOS == "windows" {
		return "C:" + p
	}
	return p
}

// writeSettings writes a settings file and returns its path.
func writeSettings(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if text != "" {
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func readText(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustKey(t *testing.T, name string) Key {
	t.Helper()
	k, err := FindKey(name)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// docsKeys returns the names in the first column of the table of keys in
// docs/configuration.md, with the text of the row.
func docsKeys(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile("../../docs/configuration.md")
	if err != nil {
		t.Fatal(err)
	}
	_, text, ok := strings.Cut(string(b), "\n### Keys\n")
	if !ok {
		t.Fatal("docs/configuration.md has no section Keys")
	}
	text, _, _ = strings.Cut(text, "\n### ")
	out := map[string]string{}
	name := regexp.MustCompile("`([^`]+)`")
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		first, _, _ := strings.Cut(line[1:], "|")
		for _, m := range name.FindAllStringSubmatch(first, -1) {
			out[m[1]] = line
		}
	}
	return out
}

// An entry of agent_models has keys that SetKey can set one at a time.
func TestSetEntryKeys(t *testing.T) {
	p := writeSettings(t, "")
	set := func(name, value string) error { return SetKey(p, mustKey(t, name), []string{value}) }
	for _, kv := range [][2]string{
		{"agent_models.claude.provider", "ollama"}, {"agent_models.claude.name", "qwen3"}, {"agent_models.claude.context_window", "65536"},
		{"agent_models.codex", `{"provider": "vllm", "base_url": "http://localhost:8000"}`},
		{"agent_ask.claude", "true"},
	} {
		if err := set(kv[0], kv[1]); err != nil {
			t.Fatalf("%s: %v", kv[0], err)
		}
	}
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.AgentModels["claude"], (AgentModel{Provider: "ollama", Name: "qwen3", ContextWindow: 65536}); got != want {
		t.Errorf("claude: %+v, want %+v", got, want)
	}
	if got := s.AgentModels["codex"]; got.Provider != "vllm" || got.BaseURL != "http://localhost:8000" || !s.AgentAsk["claude"] {
		t.Errorf("codex: %+v, agent_ask %v", got, s.AgentAsk)
	}
	k := mustKey(t, "agent_models.claude")
	v, err := k.Value(s)
	if err != nil || k.Short(v) != "provider: ollama, name: qwen3, context_window: 65536" {
		t.Errorf("short value %q, %v", k.Short(v), err)
	}
	if ok, err := UnsetKey(p, "agent_models.claude.name"); err != nil || !ok || strings.Contains(readText(t, p), "qwen3") {
		t.Errorf("unset: %v, %v: %s", ok, err, readText(t, p))
	}
	for _, name := range []string{"agent_models.claude.nam", "agent_models.claude.", "agent_models..provider"} {
		var ke *KeyError
		if _, err := FindKey(name); !errors.As(err, &ke) || len(ke.Near) != 4 {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := set("agent_models.claude.provider", "nope"); err == nil {
		t.Error("a provider that Sandpit does not know: no error")
	}
}

// Each key has a type, a time and a description, and the docs have the same
// keys.
func TestKeys(t *testing.T) {
	docs := docsKeys(t)
	names := map[string]bool{}
	for _, k := range Keys() {
		names[k.Name] = true
		if k.Type == "" || k.Applies == "" || k.Doc == "" || k.Type == TypeMap && k.Elem == "" {
			t.Errorf("%s: add the key to keyInfo: %+v", k.Name, k)
		}
		if _, ok := docs[k.Name]; !ok {
			t.Errorf("the table in docs/configuration.md has no key %s", k.Name)
		}
	}
	for name := range keyInfo {
		if !names[name] {
			t.Errorf("keyInfo has %s, but Settings does not have it", name)
		}
	}
	for name, row := range docs {
		if strings.Contains(name, "[]") {
			continue // A key of an entry.
		}
		if strings.Contains(name, "<agent>") || strings.Contains(name, "<name>") {
			// A key of an entry of a map, for example agent_models.
			mustKey(t, strings.NewReplacer("<agent>", "claude", "<name>", "claude").Replace(name))
			continue
		}
		if !names[name] {
			t.Errorf("docs/configuration.md has %s, but Settings does not have it", name)
			continue
		}
		k := mustKey(t, name)
		if restart := strings.Contains(row, "at the next start of the daemon"); restart != (k.Applies == AppliesRestart) {
			t.Errorf("%s applies %s, but docs/configuration.md says: %s", name, k.Applies, row)
		}
		if start := strings.Contains(row, "at the next start of a sandbox"); start && k.Applies != AppliesStart {
			t.Errorf("%s applies %s, but docs/configuration.md says: %s", name, k.Applies, row)
		}
	}
}

// Resolved gives a value to each key with a pointer, so that ls does not
// show an empty value for a key with a default.
func TestResolvedHasNoNil(t *testing.T) {
	var walk func(v reflect.Value, name string)
	walk = func(v reflect.Value, name string) {
		switch v.Kind() {
		case reflect.Pointer:
			if v.IsNil() {
				t.Errorf("%s is nil after Resolved", name)
			}
		case reflect.Struct:
			for i := range v.NumField() {
				walk(v.Field(i), name+"."+v.Type().Field(i).Name)
			}
		}
	}
	walk(reflect.ValueOf(Defaults().Resolved()), "Settings")
	walk(reflect.ValueOf(Settings{}.Resolved()), "Settings")
}

func TestFindKey(t *testing.T) {
	if k := mustKey(t, "agents.claude"); k.Type != TypeText || k.Applies != AppliesNew {
		t.Errorf("agents.claude = %+v", k)
	}
	if k := mustKey(t, "agents.my.agent"); !slices.Equal(k.path, []string{"agents", "my.agent"}) {
		t.Errorf("agents.my.agent = %+v", k)
	}
	if k := mustKey(t, "agents.my.agent.version"); !slices.Equal(k.path, []string{"agents", "my.agent", "version"}) {
		t.Errorf("agents.my.agent.version = %+v", k)
	}
	if k := mustKey(t, "agents.claude.version"); k.Type != TypeText || !slices.Equal(k.path, []string{"agents", "claude", "version"}) {
		t.Errorf("agents.claude.version = %+v", k)
	}
	// The name of a model can have dots.
	if k := mustKey(t, "usage.prices.some-2.5-pro*"); k.Type != TypeEntry || !slices.Equal(k.path, []string{"usage", "prices", "some-2.5-pro*"}) {
		t.Errorf("usage.prices.some-2.5-pro* = %+v", k)
	}
	if k := mustKey(t, "usage.prices.some-2.5-pro.cache_read"); k.Type != TypeDecimal || !slices.Equal(k.path, []string{"usage", "prices", "some-2.5-pro", "cache_read"}) {
		t.Errorf("usage.prices.some-2.5-pro.cache_read = %+v", k)
	}
	if k := mustKey(t, "credentials.rate_limits.my.secret"); k.Type != TypeRate || k.path[2] != "my.secret" {
		t.Errorf("credentials.rate_limits.my.secret = %+v", k)
	}
	for _, c := range []struct {
		name  string
		group bool
		near  []string
	}{
		{"approvals", true, []string{"approvals.enabled", "approvals.timeout"}},
		{"approval.timeout", false, []string{"approvals.timeout", "mcp.call_timeout", "mcp.helper.idle_timeout", "credential_helpers.timeout"}},
		{"docekr", false, []string{"docker"}},
		{"upstream-proxy", false, []string{"network.upstream_proxy", "network.upstream_proxy_resolves"}},
		{"agents.", false, nil},
		{"agents.claude.verson", false, []string{"agents.claude.template", "agents.claude.version"}},
		{"agents.claude.version.x", false, []string{"agents.claude.template", "agents.claude.version"}},
		{"", false, nil},
		{"zzzzzzzzzzzz", false, nil},
	} {
		_, err := FindKey(c.name)
		var ke *KeyError
		if !errors.As(err, &ke) || ke.Group != c.group {
			t.Errorf("FindKey(%q) = %v", c.name, err)
			continue
		}
		for _, n := range c.near {
			if n == "mcp.call_timeout" || n == "mcp.helper.idle_timeout" {
				continue // Only a like name.
			}
			if !slices.Contains(ke.Near, n) {
				t.Errorf("FindKey(%q) names %v, not %s", c.name, ke.Near, n)
			}
		}
	}
}

func TestKeyValue(t *testing.T) {
	p := writeSettings(t, `resources: {memory: 1536MiB}
network: {upstream_proxy: "http://me:secret@proxy.example.com:3128"}
agents: {b: reg/b:1, a: reg/a:1}
hooks: {start: [`+absPath("/bin/a")+`, `+absPath("/bin/b")+`]}
credentials: {rate_limits: {"*": 5/m}}
event_sinks:
  - {name: one, type: http, endpoint: "https://x.example.com/?token=abc"}
mcp: {call_timeout: 90, helper: {idle_timeout: 0}}
`)
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ key, text, short string }{
		{"resources.memory", "1536MiB", "1536MiB"},
		{"network.upstream_proxy", "http://me:secret@proxy.example.com:3128", "http://me:xxxxx@proxy.example.com:3128"},
		{"agents", "a: reg/a:1\nb: reg/b:1", "a, b"},
		{"agents.a", "reg/a:1", "reg/a:1"},
		{"agents.c", "", ""},
		{"hooks.start", absPath("/bin/a") + "\n" + absPath("/bin/b"), absPath("/bin/a") + ", " + absPath("/bin/b")},
		{"hooks.stop", "", ""},
		{"credentials.rate_limits.*", "5/m", "5/m"},
		{"mcp.call_timeout", "1m30s", "1m30s"},
		{"mcp.helper.idle_timeout", "0s", "0s"},
		{"credential_helpers.cache_ttl", "5m", "5m"},
		{"docker", "true", "true"},
		{"network.upstream_proxy_resolves", "false", "false"},
		{"runsc.path", "", ""},
		{"drivers.plugins", "", ""},
	} {
		k := mustKey(t, c.key)
		v, err := k.Value(s.Resolved())
		if err != nil {
			t.Fatalf("%s: %v", c.key, err)
		}
		if v.Text != c.text || k.Short(v) != c.short {
			t.Errorf("%s = %q, short %q; want %q, %q", c.key, v.Text, k.Short(v), c.text, c.short)
		}
	}
	k := mustKey(t, "event_sinks")
	v, err := k.Value(s)
	if err != nil || k.Short(v) != "1 entry: one" || !strings.Contains(v.Text, "token=abc") {
		t.Errorf("event_sinks: %+v, %q, %v", v, k.Short(v), err)
	}
	if v, _ := mustKey(t, "agents.c").Value(s); v.Any != nil {
		t.Errorf("an entry that the map does not have = %v", v.Any)
	}
	// Each default has a value that SetKey accepts, except an empty list.
	for _, k := range Keys() {
		v, err := k.Value(Defaults().Resolved())
		if err != nil || v.Any == nil {
			t.Errorf("%s: %v, %v", k.Name, v.Any, err)
		}
		if v.Text != "" && k.Type != TypeTexts {
			if err := SetKey(writeSettings(t, ""), k, []string{v.Text}); err != nil {
				t.Errorf("set the default of %s: %v", k.Name, err)
			}
		}
	}
}

func TestSetKey(t *testing.T) {
	p := writeSettings(t, `# My settings.
backend: gvisor # pinned

# Ask me.
approvals:
  enabled: false # not now
hooks: {}
`)
	for _, c := range []struct {
		key    string
		values []string
	}{
		{"approvals.enabled", []string{"on"}},
		{"approvals.timeout", []string{"2m"}},
		{"resources.memory", []string{"4GiB"}},
		{"resources.cpus", []string{"2"}},
		{"hooks.start", []string{absPath("/bin/a b"), absPath("/bin/c")}},
		{"runsc.extra_flags", []string{`["--debug", "--x=yes"]`}},
		{"agents.claude", []string{"true"}},
		{"credentials.rate_limits.kit:my.name", []string{"5/m"}},
		{"event_sinks", []string{`[{"name": "local", "type": "jsonl", "path": "` + absPath("/var/log/x") + `", "types": ["alert"]}]`}},
		{"mcp.helper.idle_timeout", []string{"0"}},
	} {
		if err := SetKey(p, mustKey(t, c.key), c.values); err != nil {
			t.Fatalf("%s: %v", c.key, err)
		}
	}
	want := `# My settings.
backend: gvisor # pinned
# Ask me.
approvals:
  enabled: true # not now
  timeout: 2m
hooks:
  start:
    - ` + absPath("/bin/a b") + `
    - ` + absPath("/bin/c") + `
resources:
  memory: 4GiB
  cpus: 2
runsc:
  extra_flags:
    - --debug
    - --x=yes
agents:
  claude: "true"
credentials:
  rate_limits:
    kit:my.name: 5/m
event_sinks:
  - name: local
    type: jsonl
    path: ` + absPath("/var/log/x") + `
    types:
      - alert
mcp:
  helper:
    idle_timeout: 0
`
	if got := readText(t, p); strings.ReplaceAll(got, "\n\n", "\n") != want {
		t.Errorf("the file is:\n%s\nwant:\n%s", got, want)
	}
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.Hooks.Start, []string{absPath("/bin/a b"), absPath("/bin/c")}) || s.Agents["claude"].Template != "true" || s.MCPHelperIdleTimeout() != 0 {
		t.Errorf("settings: %+v", s)
	}
}

// The keys of the usage have types of their own, and the name of a model can
// have dots.
func TestSetUsageKeys(t *testing.T) {
	p := writeSettings(t, "backend: gvisor\n")
	for _, c := range []struct{ key, value string }{
		{"usage.prices.some-2.5.input", "4"},
		{"usage.prices.some-2.5.cache_read", "0.4"},
		{"usage.prices.other*", `{"input": 1, "output": 2}`},
		{"usage.budget.tokens", "20M"},
		{"usage.budget.cost_usd", "2.5"},
		{"history.keep", "false"},
		{"notifications.events", "[]"},
	} {
		if err := SetKey(p, mustKey(t, c.key), []string{c.value}); err != nil {
			t.Fatalf("%s: %v", c.key, err)
		}
	}
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if m := s.Usage.Prices["some-2.5"]; m.Input != 4 || m.CacheRead == nil || *m.CacheRead != 0.4 || s.Usage.Prices["other*"].Output != 2 {
		t.Errorf("prices: %+v", s.Usage.Prices)
	}
	if s.Usage.Budget.Tokens != 20_000_000 || s.Usage.Budget.CostUSD != 2.5 || s.HistoryKept() || s.Notifications.Wants(NotifyFinished) {
		t.Errorf("settings: %+v %v %+v", s.Usage.Budget, s.HistoryKept(), s.Notifications)
	}
	for key, want := range map[string]string{"usage.budget.tokens": "0", "usage.budget.cost_usd": "0", "usage.budget.action": "alert", "history.keep": "true", "notifications.desktop": "auto"} {
		if v, err := mustKey(t, key).Value(Defaults().Resolved()); err != nil || v.Text != want {
			t.Errorf("the default of %s = %q, %v; want %q", key, v.Text, err, want)
		}
	}
	for key, value := range map[string]string{"usage.budget.tokens": "lots", "usage.budget.cost_usd": "1e3", "usage.prices.x.input": "NaN", "usage.prices.x": "5"} {
		if err := SetKey(p, mustKey(t, key), []string{value}); err == nil {
			t.Errorf("SetKey(%s, %s): no error", key, value)
		}
	}
}

func TestSetKeyRefuses(t *testing.T) {
	const text = "backend: gvisor\nhooks: 5\n"
	p := writeSettings(t, "backend: gvisor\n")
	notMap := writeSettings(t, text)
	for _, c := range []struct {
		key  string
		val  []string
		want string
	}{
		{"docker", []string{"maybe"}, `bad value "maybe" for docker: use true or false`},
		{"resources.cpus", []string{"two"}, "use a number"},
		{"resources.memory", []string{"4 apples"}, "use a size"},
		{"approvals.timeout", []string{"soon"}, "use a time"},
		{"approvals.timeout", []string{"-5s"}, "approvals.timeout must not be negative"},
		{"credentials.rate_limits.x", []string{"5/w"}, "bad rate limit"},
		{"backend", []string{"nope"}, "unknown backend"},
		{"backend", []string{"a", "b"}, "has one value, not 2"},
		{"backend", nil, "has one value, not 0"},
		{"ssh_agent.socket", []string{"~/x.sock"}, "must be an absolute path"},
		{"ssh_agent.socket", []string{"/x\x1b[2J"}, "control character"},
		{"ssh_agent.socket", []string{"/" + strings.Repeat("x", maxValue)}, "more than 65536 bytes"},
		{"event_sinks", []string{"local"}, "use a list in YAML or JSON"},
		{"event_sinks", []string{`[{"name": "x"}]`}, "event_sinks[0]: type must be"},
		{"event_sinks", []string{`[{"name": [], "endpoint": "https://secret"}]`}, "event_sinks has a value of the wrong type"},
		{"event_sinks", []string{`[{`}, "use YAML or JSON"},
		{"agents", []string{"[a]"}, "use a map in YAML or JSON"},
		{"hooks.start", []string{"[1, {a: b}]"}, "not valid"},
	} {
		err := SetKey(p, mustKey(t, c.key), c.val)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("SetKey(%s, %.40q) = %v; want %q", c.key, c.val, err, c.want)
		}
	}
	if got := readText(t, p); got != "backend: gvisor\n" {
		t.Errorf("the file changed:\n%s", got)
	}
	if err := SetKey(notMap, mustKey(t, "hooks.start"), []string{"/x"}); err == nil || err.Error() != "line 2: hooks is not a map of keys" {
		t.Errorf("a group with a value: %v", err)
	}
	if got := readText(t, notMap); got != text {
		t.Errorf("the file changed:\n%s", got)
	}
}

// A wrong value in the file does not stop a change that removes the
// problem.
func TestSetKeyRepairsFile(t *testing.T) {
	p := writeSettings(t, "resources:\n  cpus: lots\n")
	if err := SetKey(p, mustKey(t, "docker"), []string{"false"}); err == nil {
		t.Error("SetKey accepted a file that the daemon cannot read")
	}
	if err := SetKey(p, mustKey(t, "resources.cpus"), []string{"2"}); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, p); got != "resources:\n  cpus: 2\n" {
		t.Errorf("the file is:\n%s", got)
	}
	var fe *FileError
	if err := SetKey(writeSettings(t, "a: [b"), mustKey(t, "docker"), []string{"true"}); !errors.As(err, &fe) {
		t.Errorf("a file that is not YAML: %v", err)
	}
}

func TestUnsetKey(t *testing.T) {
	const text = `# My settings.
backend: gvisor
# The limits.
mcp:
  helper:
    resources:
      # Small.
      cpus: 2
approvals:
  enabled: true
  timeout: 1m
agents:
  claude: reg/a:1
`
	p := writeSettings(t, text)
	for _, c := range []struct {
		name string
		had  bool
	}{
		{"docker", false}, {"mcp.helper.idle_timeout", false}, {"agents.codex", false},
		{"mcp.helper.resources.cpus", true}, {"approvals", true}, {"agents.claude", true}, {"agents.claude", false},
	} {
		had, err := UnsetKey(p, c.name)
		if err != nil || had != c.had {
			t.Errorf("UnsetKey(%s) = %v, %v; want %v", c.name, had, err, c.had)
		}
	}
	got := readText(t, p)
	for _, want := range []string{"# My settings.", "backend: gvisor", "# The limits.", "# Small."} {
		if !strings.Contains(got, want) {
			t.Errorf("the file has no %q:\n%s", want, got)
		}
	}
	for _, no := range []string{"mcp", "cpus", "approvals", "agents", "{}"} {
		if strings.Contains(got, no) {
			t.Errorf("the file has %q:\n%s", no, got)
		}
	}
	if had, err := UnsetKey(p, "backend"); !had || err != nil {
		t.Errorf("unset the last key: %v, %v", had, err)
	}
	if s, err := Load(p); err != nil || s.Backend != "auto" {
		t.Errorf("after the last key: %q, %v\n%s", s.Backend, err, readText(t, p))
	}
	if had, err := UnsetKey(filepath.Join(t.TempDir(), "none.yaml"), "docker"); had || err != nil {
		t.Errorf("no file: %v, %v", had, err)
	}
	if _, err := UnsetKey(p, "nope"); err == nil {
		t.Error("UnsetKey accepted an unknown key")
	}
	// The plug-in is in use, so its removal gives a file that is not valid.
	sum := strings.Repeat("ab", 32)
	p = writeSettings(t, "backend: mine\ndrivers:\n  plugins:\n    - {name: mine, path: /x, sha256: "+sum+"}\n")
	if _, err := UnsetKey(p, "drivers.plugins"); err == nil {
		t.Error("UnsetKey wrote a file that the daemon cannot read")
	}
}

// An entry of agents can be only the text of the template. The keys of the
// entry work with both forms.
func TestAgentKeys(t *testing.T) {
	p := writeSettings(t, "agents:\n  claude: slim # Small.\n")
	value := func(name string) string {
		t.Helper()
		s, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		v, err := mustKey(t, name).Value(s)
		if err != nil {
			t.Fatal(err)
		}
		return v.Text
	}
	if got := value("agents.claude"); got != "slim" {
		t.Errorf("the short form is %q", got)
	}
	if got := value("agents.claude.template"); got != "slim" {
		t.Errorf("the template of the short form is %q", got)
	}
	if err := SetKey(p, mustKey(t, "agents.claude.version"), []string{"latest"}); err != nil {
		t.Fatal(err)
	}
	if got, want := readText(t, p), "agents:\n  claude:\n    template: slim # Small.\n    version: latest\n"; got != want {
		t.Errorf("the file is:\n%s\nwant:\n%s", got, want)
	}
	if got := value("agents.claude"); got != "template: slim\nversion: latest" {
		t.Errorf("the long form is %q", got)
	}
	if err := SetKey(p, mustKey(t, "agents.claude.template"), []string{"reg/a:1"}); err == nil {
		t.Error("SetKey accepted a template reference and a version")
	}
	if had, err := UnsetKey(p, "agents.claude.version"); !had || err != nil {
		t.Errorf("unset the version: %v, %v", had, err)
	}
	if got := value("agents.claude"); got != "slim" {
		t.Errorf("with no version: %q", got)
	}
	p = writeSettings(t, "agents:\n  claude: slim\n  codex: docker\n")
	if had, err := UnsetKey(p, "agents.claude.template"); !had || err != nil {
		t.Errorf("unset the template of the short form: %v, %v", had, err)
	}
	if got, want := readText(t, p), "agents:\n  codex: docker\n"; got != want {
		t.Errorf("the file is:\n%s\nwant:\n%s", got, want)
	}
}

func TestInFile(t *testing.T) {
	data := []byte("approvals:\n  enabled: true\n  timeout:\nagents: {claude: x}\n")
	for name, want := range map[string]bool{"approvals.enabled": true, "approvals.timeout": false, "agents": true, "agents.claude": true, "agents.codex": false, "docker": false} {
		if got := mustKey(t, name).InFile(data); got != want {
			t.Errorf("InFile(%s) = %v", name, got)
		}
	}
	if mustKey(t, "docker").InFile(nil) || mustKey(t, "docker").InFile([]byte("[")) {
		t.Error("a file with no keys has docker")
	}
}

// Two programs change the file at the same time: no change gets lost.
func TestSetKeyAtTheSameTime(t *testing.T) {
	p := writeSettings(t, "backend: auto\n")
	const n, rounds = 4, 50
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			for r := range rounds {
				k, _ := FindKey(fmt.Sprintf("agents.a%d-%d", i, r))
				if err := SetKey(p, k, []string{"reg/x:1"}); err != nil {
					errs[i] = err
					return
				}
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Agents) != n*rounds {
		t.Errorf("the file has %d of %d changes", len(s.Agents), n*rounds)
	}
	if l, _ := filepath.Glob(filepath.Join(filepath.Dir(p), ".*.tmp-*")); len(l) != 0 {
		t.Errorf("temporary files stay: %v", l)
	}
}

func TestReplaceFile(t *testing.T) {
	p := writeSettings(t, "backend: auto\n")
	if err := ReplaceFile(p, []byte("backend: vz\n"), []byte("backend: gvisor\n")); !errors.Is(err, ErrFileChanged) {
		t.Errorf("a file with other content: %v", err)
	}
	if got := readText(t, p); got != "backend: auto\n" {
		t.Errorf("the file is %q", got)
	}
	if runtime.GOOS == "windows" {
		return // A symbolic link needs a right.
	}
	link := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	if err := SetKey(link, mustKey(t, "backend"), []string{"gvisor"}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is not a link now: %v, %v", fi, err)
	}
	if got := readText(t, p); got != "backend: gvisor\n" {
		t.Errorf("the target of the link is %q", got)
	}
}

// TestReplaceFileNoTarget checks a link to a file that does not exist yet,
// for example in a folder of dotfiles.
func TestReplaceFileNoTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a symbolic link needs a right")
	}
	dir := t.TempDir()
	for _, d := range []string{"config", "dotfiles"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(dir, "dotfiles", "sandpit.yaml")
	for name, to := range map[string]string{"absolute": target, "relative": "../dotfiles/sandpit.yaml", "two": "relative2"} {
		link := filepath.Join(dir, "config", name)
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
		if name == "two" {
			if err := os.Symlink("../dotfiles/sandpit.yaml", filepath.Join(dir, "config", to)); err != nil {
				t.Fatal(err)
			}
		}
		if err := SetKey(link, mustKey(t, "backend"), []string{"gvisor"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, err := os.Readlink(link); err != nil || got != to {
			t.Errorf("%s: the link is %q now: %v", name, got, err)
		}
		if got := readText(t, target); got != "backend: gvisor\n" {
			t.Errorf("%s: the target of the link is %q", name, got)
		}
		if err := os.Remove(target); err != nil {
			t.Fatal(err)
		}
	}
	// No folder for the target: the link stays, and the error names both.
	link := filepath.Join(dir, "config", "none")
	if err := os.Symlink("../none/sandpit.yaml", link); err != nil {
		t.Fatal(err)
	}
	err := SetKey(link, mustKey(t, "backend"), []string{"gvisor"})
	if err == nil || !strings.Contains(err.Error(), link) || !strings.Contains(err.Error(), filepath.Join("none", "sandpit.yaml")) {
		t.Errorf("error %v", err)
	}
	if _, err := os.Readlink(link); err != nil {
		t.Error(err)
	}
	loop := filepath.Join(dir, "config", "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceFile(loop, nil, []byte("backend: gvisor\n")); err == nil {
		t.Error("no error for a link to itself")
	}
}

// TestLockSettings checks that a write waits for the lock, and that a folder
// with no lock file does not stop it.
func TestLockSettings(t *testing.T) {
	p := writeSettings(t, "backend: auto\n")
	unlock, err := lockSettings(p)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- SetKey(p, mustKey(t, "backend"), []string{"gvisor"}) }()
	select {
	case err := <-done:
		t.Fatalf("SetKey did not wait for the lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if got := readText(t, p); got != "backend: auto\n" {
		t.Errorf("the file is %q", got)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := readText(t, p); got != "backend: gvisor\n" {
		t.Errorf("the file is %q", got)
	}
	// A folder in the place of the lock file.
	p = writeSettings(t, "backend: auto\n")
	if err := os.Mkdir(filepath.Join(filepath.Dir(p), ".settings.yaml.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SetKey(p, mustKey(t, "backend"), []string{"gvisor"}); err != nil {
		t.Error(err)
	}
}

func TestCheckFile(t *testing.T) {
	if p, err := CheckFile([]byte("backend: gvisor\n")); err != nil || p != nil {
		t.Errorf("a good file: %v, %v", p, err)
	}
	if _, err := CheckFile([]byte("backend: nope\n")); err == nil {
		t.Error("CheckFile accepted an unknown backend")
	}
	p, err := CheckFile([]byte("event_sinks:\n  - name: x\n    type: nope\n"))
	if err != nil || len(p) != 1 || !strings.HasPrefix(p[0], "event_sinks[0]: type must be") {
		t.Errorf("a bad sink: %v, %v", p, err)
	}
}

func FuzzSetKey(f *testing.F) {
	f.Add("backend: auto\n", "agents.claude", "x")
	f.Add("# c\nresources: {cpus: 1}\n", "resources.memory", "4GiB")
	f.Add("", "event_sinks", `[{"name": "a", "type": "jsonl", "path": "/x"}]`)
	f.Add("hooks: &a {start: []}\n", "hooks.start", "[/a, /b]")
	f.Fuzz(func(t *testing.T, text, name, value string) {
		k, err := FindKey(name)
		if err != nil || len(text) > 4096 || len(value) > 4096 {
			return
		}
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := SetKey(p, k, []string{value}); err != nil {
			if got, _ := os.ReadFile(p); string(got) != text {
				t.Fatalf("an error changed the file: %q", got)
			}
			return
		}
		s, err := Load(p)
		if err != nil {
			t.Fatalf("SetKey(%q, %q) on %q wrote a bad file: %v", name, value, text, err)
		}
		if _, err := k.Value(s.Resolved()); err != nil {
			t.Fatalf("Value(%q): %v", name, err)
		}
	})
}
