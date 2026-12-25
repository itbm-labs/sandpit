//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of the commands for the daily work with sandboxes: update,
// restart, logs, stats, --all and the restart policy.

const gib = int64(1) << 30

// TestUpdateAndRestart checks sandpit update for a sandbox that runs: the
// new settings wait for the next start, sandpit restart applies them, and
// the disk of the sandbox stays. On a microVM backend, the file system of
// the guest grows with the disk.
func TestUpdateAndRestart(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t), "--cpus", "1", "--disk", "2GiB")
	// The home folder is on the disk of the sandbox. A daemon with no root runs
	// the command as a user that cannot write to /root.
	d.Sh(t, sb.Name, "echo kept > ~/update.txt")
	size := rootSize(t, d, sb.Name)
	extra := NewWorkspace(t)
	writeFile(t, filepath.Join(extra, "extra.txt"), "from the host\n")

	r := d.MustRun(t, "update", sb.Name, "--cpus", "2", "--disk", "4GiB", "--env", "E2E_UPDATE=yes",
		"--mount", extra+":/e2e-extra:ro", "--idle-timeout", "2h")
	if !strings.Contains(r.Stderr, "sandpit restart "+sb.Name) {
		t.Errorf("update does not tell how to apply the settings: %s", r)
	}
	got := d.Inspect(t, sb.Name)
	switch p := got.Pending; {
	case p == nil || p.Resources == nil || p.Resources.Cpus == nil || *p.Resources.Cpus != 2:
		t.Errorf("the update does not wait for the next start: %+v", p)
	case p.Env == nil || !slices.Equal(*p.Env, []string{"E2E_UPDATE"}):
		t.Errorf("pending environment: %v", p.Env)
	}
	if got.IdleTimeoutSeconds == nil || *got.IdleTimeoutSeconds != 7200 {
		t.Errorf("the idle timeout did not apply at once: %v", got.IdleTimeoutSeconds)
	}
	if out := d.Sh(t, sb.Name, "echo [$E2E_UPDATE]; ls /e2e-extra 2>/dev/null || echo none"); out != "[]\nnone\n" {
		t.Errorf("the running sandbox has the new settings: %q", out)
	}

	r = d.MustRun(t, "restart", "-t", "2", sb.Name)
	if !strings.Contains(r.Stdout, sb.Name) {
		t.Errorf("restart output: %s", r)
	}
	got = d.Inspect(t, sb.Name)
	if got.State != api.SandboxStateRunning || got.Pending != nil {
		t.Errorf("after the restart: state %s, pending %+v", got.State, got.Pending)
	}
	if c, b := got.Resources.Cpus, got.Resources.DiskBytes; c == nil || *c != 2 || b == nil || *b != 4*gib {
		t.Errorf("resources after the restart: %+v", got.Resources)
	}
	out := d.Sh(t, sb.Name, "cat ~/update.txt; echo $E2E_UPDATE; cat /e2e-extra/extra.txt")
	if out != "kept\nyes\nfrom the host\n" {
		t.Errorf("the sandbox after the restart gave %q", out)
	}
	if Backend() != backendGVisor {
		if after := rootSize(t, d, sb.Name); after < size+gib {
			t.Errorf("the file system of the guest has %d bytes, and it had %d before the disk grew from 2 GiB to 4 GiB", after, size)
		}
		if r := d.Run(t, "update", sb.Name, "--disk", "3GiB"); r.Code == 0 || !strings.Contains(r.Stderr, "cannot get smaller") {
			t.Errorf("update made the disk of a microVM smaller: %s", r)
		}
	}
}

// rootSize returns the size of the root file system that the guest sees.
func rootSize(t *testing.T, d *Daemon, name string) int64 {
	t.Helper()
	f := strings.Fields(d.Sh(t, name, "df -Pk / | tail -n 1"))
	if len(f) < 2 {
		t.Fatalf("df in the guest gave %q", f)
	}
	n, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil {
		t.Fatalf("df in the guest gave %q: %v", f, err)
	}
	return n * 1024
}

