package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/paths"
)

// otherDaemon is a sandpitd of this user that runs with another runtime
// folder than the CLI uses. No other daemon can start while it runs,
// because it has the lock of the data folder.
type otherDaemon struct {
	pid    int
	socket string
	run    string // its runtime folder
	// earlier tells that run was the default folder of an earlier version
	// of Sandpit (paths.Paths.Earlier): the daemon started before an
	// update.
	earlier bool
}

// findOtherDaemon finds a sandpitd with another runtime folder: the daemon
// of the lock file in the data folder, or a daemon in a runtime folder of
// an earlier version. It returns nil when no such daemon runs. On Windows,
// it finds none: the default folder there did not change.
func (a *app) findOtherDaemon(p paths.Paths) *otherDaemon {
	if runtime.GOOS == "windows" {
		return nil
	}
	var found []otherDaemon
	// The content of the lock file: see folderLock in internal/daemon.
	if b, err := a.probes.readFile(p.LockFiles()[0]); err == nil {
		var l struct {
			PID        int    `json:"pid"`
			Socket     string `json:"socket"`
			RuntimeDir string `json:"runtime_dir"`
		}
		if json.Unmarshal(b, &l) == nil && l.Socket != "" {
			if l.RuntimeDir == "" {
				// An older daemon wrote no runtime folder. Its socket is
				// in it.
				l.RuntimeDir = filepath.Dir(l.Socket)
			}
			found = append(found, otherDaemon{pid: l.PID, socket: l.Socket, run: l.RuntimeDir})
		}
	}
	for _, dir := range p.Earlier {
		// Another user can make a folder in /tmp.
		if paths.CheckRuntimeDir(dir) != nil {
			continue
		}
		q := paths.Paths{RuntimeDir: dir}
		found = append(found, otherDaemon{pid: a.readPID(q), socket: q.Socket(), run: dir})
	}
	for _, d := range found {
		if d.pid <= 1 || sameSocket(d.socket, p.Socket()) || !processAlive(d.pid) {
			continue
		}
		// The file can be old, and the PID can now be another process.
		if name, _ := a.processName(d.pid); !strings.HasPrefix(name, "sandpitd") {
			continue
		}
		d.earlier = slices.Contains(p.Earlier, filepath.Clean(d.run))
		return &d
	}
	return nil
}

// startError is the error of "sandpit daemon start" for a daemon that runs
// with another runtime folder.
func (d *otherDaemon) startError(p paths.Paths) error {
	if d.earlier {
		return &sandpitError{
			msg:  fmt.Sprintf("the sandpitd of an earlier version (PID %d) still runs, with the runtime folder %s", d.pid, clean(d.run)),
			hint: "Restart the daemon with: sandpit daemon restart. The sandboxes keep running.",
		}
	}
	return &sandpitError{
		msg:  fmt.Sprintf("another sandpitd (PID %d) uses the data folder %s, with the runtime folder %s", d.pid, p.DataDir, clean(d.run)),
		hint: "To use that daemon, set SANDPIT_RUNTIME_DIR=" + clean(d.run) + ". To stop it: " + d.stopCommand(),
	}
}

// stopCommand is the command that stops the daemon.
func (d *otherDaemon) stopCommand() string {
	return "SANDPIT_RUNTIME_DIR=" + quoteArgs([]string{clean(d.run)}) + " sandpit daemon stop"
}

// stopOther stops the daemon d: over the API, else with a signal. The
// system can have removed the socket from the temporary folder.
func (a *app) stopOther(ctx context.Context, d *otherDaemon) error {
	if paths.CheckRuntimeDir(d.run) == nil {
		c, err := a.d.NewClient("unix://" + d.socket)
		if err == nil && healthy(ctx, c) && shutdownDaemon(ctx, c) == nil &&
			waitStopped(ctx, c, 15*time.Second) && waitExited(ctx, d.pid, 15*time.Second) {
			return nil
		}
	}
	_, err := a.endDaemon(ctx, d.pid, "", false)
	return err
}

// daemonPID returns the process ID in the PID file of the local daemon, or
// 0 when the file is missing or bad.
func (a *app) daemonPID() int {
	p, err := a.d.Paths()
	if err != nil {
		return 0
	}
	return a.readPID(p)
}

// readPID returns the process ID in the PID file of p, or 0 when the file
// is missing or bad.
func (a *app) readPID(p paths.Paths) int {
	b, err := a.probes.readFile(p.PIDFile())
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return 0
	}
	return pid
}

// endPIDFile ends the daemon of the PID file of p with a signal (see
// endDaemon). It returns false when no daemon runs.
func (a *app) endPIDFile(ctx context.Context, p paths.Paths, hangs bool) (bool, error) {
	b, err := a.probes.readFile(p.PIDFile())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, &sandpitError{msg: err.Error()}
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return false, &sandpitError{msg: fmt.Sprintf("bad PID file %s", p.PIDFile())}
	}
	return a.endDaemon(ctx, pid, p.PIDFile(), hangs)
}

// endDaemon ends the daemon process pid with SIGTERM, and waits until it
// ends. pidFile is the PID file with the PID, or "". hangs tells that the
// daemon does not answer: it then gets less time, and SIGKILL after that.
// endDaemon returns false when the process does not run.
func (a *app) endDaemon(ctx context.Context, pid int, pidFile string, hangs bool) (bool, error) {
	if !processAlive(pid) {
		return false, nil
	}
	// A PID file can be old, and the PID can now be another process. Send
	// the signal only to a process that is sandpitd. On Windows, terminate
	// checks the program itself, with the handle that ends the process,
	// because Windows soon gives the ID of an ended process to a new
	// process.
	if runtime.GOOS != "windows" {
		comm, ok := a.processName(pid)
		if !ok {
			return false, &sandpitError{msg: fmt.Sprintf("cannot see if process %d of the PID file is sandpitd", pid), hint: fmt.Sprintf("Stop the daemon by hand: kill %d", pid)}
		}
		if !strings.HasPrefix(comm, "sandpitd") {
			e := &sandpitError{msg: fmt.Sprintf("process %d of the PID file is not sandpitd", pid)}
			if pidFile != "" {
				e.hint = "Remove the old PID file " + pidFile
			}
			return false, e
		}
	}
	if err := terminate(pid); err != nil {
		return false, &sandpitError{msg: fmt.Sprintf("stop process %d: %v", pid, err)}
	}
	grace := 15 * time.Second
	if hangs {
		grace = hungStopWait
	}
	ended := waitExited(ctx, pid, grace)
	if !ended && hangs && ctx.Err() == nil {
		// A daemon that hangs does not act on SIGTERM. It keeps its state
		// in files that it replaces as a whole, and the sandboxes do not
		// need it, so SIGKILL is safe.
		a.infof("The daemon (PID %d) does not answer and does not stop. Ending it with SIGKILL...", pid)
		if err := kill(pid); err != nil {
			return false, &sandpitError{msg: fmt.Sprintf("stop process %d: %v", pid, err)}
		}
		ended = waitExited(ctx, pid, 5*time.Second)
	}
	if !ended {
		return false, &sandpitError{
			msg:  fmt.Sprintf("the daemon (PID %d) did not stop within %s", pid, grace),
			hint: fmt.Sprintf("Wait and try again, or end it with: kill -9 %d. The sandboxes keep running.", pid),
		}
	}
	return true, nil
}
