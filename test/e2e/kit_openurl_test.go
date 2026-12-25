//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of open-url@1 and auto-restart@1.

const (
	// kitURLHelper is the xdg-open helper of open-url@1 in the guest.
	kitURLHelper = "/run/sandpit-browser/bin/xdg-open"
	// The output files of the hooks of the open-url kit.
	kitURLInstallOut = "/var/tmp/openurl-install.out"
	kitURLStartupOut = "/var/tmp/openurl-startup.out"
	// kitRestartLog gets one line at each run of the startup hook of the
	// auto-restart kits.
	kitRestartLog = "/var/tmp/autorestart.log"
)

// kitURLHook returns a hook that writes BROWSER, the xdg-open of the PATH
// and the result of a URL to the file out.
func kitURLHook(out string) spec.CommandLine {
	return spec.CommandLine{"/bin/sh", "-c",
		`out=$1; { echo "browser=$BROWSER"; echo "xdg=$(command -v xdg-open)"; "$BROWSER" "https://example.invalid/hook" && echo opened; } > "$out" 2>&1`,
		"sh", out}
}

// openWith opens the URL u with the command cmd ("$BROWSER" or xdg-open)
// in the sandbox name.
func openWith(t *testing.T, d *Daemon, name, cmd string, u ...string) Result {
	t.Helper()
	return d.Exec(t, name, append([]string{"sh", "-c", "exec " + cmd + ` "$@"`, "sh"}, u...)...)
}

