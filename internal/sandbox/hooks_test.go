package sandbox

import (
	"log/slog"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
)

// shellVars are variables that /bin/sh can add to the environment of a
// command that it runs.
var shellVars = map[string]bool{"PWD": true, "OLDPWD": true, "SHLVL": true, "_": true}

// TestHookEnvAllowList checks that a lifecycle hook gets only the
// variables of the allow-list and the SANDPIT_* variables of the event.
func TestHookEnvAllowList(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("shell scripts need a Unix host")
	}
	t.Setenv("SANDPIT_TEST_SECRET", "sk-hook-canary")
	t.Setenv("HTTPS_PROXY", "http://user:proxy-canary@proxy.example:3128")
	t.Setenv("GITHUB_TOKEN", "ghp_hook_canary")
	t.Setenv("LANG", "en_GB.UTF-8")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/4242")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/run/user/4242/bus")
	te := newTestEnv(t)
	dir := realTempDir(t)
	out := filepath.Join(dir, "env")
	script := filepath.Join(dir, "env.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nenv > "+out+".tmp && mv "+out+".tmp "+out+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	te.setSettings(func(s *config.Settings) { s.Hooks.Create = []string{script} })
	ws := workspaceDir(t, "hookenv")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws})
	eventually(t, "hook output", func() bool {
		_, err := os.Stat(out)
		return err == nil
	})
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "LANG": true, "LC_ALL": true, "TZ": true, "TMPDIR": true,
		"XDG_RUNTIME_DIR": true, "DBUS_SESSION_BUS_ADDRESS": true}
	got := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		k, v, _ := strings.Cut(line, "=")
		got[k] = v
		if !allowed[k] && !shellVars[k] && !strings.HasPrefix(k, "SANDPIT_") {
			t.Errorf("the hook got the variable %s", k)
		}
	}
	for _, canary := range []string{"sk-hook-canary", "proxy-canary", "ghp_hook_canary"} {
		if strings.Contains(string(b), canary) {
			t.Errorf("the hook got a secret of the daemon environment: %s", canary)
		}
	}
	want := map[string]string{
		"SANDPIT_HOOK":         "lifecycle",
		"SANDPIT_EVENT":        "create",
		"SANDPIT_SANDBOX_ID":   sb.ID,
		"SANDPIT_SANDBOX_NAME": sb.Name,
		"SANDPIT_AGENT":        "shell",
		"SANDPIT_WORKSPACE":    ws,
		"SANDPIT_BACKEND":      sb.Backend,
		"LANG":                 "en_GB.UTF-8",
		// A hook can send a desktop notification on the session bus.
		"XDG_RUNTIME_DIR":          "/run/user/4242",
		"DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/4242/bus",
	}
	if sb.Backend == "" {
		t.Error("the sandbox has no backend")
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s=%q, want %q", k, got[k], v)
		}
	}
	for k := range got {
		if strings.HasPrefix(k, "SANDPIT_") && want[k] == "" {
			t.Errorf("the hook got the variable %s of the daemon environment", k)
		}
	}
}

// TestHookUnsafe checks that a lifecycle hook that is not safe to run
// never runs, and that the log tells why.
func TestHookUnsafe(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the test uses Unix modes")
	}
	var logs syncBuffer
	te := newTestEnv(t, func(_ *testEnv, o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	})
	dir := realTempDir(t)
	ran := filepath.Join(dir, "ran")
	write := func(name string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho "+name+" >> "+ran+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	open := write("open.sh", 0o777)
	group := write("group.sh", 0o775)
	safe := write("safe.sh", 0o755)
	link := filepath.Join(dir, "link.sh")
	if err := os.Symlink(safe, link); err != nil {
		t.Fatal(err)
	}
	te.setSettings(func(s *config.Settings) {
		s.Hooks.Create = []string{open, group, filepath.Join(dir, "missing.sh"), link}
	})
	te.create(CreateRequest{Agent: "shell"})
	eventually(t, "the safe hook", func() bool {
		b, _ := os.ReadFile(ran)
		return strings.Contains(string(b), "safe.sh")
	})
	eventually(t, "the log lines", func() bool {
		return strings.Count(logs.String(), "lifecycle hook skipped: the program is not safe to run") == 3
	})
	b, _ := os.ReadFile(ran)
	if got := strings.TrimSpace(string(b)); got != "safe.sh" {
		t.Errorf("the hooks that ran: %q", got)
	}
	l := logs.String()
	for _, want := range []string{open + " (mode 0777)", group + " (mode 0775)", "chmod go-w"} {
		if !strings.Contains(l, want) {
			t.Errorf("the log has no %q:\n%s", want, l)
		}
	}
}
