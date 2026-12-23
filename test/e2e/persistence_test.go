//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// pids returns the process IDs of the long-running host processes of a
// sandbox. It leaves out the short "sandpit-vmm connect" processes that a
// rootless daemon starts for each guest connection.
func pids(d *Daemon, id string) []int {
	var out []int
	for _, p := range processesWith(d.Paths.SandboxRuntimeDir(id) + "/") {
		if !strings.Contains(p.cmdline, " connect ") {
			out = append(out, p.pid)
		}
	}
	slices.Sort(out)
	return out
}

// TestDaemonRestart checks that running sandboxes keep running when the
// daemon stops, and that a new daemon takes control of them again.
func TestDaemonRestart(t *testing.T) {
	d := NewDaemon(t)
	ws := NewWorkspace(t)
	running := d.CreateShell(t, ws)
	stopped := d.CreateShell(t, "")
	d.MustRun(t, "stop", "-t", "1", stopped.Name)
	d.Sh(t, running.Name, "echo before > /tmp/marker")
	// A detached command that runs during the restart.
	d.MustRun(t, "exec", "-d", running.Name, "--", "sh", "-c", "for i in $(seq 1 600); do echo $i > /tmp/counter; sleep 0.1; done")
	before := pids(d, running.Id)
	if len(before) == 0 {
		t.Fatal("the running sandbox has no host processes")
	}

	for _, how := range []string{"SIGTERM", "SIGKILL"} {
		t.Run(how, func(t *testing.T) {
			if how == "SIGTERM" {
				d.Stop(t)
			} else {
				d.Kill(t)
			}
			// The sandbox runs with no daemon.
			if now := pids(d, running.Id); !slices.Equal(now, before) {
				t.Errorf("the processes of the sandbox changed when the daemon stopped: %v, then %v", before, now)
			}
			if r := d.Run(t, "ls"); r.Code != 125 {
				t.Errorf("ls with no daemon: %s", r)
			}
			d.Start(t)

			sb := d.WaitState(t, running.Name, api.SandboxStateRunning, stateTimeout)
			if sb.Id != running.Id {
				t.Errorf("the sandbox has a new ID: %s, was %s", sb.Id, running.Id)
			}
			if now := pids(d, running.Id); !slices.Equal(now, before) {
				t.Errorf("the processes of the sandbox changed after the restart: %v, then %v", before, now)
			}
			if out := d.Sh(t, running.Name, "cat /tmp/marker && echo after"); out != "before\nafter\n" {
				t.Errorf("exec after the restart: %q", out)
			}
			// The detached command still runs: its counter grows.
			c1 := d.Sh(t, running.Name, "cat /tmp/counter")
			Poll(t, 30*time.Second, "the counter of the detached command grows", func() error {
				if c2 := d.Sh(t, running.Name, "cat /tmp/counter"); c2 == c1 {
					return fmt.Errorf("the counter stays at %s", strings.TrimSpace(c2))
				}
				return nil
			})
			if s := d.Inspect(t, running.Name).AgentSession; s == nil || !s.Running {
				t.Errorf("the agent session does not run after the restart: %+v", s)
			}
			// The stopped sandbox stays stopped.
			if s := d.Inspect(t, stopped.Name); s.State != api.SandboxStateStopped {
				t.Errorf("the stopped sandbox is %s after the restart", s.State)
			}
		})
		if t.Failed() {
			return
		}
	}

	// The stopped sandbox starts, and a stop and remove work.
	d.MustRun(t, "start", stopped.Name)
	if out := d.Sh(t, stopped.Name, "echo ok"); out != "ok\n" {
		t.Errorf("exec in the sandbox that was stopped: %q", out)
	}
	d.MustRun(t, "stop", "-t", "1", running.Name)
	if left := waitNoProcesses(d.Paths.SandboxRuntimeDir(running.Id)+"/", processTimeout); len(left) > 0 {
		t.Errorf("processes are left after a stop:\n%s", formatProcs(left))
	}
}

// TestStopStartKeepsDisk checks that files on the sandbox disk (not in the
// workspace) stay after a stop and a start, also as root in the guest.
func TestStopStartKeepsDisk(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	d.Sh(t, sb.Name, "mkdir -p $HOME/data && echo home > $HOME/data/f")
	if r := d.Run(t, "exec", "-u", "root", sb.Name, "--", "sh", "-c", "mkdir -p /opt/e2e && echo root > /opt/e2e/f && echo 'e2e:x:4242:4242::/tmp:/bin/sh' >> /etc/passwd"); r.Code != 0 {
		t.Fatalf("%s", r)
	}
	d.MustRun(t, "stop", "-t", "1", sb.Name)
	d.WaitState(t, sb.Name, api.SandboxStateStopped, stateTimeout)
	d.MustRun(t, "start", sb.Name)
	if out := d.Sh(t, sb.Name, "cat $HOME/data/f /opt/e2e/f; grep -c ^e2e: /etc/passwd"); out != "home\nroot\n1\n" {
		t.Errorf("after a stop and a start: %q", out)
	}
	// A second cycle, with the default stop timeout of the API.
	d.MustRun(t, "stop", sb.Name)
	d.MustRun(t, "start", sb.Name)
	if out := d.Sh(t, sb.Name, "cat /opt/e2e/f"); out != "root\n" {
		t.Errorf("after a second stop and start: %q", out)
	}
}

// TestStopTermsAllProcesses checks that a stop gives SIGTERM and the stop
// timeout to each process of the guest, not only to the exec leaders: here
// a background process of an exec that exited, as with "server &".
func TestStopTermsAllProcesses(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	sb := d.CreateShell(t, ws)
	slow := filepath.Join(ws, "slow.sh")
	writeFile(t, slow, "#!/bin/sh\ntrap 'sleep 1; echo done > \"$1\"; exit 0' TERM\ntouch \"$1.up\"\nwhile :; do sleep 0.1; done\n")
	if err := os.Chmod(slow, 0o755); err != nil {
		t.Fatal(err)
	}
	bg := filepath.Join(ws, "bg")
	d.MustRun(t, "exec", sb.Name, "--", "sh", "-c", `"$0" "$1" >/dev/null 2>&1 &`, slow, bg)
	deadline := time.Now().Add(time.Minute)
	for {
		if _, err := os.Stat(bg + ".up"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the background process did not start")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The interactive shell of the agent session ignores SIGTERM, so the
	// stop takes the whole timeout.
	d.MustRun(t, "stop", "-t", "5", sb.Name)
	if got, err := os.ReadFile(bg); err != nil || string(got) != "done\n" {
		t.Errorf("the background process did not stop after SIGTERM: %q, %v", got, err)
	}
}

// TestMountlessKeepsFiles checks that the files of a mountless sandbox stay
// on its disk.
func TestMountlessKeepsFiles(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, "")
	d.Sh(t, sb.Name, "echo kept > notes.txt")
	d.MustRun(t, "stop", "-t", "1", sb.Name)
	d.MustRun(t, "start", sb.Name)
	if out := d.Sh(t, sb.Name, "cat /home/agent/workspace/notes.txt"); out != "kept\n" {
		t.Errorf("after a stop and a start: %q", out)
	}
}
