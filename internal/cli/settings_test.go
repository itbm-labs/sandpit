package cli

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/hosttest"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// localHarness is a harness whose daemon is the local daemon.
func localHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	s, err := clienttest.StartAt(noSocket(t, h))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.Settings.File = h.paths.SettingsFile()
	h.srv = s
	return h
}

// writeSettingsFile writes the settings file of h.
func (h *harness) writeSettingsFile(text string) {
	h.t.Helper()
	if err := os.MkdirAll(h.paths.ConfigDir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(h.paths.SettingsFile(), []byte(text), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) settingsText() string {
	h.t.Helper()
	b, err := os.ReadFile(h.paths.SettingsFile())
	if err != nil {
		h.t.Fatal(err)
	}
	return string(b)
}

// has fails the test when text does not have each of want.
func has(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("no %q in:\n%s", w, text)
		}
	}
}

func TestDaemonReload(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "daemon", "reload")
	has(t, h.out(), "PART", "settings", "organisation policy   ok       state none", "MCP servers")
	if h.errs() != "" {
		t.Errorf("stderr: %s", h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/system/reload")); n != 1 {
		t.Errorf("%d reload requests", n)
	}

	h.srv.Lock()
	h.srv.ReloadResult = &api.ReloadResult{
		Parts: []api.ReloadPart{
			{Name: "settings", Ok: true},
			{Name: "policy", Error: ptr("line 3: bad\x1b[31m rule")},
			{Name: "event_sinks", Error: ptr("sink x is disabled. type must be jsonl"), Detail: ptr("2 sinks")},
		},
		RestartKeys: []string{"decision_hooks", "remote.ssh"},
		Warnings:    []string{"no proxy"},
	}
	h.srv.Unlock()
	h.mustRun(1, "daemon", "reload")
	has(t, h.errs(),
		`Warning: policy: line 3: bad\x1b[31m rule. The old state stays in use.`,
		"Warning: event sinks: sink x is disabled. type must be jsonl\n",
		"Warning: The changes of decision_hooks and remote.ssh apply only after a restart of the daemon. Run: sandpit daemon restart.",
		"Warning: no proxy",
		"Error: the reload has an error: policy, event sinks")
	h.mustRun(1, "--format", "json", "daemon", "reload")
	var res api.ReloadResult
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil || len(res.Parts) != 3 {
		t.Errorf("json: %v\n%s", err, h.out())
	}
}

// A daemon without the call: the error tells what to do.
func TestDaemonReloadOldDaemon(t *testing.T) {
	h := newHarness(t)
	shutdownServer(t, noSocket(t, h), 404)
	h.mustRun(125, "daemon", "reload")
	has(t, h.errs(), "older than this CLI", "sandpit daemon restart")
}

func TestSettingsSet(t *testing.T) {
	h := localHarness(t)
	h.writeSettingsFile("# Mine.\nbackend: gvisor # pinned\n")
	h.mustRun(0, "settings", "set", "approvals.enabled", "on")
	if got, want := h.out(), "approvals.enabled: true\n"; got != want {
		t.Errorf("stdout %q, want %q", got, want)
	}
	has(t, h.errs(), "The change applies at once.")
	progA, progB := "/bin/a", "/bin/b"
	if runtime.GOOS == "windows" {
		progA, progB = "C:"+progA, "C:"+progB
	}
	h.mustRun(0, "settings", "set", "hooks.start", progA, progB)
	has(t, h.out(), "hooks.start: "+progA+", "+progB)
	h.mustRun(0, "settings", "set", "agents.claude", "reg.example.com/x:1")
	has(t, h.errs(), "The change applies to new sandboxes.")
	if got, want := h.settingsText(), `# Mine.
backend: gvisor # pinned
approvals:
  enabled: true
hooks:
  start:
    - `+progA+`
    - `+progB+`
agents:
  claude: reg.example.com/x:1
`; got != want {
		t.Errorf("the file is:\n%s\nwant:\n%s", got, want)
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/system/reload")); n != 3 {
		t.Errorf("%d reload requests, want 3", n)
	}

	// A key that needs a restart: the daemon names it.
	h.srv.Lock()
	h.srv.ReloadResult = &api.ReloadResult{Ok: true, Parts: []api.ReloadPart{{Name: "settings", Ok: true}}, RestartKeys: []string{"remote.ssh"}}
	h.srv.Unlock()
	h.mustRun(0, "settings", "set", "remote.ssh", "false")
	has(t, h.errs(), "The change of remote.ssh applies only after a restart of the daemon.")
	if strings.Contains(h.errs(), "The change applies") {
		t.Errorf("two times to apply: %s", h.errs())
	}

	h.mustRun(0, "--format", "json", "settings", "unset", "hooks")
	var out struct {
		Settings []api.Setting
		Reload   *api.ReloadResult
	}
	if err := json.Unmarshal([]byte(h.out()), &out); err != nil || len(out.Settings) != 4 || out.Settings[1].Source != "default" || out.Reload == nil {
		t.Errorf("json: %v\n%s", err, h.out())
	}
	h.mustRun(0, "settings", "unset", "agents.claude", "docker")
	has(t, h.out(), "agents.claude: no entry", "docker: true (default)")
	has(t, h.errs(), "The settings file does not set docker.")
	before := len(h.srv.RequestsTo("POST", "/v1/system/reload"))
	h.mustRun(0, "settings", "unset", "docker")
	if n := len(h.srv.RequestsTo("POST", "/v1/system/reload")); n != before {
		t.Error("unset of a key that the file does not have made the daemon reload")
	}
}

