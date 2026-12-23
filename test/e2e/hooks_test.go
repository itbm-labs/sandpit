//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// hookTimeout is the time for a lifecycle hook to run after its event.
// The daemon runs the hooks in the background.
const hookTimeout = 30 * time.Second

// hookEnvAllowed are the variables of the daemon environment that a hook
// gets (see policy.HookEnv).
var hookEnvAllowed = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TZ", "TMPDIR"}

// hookShellVars are the variables that /bin/sh sets itself.
var hookShellVars = []string{"PWD", "OLDPWD", "SHLVL", "_"}

// lifecycleEnvScript writes the environment of a lifecycle hook to the
// file env-EVENT in the folder @DIR@.
const lifecycleEnvScript = `#!/bin/sh
env > '@DIR@/env-'"$SANDPIT_EVENT"'.tmp' && mv '@DIR@/env-'"$SANDPIT_EVENT"'.tmp' '@DIR@/env-'"$SANDPIT_EVENT"
`

// decisionScript is a decision hook. It writes each input to the file
// inputs.jsonl and its environment to the file decision-env, in the folder
// @DIR@. It allows example.com, denies example.net and abstains for all
// other names.
const decisionScript = `#!/bin/sh
in=$(cat)
printf '%s\n' "$in" >> '@DIR@/inputs.jsonl'
env > '@DIR@/decision-env.tmp' && mv '@DIR@/decision-env.tmp' '@DIR@/decision-env'
case "$in" in
*'"host":"example.com"'*) printf '{"decision":"allow","reason":"The e2e hook allows example.com."}\n' ;;
*'"host":"example.net"'*) printf '{"decision":"deny","reason":"The e2e hook denies example.net."}\n' ;;
*) printf '{"decision":""}\n' ;;
esac
`

// markerScript writes a line to the file @FILE@ and allows the request
// when it runs as a decision hook. A test that uses it checks that the
// daemon never runs it.
const markerScript = `#!/bin/sh
echo "${SANDPIT_EVENT:-decision} ${SANDPIT_SANDBOX_NAME:-}" >> '@FILE@'
printf '{"decision":"allow","reason":"The marker hook ran."}\n'
`

// controlScript writes the event and the sandbox name of a lifecycle hook
// to the file @FILE@.
const controlScript = `#!/bin/sh
echo "$SANDPIT_EVENT $SANDPIT_SANDBOX_NAME" >> '@FILE@'
`

// hookFolder makes a folder for hook programs. Only its owner can write
// to it, so that the daemon runs the programs in it.
func hookFolder(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the hooks of the test are shell scripts")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

// writeHook writes a hook program with the mode perm. @DIR@ and @FILE@
// in script change to dir and file.
func writeHook(t *testing.T, dir, base, script, file string, perm os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, base)
	data := strings.NewReplacer("@DIR@", dir, "@FILE@", file).Replace(script)
	if err := os.WriteFile(p, []byte(data), 0o700); err != nil {
		t.Fatal(err)
	}
	// Chmod sets the mode with no umask.
	if err := os.Chmod(p, perm); err != nil {
		t.Fatal(err)
	}
	return p
}

// hookEnvFile reads a file of the output of env. It fails the test when
// the file has a variable that is not in allowed.
func hookEnvFile(t *testing.T, path string, allowed []string) map[string]string {
	t.Helper()
	env := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(readFile(t, path)), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		env[k] = v
		if !slices.Contains(allowed, k) {
			t.Errorf("%s: the hook got the variable %s, which is not in the allow-list", filepath.Base(path), k)
		}
	}
	return env
}

// waitFile waits until path exists.
func waitFile(t *testing.T, path string) {
	t.Helper()
	Poll(t, hookTimeout, filepath.Base(path)+" exists", func() error {
		_, err := os.Stat(path)
		return err
	})
}