// recordingOpener writes a program that records its arguments, one line
// for each call, as "N:ARG1". It returns the program and its log.
func recordingOpener(t *testing.T) (prog, log string) {
	t.Helper()
	dir := t.TempDir()
	prog = filepath.Join(dir, "opener")
	log = filepath.Join(dir, "opened.log")
	script := "#!/bin/sh\nprintf '%s:%s\\n' \"$#\" \"$1\" >> " + log + "\n"
	if err := os.WriteFile(prog, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return prog, log
}

// opened returns the lines of the log of the recording opener.
func opened(t *testing.T, log string) []string {
	t.Helper()
	b, err := os.ReadFile(log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// TestKitOpenURL checks open-url@1 on a real sandbox, with the probes of
// the open-url@1 suite of the kit specification:
//
//   - The hooks that declare BROWSER, the workload and each exec get
//     BROWSER, the absolute path of an executable helper, and xdg-open on
//     the PATH. The install hooks can use it.
//   - With open_url_isolated, http and https URLs succeed through both
//     commands and open nothing on the host. A call with no URL or with
//     two URLs fails, and each URL that is not a web URL that Sandpit can
//     open fails.
//   - The budget stops the URLs of a sandbox.
//   - With no isolation, the program of oauth.open_command gets the URL
//     as one argument. The daemon log has no path and no query of a URL.
func TestKitOpenURL(t *testing.T) {
	prog, openLog := recordingOpener(t)
	d := NewDaemon(t, WithSettings(map[string]any{"oauth": map[string]any{"open_command": []string{prog}}}))
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()

	ref := newRuntimeKit(t, d, e2eKit{caps: []spec.Capability{
		e2eCap(t, "open-url@1", false),
		lifecycleRequest(t, spec.Lifecycle{
			Install: []spec.InstallHook{{Command: kitURLHook(kitURLInstallOut), Env: []string{"BROWSER"}}},
			Startup: []spec.StartupHook{{Command: kitURLHook(kitURLStartupOut), Env: []string{"BROWSER"}}},
		}),
	}}, nil, nil)
	refs := []api.KitRefArgs{{Ref: ref}}
	if _, err := d.Client().PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}

	t.Run("isolated", func(t *testing.T) {
		name := UniqueName("kiturl")
		isolated, budget := true, 28
		if err := createContextSandbox(ctx, t, d, name, &api.KitOptions{OpenUrlIsolated: &isolated, OpenUrlBudget: &budget}, refs...); err != nil {
			t.Fatalf("create a sandbox with open-url@1: %v", err)
		}
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)

		hookOut := "browser=" + kitURLHelper + "\nxdg=" + kitURLHelper + "\nopened\n"
		guestHas(t, d, name, kitURLInstallOut, hookOut)
		guestHas(t, d, name, kitURLStartupOut, hookOut)
		if out := d.Sh(t, name, `echo "$BROWSER"; command -v xdg-open; test -x "$BROWSER" && echo executable`); out != kitURLHelper+"\n"+kitURLHelper+"\nexecutable\n" {
			t.Errorf("the helper of an exec: %q", out)
		}

		for _, cmd := range []string{`"$BROWSER"`, "xdg-open"} {
			for _, u := range []string{"http://example.invalid/accepted", "https://example.invalid/accepted"} {
				if r := openWith(t, d, name, cmd, u); r.Code != 0 {
					t.Errorf("%s %s: %s", cmd, u, r)
				}
			}
			if r := openWith(t, d, name, cmd); r.Code == 0 {
				t.Errorf("%s with no URL worked", cmd)
			}
			if r := openWith(t, d, name, cmd, "https://example.invalid/a", "https://example.invalid/b"); r.Code == 0 {
				t.Errorf("%s with two URLs worked", cmd)
			}
			for _, u := range []string{
				"file:///tmp/example", "/tmp/example", "mailto:user@example.invalid", "https://",
				"https://user:password@example.invalid/", "https://example.invalid/a b", `https://example.invalid/\path`,
				"https://example.invalid/a\tb", "https://example.invalid/a\nb", "https://example.invalid/\001",
			} {
				if r := openWith(t, d, name, cmd, u); r.Code == 0 {
					t.Errorf("%s %q worked", cmd, u)
				}
			}
		}
		if r := openWith(t, d, name, `"$BROWSER"`, "https://user:password@example.invalid/"); !strings.Contains(r.Stderr, "user name or a password") {
			t.Errorf("the answer for a URL with a password: %s", r)
		}

		// The hooks and the probes used 20 URLs of the budget of 28. The
		// limiter adds one URL each 12 seconds.
		refused := false
		for i := 0; i < 28 && !refused; i++ {
			r := openWith(t, d, name, `"$BROWSER"`, "https://example.invalid/budget")
			if r.Code != 0 {
				if !strings.Contains(r.Stderr, "too many URLs") {
					t.Fatalf("a URL in the budget failed: %s", r)
				}
				refused = true
			}
		}
		if !refused {
			t.Error("the budget did not stop the URLs")
		}
		if got := opened(t, openLog); len(got) != 0 {
			t.Errorf("isolated URLs opened on the host: %q", got)
		}
	})

	t.Run("host", func(t *testing.T) {
		name := UniqueName("kiturlhost")
		if err := createContextSandbox(ctx, t, d, name, nil, refs...); err != nil {
			t.Fatalf("create a sandbox with open-url@1: %v", err)
		}
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
		guestHas(t, d, name, kitURLStartupOut, "opened\n")
		const secretURL = "https://example.invalid/kit-url-secret-path?code=kit-url-secret-code#kit-url-secret-fragment"
		if r := openWith(t, d, name, "xdg-open", secretURL); r.Code != 0 {
			t.Fatalf("xdg-open: %s", r)
		}
		if r := openWith(t, d, name, `"$BROWSER"`, "HTTP://LOCALHOST:8080/cb"); r.Code != 0 {
			t.Fatalf("$BROWSER: %s", r)
		}
		var got []string
		Poll(t, 30*time.Second, "the host opener gets the URLs", func() error {
			got = opened(t, openLog)
			if len(got) < 4 {
				return fmt.Errorf("the host opener got %q", got)
			}
			return nil
		})
		want := []string{"1:https://example.invalid/hook", "1:https://example.invalid/hook", "1:" + secretURL, "1:http://localhost:8080/cb"}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("the host opener got %q, want %q", got, want)
		}
		if log := d.Log(); strings.Contains(log, "kit-url-secret") {
			t.Error("the daemon log has a part of a URL")
		}
	})
}