func TestSettingsSetErrors(t *testing.T) {
	h := localHarness(t)
	h.writeSettingsFile("backend: gvisor\n")
	for _, c := range []struct {
		args []string
		code int
		want []string
	}{
		{[]string{"approvals.enabled=true"}, 125, []string{"sandpit settings set approvals.enabled true"}},
		{[]string{"approvals.enabled"}, 125, []string{"give a KEY and a VALUE"}},
		{[]string{"approvals", "on"}, 125, []string{"approvals is a group of keys", "Use approvals.enabled or approvals.timeout."}},
		{[]string{"approval.enabled", "on"}, 125, []string{`the settings have no key "approval.enabled"`, "approvals.enabled"}},
		{[]string{"nothing-like-it", "on"}, 125, []string{"List the keys: sandpit settings ls"}},
		{[]string{"docker", "2"}, 125, []string{"use true or false"}},
		{[]string{"backend", "nope"}, 125, []string{"unknown backend"}},
		{[]string{"event_sinks", `[{"name": "x", "type": "file"}]`}, 125, []string{"event_sinks[0]: type must be jsonl"}},
	} {
		h.mustRun(c.code, append([]string{"settings", "set"}, c.args...)...)
		has(t, h.errs(), c.want...)
	}
	if got := h.settingsText(); got != "backend: gvisor\n" {
		t.Errorf("an error changed the file:\n%s", got)
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/system/reload")); n != 0 {
		t.Errorf("%d reload requests after errors", n)
	}
	h.mustRun(125, "settings", "unset")
	h.mustRun(125, "settings", "unset", "backend", "nope")
	if got := h.settingsText(); got != "backend: gvisor\n" {
		t.Errorf("unset changed the file before it checked each name:\n%s", got)
	}

	// The daemon refuses the file, for example a daemon of another version.
	h.srv.Lock()
	h.srv.ReloadResult = &api.ReloadResult{Parts: []api.ReloadPart{{Name: "settings", Error: ptr("unknown backend")}}}
	h.srv.Unlock()
	h.mustRun(125, "settings", "set", "docker", "false")
	has(t, h.errs(), "Warning: settings: unknown backend. The old state stays in use.", "the daemon did not accept the settings file")
}

