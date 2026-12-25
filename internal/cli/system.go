package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func (a *app) daemonCmd() *cobra.Command {
	cmd := groupCmd("daemon", "Start, stop and check the daemon")
	cmd.AddCommand(a.daemonStartCmd(), a.daemonStopCmd(), a.daemonStatusCmd(), a.daemonLogsCmd())
	return cmd
}

// healthy tells if the daemon answers the health check.
func healthy(ctx context.Context, c *client.Client) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := c.Health(ctx)
	return err == nil
}

// newServiceManager makes the Manager of the per-user service of the
// daemon. Tests replace it.
var newServiceManager = service.New

// daemonService returns the per-user service of the daemon and its state.
// ok is false when the CLI cannot read the state. Then start and stop
// manage the daemon process directly.
func (a *app) daemonService(ctx context.Context, c *client.Client) (m service.Manager, st service.Status, ok bool) {
	p, err := a.d.Paths()
	if err != nil {
		return nil, st, false
	}
	bin, _ := a.daemonBinary()
	m, err = newServiceManager(service.Options{
		DaemonPath: bin,
		LogDir:     p.StateDir,
		UID:        a.probes.uid(),
		Run: service.RunnerFunc(func(_ context.Context, name string, args ...string) (string, error) {
			return a.probes.run(name, args...)
		}),
		LookPath: a.probes.lookPath,
		Stop:     func(ctx context.Context) error { return shutdownDaemon(ctx, c) },
		Running:  func(ctx context.Context) bool { return healthy(ctx, c) },
	})
	if err != nil {
		return nil, st, false
	}
	if st, err = m.Status(ctx); err != nil {
		return nil, st, false
	}
	return m, st, true
}

// serviceManaged tells if a service manager runs the daemon of this kind
// of service. The Windows start-up entry runs the daemon only at login, so
// start runs it in the background, as with no service.
func serviceManaged(k service.Kind) bool { return k == service.KindSystemd || k == service.KindLaunchd }

// serviceName is the name of the service for the user.
func serviceName(k service.Kind) string {
	if k == service.KindLaunchd {
		return service.LaunchdLabel
	}
	return service.UnitName
}

// shutdownDaemon asks the daemon to stop with the shutdown call of the
// API. It returns an error that wraps errors.ErrUnsupported when the
// daemon does not have the call (HTTP 404, 405 or 501).
func shutdownDaemon(ctx context.Context, c *client.Client) error {
	err := c.ShutdownDaemon(ctx)
	var e *client.Error
	if errors.As(err, &e) && (e.Code == client.CodeNotImplemented || e.Status == http.StatusNotFound ||
		e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented) {
		return fmt.Errorf("the daemon has no shutdown call: %w", errors.ErrUnsupported)
	}
	return err
}

