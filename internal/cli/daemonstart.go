package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/daemonlog"
	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The start, the stop and the health of the local daemon. "sandpit daemon"
// uses these functions, and also each other command that needs the local
// daemon (readyLocal).

const (
	// startWait is the default time that a new daemon gets for its first
	// answer.
	startWait = 30 * time.Second
	// envAutostart turns off the start of the daemon by the other commands.
	envAutostart = "SANDPIT_AUTOSTART"
)

// Time limits for a daemon that hangs. Variables, so that tests can change
// them.
var (
	// answerWait is the longest wait for the first answer of the local
	// daemon. A daemon that works answers the health check in milliseconds.
	answerWait = 5 * time.Second
	// hungStopWait is the time that a daemon that does not answer gets
	// after SIGTERM.
	hungStopWait = 5 * time.Second
)

// daemonState is the result of probeDaemon.
type daemonState int

const (
	// daemonRuns: the daemon answers the health check.
	daemonRuns daemonState = iota
	// daemonMissing: no process listens on the socket.
	daemonMissing
	// daemonHangs: a process has the socket, but it does not answer.
	daemonHangs
	// daemonRefuses: the check gave another error, for example a socket of
	// another user.
	daemonRefuses
)

// probeDaemon sends a health check to the daemon and waits up to limit for
// the answer.
func probeDaemon(ctx context.Context, c *client.Client, limit time.Duration) (daemonState, error) {
	hctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	_, err := c.Health(hctx)
	var un *client.UnreachableError
	switch {
	case err == nil:
		return daemonRuns, nil
	case errors.As(err, &un) && un.NotRunning():
		return daemonMissing, err
	case ctx.Err() == nil && errors.Is(hctx.Err(), context.DeadlineExceeded):
		return daemonHangs, err
	}
	return daemonRefuses, err
}

// systemInfo returns the information of the daemon, or nil when it does
// not answer in a short time.
func systemInfo(ctx context.Context, c *client.Client) *api.SystemInfo {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	info, err := c.SystemInfo(ctx)
	if err != nil {
		return nil
	}
	return info
}

// daemonInfo returns the information of the daemon. For the local daemon,
// it waits at most answerWait.
func (a *app) daemonInfo(ctx context.Context, c *client.Client) (*api.SystemInfo, error) {
	if !a.isLocal(c) {
		return c.SystemInfo(ctx)
	}
	ictx, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	info, err := c.SystemInfo(ictx)
	if err != nil && ctx.Err() == nil && errors.Is(ictx.Err(), context.DeadlineExceeded) {
		return nil, a.hungError()
	}
	return info, err
}

// hungError is the error for a local daemon that runs and does not answer.
func (a *app) hungError() error {
	who := "the daemon"
	if pid := a.daemonPID(); pid > 0 && processAlive(pid) {
		who += fmt.Sprintf(" (PID %d)", pid)
	}
	return &sandpitError{
		msg:  fmt.Sprintf("%s runs, but it did not answer within %s", who, answerWait),
		hint: "Restart it with: sandpit daemon restart. The sandboxes keep running.",
	}
}

// isLocal tells if c uses the socket of the local daemon of this user.
func (a *app) isLocal(c *client.Client) bool {
	if c.Remote() {
		return false
	}
	p, err := a.d.Paths()
	return err == nil && sameSocket(c.Socket(), p.Socket())
}

// checkRuntimeDir returns an error when the path of the runtime folder is too
// long for the socket of the daemon and for the sockets of the sandboxes. The
// system tells only "invalid argument" for such a socket.
func (a *app) checkRuntimeDir() error {
	p, err := a.d.Paths()
	if err != nil {
		return err
	}
	var long *paths.LongDirError
	if errors.As(p.CheckRuntimeDirLength(), &long) {
		return &sandpitError{msg: long.Error(), hint: long.Hint()}
	}
	return nil
}

// readyLocal prepares the local daemon for a command that needs it: it
// starts a daemon that does not run, it returns an error for a daemon that
// does not answer, and it tells if the daemon has another version. It does
// nothing for a remote daemon and for another socket.
func (a *app) readyLocal(ctx context.Context, c *client.Client) error {
	if !a.isLocal(c) {
		return nil
	}
	st, _ := probeDaemon(ctx, c, answerWait)
	if st != daemonRuns {
		if err := a.checkRuntimeDir(); err != nil {
			return err
		}
	}
	switch st {
	case daemonRuns:
		a.checkVersion(ctx, c)
	case daemonHangs:
		return a.hungError()
	case daemonMissing:
		if !a.autostart() {
			return nil // The command gives the error.
		}
		if user := a.d.Getenv("SUDO_USER"); a.probes.uid() == 0 && user != "" && user != "root" {
			return &sandpitError{
				msg:  "no daemon of root runs, and Sandpit does not start one for a command with sudo",
				hint: "Run the command without sudo: your sandboxes belong to the daemon of your user. If you want a daemon of root, run: sudo sandpit daemon start",
			}
		}
		return a.startDaemon(ctx, c, startWait, true)
	}
	return nil
}

