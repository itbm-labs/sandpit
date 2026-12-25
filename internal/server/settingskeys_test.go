package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

const settingsKeysPath = "/v1/system/settings/keys"

// setKeys makes a change of one or more keys with one value each.
func setKeys(kv ...string) api.SettingsChange {
	var set []api.SettingValue
	for i := 0; i+1 < len(kv); i += 2 {
		set = append(set, api.SettingValue{Key: kv[i], Values: []string{kv[i+1]}})
	}
	return api.SettingsChange{Set: &set}
}

func findSetting(t *testing.T, list []api.Setting, key string) api.Setting {
	t.Helper()
	i := slices.IndexFunc(list, func(x api.Setting) bool { return x.Key == key })
	if i < 0 {
		t.Fatalf("no setting %s", key)
	}
	return list[i]
}

func writeSettings(t *testing.T, h *harness, text string) {
	t.Helper()
	if err := os.WriteFile(h.paths.SettingsFile(), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestListSettings(t *testing.T) {
	for _, n := range []string{"https_proxy", "http_proxy", "HTTP_PROXY"} {
		t.Setenv(n, "")
	}
	t.Setenv("HTTPS_PROXY", "http://me:envpassword1@env.example.com:3128")
	restart := []string{"remote.ssh"}
	h := newHarness(t, func(o *Options) { o.RestartKeys = func() []string { return restart } })
	writeSettings(t, h, `# mine
docker: true
event_sinks:
  - {name: one, type: http, endpoint: "https://x.example.com/in?token=sinktoken1234"}
`)
	if err := h.live.Reload(); err != nil {
		t.Fatal(err)
	}
	b, st := testOrgBundle()
	h.srv.opts.Org = &fakeOrg{b: b, st: st}

	var res api.SettingsList
	h.expect(http.StatusOK, "GET", settingsKeysPath, nil, &res)
	if res.File != h.paths.SettingsFile() || res.Error != nil || !slices.Equal(deref(res.RestartKeys), restart) {
		t.Errorf("list %s, error %v, restart %v", res.File, res.Error, res.RestartKeys)
	}
	for _, k := range config.Keys() {
		findSetting(t, res.Settings, k.Name)
	}
	if x := findSetting(t, res.Settings, "docker"); x.Source != api.SettingSourceOrganisation || x.Value != false || x.Note == nil {
		t.Errorf("docker %+v", x)
	}
	x := findSetting(t, res.Settings, "network.upstream_proxy")
	if x.Source != api.SettingSourceEnvironment || !strings.Contains(x.Text, "env.example.com:3128") {
		t.Errorf("proxy %+v", x)
	}
	if all := string(h.allBodies()); strings.Contains(all, "envpassword1") || strings.Contains(all, "sinktoken1234") {
		t.Error("the answer has a secret")
	}

	// An error in the file: the answer has the settings in use.
	restart = nil
	writeSettings(t, h, "docker: true\nbackend: nope\n")
	res = api.SettingsList{}
	h.expect(http.StatusOK, "GET", settingsKeysPath, nil, &res)
	if res.Error == nil || !strings.Contains(*res.Error, "unknown backend") || res.RestartKeys != nil {
		t.Errorf("error %v, restart %v", res.Error, res.RestartKeys)
	}
	if x := findSetting(t, res.Settings, "backend"); x.Text != "auto" {
		t.Errorf("backend %+v", x)
	}
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.SettingsError == nil || *info.SettingsError != *res.Error || info.LogLevel != nil {
		t.Errorf("info: error %v, level %v", info.SettingsError, info.LogLevel)
	}
}

// absPath makes the slash path p absolute on this system: C:/w for /w on
// Windows.
func absPath(p string) string {
	if runtime.GOOS == "windows" {
		return "C:" + p
	}
	return p
}

func TestChangeSettings(t *testing.T) {
	h := newHarness(t)
	reloads := 0
	h.srv.opts.Reload = func() ReloadReport {
		reloads++
		return ReloadReport{Parts: []ReloadPart{{Name: ReloadSettings}}, RestartKeys: []string{"remote.ssh"}}
	}
	progA, progB, progZ := absPath("/bin/a"), absPath("/bin/b"), absPath("/bin/z")
	writeSettings(t, h, "# mine\nbackend: gvisor # pinned\nhooks: {stop: ['"+progZ+"']}\n")
	ch := setKeys("approvals.enabled", "true", "network.upstream_proxy", "http://me:hunter2pass@p.example.com:3128", "remote.ssh", "false")
	*ch.Set = append(*ch.Set, api.SettingValue{Key: "hooks.start", Values: []string{progA, progB}})
	ch.Unset = &[]string{"backend", "mcp.gateway"}
	var res api.SettingsChangeResult
	h.expect(http.StatusOK, "PATCH", settingsKeysPath, ch, &res)
	b, err := os.ReadFile(h.paths.SettingsFile())
	if err != nil {
		t.Fatal(err)
	}
	// A path of Windows has a colon, so it can have quotes in the file.
	text := strings.ReplaceAll(string(b), "'", "")
	for _, want := range []string{"# mine", "enabled: true", "hunter2pass", "stop: [" + progZ + "], start: [" + progA + ", " + progB + "]"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in the file:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "backend:") {
		t.Errorf("the backend is still in the file:\n%s", b)
	}
	if reloads != 1 || !res.Reload.Ok || !slices.Equal(res.Reload.RestartKeys, []string{"remote.ssh"}) || !slices.Equal(res.NotSet, []string{"mcp.gateway"}) {
		t.Errorf("%d reloads, result %+v", reloads, res)
	}
	if !h.live.Get().Approvals.Enabled {
		t.Error("the change is not in use")
	}
	var names []string
	for _, x := range res.Settings {
		names = append(names, x.Key)
	}
	if want := []string{"approvals.enabled", "network.upstream_proxy", "remote.ssh", "hooks.start", "backend", "mcp.gateway"}; !slices.Equal(names, want) {
		t.Errorf("settings %v, want %v", names, want)
	}
	for _, where := range []string{string(h.allBodies()), h.logs.String()} {
		if strings.Contains(where, "hunter2pass") {
			t.Error("the answer or the log has the password")
		}
	}
	if !strings.Contains(h.logs.String(), "network.upstream_proxy") {
		t.Errorf("the log does not name the keys:\n%s", h.logs.String())
	}
}

func TestChangeSettingsErrors(t *testing.T) {
	h := newHarness(t)
	const text = "backend: gvisor\n"
	writeSettings(t, h, text)
	many := api.SettingsChange{Unset: &[]string{}}
	for i := range maxSettingsKeys + 1 {
		*many.Unset = append(*many.Unset, fmt.Sprintf("agents.a%d", i))
	}
	for _, tc := range []struct {
		name          string
		body          any
		message, hint string
	}{
		{"nothing", api.SettingsChange{}, "no change", "set"},
		{"unknown key", setKeys("approval.enabled", "true"), `no key "approval.enabled"`, "approvals.enabled"},
		{"group", setKeys("approvals", "true"), "group of keys", "approvals.timeout"},
		{"bad value", setKeys("docker", "maybe"), "use true or false", ""},
		{"bad file", setKeys("docker", "false", "backend", "nope"), "unknown backend", ""},
		{"two times", setKeys("docker", "true", "docker", "false"), "two times", ""},
		{"control character", setKeys("agents.claude", "a\x1b[31m"), "control character", ""},
		{"no value", api.SettingsChange{Set: &[]api.SettingValue{{Key: "docker"}}}, "give 1 to", ""},
		{"unset unknown", api.SettingsChange{Unset: &[]string{"backend", "nope"}}, `no key "nope"`, "sandpit settings ls"},
		{"many", many, "at most 256 keys", ""},
		{"unknown field", map[string]any{"sets": []string{}}, "unknown field", ""},
	} {
		e := h.expectError(http.StatusBadRequest, "invalid_argument", "PATCH", settingsKeysPath, tc.body)
		if !strings.Contains(e.Message, tc.message) || !strings.Contains(deref(e.Hint), tc.hint) {
			t.Errorf("%s: %q, hint %q", tc.name, e.Message, deref(e.Hint))
		}
	}
	if b, _ := os.ReadFile(h.paths.SettingsFile()); string(b) != text {
		t.Errorf("an error changed the file:\n%s", b)
	}
	writeSettings(t, h, "backend: [\n")
	h.expectError(http.StatusConflict, "conflict", "PATCH", settingsKeysPath, setKeys("docker", "true"))
}

// TestChangeSettingsRemote checks that a client on another computer cannot
// make the daemon run a program.
func TestChangeSettingsRemote(t *testing.T) {
	th := newTokenHarness(t)
	h := th.harness
	_, admin := th.token("laptop", tokens.ScopeAdmin)
	text := "hooks: {start: ['" + absPath("/bin/a") + "']}\n"
	writeSettings(t, h, text)
	for _, tr := range []string{TransportSSH, TransportTLS} {
		for _, body := range []api.SettingsChange{
			setKeys("docker", "false", "hooks.create", "/tmp/x"),
			setKeys("event_sinks", `[{"name": "x", "type": "jsonl", "path": "/home/me/.bashrc"}]`),
			setKeys("remote.tls.listen", "0.0.0.0:7443"),
			{Unset: &[]string{"hooks"}},
		} {
			a := th.send(tr, "PATCH", settingsKeysPath, admin, body)
			if e := a.apiError(t); a.status != http.StatusForbidden || deref(e.Reason) != reasonHostOnly || !strings.Contains(deref(e.Hint), "computer of the daemon") {
				t.Errorf("%s: status %d %+v", tr, a.status, e)
			}
		}
	}
	if b, _ := os.ReadFile(h.paths.SettingsFile()); string(b) != text {
		t.Errorf("a refused change changed the file:\n%s", b)
	}
	// The group network has a host-only key, but the file does not set it.
	a := th.send(TransportTLS, "PATCH", settingsKeysPath, admin, api.SettingsChange{Set: setKeys("docker", "false").Set, Unset: &[]string{"network"}})
	var res api.SettingsChangeResult
	if err := json.Unmarshal(a.body, &res); err != nil || a.status != http.StatusOK || !slices.Equal(res.NotSet, []string{"network"}) {
		t.Errorf("status %d %s", a.status, a.body)
	}
	if h.live.Get().DockerEnabled() {
		t.Error("the change is not in use")
	}
}

func TestSetLogLevel(t *testing.T) {
	var level *slog.LevelVar
	h := newHarness(t, func(o *Options) { o.LogLevel = func() *slog.LevelVar { return level } })
	h.expectError(http.StatusServiceUnavailable, "unavailable", "PUT", "/v1/system/log-level", api.LogLevelSettings{Level: "debug"})
	level = new(slog.LevelVar)
	for _, tc := range []struct {
		name string
		want slog.Level
	}{{"debug", slog.LevelDebug}, {"warn", slog.LevelWarn}, {"error", slog.LevelError}, {"info", slog.LevelInfo}} {
		var res api.LogLevelSettings
		h.expect(http.StatusOK, "PUT", "/v1/system/log-level", api.LogLevelSettings{Level: api.LogLevel(tc.name)}, &res)
		var info api.SystemInfo
		h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
		if level.Level() != tc.want || string(res.Level) != tc.name || info.LogLevel == nil || string(*info.LogLevel) != tc.name {
			t.Errorf("%s: level %s, answer %s, info %v", tc.name, level.Level(), res.Level, info.LogLevel)
		}
	}
	for _, bad := range []string{"", "loud", strings.Repeat("x", 5000)} {
		if e := h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/system/log-level", map[string]string{"level": bad}); len(e.Message) > 200 {
			t.Errorf("a message of %d bytes", len(e.Message))
		}
	}
	if level.Level() != slog.LevelInfo {
		t.Error("an error changed the level")
	}
}