// TestLogs checks sandpit logs: the text of the agent session with no
// control characters, the log of the helper process, --follow until the
// sandbox stops, and the logs of a stopped sandbox.
func TestLogs(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, "")
	tm := d.StartTerm(t, "attach", sb.Name)
	tm.Expect("Press Ctrl-P Ctrl-Q to detach.", termTimeout)
	follow := d.StartTerm(t, "logs", "--follow", "--source", "agent", sb.Name)
	tm.Send(`printf '\033[31m%s-%s\033[0m\n' e2e $((40+2))` + "\n")
	follow.Expect("e2e-42", termTimeout)

	check := func(when string) {
		t.Helper()
		Poll(t, 30*time.Second, "the logs "+when, func() error {
			r := d.MustRun(t, "logs", "--source", "agent", sb.Name)
			if !slices.Contains(strings.Split(r.Stdout, "\n"), "e2e-42") {
				return fmt.Errorf("the logs have no line e2e-42: %s", r)
			}
			if strings.ContainsAny(r.Stdout, "\x1b\r\a") {
				return fmt.Errorf("the logs have control characters: %q", r.Stdout)
			}
			return nil
		})
		if r := d.MustRun(t, "logs", "--source", "helper", sb.Name); strings.TrimSpace(r.Stdout) == "" {
			t.Errorf("%s: the helper has no log: %s", when, r)
		}
		if r := d.MustRun(t, "logs", "--tail", "1", "--source", "helper", sb.Name); strings.Count(r.Stdout, "\n") != 1 {
			t.Errorf("%s: logs --tail 1: %s", when, r)
		}
	}
	check("of a running sandbox")
	d.MustRun(t, "stop", "-t", "1", sb.Name)
	if code := follow.Wait(termTimeout); code != 0 {
		t.Errorf("logs --follow gave exit code %d when the sandbox stopped", code)
	}
	check("of a stopped sandbox")
}

// TestStatsCommand checks sandpit stats --no-stream for a running sandbox.
func TestStatsCommand(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, "")
	Poll(t, statsTimeout, "stats has the memory of the sandbox", func() error {
		r := d.MustRun(t, "stats", "--no-stream", "--json", sb.Name)
		var list []struct {
			Name        string   `json:"name"`
			CPUPercent  *float64 `json:"cpu_percent"`
			MemoryBytes *int64   `json:"memory_usage_bytes"`
		}
		if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil || len(list) != 1 || list[0].Name != sb.Name {
			return fmt.Errorf("stats JSON: %v: %s", err, r)
		}
		if list[0].MemoryBytes == nil || *list[0].MemoryBytes == 0 {
			return errors.New("the sandbox has no memory use")
		}
		return nil
	})
	if row := tableRow(d.MustRun(t, "stats", "--no-stream").Stdout, sb.Name); len(row) < 4 {
		t.Errorf("stats row: %q", row)
	}
}

// TestAllAndRestartPolicy checks stop --all, start --all and rm --all, and
// that a daemon starts a sandbox with --restart unless-stopped again after
// a power cut.
func TestAllAndRestartPolicy(t *testing.T) {
	d := NewDaemon(t)
	again := d.CreateShell(t, "", "--restart", "unless-stopped")
	plain := d.CreateShell(t, "")
	both := []api.Sandbox{again, plain}

	d.MustRun(t, "stop", "--all", "-t", "1")
	for _, sb := range both {
		d.WaitState(t, sb.Name, api.SandboxStateStopped, stateTimeout)
	}
	// ls tells about the sandboxes that it hides.
	if r := d.MustRun(t, "ls"); tableRow(r.Stdout, plain.Name) != nil || !strings.Contains(r.Stderr, "ls -a") {
		t.Errorf("ls with stopped sandboxes: %s", r)
	}
	d.MustRun(t, "start", "--all")
	for _, sb := range both {
		d.WaitState(t, sb.Name, api.SandboxStateRunning, stateTimeout)
	}

	// A power cut: the daemon and the processes of the sandboxes end.
	d.Kill(t)
	for _, sb := range both {
		dir := d.Paths.SandboxRuntimeDir(sb.Id) + string(filepath.Separator)
		killProcesses(processesWith(dir))
		if left := waitNoProcesses(dir, processTimeout); len(left) > 0 {
			t.Fatalf("processes of %s are left:\n%s", sb.Name, formatProcs(left))
		}
	}
	d.Start(t)
	d.WaitState(t, again.Name, api.SandboxStateRunning, stateTimeout)
	if s := d.Inspect(t, plain.Name); s.State != api.SandboxStateStopped {
		t.Errorf("a sandbox with no restart policy is %s after the power cut", s.State)
	}

	// With no terminal, rm --all needs --force.
	if r := d.Run(t, "rm", "--all"); r.Code == 0 || len(listJSON(t, d, "-a")) != 2 {
		t.Errorf("rm --all with no question: %s", r)
	}
	d.MustRun(t, "rm", "--all", "--force")
	if list := listJSON(t, d, "-a"); len(list) != 0 {
		t.Errorf("after rm --all: %+v", list)
	}
}