// autostart tells if a command can start the local daemon: the variable
// SANDPIT_AUTOSTART does not turn it off, and there is a service or a
// sandpitd to start.
func (a *app) autostart() bool {
	switch strings.ToLower(strings.TrimSpace(a.d.Getenv(envAutostart))) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}

// needsDaemon tells if cmd is a command that uses the daemon. The other
// commands also work with no daemon, manage the daemon, or tell its state.
func needsDaemon(cmd *cobra.Command) bool {
	top := cmd
	for top.HasParent() && top.Parent().HasParent() {
		top = top.Parent()
	}
	switch top.Name() {
	case "daemon", "doctor", "diagnose", "version", "help", "completion", "uninstall", "setup", "settings", "upgrade", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
		return false
	case "reset":
		all, err := cmd.Flags().GetBool("all")
		return err != nil || !all
	case "system":
		// The SSH client of a remote CLI runs it on the server.
		return cmd.Name() != "dial-stdio"
	}
	return true
}

// startDaemon starts the local daemon with the service manager, or as a
// background process, and waits until it answers, for at most wait. auto
// tells that another command than "daemon start" needs the daemon: then
// startDaemon prints only one line.
func (a *app) startDaemon(ctx context.Context, c *client.Client, wait time.Duration, auto bool) error {
	p, err := a.d.Paths()
	if err != nil {
		return err
	}
	if err := a.checkRuntimeDir(); err != nil {
		return err
	}
	if err := paths.MakeDir(p.StateDir); err != nil {
		return &sandpitError{msg: err.Error()}
	}
	// Two commands can start the daemon at the same time. The second one
	// waits, and then finds the daemon of the first one.
	if unlock, err := lockFile(ctx, filepath.Join(p.StateDir, "daemon-start.lock"), nil); err == nil {
		defer unlock()
		if healthy(ctx, c) {
			if !auto {
				a.infof("The daemon runs already.")
			}
			return nil
		}
	}
	say := func(format string, args ...any) {
		if !auto {
			a.infof(format, args...)
		}
	}
	if auto {
		a.infof("Starting the Sandpit daemon...")
	}
	exited := make(chan error, 1)
	started := daemonStart{log: p.DaemonLog(), size: fileSize(p.DaemonLog()), at: time.Now()}
	if m, st, ok := a.daemonService(ctx, c); ok && st.Installed && serviceManaged(st.Kind) {
		started.service = st.Kind
		say("Starting %s with %s...", serviceName(st.Kind), st.Kind)
		if err := m.Start(ctx); err != nil {
			return a.daemonStartError(err.Error(), started)
		}
	} else {
		bin, err := a.daemonBinary()
		if err != nil {
			return err
		}
		logf, err := os.OpenFile(started.log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return &sandpitError{msg: "open the daemon log: " + err.Error()}
		}
		defer logf.Close()
		dc := exec.Command(bin)
		dc.Stdout, dc.Stderr = logf, logf
		dc.Dir = "/"
		detach(dc)
		say("Starting %s...", bin)
		if err := a.probes.start(dc); err != nil {
			return &sandpitError{msg: "start sandpitd: " + err.Error()}
		}
		go func() { exited <- dc.Wait() }()
	}
	deadline := time.Now().Add(wait)
	for !healthy(ctx, c) {
		select {
		case err := <-exited:
			// Another daemon can have won the race for the socket.
			if healthy(ctx, c) {
				break
			}
			msg := "sandpitd stopped at start"
			if err != nil {
				msg += ": " + err.Error()
			}
			return a.daemonStartError(msg, started)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return a.daemonStartError(fmt.Sprintf("the daemon did not answer within %s", wait), started)
		}
	}
	if auto {
		return nil
	}
	info := systemInfo(ctx, c)
	if info != nil && info.Pid != nil {
		a.infof("The daemon runs (version %s, PID %d).", clean(info.Version), *info.Pid)
	} else {
		a.infof("The daemon runs.")
	}
	if a.probes.uid() == 0 {
		a.warnf("%s", rootDaemonText)
	}
	return nil
}

// noteDaemonVersion is noteVersion with the version of the daemon of c.
func (a *app) noteDaemonVersion(ctx context.Context, c *client.Client) {
	if info := systemInfo(ctx, c); info != nil {
		a.noteVersion(info.Version)
	}
}