// A value with which no sandbox starts, or that the daemon does not use, is
// an error. An entry with an unknown name is a warning.
func TestSettingsSetProblems(t *testing.T) {
	h := localHarness(t)
	h.srv.Lock()
	h.srv.Secrets["global/internal-api"] = api.Secret{Name: "internal-api", Kind: api.SecretKindCustom, Scope: "global"}
	h.srv.Unlock()
	h.srv.AddAgentFile("version: 1\nname: mine\nimage: alpine:3.22\ncommand: [mine]\n")
	h.writeSettingsFile("backend: gvisor\n")
	h.mustRun(125, "settings", "set", "resources.memory", "8")
	has(t, h.errs(), "resources.memory must be 0, or from 256MiB", "write for example 8GiB")
	h.mustRun(125, "settings", "set", "approvals.timeout", "100h")
	has(t, h.errs(), "approvals.timeout must be from 1s to 24h, not 100h")
	if got := h.settingsText(); got != "backend: gvisor\n" {
		t.Errorf("an error changed the file:\n%s", got)
	}
	for _, c := range []struct{ key, val, want string }{
		{"agents.claud", "foo:1", `Warning: No agent has the name "claud", so agents.claud has no effect. Did you mean agents.claude?`},
		{"agents.zzzzzz", "foo:1", "The agents are antigravity, claude, codex,"},
		{"agents.claude", "foo:1", ""},
		{"agents.mine", "foo:1", ""},
		{"agent_ask.claud", "true", "Did you mean agent_ask.claude?"},
		{"agent_ask.*", "true", ""},
		{"agent_models.claud.provider", "ollama", `Warning: No agent has the name "claud", so agent_models.claud.provider has no effect. Did you mean agent_models.claude?`},
		{"agent_models.mine.provider", "ollama", ""},
		{"credentials.rate_limits.antropic", "60/m", "has no effect now. Did you mean credentials.rate_limits.anthropic?"},
		{"credentials.rate_limits.zzzzzz", "60/m", `No service and no custom secret has the name "zzzzzz"`},
		{"credentials.rate_limits.internal-api", "60/m", ""},
		{"credentials.rate_limits.anthropic", "60/m", ""},
		{"credentials.rate_limits.*", "60/m", ""},
		{"credentials.rate_limits.mcp:x", "60/m", ""},
		{"credentials.rate_limits.kit:x", "60/m", ""},
	} {
		h.mustRun(0, "settings", "set", c.key, c.val)
		if has(t, h.errs(), c.want); c.want == "" && strings.Contains(h.errs(), "Warning") {
			t.Errorf("%s: %s", c.key, h.errs())
		}
	}
}

// TestSettingsSetStdin checks a value that must not be on the command line.
func TestSettingsSetStdin(t *testing.T) {
	const proxy = "http://bob:hunter2@proxy.example.com:3128"
	h := localHarness(t)
	h.stdin = strings.NewReader(proxy + "\r\n")
	h.mustRun(0, "settings", "set", "network.upstream_proxy", "--value-stdin")
	has(t, h.settingsText(), "upstream_proxy: "+proxy+"\n")
	progA, progB := filepath.ToSlash(hosttest.Path("/bin/a")), filepath.ToSlash(hosttest.Path("/bin/b"))
	h.stdin = strings.NewReader("[" + progA + ", " + progB + "]\n")
	h.mustRun(0, "settings", "set", "hooks.start", "--value-stdin")
	has(t, h.out(), "hooks.start: "+progA+", "+progB)
	h.mustRun(125, "settings", "set", "docker", "true", "--value-stdin")
	has(t, h.errs(), "with --value-stdin, give only the KEY")
	h.mustRun(125, "settings", "set", "--value-stdin", "dokcer")
	has(t, h.errs(), `the settings have no key "dokcer"`)
	h.stdin = strings.NewReader(strings.Repeat("x", 300<<10))
	h.mustRun(125, "settings", "set", "backend", "--value-stdin")
	has(t, h.errs(), "the value is longer than")

	h = localHarness(t)
	h.term.isTerm, h.term.password = true, proxy
	h.mustRun(0, "settings", "set", "network.upstream_proxy", "--value-stdin")
	has(t, h.settingsText(), "upstream_proxy: "+proxy+"\n")
	has(t, h.errs(), "Value for network.upstream_proxy (no echo): ")
	if strings.Contains(h.out()+h.errs(), "hunter2") {
		t.Errorf("the output has the password:\n%s%s", h.out(), h.errs())
	}
	h.term.password = ""
	h.mustRun(125, "settings", "set", "docker", "--value-stdin")
	has(t, h.errs(), "no value: the settings file did not change")
}

// The commands work when the daemon does not run, and they make the folder.
func TestSettingsNoDaemon(t *testing.T) {
	h := newHarness(t)
	noSocket(t, h)
	h.mustRun(0, "settings", "path")
	if got := strings.TrimSpace(h.out()); got != h.paths.SettingsFile() {
		t.Errorf("path %q", got)
	}
	h.mustRun(0, "settings", "get", "approvals.timeout")
	if h.out() != "30s\n" {
		t.Errorf("get: %q", h.out())
	}
	h.mustRun(0, "settings", "set", "approvals.timeout", "2m")
	has(t, h.errs(), "The daemon does not run.")
	if got := h.settingsText(); got != "approvals:\n  timeout: 2m\n" {
		t.Errorf("the file is %q", got)
	}
	h.mustRun(125, "settings", "get", "agents.claude")
	has(t, h.errs(), "the settings file does not set agents.claude")
	h.mustRun(125, "settings", "get", "approvals")
	has(t, h.errs(), "sandpit settings ls approvals")

	// An old daemon has no reload call: the file is good, and the error says so.
	shutdownServer(t, h.paths.Socket(), 404)
	h.mustRun(125, "settings", "set", "docker", "false")
	has(t, h.errs(), "the new settings are in "+h.paths.SettingsFile()+", but the daemon did not read them", "older than this CLI")
	has(t, h.settingsText(), "docker: false")
}