// waitStopped waits until the daemon does not answer. It returns false
// when the daemon still answers after d.
func waitStopped(ctx context.Context, c *client.Client, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for healthy(ctx, c) {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	return true
}

// waitExited waits until the process pid ends, for at most d. A daemon
// that stops closes the API first. It ends only after it has closed its
// other parts and removed its PID file, and a new daemon can start only
// then. With pid 0 (the PID is not known), it returns true at once. It
// returns false when the process still runs after d.
func waitExited(ctx context.Context, pid int, d time.Duration) bool {
	if pid <= 0 {
		return true
	}
	deadline := time.Now().Add(d)
	for processAlive(pid) {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	return true
}

// daemonPID returns the process ID in the PID file of the local daemon, or
// 0 when the file is missing or bad.
func (a *app) daemonPID() int {
	p, err := a.d.Paths()
	if err != nil {
		return 0
	}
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

// daemonExe is the file name of the daemon.
func daemonExe() string {
	if runtime.GOOS == "windows" {
		return "sandpitd.exe"
	}
	return "sandpitd"
}

// daemonBinary finds sandpitd: next to the CLI binary, then in PATH.
func (a *app) daemonBinary() (string, error) {
	if exe, err := a.probes.executable(); err == nil {
		if r, err := realpath.Eval(exe); err == nil {
			exe = r
		}
		p := filepath.Join(filepath.Dir(exe), daemonExe())
		if fi, err := a.probes.stat(p); err == nil && fi.Mode().IsRegular() && (fi.Mode()&0o111 != 0 || runtime.GOOS == "windows") {
			return p, nil
		}
	}
	if p, err := a.probes.lookPath("sandpitd"); err == nil {
		return p, nil
	}
	return "", &sandpitError{msg: "cannot find sandpitd next to the sandpit binary or in PATH", hint: "Install Sandpit, or put sandpitd in PATH."}
}

// localDaemon checks that the CLI uses the socket of the local daemon of
// this user. Daemon start and stop manage only that daemon: sandpitd has
// no socket option, and stop reads the PID file of the runtime folder.
func (a *app) localDaemon(cmd *cobra.Command, c *client.Client) error {
	p, err := a.d.Paths()
	if err != nil {
		return err
	}
	if !c.Remote() && sameSocket(c.Socket(), p.Socket()) {
		return nil
	}
	hint := "Remove --host and SANDPIT_HOST. To run sandpitd with another socket, set SANDPIT_RUNTIME_DIR for sandpitd and for the CLI."
	if c.Remote() {
		hint = "To manage the daemon of a server, run the command on the server. Use --host local, or remove --host and SANDPIT_HOST, for the local daemon."
	}
	return &sandpitError{
		msg: fmt.Sprintf("%s manages only the local daemon at %s, not the daemon at %s (from --host, SANDPIT_HOST or sandpit host use)",
			cmd.CommandPath(), p.Socket(), daemonAddress(c)),
		hint: hint,
	}
}

// sameSocket tells if a and b are the same API socket. On Windows, names
// do not depend on case, also the names of named pipes.
func sameSocket(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func (a *app) daemonStartCmd() *cobra.Command {
	var wait time.Duration
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start the daemon",
		Long: `Start starts sandpitd. When the per-user service of the daemon is
installed, start uses the service manager:

  - Linux: the systemd user unit sandpitd.service, with
    "systemctl --user start sandpitd".
  - macOS: the launchd agent io.github.itbm-labs.sandpit.sandpitd in
    ~/Library/LaunchAgents, with "launchctl bootstrap" and "launchctl
    kickstart".

Else start runs sandpitd in the background, with its output in the daemon
log. On Windows, the start-up entry "Sandpit Daemon" starts the daemon only
at login, so start also runs sandpitd in the background. Start waits until
the daemon answers.

The desktop app installs the service. A package or "make install" can also
install the systemd user unit.

Start and stop manage only the local daemon of this user, at the socket in
the runtime folder (SANDPIT_RUNTIME_DIR). They refuse another --host or
SANDPIT_HOST.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			if err := a.localDaemon(cmd, c); err != nil {
				return err
			}
			ctx := cmd.Context()
			if healthy(ctx, c) {
				a.infof("The daemon runs already.")
				return nil
			}
			exited := make(chan error, 1)
			var logPath string
			if m, st, ok := a.daemonService(ctx, c); ok && st.Installed && serviceManaged(st.Kind) {
				a.infof("Starting %s with %s...", serviceName(st.Kind), st.Kind)
				if err := m.Start(ctx); err != nil {
					hint := "Look at the log: sandpit daemon logs --tail 20"
					if st.Kind == service.KindSystemd {
						hint = "journalctl --user -u sandpitd"
					}
					return &sandpitError{msg: err.Error(), hint: hint}
				}
			} else {
				bin, err := a.daemonBinary()
				if err != nil {
					return err
				}
				p, err := a.d.Paths()
				if err != nil {
					return err
				}
				if err := paths.MakeDir(p.StateDir); err != nil {
					return &sandpitError{msg: err.Error()}
				}
				logPath = p.DaemonLog()
				logf, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
				if err != nil {
					return &sandpitError{msg: "open the daemon log: " + err.Error()}
				}
				defer logf.Close()
				dc := exec.Command(bin)
				dc.Stdout, dc.Stderr = logf, logf
				dc.Dir = "/"
				detach(dc)
				a.infof("Starting %s...", bin)
				if err := a.probes.start(dc); err != nil {
					return &sandpitError{msg: "start sandpitd: " + err.Error()}
				}
				go func() { exited <- dc.Wait() }()
			}
			deadline := time.Now().Add(wait)
			for !healthy(ctx, c) {
				select {
				case err := <-exited:
					msg := "sandpitd stopped at start"
					if err != nil {
						msg += ": " + err.Error()
					}
					return &sandpitError{msg: msg, hint: "Look at the log: sandpit daemon logs --tail 20 (" + logPath + ")"}
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(100 * time.Millisecond):
				}
				if time.Now().After(deadline) {
					return &sandpitError{msg: fmt.Sprintf("the daemon did not answer within %s", wait), hint: "sandpit daemon logs --tail 20"}
				}
			}
			info, err := c.SystemInfo(ctx)
			if err == nil && info.Pid != nil {
				a.infof("The daemon runs (version %s, PID %d).", clean(info.Version), *info.Pid)
			} else {
				a.infof("The daemon runs.")
			}
			return nil
		},
	}
	cmd.Flags().DurationVar(&wait, "timeout", 30*time.Second, "how long to wait for the daemon")
	return cmd
}

func (a *app) daemonStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the daemon (the sandboxes keep running)",
		Long: `Stop stops sandpitd. The sandboxes keep running, and the next daemon
finds them again.

When systemd or launchd runs the daemon as a per-user service, stop uses
the service manager. Else stop asks the daemon to stop over the API (POST
/v1/system/shutdown), and waits until the daemon process ends. A daemon
that does not answer, that does not have this call, or that does not end
in 15 seconds, gets a signal: stop finds its process in the PID file of
the runtime folder. Windows has no signal for this, so there stop ends the
process (TerminateProcess), but only when its program is sandpitd.exe.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			if err := a.localDaemon(cmd, c); err != nil {
				return err
			}
			ctx := cmd.Context()
			// The process of the daemon that answers now. After a stop
			// over the API, stop waits until this process ends, so that a
			// new daemon can start at once.
			apiPID := a.daemonPID()
			triedAPI := false
			if m, st, ok := a.daemonService(ctx, c); ok && st.Installed && st.Running {
				// For the Windows start-up entry, Stop is the shutdown
				// call of the API.
				triedAPI = !serviceManaged(st.Kind)
				err := m.Stop(ctx)
				switch {
				case err == nil:
					if waitStopped(ctx, c, 15*time.Second) && waitExited(ctx, apiPID, 15*time.Second) {
						a.infof("The daemon is stopped.")
						return nil
					}
					// Another daemon answers at the socket, or the process
					// of the daemon does not end. Stop it below.
				case !errors.Is(err, errors.ErrUnsupported):
					return &sandpitError{msg: err.Error()}
				}
			}
			if !triedAPI && healthy(ctx, c) {
				// A daemon that does not have the shutdown call, or that
				// does not end, gets the signal below.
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
			// A PID file can be old, and the PID can now be another
			// process. Send the signal only to a process that is sandpitd.
			// On Windows, terminate checks the program itself, with the
			// handle that ends the process, because Windows soon gives the
			// ID of an ended process to a new process.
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
			for i := 0; i < 150 && processAlive(pid); i++ {
				time.Sleep(100 * time.Millisecond)
			}
			if processAlive(pid) {
				return &sandpitError{msg: fmt.Sprintf("the daemon (PID %d) did not stop within 15 seconds", pid)}
			}
			a.infof("The daemon is stopped.")
			return nil
		},
	}
}

// processName returns the command name of a process.
func (a *app) processName(pid int) (string, bool) {
	if b, err := a.probes.readFile(fmt.Sprintf("/proc/%d/comm", pid)); err == nil {
		return strings.TrimSpace(string(b)), true
	}
	out, err := a.probes.run("ps", "-p", strconv.Itoa(pid), "-o", "comm=")
	if err != nil {
		return "", false
	}
	name := filepath.Base(strings.TrimSpace(firstLine(out)))
	return name, name != "" && name != "."
}

func (a *app) daemonStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show if the daemon runs",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			info, err := c.SystemInfo(cmd.Context())
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(info)
			}
			pid := "-"
			if info.Pid != nil {
				pid = strconv.Itoa(*info.Pid)
			}
			if c.Remote() {
				fmt.Fprintf(a.out, "The daemon runs: version %s, PID %s, host %s.\n", clean(info.Version), pid, c.Host())
			} else {
				fmt.Fprintf(a.out, "The daemon runs: version %s, PID %s, socket %s.\n", clean(info.Version), pid, c.Socket())
			}
			if ca := info.Client; ca != nil && ca.Transport != api.ClientAccessTransportLocal {
				fmt.Fprintf(a.out, "Access: %s.\n", clean(accessText(ca)))
			}
			fmt.Fprintf(a.out, "Sandboxes: %d (%d running). Backend: %s. Preset: %s. Secret store: %s.\n",
				info.SandboxesTotal, info.SandboxesRunning, clean(info.DefaultBackend), info.Preset, clean(info.SecretStore))
			return nil
		},
	}
}