// TestHooks checks the lifecycle hooks and the decision hooks of the
// settings: the environment allow-list, the owner and mode checks, the
// decision hook at DNS time, and the refusal of a relative hook path at a
// reload and at the start of the daemon.
func TestHooks(t *testing.T) {
	dir := hookFolder(t)
	canary := fakeSecret("e2e-hook-canary-")
	unsafeMark := filepath.Join(dir, "unsafe-ran")
	envHook := writeHook(t, dir, "env.sh", lifecycleEnvScript, "", 0o755)
	unsafeHook := writeHook(t, dir, "unsafe.sh", markerScript, unsafeMark, 0o777)
	decide := writeHook(t, dir, "decide.sh", decisionScript, "", 0o755)
	// The first decision hook allows each request, but other users can
	// change it. The daemon must never run it.
	allowAll := writeHook(t, dir, "allow-all.sh", markerScript, unsafeMark, 0o777)
	hooks := map[string]any{
		"hooks": map[string]any{
			"create": []string{unsafeHook, envHook},
			"start":  []string{unsafeHook, envHook},
			"stop":   []string{unsafeHook, envHook},
		},
		"decision_hooks": []map[string]any{{"exec": allowAll}, {"exec": decide}},
	}
	f := NewFakeNet(t)
	settings := mergeMaps(f.Settings(), hooks)
	d := NewDaemon(t, WithSettings(settings),
		WithEnv("HOOK_E2E_SECRET="+canary, "SANDPIT_E2E_HOOK_CANARY="+canary))

	ws := NewWorkspace(t)
	sb := d.CreateShell(t, ws)

	// The lifecycle hooks get the allow-list and the SANDPIT_* variables
	// of the event, and no other variable of the daemon.
	lifecycleAllowed := slices.Concat(hookEnvAllowed, hookShellVars, []string{
		"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
		"SANDPIT_HOOK", "SANDPIT_EVENT", "SANDPIT_SANDBOX_ID", "SANDPIT_SANDBOX_NAME",
		"SANDPIT_AGENT", "SANDPIT_WORKSPACE", "SANDPIT_BACKEND",
	})
	checkLifecycle := func(event string) {
		t.Helper()
		path := filepath.Join(dir, "env-"+event)
		waitFile(t, path)
		if data := readFile(t, path); strings.Contains(data, canary) {
			t.Errorf("the %s hook got the canary value of the daemon environment:\n%s", event, data)
		}
		env := hookEnvFile(t, path, lifecycleAllowed)
		want := map[string]string{
			"SANDPIT_HOOK":         "lifecycle",
			"SANDPIT_EVENT":        event,
			"SANDPIT_SANDBOX_ID":   sb.Id,
			"SANDPIT_SANDBOX_NAME": sb.Name,
			"SANDPIT_AGENT":        "shell",
			"SANDPIT_BACKEND":      sb.Backend,
			"SANDPIT_WORKSPACE":    ws,
		}
		for k, v := range want {
			if env[k] != v {
				t.Errorf("the %s hook got %s=%q, want %q", event, k, env[k], v)
			}
		}
		if env["PATH"] == "" {
			t.Errorf("the %s hook got no PATH", event)
		}
	}
	checkLifecycle("create")
	checkLifecycle("start")
	if sb.Backend != Backend() {
		t.Errorf("the sandbox has the backend %q, want %q", sb.Backend, Backend())
	}

	// DNS: the decision hook decides the names that no rule lets resolve.
	// example.com resolves to a real address, not to a placeholder.
	placeholders := netip.MustParsePrefix("198.18.0.0/15")
	for _, a := range d.wantResolves(t, sb.Name, "example.com") {
		if ip, err := netip.ParseAddr(a); err != nil || placeholders.Contains(ip) {
			t.Errorf("example.com resolves to %s, want a real address", a)
		}
	}
	d.wantNXDOMAIN(t, sb.Name, "example.net")
	// All hooks abstain for example.org: the preset decides.
	d.wantNXDOMAIN(t, sb.Name, "example.org")

	// The connections: the hook allows example.com and denies example.net.
	d.wantStatus(t, sb.Name, fetch{URL: "http://example.com/hooked", Direct: true}, http.StatusOK)
	checkBlockedPage(t, "a proxy request for example.net", d.proxyGet(t, sb.Name, "http://example.net/hooked"), "hook:decide.sh")

	for _, m := range []recordMatch{
		{Host: "example.com", Decision: "allow", RuleID: "hook:decide.sh", PathType: "dns"},
		{Host: "example.net", Decision: "deny", RuleID: "hook:decide.sh", PathType: "dns"},
		{Host: "example.org", Decision: "deny", RuleID: "preset:default-deny", PathType: "dns"},
		{Host: "example.com", Decision: "allow", RuleID: "hook:decide.sh", Port: 80},
	} {
		d.waitRecord(t, sb.Name, m)
	}

	// The inputs of the decision hook: phase dns with port 0 and no
	// address, then the phase of the connection.
	var dnsInput, connInput bool
	for _, line := range strings.Split(strings.TrimSpace(readFile(t, filepath.Join(dir, "inputs.jsonl"))), "\n") {
		var in map[string]any
		if err := json.Unmarshal([]byte(line), &in); err != nil {
			t.Errorf("the decision hook got input that is not JSON: %v: %q", err, line)
			continue
		}
		if in["sandbox"] != sb.Name {
			t.Errorf("hook input %s: want the sandbox %s", line, sb.Name)
		}
		switch in["phase"] {
		case "dns":
			_, hasIP := in["ip"]
			if in["port"] != float64(0) || hasIP {
				t.Errorf("hook input %s: a DNS input must have port 0 and no ip", line)
			}
			if in["host"] == "example.com" {
				dnsInput = true
			}
		case "connection", "http":
			if in["host"] == "example.com" && in["port"] == float64(80) {
				connInput = true
			}
		default:
			t.Errorf("hook input %s: unknown phase", line)
		}
	}
	if !dnsInput || !connInput {
		t.Errorf("the decision hook did not get a DNS input (%v) and a connection input (%v) for example.com", dnsInput, connInput)
	}
	decisionAllowed := slices.Concat(hookEnvAllowed, hookShellVars, []string{"SANDPIT_HOOK"})
	if data := readFile(t, filepath.Join(dir, "decision-env")); strings.Contains(data, canary) {
		t.Errorf("the decision hook got the canary value of the daemon environment:\n%s", data)
	}
	if env := hookEnvFile(t, filepath.Join(dir, "decision-env"), decisionAllowed); env["SANDPIT_HOOK"] != "decision" {
		t.Errorf("the decision hook got SANDPIT_HOOK=%q, want decision", env["SANDPIT_HOOK"])
	}

	// The stop hook.
	d.MustRun(t, "stop", sb.Name)
	checkLifecycle("stop")

	// The daemon never ran a hook that other users can change, and the
	// log tells why.
	if _, err := os.Stat(unsafeMark); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the daemon ran a hook that other users can write to (%v)", err)
	}
	log := d.Log()
	for _, want := range []string{"lifecycle hook skipped: the program is not safe to run", unsafeHook, "(mode 0777)", "chmod go-w"} {
		if !strings.Contains(log, want) {
			t.Errorf("the daemon log has no %q", want)
		}
	}
	// The daemon tells at its start that the unsafe decision hook does
	// not decide.
	if !slices.ContainsFunc(strings.Split(log, "\n"), func(line string) bool {
		return strings.Contains(line, "decision hook: the program is not safe to run") && strings.Contains(line, allowAll)
	}) {
		t.Errorf("the daemon log does not tell that the decision hook %s is not safe to run", allowAll)
	}

	// A reload with a relative hook path keeps the old settings.
	bad := mergeMaps(settings, map[string]any{"hooks": map[string]any{"start": []string{"relative-hook.sh"}}})
	d.WriteSettings(t, bad)
	from := d.logSize()
	d.Reload(t)
	if log := d.logTail(from); !strings.Contains(log, "reload the settings: the old settings stay") ||
		!strings.Contains(log, "hooks.start[0] must be the absolute path of a program") {
		t.Errorf("the daemon log does not tell about the relative hook path:\n%s", log)
	}
	startEnv := filepath.Join(dir, "env-start")
	if err := os.Remove(startEnv); err != nil {
		t.Fatal(err)
	}
	d.MustRun(t, "start", sb.Name)
	d.WaitState(t, sb.Name, api.SandboxStateRunning, stateTimeout)
	// The old start hook runs.
	waitFile(t, startEnv)
	d.MustRun(t, "stop", sb.Name)

	// The daemon does not start with a relative decision hook path.
	d.Stop(t)
	d.WriteSettings(t, mergeMaps(settings, map[string]any{"decision_hooks": []map[string]any{{"exec": "decide.sh"}}}))
	if err := d.start(); err == nil {
		t.Error("the daemon started with a relative decision hook path")
	} else if !strings.Contains(err.Error(), "decision_hooks[0].exec must be the absolute path of a program") {
		t.Errorf("the daemon did not start, but the error does not tell about the relative path: %v", err)
	}
	if d.Running() {
		d.Stop(t)
	}
	// The cleanup needs a daemon.
	d.WriteSettings(t, settings)
	d.Start(t)
}