// The daemon can have another configuration folder than the shell.
func TestSettingsFileOfDaemon(t *testing.T) {
	h := localHarness(t)
	h.mustRun(0, "--format", "json", "settings", "path")
	file, err := json.Marshal(h.paths.SettingsFile())
	if err != nil {
		t.Fatal(err)
	}
	has(t, h.out(), `"file": `+string(file), `"exists": false`)

	other := filepath.Join(t.TempDir(), "settings.yaml")
	h.srv.Lock()
	h.srv.Settings.File = other
	h.srv.Unlock()
	h.mustRun(0, "settings", "set", "docker", "false")
	if b, err := os.ReadFile(other); err != nil || string(b) != "docker: false\n" {
		t.Errorf("the file of the daemon: %q, %v", b, err)
	}
	if _, err := os.Stat(h.paths.SettingsFile()); !os.IsNotExist(err) {
		t.Errorf("set wrote the file of the shell: %v", err)
	}

	// A daemon with another file system, for example in a container: the
	// API has its file.
	dir := filepath.Join(t.TempDir(), "none")
	h.srv.Lock()
	h.srv.Settings.File = filepath.Join(dir, "settings.yaml")
	h.srv.Unlock()
	h.mustRun(0, "settings", "set", "docker", "false")
	if got := h.out(); got != "docker: false\n" {
		t.Errorf("stdout %q", got)
	}
	if n := len(h.srv.RequestsTo("PATCH", "/v1/system/settings/keys")); n != 1 {
		t.Errorf("%d changes through the API, want 1", n)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("set made the folder: %v", err)
	}
	h.mustRun(125, "settings", "edit")
	has(t, h.errs(), "works only on the computer of the daemon", "sandpit settings set KEY VALUE")

	// A command for a file of this computer does not help.
	h.srv.Lock()
	h.srv.Info.SettingsError = ptr("open " + filepath.Join(dir, "settings.yaml") + ": permission denied")
	h.srv.Unlock()
	h.mustRun(0, "daemon", "status")
	has(t, h.errs(), "Correct its owner and its mode on the computer of the daemon")
	if strings.Contains(h.errs(), "chown") {
		t.Errorf("stderr: %s", h.errs())
	}
}

// The daemon of another host: the commands use the API.
func TestSettingsRemote(t *testing.T) {
	h := newHarness(t) // Another socket than the one of the local daemon.
	h.srv.Lock()
	h.srv.RemoteClient = true
	h.srv.Unlock()
	h.mustRun(0, "settings", "path")
	if got := strings.TrimSpace(h.out()); got != h.srv.Settings.File {
		t.Errorf("path %q", got)
	}
	h.mustRun(0, "--format", "json", "settings", "path")
	if strings.Contains(h.out(), "exists") {
		t.Errorf("the CLI cannot know if the file of a remote daemon exists: %s", h.out())
	}

	h.mustRun(0, "settings", "set", "approvals.timeout", "2m")
	if got := h.out(); got != "approvals.timeout: 2m\n" {
		t.Errorf("stdout %q", got)
	}
	has(t, h.errs(), "The change applies at once.")
	h.mustRun(0, "settings", "set", "network.upstream_proxy", "http://me:secret@proxy.example.com:3128")
	for _, args := range [][]string{{"get", "network.upstream_proxy"}, {"ls", "network"}, {"ls", "--format", "json"}} {
		h.mustRun(0, append([]string{"settings"}, args...)...)
		has(t, h.out(), "proxy.example.com:3128")
		if strings.Contains(h.out(), "secret@") {
			t.Errorf("%v shows the password of a remote daemon:\n%s", args, h.out())
		}
	}
	h.mustRun(0, "settings", "ls", "--changed", "-q")
	if got := h.out(); got != "approvals.timeout\nnetwork.upstream_proxy\n" {
		t.Errorf("ls --changed -q: %q", got)
	}
	h.mustRun(0, "settings", "unset", "network", "docker")
	has(t, h.out(), "network.upstream_proxy: empty (default)")
	has(t, h.errs(), "The settings file does not set docker.")

	// Only the host itself can change a key that names a program.
	h.mustRun(125, "settings", "set", "hooks.start", "/tmp/x")
	has(t, h.errs(), "a remote client cannot change hooks.start", "Run the command on the computer of the daemon.")
	h.mustRun(125, "settings", "set", "nope", "1")
	has(t, h.errs(), `the settings have no key "nope"`)
	h.mustRun(125, "settings", "get", "approvals")
	has(t, h.errs(), "approvals is a group of keys")

	h.mustRun(125, "settings", "edit")
	has(t, h.errs(), "works only on the computer of the daemon", "sandpit settings set KEY VALUE")

	// The file of the daemon has an error: the list has the settings in use.
	h.srv.Lock()
	h.srv.EditSettings = func(l *api.SettingsList) {
		l.Error = ptr("yaml: line 3: bad\x1b[31m value")
		l.RestartKeys = &[]string{"remote.ssh"}
	}
	h.srv.Unlock()
	h.mustRun(0, "settings", "ls")
	has(t, h.errs(), `The settings file has an error: yaml: line 3: bad\x1b[31m value. The daemon uses the settings from before the error.`,
		"The change of remote.ssh applies only after a restart of the daemon.")
}

