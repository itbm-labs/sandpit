//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The file event tests watch the workspace in the guest with BusyBox
// inotifyd. inotifyd prints one line for each event: the event letters, a
// tab and the watched path. An event of an entry in a watched folder also
// has a tab and the name of the entry. The letters are e (IN_ATTRIB), w
// (IN_CLOSE_WRITE) and r (IN_OPEN). The guest gets these events only from
// the replay of the daemon: gVisor gives no guest event for a host change.

const (
	// replayTimeout limits the wait for a replayed event.
	replayTimeout = 30 * time.Second
	// quietTime is the time that a check for no events waits.
	quietTime = 3 * time.Second
)

// inotifyLog is the output file of inotifyd in a sandbox.
type inotifyLog struct {
	d    *Daemon
	name string
	path string
}

// startInotifyd starts inotifyd in the sandbox with the watches (each one
// PATH:MASK) and returns its output file.
func startInotifyd(t *testing.T, d *Daemon, name string, watches ...string) inotifyLog {
	t.Helper()
	l := inotifyLog{d: d, name: name, path: "/tmp/inotifyd-" + strconv.FormatInt(time.Now().UnixNano(), 36) + ".log"}
	args := append([]string{"exec", "-d", name, "--", "sh", "-c", `out="$1"; shift; exec inotifyd - "$@" >"$out" 2>&1`, "sh", l.path}, watches...)
	d.MustRun(t, args...)
	// inotifyd makes the file at once, and writes an error to it when a
	// watch fails.
	Poll(t, replayTimeout, "inotifyd starts", func() error {
		r := d.Exec(t, name, "sh", "-c", `test -f "$1" && pidof inotifyd >/dev/null && cat "$1"`, "sh", l.path)
		if r.Code != 0 {
			return fmt.Errorf("inotifyd does not run: %s", r)
		}
		if strings.Contains(r.Stdout, "inotifyd:") {
			t.Fatalf("inotifyd failed: %s", r.Stdout)
		}
		return nil
	})
	return l
}

// lines returns the lines of the output file.
func (l inotifyLog) lines(t *testing.T) []string {
	t.Helper()
	out := l.d.shArgs(t, l.name, `cat "$1"`, l.path)
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n")
}

// linesFrom returns the lines of the output file after the first from.
func (l inotifyLog) linesFrom(t *testing.T, from int) []string {
	t.Helper()
	ls := l.lines(t)
	if len(ls) == 1 && ls[0] == "" {
		ls = nil
	}
	if from > len(ls) {
		return nil
	}
	return ls[from:]
}

// count returns the number of lines in the output file.
func (l inotifyLog) count(t *testing.T) int {
	t.Helper()
	return len(l.linesFrom(t, 0))
}

// wait waits until the lines after the first from have each line of want.
func (l inotifyLog) wait(t *testing.T, from int, what string, want ...string) []string {
	t.Helper()
	var got []string
	Poll(t, replayTimeout, what, func() error {
		got = l.linesFrom(t, from)
		for _, w := range want {
			if !slices.Contains(got, w) {
				return fmt.Errorf("no line %q in the guest events %q", w, got)
			}
		}
		return nil
	})
	return got
}

// waitReplay writes new files with the prefix in the host folder dir until
// the guest gets an event of one of them, so that the replay is ready. The
// output file must watch dir.
func (l inotifyLog) waitReplay(t *testing.T, dir, prefix string) {
	t.Helper()
	n := 0
	Poll(t, replayTimeout, "the replay of host file events starts", func() error {
		n++
		writeFile(t, filepath.Join(dir, prefix+"-"+strconv.Itoa(n)), "ready\n")
		for _, line := range l.linesFrom(t, 0) {
			if strings.Contains(line, "\t"+prefix+"-") {
				return nil
			}
		}
		return errors.New("no replayed event yet")
	})
}

// shArgs runs script with "sh -c SCRIPT sh ARGS..." in the sandbox, so that
// the script gets the paths as arguments and not in its text. It fails the
// test when the exit code is not 0, and returns the stdout.
func (d *Daemon) shArgs(t *testing.T, name, script string, args ...string) string {
	t.Helper()
	r := d.Exec(t, name, append([]string{"sh", "-c", script, "sh"}, args...)...)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	return r.Stdout
}

