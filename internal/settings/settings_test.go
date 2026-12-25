package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/hosttest"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// list returns the settings of a file with the text.
func list(t *testing.T, text string) []api.Setting {
	t.Helper()
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := config.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	out, err := List(s, []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func find(t *testing.T, all []api.Setting, name string) *api.Setting {
	t.Helper()
	i := slices.IndexFunc(all, func(x api.Setting) bool { return x.Key == name })
	if i < 0 {
		t.Fatalf("no setting %s", name)
	}
	return &all[i]
}

func noteOf(x *api.Setting) string {
	if x.Note == nil {
		return ""
	}
	return *x.Note
}

func TestList(t *testing.T) {
	all := list(t, `resources: {memory: 8GiB}
agents: {claude: "reg.example.com/x:1", "my.agent": "y:2"}
remote: {ssh: true}
`)
	for _, k := range config.Keys() {
		x := find(t, all, k.Name)
		if x.Description == "" || x.Applies == "" || x.Type == "" {
			t.Errorf("%+v has no text", x)
		}
		if x.HostOnly != k.HostOnly {
			t.Errorf("%s: host_only %v", x.Key, x.HostOnly)
		}
	}
	mem := find(t, all, "resources.memory")
	if mem.Text != "8GiB" || mem.Source != api.SettingSourceFile || mem.DefaultSummary == "" || mem.Applies != "to new sandboxes" {
		t.Errorf("%+v", mem)
	}
	// The value in the file is the same as the default: the source is the file.
	if x := find(t, all, "remote.ssh"); x.Source != api.SettingSourceFile || x.Value != true {
		t.Errorf("%+v", x)
	}
	if x := find(t, all, "docker"); x.Source != api.SettingSourceDefault || x.Value != true || x.Default != true {
		t.Errorf("%+v", x)
	}
	if x := find(t, all, "agents.my.agent"); x.Parent == nil || *x.Parent != "agents" || x.Text != "y:2" || x.Source != api.SettingSourceFile {
		t.Errorf("%+v", x)
	}

	// The file has an error now: the settings in use are from the file too.
	s := config.Defaults()
	s.Backend = "gvisor"
	broken, err := List(s, []byte("backend: [\n"))
	if err != nil {
		t.Fatal(err)
	}
	if x := find(t, broken, "backend"); x.Text != "gvisor" || x.Source != api.SettingSourceFile {
		t.Errorf("%+v", x)
	}
}

func TestSelectAndFind(t *testing.T) {
	all := list(t, "agents: {claude: x, codex: y}\n")
	keys := func(names ...string) string {
		t.Helper()
		got, err := Select(all, names)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, x := range got {
			out = append(out, x.Key)
		}
		return strings.Join(out, " ")
	}
	// The entries come in place of their map.
	if got := keys(); !strings.Contains(got, "agents.claude agents.codex") || slices.Contains(strings.Fields(got), "agents") {
		t.Errorf("all: %s", got)
	}
	for _, tc := range [][2]string{
		{"agents", "agents.claude agents.codex"},
		{"docker", "docker"},
		{"approvals", "approvals.enabled approvals.timeout"},
		{"agents.gemini", "agents.gemini"},
		{"credentials.rate_limits", "credentials.rate_limits"},
	} {
		if got := keys(tc[0]); got != tc[1] {
			t.Errorf("%s: %q, want %q", tc[0], got, tc[1])
		}
	}
	var ke *config.KeyError
	if _, err := Select(all, []string{"docker", "nope"}); !errors.As(err, &ke) || ke.Name != "nope" {
		t.Errorf("error %v", err)
	}
	if x, err := Find(all, "agents.gemini"); err != nil || x.Value != nil || x.Source != api.SettingSourceDefault {
		t.Errorf("%+v, %v", x, err)
	}
	if _, err := Find(all, "approvals"); !errors.As(err, &ke) || !ke.Group {
		t.Errorf("error %v", err)
	}
	// The daemon is older than this program: it does not have the key.
	if _, err := Find(all[:1], "docker"); !errors.As(err, &ke) || ke.Name != "docker" {
		t.Errorf("error %v", err)
	}
}

// The settings of a key of an entry have the value of the entry, also from the
// JSON of the API.
func TestFindEntryKeys(t *testing.T) {
	all := list(t, `agents: {claude: {version: 2.0.1}, codex: "reg.example.com/x:1"}
agent_models: {claude: {provider: ollama, name: qwen3, context_window: 1000000}}
agent_ask: {claude: true}
usage: {prices: {my.model-1: {input: 1.5}}}
`)
	b, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	var remote []api.Setting
	if err := json.Unmarshal(b, &remote); err != nil {
		t.Fatal(err)
	}
	for _, all := range [][]api.Setting{all, remote} {
		for name, want := range map[string]string{
			"agents.claude.version":              "2.0.1",
			"agents.codex.template":              "reg.example.com/x:1",
			"agent_models.claude.provider":       "ollama",
			"agent_models.claude.context_window": "1000000",
			"usage.prices.my.model-1.input":      "1.5",
		} {
			x, err := Find(all, name)
			if err != nil || x.Text != want || x.Summary != want || x.Value == nil || x.Key != name || x.Source != api.SettingSourceFile {
				t.Errorf("%s: %+v, %v", name, x, err)
			}
			if got, err := Select(all, []string{name}); err != nil || len(got) != 1 || got[0].Text != want {
				t.Errorf("select %s: %+v, %v", name, got, err)
			}
		}
		for _, name := range []string{"agents.codex.version", "agents.claude.template", "agent_models.claude.base_url", "agent_models.codex.name", "agent_ask.claude.template"} {
			if x, err := Find(all, name); err != nil || x.Value != nil || x.Source != api.SettingSourceDefault {
				t.Errorf("%s: %+v, %v", name, x, err)
			}
		}
	}
}

// absPath makes the slash path p absolute on this system: C:/bin for /bin on
// Windows.
func absPath(p string) string { return filepath.ToSlash(hosttest.Path(p)) }

// TestHide checks that no part of an answer has a secret of the file.
func TestHide(t *testing.T) {
	all := list(t, `network: {upstream_proxy: "http://me:hunter2pass@proxy.example.com:3128"}
event_sinks: [{name: one, type: http, endpoint: "https://x.example.com/in?token=abcdef123456"}]
decision_hooks: [{url: "https://bot:hunter2pass@hook.example.com/abcdef123456"}]
hooks: {start: ["`+absPath("/bin/x")+` --token=abcdef123456"]}
agents: {claude: "reg.example.com/x:1"}
`)
	for i := range all {
		if err := Hide(&all[i]); err != nil {
			t.Fatal(err)
		}
	}
	b, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	for _, no := range []string{"hunter2pass", "abcdef123456"} {
		if strings.Contains(string(b), no) {
			t.Errorf("the answer has %s", no)
		}
	}
	for _, want := range []string{"proxy.example.com:3128", "x.example.com", "hook.example.com", "reg.example.com/x:1"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the answer does not have %s", want)
		}
	}
	if x := find(t, all, "event_sinks"); !strings.Contains(x.Text, "name: one") || x.Summary != "1 entry: one" {
		t.Errorf("%+v", x)
	}
}

// TestHideURL checks a password with characters that are legal in the user
// part of a URL and that end a URL in a text.
func TestHideURL(t *testing.T) {
	for _, pw := range []string{"Pr0xyPw'Tail99", "Pr0xyPw!$&'()*+,;=Tail99", "Pr0xyPw@Tail99", "Pr0xyPw%2FTail99", "'Tail99", "Tail99'"} {
		all := list(t, `network: {upstream_proxy: "http://bob:`+pw+`@proxy.example.com:3128"}
decision_hooks: [{url: "https://bob:`+pw+`@hook.example.com/x"}, {exec: "`+absPath("/bin/hook")+`"}]
event_sinks: [{name: one, type: http, endpoint: "https://x.example.com/in'?token=`+pw+`"}]
`)
		for i := range all {
			if err := Hide(&all[i]); err != nil {
				t.Fatal(err)
			}
		}
		b, err := json.Marshal(all)
		if err != nil {
			t.Fatal(err)
		}
		for _, no := range []string{"bob", "Pr0xyPw", "Tail99", "in'"} {
			if strings.Contains(string(b), no) {
				t.Errorf("%s: the answer has %s", pw, no)
			}
		}
		if x := find(t, all, "network.upstream_proxy"); x.Text != "http://[hidden]@proxy.example.com:3128" || x.Value != x.Text || x.Summary != x.Text {
			t.Errorf("%s: %+v", pw, x)
		}
		if x := find(t, all, "decision_hooks"); !strings.Contains(x.Text, "https://[hidden]@hook.example.com/[hidden]") || !strings.Contains(x.Text, "/bin/hook") {
			t.Errorf("%s: %+v", pw, x)
		}
	}
}

// TestHideArgs checks the arguments of programs.
func TestHideArgs(t *testing.T) {
	all := list(t, `drivers: {plugins: [{name: one, path: "`+absPath("/opt/one")+`", sha256: `+strings.Repeat("a", 64)+`, args: ["--api-token", "PLUGINSECRET1", "--token=PLUGINSECRET2", "PLUGINSECRET3"]}, {name: two, path: "`+absPath("/opt/two")+`", sha256: `+strings.Repeat("b", 64)+`}]}
oauth: {open_command: ["`+absPath("/bin/open")+`", "--token", "OPENSECRET", "--new"]}
`)
	for i := range all {
		if err := Hide(&all[i]); err != nil {
			t.Fatal(err)
		}
	}
	b, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	for _, no := range []string{"PLUGINSECRET", "OPENSECRET"} {
		if strings.Contains(string(b), no) {
			t.Errorf("the answer has %s", no)
		}
	}
	if x := find(t, all, "drivers.plugins"); !strings.Contains(x.Text, "/opt/one") || strings.Count(x.Text, "[hidden]") != 4 || x.Summary != "2 entries: one, two" {
		t.Errorf("%+v", x)
	}
	if x := find(t, all, "oauth.open_command"); x.Text != absPath("/bin/open")+"\n--token\n[hidden]\n--new" || x.Summary != absPath("/bin/open")+", --token, [hidden], --new" {
		t.Errorf("%+v", x)
	}
}

func TestEffectiveEnv(t *testing.T) {
	env := map[string]string{"HTTP_PROXY": "http://plain.example.com", "HTTPS_PROXY": "http://me:pw@tls.example.com"}
	e := Effective{Getenv: func(k string) string { return env[k] }}
	all := list(t, "")
	e.Apply(all)
	x := find(t, all, "network.upstream_proxy")
	if x.Text != "http://me:pw@tls.example.com" || x.Source != api.SettingSourceEnvironment || !strings.Contains(noteOf(x), "HTTPS_PROXY") {
		t.Errorf("%+v, note %s", x, noteOf(x))
	}
	if err := Hide(x); err != nil || strings.Contains(x.Text+x.Summary+noteOf(x), "pw@") {
		t.Errorf("%+v, %v", x, err)
	}
	// Go reads a proxy variable with no scheme too.
	env["HTTPS_PROXY"] = "me:pw@tls.example.com:3128"
	all = list(t, "")
	e.Apply(all)
	if x := find(t, all, "network.upstream_proxy"); Hide(x) != nil || x.Text != "[hidden]@tls.example.com:3128" {
		t.Errorf("%+v", x)
	}
	// The settings win over the environment.
	all = list(t, "network: {upstream_proxy: \"http://mine.example.com\"}\n")
	e.Apply(all)
	if x := find(t, all, "network.upstream_proxy"); x.Text != "http://mine.example.com" || x.Source != api.SettingSourceFile || !strings.Contains(noteOf(x), "does not use HTTPS_PROXY") {
		t.Errorf("%+v, note %s", x, noteOf(x))
	}
	clear(env)
	all = list(t, "")
	e.Apply(all)
	if x := find(t, all, "network.upstream_proxy"); x.Source != api.SettingSourceDefault || x.Note != nil {
		t.Errorf("%+v", x)
	}
}

func TestEffectiveSystemProxy(t *testing.T) {
	env := map[string]string{}
	proxy, script := "http://system.example.com:3128", false
	e := Effective{Getenv: func(k string) string { return env[k] }, SystemProxy: func() (string, bool) { return proxy, script }}
	get := func(text string) *api.Setting {
		all := list(t, text)
		e.Apply(all)
		return find(t, all, "network.upstream_proxy")
	}
	if x := get(""); x.Text != proxy || x.Source != api.SettingSourceSystem || !strings.Contains(noteOf(x), "operating system") {
		t.Errorf("%+v, note %s", x, noteOf(x))
	}
	if x := get("network: {upstream_proxy: \"http://mine.example.com\"}\n"); x.Source != api.SettingSourceFile || x.Note != nil {
		t.Errorf("%+v, note %s", x, noteOf(x))
	}
	proxy, script = "", true
	if x := get(""); x.Text != "" || x.Source != api.SettingSourceDefault || !strings.Contains(noteOf(x), "proxy script") {
		t.Errorf("%+v, note %s", x, noteOf(x))
	}
	env["HTTPS_PROXY"] = "http://env.example.com"
	if x := get(""); x.Source != api.SettingSourceEnvironment || strings.Contains(noteOf(x), "script") {
		t.Errorf("%+v, note %s", x, noteOf(x))
	}
}

// The arguments of a command of the helper exec can be private.
func TestHideCommands(t *testing.T) {
	all := list(t, "credential_helpers:\n  commands:\n    gh: ["+absPath("/usr/bin/gh")+", auth, my-private-word]\n    one: ["+absPath("/usr/bin/one")+"]\n")
	n := 0
	for i := range all {
		x := &all[i]
		if !strings.HasPrefix(x.Key, "credential_helpers.commands") {
			continue
		}
		n++
		if err := Hide(x); err != nil {
			t.Fatal(err)
		}
		if s := fmt.Sprintf("%v %s %s", x.Value, x.Text, x.Summary); strings.Contains(s, "private-word") || strings.Contains(s, "auth") {
			t.Errorf("%s: %s", x.Key, s)
		}
	}
	if x := find(t, all, "credential_helpers.commands"); n < 1 || !strings.Contains(x.Text, absPath("/usr/bin/gh")) {
		t.Errorf("%d keys, %q", n, x.Text)
	}
}

func TestEffectiveOrg(t *testing.T) {
	const text = "backend: libkrun\napprovals: {enabled: true}\nmirror: {host_credentials: false}\n"
	b := &orgpolicy.Bundle{Doc: orgpolicy.Document{
		Network: orgpolicy.Network{Approvals: orgpolicy.SwitchOff, DecisionHooks: []config.DecisionHook{{URL: "https://hook.example.com"}}},
		Sandboxes: orgpolicy.Sandboxes{Backends: []string{"gvisor"}, Docker: orgpolicy.SwitchOff,
			SSHAgent: orgpolicy.SwitchOff, Plugins: orgpolicy.SwitchOff},
		Secrets:    orgpolicy.Secrets{Helpers: []string{"vault"}},
		Mirror:     orgpolicy.Mirror{HostCredentials: orgpolicy.SwitchOff},
		EventSinks: []config.EventSink{{Name: "siem"}, {Name: "two"}},
	}}
	all := list(t, text)
	Effective{Bundle: b, Status: orgpolicy.Status{State: orgpolicy.StateActive}}.Apply(all)
	for _, tc := range []struct {
		key, text, note string
		source          api.SettingSource
	}{
		// The daemon refuses the backend: it does not use another one.
		{"backend", "libkrun", "does not permit this backend", api.SettingSourceFile},
		{"approvals.enabled", "false", "turns it off", api.SettingSourceOrganisation},
		{"docker", "false", "turns it off", api.SettingSourceOrganisation},
		// The value of the file is the same.
		{"mirror.host_credentials", "false", "turns it off", api.SettingSourceFile},
		{"oauth.browser_shim", "true", "", api.SettingSourceDefault},
		{"drivers.plugins", "", "does not permit driver plug-ins", api.SettingSourceDefault},
		{"ssh_agent.socket", "", "does not permit the SSH agent", api.SettingSourceDefault},
		{"credential_helpers.dirs", "", "only these credential helpers: vault.", api.SettingSourceDefault},
		{"event_sinks", "", "adds 2 event sinks", api.SettingSourceDefault},
		{"decision_hooks", "", "adds 1 decision hook.", api.SettingSourceDefault},
		{"resources.cpus", find(t, all, "resources.cpus").Text, "", api.SettingSourceDefault},
	} {
		x := find(t, all, tc.key)
		if x.Text != tc.text || x.Source != tc.source || !strings.Contains(noteOf(x), tc.note) || (tc.note == "") != (x.Note == nil) {
			t.Errorf("%s: %q from %s, note %q; want %q from %s, note %q", tc.key, x.Text, x.Source, noteOf(x), tc.text, tc.source, tc.note)
		}
	}

	// A bundle that is not valid: the daemon fails closed.
	all = list(t, text)
	Effective{Status: orgpolicy.Status{State: orgpolicy.StateInvalid, Error: "bad signature"}}.Apply(all)
	if x := find(t, all, "backend"); !strings.Contains(noteOf(x), "refuses new sandboxes") || x.Text != "libkrun" {
		t.Errorf("%+v, note %s", x, noteOf(x))
	}
	if x := find(t, all, "approvals.enabled"); x.Text != "false" || x.Source != api.SettingSourceOrganisation {
		t.Errorf("%+v", x)
	}
}

func TestApplies(t *testing.T) {
	all := list(t, "")
	got := Applies([]api.Setting{*find(t, all, "docker"), *find(t, all, "backend"), *find(t, all, "approvals.enabled")})
	if !slices.Equal(got, []string{"to new sandboxes", "at once"}) {
		t.Errorf("%v", got)
	}
}