// A remote daemon without the calls.
func TestSettingsRemoteOldDaemon(t *testing.T) {
	h := newHarness(t)
	sock := noSocket(t, h)
	l, err := clienttest.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	h.paths.RuntimeDir = t.TempDir() // The daemon is not the local one.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/system/settings", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"backend": "auto", "resources": {}, "file": "/srv/settings.yaml"}`))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	for _, args := range [][]string{{"ls"}, {"get", "docker"}, {"set", "docker", "false"}, {"unset", "docker"}} {
		h.mustRun(125, append([]string{"settings"}, args...)...)
		has(t, h.errs(), "older than this CLI", "Run the command on the computer of the daemon")
	}
}

// The daemon knows values that the file does not have.
func TestSettingsSources(t *testing.T) {
	h := localHarness(t)
	h.writeSettingsFile("docker: true\nresources: {cpus: 3}\n")
	h.srv.Lock()
	h.srv.EditSettings = func(l *api.SettingsList) {
		for i := range l.Settings {
			switch x := &l.Settings[i]; x.Key {
			case "docker":
				x.Value, x.Text, x.Summary = false, "false", "false"
				x.Source, x.Note = api.SettingSourceOrganisation, ptr("The organisation policy turns it off.")
			case "network.upstream_proxy":
				x.Value, x.Text, x.Summary = "http://p.example.com", "http://p.example.com", "http://p.example.com"
				x.Source = api.SettingSourceEnvironment
			}
		}
	}
	h.srv.Unlock()
	h.mustRun(0, "settings", "ls", "--wide")
	for _, want := range []string{
		`(?m)^docker +false +organisation +true +to new sandboxes`,
		`(?m)^network.upstream_proxy +http://p.example.com +environment +- +at once`,
		`(?m)^resources.cpus +3 +file +\d+ +to new sandboxes`,
	} {
		if !regexp.MustCompile(want).MatchString(h.out()) {
			t.Errorf("no %s in:\n%s", want, h.out())
		}
	}
	has(t, h.errs(), "docker: The organisation policy turns it off.")
	h.mustRun(0, "settings", "ls", "--changed", "-q")
	if got, want := h.out(), "resources.cpus\ndocker\nnetwork.upstream_proxy\n"; got != want {
		t.Errorf("ls --changed -q: %q, want %q", got, want)
	}
	h.mustRun(0, "settings", "get", "docker")
	if h.out() != "false\n" {
		t.Errorf("get: %q", h.out())
	}
	// The file gets the value, and the command tells that it has no effect.
	h.mustRun(0, "settings", "set", "docker", "on")
	if got := h.out(); got != "docker: false (organisation policy)\n" {
		t.Errorf("set: %q", got)
	}
	has(t, h.errs(), "docker: The organisation policy turns it off.")
}

func TestDaemonLogLevel(t *testing.T) {
	h := newHarness(t)
	h.mustRun(125, "daemon", "log-level") // The fake has no level yet.
	has(t, h.errs(), "older than this CLI")
	h.mustRun(0, "daemon", "log-level", "debug")
	has(t, h.out(), "The level of the daemon log is debug until the daemon stops.")
	h.mustRun(0, "daemon", "log-level")
	if h.out() != "debug\n" {
		t.Errorf("log-level: %q", h.out())
	}
	h.mustRun(0, "--format", "json", "daemon", "log-level", "warn")
	has(t, h.out(), `"level": "warn"`)
	h.mustRun(125, "daemon", "log-level", "loud")
	has(t, h.errs(), `debug, info, warn or error, not "loud"`)

	shutdownServer(t, noSocket(t, h), 404)
	h.mustRun(125, "daemon", "log-level", "info")
	has(t, h.errs(), "older than this CLI", "Restart the daemon")
}