// TestFileEvents checks that a guest program that watches the workspace
// sees the changes of the host, and that guest changes cause no loop.
func TestFileEvents(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	dir := filepath.Join(ws, "dir")
	watched := filepath.Join(dir, "watched.txt")
	gone := filepath.Join(dir, "gone.txt")
	writeFile(t, watched, "one\n")
	writeFile(t, gone, "gone\n")
	sb := d.CreateShell(t, ws)
	if got := d.Inspect(t, sb.Name).Limited; got != nil && slices.Contains(*got, "file-events") {
		t.Errorf("limited %q for a small workspace", *got)
	}
	log := startInotifyd(t, d, sb.Name, dir+":ew", watched+":ew")
	log.waitReplay(t, dir, "ready")

	t.Run("host write", func(t *testing.T) {
		from := log.count(t)
		writeFile(t, watched, "two\n")
		log.wait(t, from, "the guest events of a host write", "e\t"+watched, "w\t"+watched)
		if got := d.Sh(t, sb.Name, "cat "+watched); got != "two\n" {
			t.Errorf("the guest reads %q after the replay", got)
		}
		if got := readFile(t, watched); got != "two\n" {
			t.Errorf("the replay changed the host file: %q", got)
		}
	})

	t.Run("host remove", func(t *testing.T) {
		from := log.count(t)
		if err := os.Remove(gone); err != nil {
			t.Fatal(err)
		}
		log.wait(t, from, "the guest event of the parent folder after a host remove", "e\t"+dir)
	})

	t.Run("host folder", func(t *testing.T) {
		from := log.count(t)
		writeFile(t, filepath.Join(dir, "sub", "new.txt"), "new\n")
		log.wait(t, from, "the guest event of a new host folder", "e\t"+dir+"\tsub")
	})

	t.Run("guest write", func(t *testing.T) {
		from := log.count(t)
		d.shArgs(t, sb.Name, `echo guest >"$1"`, filepath.Join(dir, "guest.txt"))
		got := log.wait(t, from, "the guest events of a guest write", "w\t"+dir+"\tguest.txt")
		// The events of the guest write and of its replay end. A loop never
		// has a quiet time.
		n := log.count(t)
		Poll(t, time.Minute, "no more guest events after a guest write", func() error {
			time.Sleep(quietTime)
			more := log.linesFrom(t, n)
			n += len(more)
			if len(more) > 0 {
				return fmt.Errorf("%d more lines in %v: %q (first lines %q)", len(more), quietTime, more, got)
			}
			return nil
		})
		if got := log.linesFrom(t, from); !slices.Equal(got, []string{"w\t" + dir + "\tguest.txt"}) {
			t.Errorf("one guest write gives the events %q, want one", got)
		}
	})
}

// TestFileEventsSettings checks the watch cap, and that a sandbox keeps the
// file event settings of its start until the next start.
func TestFileEventsSettings(t *testing.T) {
	d := NewDaemon(t, WithSettings(map[string]any{"file_events": map[string]any{"max_watches": 2}}))
	ws := NewWorkspace(t)
	for _, sub := range []string{"a", "b", "c"} {
		mkdir(t, filepath.Join(ws, sub))
	}
	sb := d.CreateShell(t, ws)
	hasLimit := func() bool {
		got := d.Inspect(t, sb.Name).Limited
		return got != nil && slices.Contains(*got, "file-events")
	}
	// The workspace has four folders, more than the cap. The cap is only for
	// inotify: FSEvents and ReadDirectoryChangesW watch a folder with all its
	// subfolders.
	capped := goruntime.GOOS == "linux"
	if capped {
		Poll(t, replayTimeout, "the file-events limitation", func() error {
			if !hasLimit() {
				return errors.New("no file-events in the limited features")
			}
			return nil
		})
	}
	// The root folder has a watch.
	log := startInotifyd(t, d, sb.Name, ws+":ew")
	log.waitReplay(t, ws, "capped")

	// A change of the settings applies at the next start of the sandbox,
	// also after a restart of the daemon.
	d.WriteSettings(t, map[string]any{"file_events": map[string]any{"enabled": false}})
	d.Restart(t)
	d.WaitState(t, sb.Name, api.SandboxStateRunning, stateTimeout)
	log.waitReplay(t, ws, "restarted")
	if got := hasLimit(); got != capped {
		t.Errorf("the file-events limitation after a restart of the daemon: %v, want %v", got, capped)
	}

	d.MustRun(t, "stop", "-t", "1", sb.Name)
	d.MustRun(t, "start", sb.Name)
	if hasLimit() {
		t.Error("a start with file events off keeps the file-events limitation")
	}
	log = startInotifyd(t, d, sb.Name, ws+":ew")
	writeFile(t, filepath.Join(ws, "off.txt"), "off\n")
	time.Sleep(quietTime)
	if got := log.linesFrom(t, 0); len(got) > 0 {
		t.Errorf("guest events with file events off: %q", got)
	}
}