// rootDaemonText is the warning for a daemon that runs as root.
const (
	rootDaemonText = "the daemon runs as root. " + rootDaemonHint
	rootDaemonHint = "Run it as your own user: a process that breaks out of a sandbox then has only the rights of your user."
)

// daemonRestartCmd is "sandpit daemon restart".
func (a *app) daemonRestartCmd() *cobra.Command {
	var wait time.Duration
	cmd := &cobra.Command{
		Use:   "restart",
		Short: "Restart the daemon (the sandboxes keep running)",
		Long: `Restart stops sandpitd as "sandpit daemon stop" does, and starts it as
"sandpit daemon start" does. With no daemon, it only starts one. Use it
after an update, after a change of a setting that the daemon reads only at
its start, and for a daemon that does not answer.

The sandboxes and the agents in them keep running. "sandpit run" and
"sandpit attach" connect to the new daemon again.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			if err := a.localDaemon(cmd, c); err != nil {
				return err
			}
			if err := a.stopDaemon(cmd.Context(), c); err != nil {
				return err
			}
			if err := a.startDaemon(cmd.Context(), c, wait, false); err != nil {
				return err
			}
			a.noteDaemonVersion(cmd.Context(), c)
			return nil
		},
	}
	cmd.Flags().DurationVar(&wait, "timeout", startWait, "how long to wait for the new daemon")
	return cmd
}

// stopDaemon stops the local daemon. The sandboxes keep running.
func (a *app) stopDaemon(ctx context.Context, c *client.Client) error {
	return a.stopDaemonOf(ctx, c, true)
}

// stopDaemonOf is stopDaemon. Without viaService, it does not use the service
// manager, whose daemon can be another one than the daemon of c.
func (a *app) stopDaemonOf(ctx context.Context, c *client.Client, viaService bool) error {
	state, _ := probeDaemon(ctx, c, answerWait)
	// The process of the daemon that answers now. After a stop over the
	// API, stop waits until this process ends, so that a new daemon can
	// start at once.
	apiPID := a.daemonPID()
	if apiPID == 0 && state == daemonRuns {
		apiPID = apiDaemonPID(ctx, c)
	}
	triedAPI := false
	if m, st, ok := a.daemonService(ctx, c); ok && viaService && st.Installed && st.Running {
		// For the Windows start-up entry, Stop is the shutdown call of the
		// API.
		triedAPI = !serviceManaged(st.Kind)
		err := m.Stop(ctx)
		switch {
		case err == nil:
			if waitStopped(ctx, c, 15*time.Second) && waitExited(ctx, apiPID, 15*time.Second) {
				a.infof("The daemon is stopped.")
				return nil
			}
			// Another daemon answers at the socket, or the process of the
			// daemon does not end. Stop it below.
		case !errors.Is(err, errors.ErrUnsupported) && state != daemonHangs:
			return &sandpitError{msg: err.Error()}
		}
	}
	if !triedAPI && state == daemonRuns && healthy(ctx, c) {
		// A daemon that does not have the shutdown call, or that does not
		// end, gets the signal below.
		if err := shutdownDaemon(ctx, c); err == nil && waitStopped(ctx, c, 15*time.Second) && waitExited(ctx, apiPID, 15*time.Second) {
			a.infof("The daemon is stopped.")
			return nil
		}
	}
	p, err := a.d.Paths()
	if err != nil {
		return err
	}
	b, err := a.probes.readFile(p.PIDFile())
	if errors.Is(err, os.ErrNotExist) {
		a.infof("The daemon does not run.")
		return nil
	}
	if err != nil {
		return &sandpitError{msg: err.Error()}
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return &sandpitError{msg: fmt.Sprintf("bad PID file %s", p.PIDFile())}
	}
	if !processAlive(pid) {
		a.infof("The daemon does not run.")
		return nil
	}
	// A PID file can be old, and the PID can now be another process. Send
	// the signal only to a process that is sandpitd. On Windows, terminate
	// checks the program itself, with the handle that ends the process,
	// because Windows soon gives the ID of an ended process to a new
	// process.
	if runtime.GOOS != "windows" {
		comm, ok := a.processName(pid)
		if !ok {
			return &sandpitError{msg: fmt.Sprintf("cannot see if process %d of the PID file is sandpitd", pid), hint: fmt.Sprintf("Stop the daemon by hand: kill %d", pid)}
		}
		if !strings.HasPrefix(comm, "sandpitd") {
			return &sandpitError{msg: fmt.Sprintf("process %d of the PID file is not sandpitd", pid), hint: "Remove the old PID file " + p.PIDFile()}
		}
	}
	if err := terminate(pid); err != nil {
		return &sandpitError{msg: fmt.Sprintf("stop process %d: %v", pid, err)}
	}
	grace := 15 * time.Second
	if state == daemonHangs {
		grace = hungStopWait
	}
	ended := waitExited(ctx, pid, grace)
	if !ended && state == daemonHangs && ctx.Err() == nil {
		// A daemon that hangs does not act on SIGTERM. It keeps its state
		// in files that it replaces as a whole, and the sandboxes do not
		// need it, so SIGKILL is safe.
		a.infof("The daemon (PID %d) does not answer and does not stop. Ending it with SIGKILL...", pid)
		if err := kill(pid); err != nil {
			return &sandpitError{msg: fmt.Sprintf("stop process %d: %v", pid, err)}
		}
		ended = waitExited(ctx, pid, 5*time.Second)
	}
	if !ended {
		return &sandpitError{
			msg:  fmt.Sprintf("the daemon (PID %d) did not stop within %s", pid, grace),
			hint: fmt.Sprintf("Wait and try again, or end it with: kill -9 %d. The sandboxes keep running.", pid),
		}
	}
	a.infof("The daemon is stopped.")
	return nil
}

// daemonStart is a start of the daemon that did not end: where its log is,
// and which service manager runs it.
type daemonStart struct {
	log string
	// size is the size of the log before the start.
	size int64
	// at is the time of the start.
	at time.Time
	// service is the kind of the service manager, or "" for a process of
	// the CLI.
	service service.Kind
}

// daemonStartError is the error of a daemon that did not start. msg is the
// error of the CLI. The error of the daemon, from its log or from the
// journal of systemd, replaces it.
func (a *app) daemonStartError(msg string, s daemonStart) error {
	hint := "Look at the log: sandpit daemon logs --tail 20 (" + s.log + ")"
	reason := lastDaemonError(s.log, s.size)
	if s.service == service.KindSystemd {
		hint = "Look at the log: journalctl --user -u sandpitd"
		if reason == "" {
			// The journal has the output of a daemon that ends before it
			// opens its log.
			if out, err := a.probes.run("journalctl", "--user", "-u", service.UnitName,
				"--since", "@"+strconv.FormatInt(s.at.Unix(), 10), "-o", "cat", "--no-pager"); err == nil {
				reason = daemonErrorIn(out)
			}
		}
	}
	if reason != "" {
		return &sandpitError{msg: "sandpitd stopped at start: " + reason, hint: hint}
	}
	// With a full disk, the log does not have the reason.
	dir := filepath.Dir(s.log)
	if a.probes.diskFree != nil {
		if free, err := a.freeSpace(dir); err == nil && free < diskspace.SmallFullBytes {
			msg += ": " + diskspace.Message
			hint = "Free some disk space in the file system of " + dir + ", then start the daemon again."
		}
	}
	return &sandpitError{msg: msg, hint: hint}
}

// maxStartLog limits the part of the log that lastDaemonError reads.
const maxStartLog = 256 << 10

// lastDaemonError returns the error that sandpitd wrote to its log at path
// before it ended, after the first size bytes, or "".
func lastDaemonError(path string, size int64) string {
	f, err := openShared(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil {
		if fi.Size() < size {
			size = 0 // The new daemon rotated the log.
		}
		size = max(size, fi.Size()-maxStartLog)
	}
	b, err := io.ReadAll(io.NewSectionReader(f, size, maxStartLog))
	if err != nil {
		return ""
	}
	return daemonErrorIn(string(b))
}

// daemonErrorIn returns the last error of sandpitd in the lines of text, or
// "". The error is the line that starts with "sandpitd: ", which sandpitd
// writes to stderr. The other lines are JSON, and the record of the stop
// also has the error.
func daemonErrorIn(text string) string {
	reason := ""
	for line := range strings.Lines(text) {
		if s, ok := strings.CutPrefix(line, "sandpitd: "); ok {
			reason = clean(strings.TrimSpace(s))
			continue
		}
		var rec struct {
			Msg   string `json:"msg"`
			Error string `json:"error"`
		}
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == daemonlog.StopError && rec.Error != "" {
			reason = clean(strings.TrimSpace(rec.Error))
		}
	}
	return reason
}

// apiDaemonPID returns the process ID that the local daemon gives over the
// API, or 0. A daemon that started with a full disk has no process ID in its
// PID file.
func apiDaemonPID(ctx context.Context, c *client.Client) int {
	info := systemInfo(ctx, c)
	if info == nil || info.Pid == nil || *info.Pid <= 1 {
		return 0
	}
	return int(*info.Pid)
}

// fileSize returns the size of the file at path, or 0.
func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}