// Daemon status tells about settings that the daemon does not use.
func TestDaemonStatusSettings(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "daemon", "status")
	if h.errs() != "" {
		t.Errorf("stderr: %s", h.errs())
	}
	h.srv.Lock()
	h.srv.Info.SettingsError = ptr("yaml: line 2: bad")
	h.srv.Info.SettingsRestartKeys = &[]string{"decision_hooks"}
	h.srv.Unlock()
	h.mustRun(0, "daemon", "status")
	has(t, h.errs(), "Warning: The settings file has an error: yaml: line 2: bad.", "sandpit settings edit",
		"The change of decision_hooks applies only after a restart of the daemon.")
}

func TestSettingsLs(t *testing.T) {
	h := localHarness(t)
	h.writeSettingsFile(`resources: {cpus: 3}
network: {upstream_proxy: "http://me:secret@proxy.example.com:3128"}
credentials: {rate_limits: {anthropic: 5/m, "kit:a.b": 6/m}}
event_sinks: [{name: one, type: http, endpoint: "https://x.example.com/?token=abc"}]
`)
	h.mustRun(0, "settings", "ls")
	has(t, h.out(), "KEY", "resources.cpus ", "http://me:xxxxx@proxy.example.com:3128", "credentials.rate_limits.kit:a.b", "1 entry: one")
	for _, no := range []string{"secret@", "token=abc"} {
		if strings.Contains(h.out(), no) {
			t.Errorf("ls shows %q", no)
		}
	}
	h.mustRun(0, "settings", "ls", "--changed", "-q")
	if got, want := h.out(), "resources.cpus\nnetwork.upstream_proxy\nevent_sinks\ncredentials.rate_limits.anthropic\ncredentials.rate_limits.kit:a.b\n"; got != want {
		t.Errorf("ls --changed -q:\n%s\nwant:\n%s", got, want)
	}
	h.mustRun(0, "settings", "ls", "--wide", "resources", "docker")
	has(t, h.out(), "APPLIES", "resources.memory", "to new sandboxes", "Turn on Docker Engine")
	if strings.Contains(h.out(), "backend") {
		t.Errorf("ls resources docker has another key:\n%s", h.out())
	}
	h.mustRun(125, "settings", "ls", "nope")
	h.mustRun(0, "--format", "json", "settings", "ls", "event_sinks")
	has(t, h.out(), "token=abc", `"source": "file"`)

	h.writeSettingsFile("backend: nope\n")
	h.mustRun(125, "settings", "ls")
	has(t, h.errs(), "the settings file "+h.paths.SettingsFile()+" has an error: unknown backend", "sandpit settings edit")
	// The user can repair the file.
	h.mustRun(0, "settings", "set", "backend", "auto")
	h.mustRun(0, "settings", "ls", "--changed")
}

// fakeEditor makes an editor that writes the texts to its file, one for
// each start. An argument with a space tests that the shell reads the
// value.
func (h *harness) fakeEditor(texts ...string) {
	h.t.Helper()
	dir := filepath.Join(h.wd, "ed it")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	for i, s := range texts {
		if err := os.WriteFile(filepath.Join(dir, "text"+string(rune('0'+i))), []byte(s), 0o600); err != nil {
			h.t.Fatal(err)
		}
	}
	script := `#!/bin/sh
cd "$(dirname "$0")" || exit 1
[ "$1" = "--flag x" ] || exit 9
n=$(cat count 2>/dev/null || echo 0)
echo $((n+1)) >count
cp "$2" seen
echo "$2" >name
[ -f "text$n" ] || exit 0
cat "text$n" >"$2"
`
	p := filepath.Join(dir, "editor")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		h.t.Fatal(err)
	}
	h.env["VISUAL"] = `"` + p + `" "--flag x"`
}