func (a *app) daemonLogsCmd() *cobra.Command {
	var (
		follow bool
		tail   int
	)
	cmd := &cobra.Command{
		Use:   "logs [--follow] [--tail N]",
		Short: "Show the daemon log",
		Long:  "Logs shows the log file of the daemon (JSON lines). With systemd, also see: journalctl --user -u sandpitd.",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := a.d.Paths()
			if err != nil {
				return err
			}
			file := p.DaemonLog()
			f, err := openShared(file)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return &cmdError{msg: "no daemon log at " + file, hint: "With systemd, run: journalctl --user -u sandpitd"}
				}
				return &cmdError{msg: err.Error()}
			}
			defer f.Close()
			if err := writeTail(a.out, f, tail); err != nil {
				return err
			}
			if !follow {
				return nil
			}
			ctx, cancel := a.signalContext(cmd.Context())
			defer cancel()
			return followFile(ctx, a.out, file, f)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "wait for new lines")
	cmd.Flags().IntVarP(&tail, "tail", "n", 0, "show only the last N lines (0 shows all)")
	return cmd
}

// writeTail writes the last n lines of f (all lines when n is 0), and
// leaves the offset at the end.
func writeTail(w io.Writer, f *os.File, n int) error {
	if n <= 0 {
		_, err := io.Copy(w, f)
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	const window = 4 << 20
	start := max(fi.Size()-window, 0)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	lines := strings.SplitAfter(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if start > 0 && len(lines) > 0 {
		lines = lines[1:]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	_, err = io.WriteString(w, strings.Join(lines, ""))
	return err
}

// followFile writes new data of a log file until ctx ends. It opens the
// file again when the log rotates. name is open with openShared, so that
// this command does not stop the rotation on Windows.
func followFile(ctx context.Context, w io.Writer, name string, f *os.File) error {
	offset, _ := f.Seek(0, io.SeekCurrent)
	first := f
	defer func() {
		if f != first {
			f.Close()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(250 * time.Millisecond):
		}
		fi, err := os.Stat(name)
		if err != nil {
			continue
		}
		cur, _ := f.Stat()
		if !os.SameFile(fi, cur) || fi.Size() < offset {
			nf, err := openShared(name)
			if err != nil {
				continue
			}
			if f != first {
				f.Close()
			}
			f, offset = nf, 0
		}
		n, err := io.Copy(w, f)
		offset += n
		if err != nil {
			return err
		}
	}
}

func (a *app) dfCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "df",
		Short: "Show the disk usage of templates, sandboxes, checkpoints, package caches and the registry mirror",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			du, err := c.DiskUsage(cmd.Context())
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(du)
			}
			sort.Slice(du.Sandboxes, func(i, j int) bool { return du.Sandboxes[i].Name < du.Sandboxes[j].Name })
			t := newTable(a.out, "TYPE", "NAME", "SIZE")
			t.row("templates", "", humanSize(du.TemplatesBytes))
			for _, s := range du.Sandboxes {
				t.row("sandbox", s.Name, humanSize(s.Bytes))
				if s.CheckpointBytes != nil && *s.CheckpointBytes > 0 {
					t.row("checkpoints", s.Name, humanSize(*s.CheckpointBytes))
				}
			}
			if n := du.PackageCacheBytes; n != nil && *n > 0 {
				t.row("package caches", "", humanSize(*n))
			}
			if du.MirrorBytes != nil {
				t.row("mirror", "", humanSize(*du.MirrorBytes))
			}
			t.row("total", "", humanSize(du.TotalBytes))
			return t.flush()
		},
	}
}