// TestHooksOnlyFromSettings checks that only settings.yaml can add a hook:
// the settings API, an environment file, the policy file and the labels
// of a template cannot.
func TestHooksOnlyFromSettings(t *testing.T) {
	dir := hookFolder(t)
	mark := filepath.Join(dir, "marker-ran")
	control := filepath.Join(dir, "control.log")
	marker := writeHook(t, dir, "marker.sh", markerScript, mark, 0o755)
	controlHook := writeHook(t, dir, "control.sh", controlScript, control, 0o755)
	// A hook of the settings shows when the hooks of an event ran.
	d := NewDaemon(t, WithSettings(map[string]any{"hooks": map[string]any{
		"create": []string{controlHook}, "start": []string{controlHook}, "stop": []string{controlHook},
	}}))
	ctx := Context(t)
	noMarker := func(what string) {
		t.Helper()
		if _, err := os.Stat(mark); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the daemon ran a hook that does not come from settings.yaml (%v):\n%s", what, err, readFile(t, mark))
		}
	}

	// The settings API has no hook keys.
	before := readFile(t, d.SettingsPath())
	c := d.Client()
	for _, body := range []string{
		fmt.Sprintf(`{"hooks":{"create":[%q],"start":[%q]}}`, marker, marker),
		fmt.Sprintf(`{"decision_hooks":[{"exec":%q}]}`, marker),
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.BaseURL()+"/v1/system/settings", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := c.HTTPClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		answer, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest || !strings.Contains(string(answer), client.CodeInvalid) {
			t.Errorf("PUT /v1/system/settings %s: HTTP status %d %s, want %d and %s", body, res.StatusCode, answer, http.StatusBadRequest, client.CodeInvalid)
		}
	}
	if after := readFile(t, d.SettingsPath()); after != before {
		t.Errorf("a refused settings update changed settings.yaml:\n%s", after)
	}

	// The policy file has no hook keys. A reload keeps the old policy.
	policyPath := d.Paths.PolicyFile()
	oldPolicy, err := os.ReadFile(policyPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	writeFile(t, policyPath, fmt.Sprintf("default: balanced\ndecision_hooks:\n  - exec: %q\nrules: []\n", marker))
	from := d.logSize()
	d.Reload(t)
	if log := d.logTail(from); !strings.Contains(log, "the old policy stays") || !strings.Contains(log, "unknown key") {
		t.Errorf("the daemon log does not tell about the unknown key of the policy file:\n%s", log)
	}
	if oldPolicy == nil {
		err = os.Remove(policyPath)
	} else {
		err = os.WriteFile(policyPath, oldPolicy, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	d.Reload(t)

	// An environment file has no hook keys, at the top or in a sandbox.
	ws := NewWorkspace(t)
	envName := UniqueName("envhook")
	d.CleanupSandbox(t, envName)
	sandbox := fmt.Sprintf("  web:\n    agent: shell\n    name: %s\n    template: %q\n    mode: mountless\n", envName, Template())
	for i, doc := range []string{
		fmt.Sprintf("version: 1\nhooks:\n  create: [%q]\nsandboxes:\n%s", marker, sandbox),
		fmt.Sprintf("version: 1\ndecision_hooks:\n  - exec: %q\nsandboxes:\n%s", marker, sandbox),
		fmt.Sprintf("version: 1\nsandboxes:\n%s    hooks:\n      start: [%q]\n", sandbox, marker),
	} {
		file := filepath.Join(ws, fmt.Sprintf("sandpit-%d.yaml", i))
		writeFile(t, file, doc)
		r := d.Run(t, "env", "up", "--yes", "-f", file)
		if r.Code == 0 || !strings.Contains(r.Stderr, "unknown key") || !strings.Contains(r.Stderr, "hooks") {
			t.Errorf("env up with a hook key: want a failure that names the unknown key: %s", r)
		}
	}
	if sb, err := d.get(envName); err == nil {
		t.Errorf("env up made the sandbox %s from a file with a hook key", sb.Name)
	}

	// The labels of a template cannot add a hook.
	ref, norm := d.saveRef(t, "hooklabels")
	tag, err := name.NewTag(ref)
	if err != nil {
		t.Fatal(err)
	}
	img := d.importSource(t, "hooks")
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	for _, k := range []string{"io.sandpit.hooks.create", "io.sandpit.hooks.start", "io.sandpit.hooks.stop",
		"io.sandpit.decision_hooks", "io.sandpit.hook", "io.sandpit.agent.hooks"} {
		cfg.Config.Labels[k] = marker
	}
	if img, err = mutate.ConfigFile(img, cfg); err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(tarball.Write(tag, img, pw)) }()
	tpl := d.importWait(t, pr, client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatDockerArchive})
	if tpl.Labels == nil || (*tpl.Labels)["io.sandpit.hooks.create"] != marker {
		t.Fatalf("the imported template has no hook labels: %+v", tpl)
	}
	sbName := d.runSaved(t, norm)
	// A decision hook of a label would decide this name at DNS time.
	d.wantNXDOMAIN(t, sbName, "example.com")
	d.MustRun(t, "stop", sbName)
	d.MustRun(t, "start", sbName)
	d.WaitState(t, sbName, api.SandboxStateRunning, stateTimeout)
	d.MustRun(t, "stop", sbName)
	// The hooks of an event run in order, so when the control hook has
	// run for each event, a hook of a label would have run too.
	Poll(t, hookTimeout, "the control hook runs for each event", func() error {
		data, err := os.ReadFile(control)
		if err != nil {
			return err
		}
		for _, ev := range []string{"create", "start", "stop"} {
			if strings.Count(string(data), ev+" "+sbName+"\n") < map[string]int{"create": 1, "start": 2, "stop": 2}[ev] {
				return fmt.Errorf("no %s line for %s yet:\n%s", ev, sbName, data)
			}
		}
		return nil
	})
	noMarker("template labels")
	noMarker("the settings API, the policy file and the environment files")
}