// edited returns a file of fakeEditor.
func (h *harness) edited(name string) string {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.wd, "ed it", name))
	if err != nil {
		h.t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestSettingsEdit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake editor is a shell script")
	}
	h := localHarness(t)
	h.term.isTerm = true

	// The first text has an error; the second is good.
	h.stdin = strings.NewReader("\n")
	h.fakeEditor("backend: nope\n", "backend: gvisor # mine\n")
	h.mustRun(0, "settings", "edit")
	has(t, h.errs(), "The new text has an error: unknown backend", "Edit the text again? [Y/n]", "Saved "+h.paths.SettingsFile())
	if got := h.settingsText(); got != "backend: gvisor # mine\n" {
		t.Errorf("the file is %q", got)
	}
	if h.edited("count") != "2" || h.edited("seen") != "backend: nope" {
		t.Errorf("the editor ran %s times, and the last time it saw %q", h.edited("count"), h.edited("seen"))
	}
	if _, err := os.Stat(filepath.Dir(h.edited("name"))); !os.IsNotExist(err) {
		t.Errorf("the temporary folder stays: %v", err)
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/system/reload")); n != 1 {
		t.Errorf("%d reload requests", n)
	}

	// No change.
	h.fakeEditor()
	h.mustRun(0, "settings", "edit")
	has(t, h.errs(), "No change.")

	// No change of a file with an error.
	h.writeSettingsFile("backend: nope\n")
	h.mustRun(125, "settings", "edit")
	has(t, h.errs(), "No change.", "Error: the settings file "+h.paths.SettingsFile()+" still has an error: unknown backend", "Hint: Correct the file: sandpit settings edit")
	h.writeSettingsFile("backend: gvisor # mine\n")

	// The user stops: the text stays in the temporary file.
	if err := os.Remove(filepath.Join(h.wd, "ed it", "count")); err != nil {
		t.Fatal(err)
	}
	h.stdin = strings.NewReader("n\n")
	h.fakeEditor("backend: nope\n")
	h.mustRun(1, "settings", "edit")
	has(t, h.errs(), "the settings file did not change", "Your text is in ")
	tmp := h.edited("name")
	if b, err := os.ReadFile(tmp); err != nil || string(b) != "backend: nope\n" {
		t.Errorf("the text of the user: %q, %v", b, err)
	}
	os.RemoveAll(filepath.Dir(tmp))
	if got := h.settingsText(); got != "backend: gvisor # mine\n" {
		t.Errorf("the file is %q", got)
	}

	// An editor that fails.
	h.env["VISUAL"] = "exit 3;"
	h.mustRun(125, "settings", "edit")
	has(t, h.errs(), "failed: exit status 3")

	// No editor on the computer.
	delete(h.env, "VISUAL")
	h.probes = defaultProbes()
	h.probes.lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	h.mustRun(125, "settings", "edit")
	has(t, h.errs(), "no editor found", "EDITOR")
}

// A settings file that the user cannot read needs another owner or another
// mode, and not a correction of its text.
func TestSettingsNoAccess(t *testing.T) {
	h := localHarness(t)
	file := h.paths.SettingsFile()
	h.writeSettingsFile("backend: auto\n")
	want := "chmod u+rwX " + shellquote.Command(file)
	if runtime.GOOS == "windows" {
		want = "icacls " + shellquote.Command(file)
	}
	denied := &fs.PathError{Op: "open", Path: file, Err: fs.ErrPermission}
	if _, _, hint := classify(settingsError(denied)); !strings.HasSuffix(hint, want) || strings.Contains(hint, "settings edit") {
		t.Errorf("hint %q", hint)
	}
	// With no such file, the folder is the problem.
	denied.Path = filepath.Join(filepath.Dir(file), "none")
	if _, _, hint := classify(settingsError(denied)); runtime.GOOS != "windows" && !strings.HasSuffix(hint, "chmod u+rwX "+shellquote.Command(filepath.Dir(file))) {
		t.Errorf("hint for the folder %q", hint)
	}
	h.srv.Lock()
	h.srv.Info.SettingsError = ptr("open " + file + ": permission denied")
	h.srv.Unlock()
	h.mustRun(0, "daemon", "status")
	has(t, h.errs(), "Warning: The settings file has an error: open ", want)
	if strings.Contains(h.errs(), "settings edit") {
		t.Errorf("stderr: %s", h.errs())
	}

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return // The mode does not stop these users.
	}
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"settings", "ls"}, {"settings", "edit"}, {"settings", "set", "backend", "auto"}} {
		h.mustRun(125, args...)
		has(t, h.errs(), "permission denied", "Hint: Your user has no access to the file.", want)
	}
	a := newApp(h.deps())
	if c := a.checkSettings(); len(c) != 1 || c[0].Status != checkFail || !strings.Contains(c[0].Hint, want) {
		t.Errorf("doctor: %+v", c)
	}
}