// TestKitAutoRestart checks auto-restart@1: when the daemon and the
// sandboxes stop as at a power cut, the new daemon starts the sandbox
// with auto-restart@1 again, and its startup hook runs again. A sandbox
// that the user stopped, and a sandbox with no auto-restart@1, stay
// stopped.
func TestKitAutoRestart(t *testing.T) {
	d := NewDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()

	hook := spec.Lifecycle{Startup: []spec.StartupHook{{Command: spec.CommandLine{"/bin/sh", "-c", "echo started >> " + kitRestartLog}}}}
	auto := newRuntimeKit(t, d, e2eKit{caps: []spec.Capability{e2eCap(t, "auto-restart@1", false), lifecycleRequest(t, hook)}}, nil, nil)
	plain := newRuntimeKit(t, d, e2eKit{version: "1.0.1", caps: []spec.Capability{lifecycleRequest(t, hook)}}, nil, nil)
	for _, ref := range []string{auto, plain} {
		if _, err := d.Client().PutKitGrant(ctx, api.KitGrantRequest{Kits: []api.KitRefArgs{{Ref: ref}}}); err != nil {
			t.Fatalf("PutKitGrant: %v", err)
		}
	}
	names := map[string]string{"auto": UniqueName("kitauto"), "plain": UniqueName("kitplain"), "stopped": UniqueName("kitstopped")}
	refOf := map[string]string{"auto": auto, "plain": plain, "stopped": auto}
	ids := map[string]string{}
	for _, k := range []string{"auto", "plain", "stopped"} {
		if err := createContextSandbox(ctx, t, d, names[k], nil, api.KitRefArgs{Ref: refOf[k]}); err != nil {
			t.Fatalf("create %s: %v", k, err)
		}
		d.WaitState(t, names[k], api.SandboxStateRunning, stateTimeout)
		pollGuestFile(t, d, names[k], kitRestartLog, "started\n")
		ids[k] = d.Inspect(t, names[k]).Id
		// The kernel of a microVM keeps new data in its memory for some
		// seconds, and a power cut loses it, as on a real computer. The
		// test compares the log before and after the cut, so the guest
		// writes the log to its disk first.
		d.Sh(t, names[k], "sync")
	}
	d.MustRun(t, "stop", "-t", "1", names["stopped"])
	d.WaitState(t, names["stopped"], api.SandboxStateStopped, stateTimeout)

	// A power cut: the daemon and the processes of the sandboxes end.
	d.Kill(t)
	for _, k := range []string{"auto", "plain"} {
		dir := d.Paths.SandboxRuntimeDir(ids[k]) + "/"
		killProcesses(processesWith(dir))
		if left := waitNoProcesses(dir, processTimeout); len(left) > 0 {
			t.Fatalf("processes of %s are left:\n%s", k, formatProcs(left))
		}
	}
	d.Start(t)

	d.WaitState(t, names["auto"], api.SandboxStateRunning, stateTimeout)
	pollGuestFile(t, d, names["auto"], kitRestartLog, "started\nstarted\n")
	// The daemon writes the message after the start, and the guest can run
	// its hook before that.
	Poll(t, 10*time.Second, "the message about the start in the daemon log", func() error {
		for line := range strings.Lines(d.Log()) {
			if strings.Contains(line, "started the sandbox again") && strings.Contains(line, names["auto"]) {
				return nil
			}
		}
		return errors.New("the daemon log does not tell about the start")
	})
	for _, k := range []string{"plain", "stopped"} {
		if s := d.Inspect(t, names[k]); s.State != api.SandboxStateStopped {
			t.Errorf("sandbox %s is %s after the restart, want stopped", k, s.State)
		}
	}

	// A sandbox that the user stopped stays stopped at the next restart.
	d.MustRun(t, "stop", "-t", "1", names["auto"])
	d.WaitState(t, names["auto"], api.SandboxStateStopped, stateTimeout)
	d.Restart(t)
	time.Sleep(5 * time.Second)
	if s := d.Inspect(t, names["auto"]); s.State != api.SandboxStateStopped {
		t.Errorf("a stopped sandbox with auto-restart@1 is %s after a restart", s.State)
	}
}