func (a *app) resetCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "reset",
		Short: "Remove all sandboxes, reset the policy and empty the registry mirror",
		Long: `Reset removes all sandboxes and their disks. It removes your rules, the
approval rules and the env rules, and sets the balanced preset. It also
empties the cache of the registry mirror and removes the package caches that
sandboxes share. It first stops the tasks, because a task makes new sandboxes.
Secrets, templates and the results of the tasks stay.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			list, err := c.ListSandboxes(ctx, nil)
			if err != nil {
				return err
			}
			active, err := activeTasks(ctx, c)
			if err != nil {
				return err
			}
			if !force {
				q := fmt.Sprintf("Remove all %d sandboxes and their disks, reset the policy, empty the registry mirror and remove the package caches?", len(list))
				if len(active) > 0 {
					q = fmt.Sprintf("Stop %s (%s). ", plural(len(active), "task"), taskNames(active)) + q
				}
				if err := a.confirm(q, "sandpit reset -f"); err != nil {
					return err
				}
			}
			if len(active) > 0 {
				for _, t := range active {
					if _, err := c.StopTask(ctx, t.Id, 0); err != nil && !client.IsNotFound(err) {
						return err
					}
				}
				a.infof("Stopped %s.", plural(len(active), "task"))
				// A task can have made a sandbox since the first list.
				if list, err = c.ListSandboxes(ctx, nil); err != nil {
					return err
				}
			}
			var names []string
			for _, sb := range list {
				names = append(names, sb.Name)
			}
			sort.Strings(names)
			var rmErr error
			if len(names) > 0 {
				rmErr = a.each(names, func(name string) error {
					if _, err := a.removeSandbox(ctx, c, name, true); err != nil && !client.IsNotFound(err) {
						return err
					}
					fmt.Fprintln(a.out, clean(name))
					return nil
				})
			}
			if err := resetPolicy(ctx, c); err != nil {
				return err
			}
			freed, mirrored, err := clearMirror(ctx, c)
			if err != nil {
				return err
			}
			if n, err := clearCaches(ctx, c); err != nil {
				return err
			} else if n > 0 {
				a.infof("Removed %s.", plural(n, "package cache"))
			}
			if rmErr != nil {
				return rmErr
			}
			if !mirrored {
				a.infof("Removed %d sandboxes. The policy is reset.", len(names))
				return nil
			}
			a.infof("Removed %d sandboxes. The policy is reset. The cache of the registry mirror is empty (%s removed).", len(names), humanSize(freed))
			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not ask for a confirmation")
	return cmd
}

// activeTasks returns the tasks with an attempt that did not end. An older
// daemon has no tasks.
func activeTasks(ctx context.Context, c *client.Client) ([]api.Task, error) {
	list, err := c.ListTasks(ctx)
	var e *client.Error
	if errors.As(err, &e) && (e.Code == client.CodeNotImplemented || e.Status == http.StatusNotFound) {
		return nil, nil
	}
	return slices.DeleteFunc(list, func(t api.Task) bool { return !t.Active }), err
}

// taskNames names the first tasks of a list for a question.
func taskNames(list []api.Task) string {
	const most = 5
	var names []string
	for _, t := range list[:min(len(list), most)] {
		names = append(names, clean(t.Name))
	}
	s := strings.Join(names, ", ")
	if n := len(list) - len(names); n > 0 {
		s += fmt.Sprintf(" and %d more", n)
	}
	return s
}

// clearMirror empties the cache of the registry mirror. It returns the
// bytes that it removed. ok is false when the daemon has no mirror: an
// older daemon that does not have the call (HTTP 404, 405 or 501), or a
// mirror whose cache did not open (HTTP 503).
func clearMirror(ctx context.Context, c *client.Client) (freed int64, ok bool, err error) {
	freed, err = c.ClearMirror(ctx)
	var e *client.Error
	if errors.As(err, &e) && (e.Code == client.CodeNotImplemented || e.Code == client.CodeUnavailable ||
		e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return freed, true, nil
}

type versionInfo struct {
	Client struct {
		Version string `json:"version"`
		API     string `json:"api_version"`
		Go      string `json:"go_version"`
		OS      string `json:"os"`
		Arch    string `json:"arch"`
	} `json:"client"`
	Daemon *api.SystemInfo `json:"daemon"`
}

func (a *app) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show the versions of the CLI and the daemon",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var v versionInfo
			v.Client.Version = version.String()
			v.Client.API = version.APIVersion
			v.Client.Go = runtime.Version()
			v.Client.OS, v.Client.Arch = runtime.GOOS, runtime.GOARCH
			var derr error
			if c, err := a.client(); err == nil {
				ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Second)
				v.Daemon, derr = c.SystemInfo(ctx)
				cancel()
			} else {
				derr = err
			}
			if a.jsonOut() {
				return a.printJSON(v)
			}
			fmt.Fprintf(a.out, "Client: %s (API %s, %s, %s/%s)\n", v.Client.Version, v.Client.API, v.Client.Go, v.Client.OS, v.Client.Arch)
			if v.Daemon != nil {
				d := clean(v.Daemon.Version)
				if cm := str(v.Daemon.Commit); cm != "" {
					d += " (" + clean(cm) + ")"
				}
				fmt.Fprintf(a.out, "Daemon: %s (%s/%s)\n", d, clean(v.Daemon.Os), clean(v.Daemon.Arch))
			} else {
				fmt.Fprintf(a.out, "Daemon: not reachable (%s)\n", clean(apiMessage(derr)))
			}
			return nil
		},
	}
}

func (a *app) systemCmd() *cobra.Command {
	cmd := groupCmd("system", "Show daemon and host information")
	cmd.AddCommand(&cobra.Command{
		Use:   "info",
		Short: "Show daemon and host information",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			info, err := c.SystemInfo(cmd.Context())
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(info)
			}
			a.printInfo(info)
			return nil
		},
	}, a.systemEventsCmd(), a.dialStdioCmd(), a.tlsCmd(), a.systemPluginsCmd(), a.systemSinksCmd())
	return cmd
}

// accessText describes the access of the client: the scope, the transport
// and the token or the certificate.
func accessText(ca *api.ClientAccess) string {
	s := string(ca.Scope) + " over " + string(ca.Transport)
	switch {
	case str(ca.TokenName) != "":
		s += " (token " + str(ca.TokenName) + ")"
	case str(ca.CertificateSubject) != "":
		s += " (certificate " + str(ca.CertificateSubject) + ")"
	}
	return s
}

func (a *app) printInfo(info *api.SystemInfo) {
	t := newTable(a.out)
	ver := info.Version
	if c := str(info.Commit); c != "" {
		ver += " (" + c + ")"
	}
	t.row("Version:", ver)
	t.row("OS/arch:", info.Os+"/"+info.Arch)
	if info.Pid != nil {
		t.row("PID:", strconv.Itoa(*info.Pid))
	}
	if info.Uid != nil {
		t.row("UID:", strconv.Itoa(*info.Uid))
	}
	if sid := str(info.UserSid); sid != "" {
		t.row("User SID:", sid)
	}
	if addr := str(info.ApiAddress); addr != "" {
		t.row("API address:", addr)
	}
	if id := str(info.DaemonId); id != "" {
		t.row("Daemon ID:", id)
	}
	if info.Client != nil {
		t.row("Access:", accessText(info.Client))
	}
	t.row("Default backend:", info.DefaultBackend)
	for _, b := range info.Backends {
		s := "available"
		if !b.Available {
			s = "not available: " + str(b.Reason)
		}
		if l := strs(b.Limited); len(l) > 0 {
			s += " (limited: " + strings.Join(l, ", ") + ")"
		}
		t.row("Backend "+b.Name+":", oneLine(s))
	}
	t.row("Preset:", string(info.Preset))
	appr := "off"
	if info.Approvals.Enabled {
		appr = fmt.Sprintf("on (%ds timeout)", info.Approvals.TimeoutSeconds)
	}
	t.row("Approvals:", appr)
	t.row("Secret store:", info.SecretStore)
	t.row("Registry mirror:", mirrorSummary(info.Mirror))
	t.row("MCP gateway:", mcpSystemText(info.Mcp))
	t.row("Sandboxes:", fmt.Sprintf("%d (%d running)", info.SandboxesTotal, info.SandboxesRunning))
	keys := make([]string, 0, len(info.Paths))
	for k := range info.Paths {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.row("Path "+k+":", info.Paths[k])
	}
	_ = t.flush()
}

// mirrorSummary describes the registry mirror of the daemon on one line:
// on or off, the cache and the host credentials. m is nil when the daemon
// has no mirror.
func mirrorSummary(m *api.MirrorInfo) string {
	if m == nil {
		return "not available"
	}
	s := "off"
	if m.Enabled {
		s = "on at " + m.Url
	}
	s += "; " + mirrorCache(m)
	if m.HostCredentials {
		return s + "; host credentials on"
	}
	return s + "; host credentials off"
}

// firstLine returns the first line of s.
func firstLine(s string) string {
	sc := bufio.NewScanner(strings.NewReader(s))
	if sc.Scan() {
		return strings.TrimSpace(sc.Text())
	}
	return ""
}