// A new file starts with a header that shows the format.
func TestSettingsEditNewFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake editor is a shell script")
	}
	h := newHarness(t)
	noSocket(t, h)
	h.fakeEditor()
	h.mustRun(0, "settings", "edit")
	has(t, h.edited("seen"), "# The settings of the Sandpit daemon.")
	if _, err := os.Stat(h.paths.SettingsFile()); !os.IsNotExist(err) {
		t.Errorf("edit with no change made the file: %v", err)
	}
	h.fakeEditor("x", settingsHeader+"docker: false\n")
	h.mustRun(0, "settings", "edit")
	has(t, h.errs(), "The daemon does not run.")
	has(t, h.settingsText(), "docker: false")

	// With no daemon, the command tells about a key with a typing error.
	if err := os.Remove(filepath.Join(h.wd, "ed it", "count")); err != nil {
		t.Fatal(err)
	}
	h.fakeEditor("docker: false\nnetwork:\n  upstream_proxxy: http://127.0.0.1:1\n")
	h.mustRun(0, "settings", "edit")
	has(t, h.errs(), `Warning: line 3 has the unknown key "network.upstream_proxxy", which has no effect. Did you mean "network.upstream_proxy"?`)

	// A value that is out of its limits is an error.
	if err := os.Remove(filepath.Join(h.wd, "ed it", "count")); err != nil {
		t.Fatal(err)
	}
	h.fakeEditor("resources:\n  memory: 5\n")
	h.mustRun(125, "settings", "edit")
	has(t, h.errs(), "The new text has an error: resources.memory must be 0, or from 256MiB")
	os.RemoveAll(filepath.Dir(h.edited("name")))
	has(t, h.settingsText(), "docker: false")
}

func TestPolicyApprovals(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.Policy.Approvals = api.ApprovalSettings{Enabled: false, TimeoutSeconds: 30}
	h.srv.Policy.Default = api.Balanced
	h.srv.Unlock()
	h.mustRun(0, "policy", "approvals")
	has(t, h.out(), "Approvals of connections are off.")
	has(t, h.errs(), "sandpit policy approvals on")
	if n := len(h.srv.RequestsTo("PUT", "/v1/policy")); n != 0 {
		t.Errorf("the state made %d changes", n)
	}
	h.mustRun(0, "policy", "approvals", "on", "--timeout", "2m")
	has(t, h.out(), "Approvals of connections are on.", "waits 2m for your answer")
	has(t, h.errs(), "sandpit approvals --follow")
	h.mustRun(0, "policy", "approvals", "off")
	var u api.PolicyUpdate
	h.body("PUT", "/v1/policy", &u)
	if u.Default != nil || u.Approvals == nil || *u.Approvals != (api.ApprovalSettings{Enabled: false, TimeoutSeconds: 120}) {
		t.Errorf("off sent %+v; it must keep the timeout", u.Approvals)
	}
	// Only the time: the state stays.
	h.mustRun(0, "policy", "approvals", "--timeout", "1500ms", "--format", "json")
	h.body("PUT", "/v1/policy", &u)
	if *u.Approvals != (api.ApprovalSettings{Enabled: false, TimeoutSeconds: 2}) {
		t.Errorf("--timeout sent %+v", u.Approvals)
	}
	has(t, h.out(), `"timeout_seconds": 2`)
	h.mustRun(0, "policy", "approvals", "-q")
	if h.out() != "off\n" {
		t.Errorf("-q: %q", h.out())
	}
	// An older daemon gives a timeout of the file that it refuses in a
	// request.
	h.srv.Lock()
	h.srv.Policy.Approvals = api.ApprovalSettings{Enabled: true, TimeoutSeconds: 360000}
	h.srv.Unlock()
	h.mustRun(0, "policy", "approvals", "off")
	h.body("PUT", "/v1/policy", &u)
	if *u.Approvals != (api.ApprovalSettings{Enabled: false, TimeoutSeconds: 86400}) {
		t.Errorf("off with a timeout out of the limits sent %+v", u.Approvals)
	}
	for _, args := range [][]string{{"yes"}, {"on", "off"}, {"on", "--timeout", "0"}, {"on", "--timeout", "25h"}, {"on", "--timeout", "soon"}} {
		h.mustRun(125, append([]string{"policy", "approvals"}, args...)...)
	}
}
