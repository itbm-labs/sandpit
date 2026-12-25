package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// reloadAPI calls POST /v1/system/reload.
func reloadAPI(t *testing.T, c *http.Client) api.ReloadResult {
	t.Helper()
	resp, err := c.Post("http://sandpitd/v1/system/reload", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var res api.ReloadResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, %v", resp.StatusCode, err)
	}
	return res
}

// TestReloadAPI checks that a reload through the API gives the result of
// each part, and that an error in one part does not stop the other parts.
func TestReloadAPI(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	stop := startDaemon(t, p)
	c := unixClient(p.Socket())
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	part := func(res api.ReloadResult, name string) api.ReloadPart {
		t.Helper()
		i := slices.IndexFunc(res.Parts, func(x api.ReloadPart) bool { return x.Name == name })
		if i < 0 {
			t.Fatalf("no part %s in %+v", name, res.Parts)
		}
		return res.Parts[i]
	}
	text := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	readPolicy := func() api.Policy {
		t.Helper()
		resp, err := c.Get("http://sandpitd/v1/policy")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var pol api.Policy
		if err := json.NewDecoder(resp.Body).Decode(&pol); err != nil {
			t.Fatal(err)
		}
		return pol
	}
	policy := func() (preset string, approvals bool) {
		t.Helper()
		pol := readPolicy()
		return string(pol.Default), pol.Approvals.Enabled
	}

	res := reloadAPI(t, c)
	if !res.Ok || len(res.RestartKeys) != 0 {
		t.Fatalf("result %+v", res)
	}
	for _, name := range []string{"settings", "policy", "org_policy", "event_sinks", "mcp"} {
		if x := part(res, name); !x.Ok || x.Error != nil {
			t.Errorf("part %+v", x)
		}
	}

	// A bad event sink becomes disabled. The other settings and the policy
	// apply.
	write(p.SettingsFile(), `approvals:
  enabled: true
decision_hooks:
  - url: http://127.0.0.1:1/check
event_sinks:
  - name: broken
    type: jsonl
  - name: good
    type: jsonl
    path: `+p.StateDir+`/events.jsonl
`)
	write(p.PolicyFile(), "default: deny-all\n")
	res = reloadAPI(t, c)
	if x := part(res, "event_sinks"); res.Ok || x.Ok || !strings.Contains(text(x.Error), "sink broken is disabled") || strings.Contains(text(x.Error), "good") {
		t.Errorf("result %+v, part %+v", res, x)
	}
	if !part(res, "settings").Ok || !part(res, "policy").Ok {
		t.Errorf("parts %+v", res.Parts)
	}
	if !slices.Equal(res.RestartKeys, []string{"decision_hooks"}) {
		t.Errorf("restart keys %v", res.RestartKeys)
	}
	if preset, on := policy(); preset != "deny-all" || !on {
		t.Errorf("preset %s, approvals %v", preset, on)
	}

	// A bad policy file does not stop the settings.
	write(p.PolicyFile(), "default: maybe\n")
	write(p.SettingsFile(), "approvals:\n  enabled: false\n")
	res = reloadAPI(t, c)
	if x := part(res, "policy"); res.Ok || x.Ok || text(x.Error) == "" {
		t.Errorf("result %+v", res)
	}
	if x := part(res, "event_sinks"); !x.Ok {
		t.Errorf("part %+v", x)
	}
	if preset, on := policy(); preset != "deny-all" || on {
		t.Errorf("preset %s, approvals %v: want the old preset and the new approvals", preset, on)
	}

	// A bad settings file does not stop the policy.
	write(p.PolicyFile(), "default: balanced\n")
	write(p.SettingsFile(), "approvals: [\n")
	res = reloadAPI(t, c)
	if x := part(res, "settings"); res.Ok || x.Ok || text(x.Error) == "" || !part(res, "policy").Ok {
		t.Errorf("result %+v", res)
	}
	if preset, _ := policy(); preset != "balanced" {
		t.Errorf("preset %s", preset)
	}

	// A key with a typing error and a value out of its limits do not stop
	// the reload, but the user hears about them. The value in use is in its
	// limits, so that a client can send it back.
	write(p.SettingsFile(), "approvals:\n  enabled: true\n  timeout: 100h\nnetwork:\n  upstream_proxxy: http://127.0.0.1:1\n")
	res = reloadAPI(t, c)
	if !res.Ok || len(res.Warnings) != 2 ||
		res.Warnings[0] != "settings.yaml: approvals.timeout must be from 1s to 24h, not 100h" ||
		res.Warnings[1] != `settings.yaml: line 5 has the unknown key "network.upstream_proxxy", which has no effect. Did you mean "network.upstream_proxy"?` {
		t.Errorf("result %+v", res)
	}
	if got := readPolicy().Approvals; got.TimeoutSeconds != 24*60*60 {
		t.Errorf("approvals %+v", got)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// After close, a late API request does not use the closed parts.
func TestReloadAfterClose(t *testing.T) {
	d := &daemon{}
	d.close()
	if rep := d.reload("api"); len(rep.Parts) != 0 || len(rep.Warnings) != 1 {
		t.Errorf("report %+v", rep)
	}
}

// TestSettingsAPI checks a change of the settings and of the log level
// through the API of a real daemon.
func TestSettingsAPI(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	stop := startDaemon(t, p)
	c := unixClient(p.Socket())
	do := func(method, path, body string, out any) {
		t.Helper()
		req, err := http.NewRequest(method, "http://sandpitd"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: status %d, %v", method, path, resp.StatusCode, err)
		}
	}
	var res api.SettingsChangeResult
	do("PATCH", "/v1/system/settings/keys", `{"set": [{"key": "remote.ssh", "values": ["false"]}, {"key": "docker", "values": ["false"]}]}`, &res)
	if !res.Reload.Ok || !slices.Equal(res.Reload.RestartKeys, []string{"remote.ssh"}) || len(res.Settings) != 2 {
		t.Errorf("result %+v", res)
	}
	var info api.SystemInfo
	do("GET", "/v1/system/info", "", &info)
	if info.SettingsRestartKeys == nil || !slices.Equal(*info.SettingsRestartKeys, []string{"remote.ssh"}) || info.SettingsError != nil ||
		info.LogLevel == nil || *info.LogLevel != api.LogLevelDebug {
		t.Errorf("restart keys %v, error %v, level %v", info.SettingsRestartKeys, info.SettingsError, info.LogLevel)
	}

	// With the level error, the log has no line of a reload.
	reloads := func() int {
		t.Helper()
		b, err := os.ReadFile(p.DaemonLog())
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(b), "reload requested")
	}
	var level api.LogLevelSettings
	do("PUT", "/v1/system/log-level", `{"level": "error"}`, &level)
	before := reloads()
	reloadAPI(t, c)
	if n := reloads(); n != before {
		t.Errorf("%d lines at the level error, want %d", n, before)
	}
	do("PUT", "/v1/system/log-level", `{"level": "info"}`, &level)
	reloadAPI(t, c)
	if n := reloads(); n != before+1 {
		t.Errorf("%d lines at the level info, want %d", n, before+1)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}
