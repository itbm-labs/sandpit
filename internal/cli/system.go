package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/daemonlog"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func (a *app) daemonCmd() *cobra.Command {
	cmd := groupCmd("daemon", "Start, stop and check the daemon")
	cmd.AddCommand(a.daemonStartCmd(), a.daemonStopCmd(), a.daemonRestartCmd(), a.daemonInstallCmd(), a.daemonUninstallCmd(), a.daemonStatusCmd(), a.daemonReloadCmd(), a.daemonLogsCmd(), a.daemonLogLevelCmd())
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
		for _, p := range []string{brewOptPath(p), p} {
			if p == "" {
				continue
			}
			if fi, err := a.probes.stat(p); err == nil && fi.Mode().IsRegular() && (fi.Mode()&0o111 != 0 || runtime.GOOS == "windows") {
				return p, nil
			}
		}
	}
	if p, err := a.probes.lookPath("sandpitd"); err == nil {
		return p, nil
	}
	return "", &sandpitError{msg: "cannot find sandpitd next to the sandpit binary or in PATH", hint: "Install Sandpit, or put sandpitd in PATH."}
}

// brewOptPath returns the path of a program of Homebrew that stays the same
// after an upgrade: PREFIX/Cellar/NAME/VERSION/bin/X is also
// PREFIX/opt/NAME/bin/X. The service of the daemon keeps its path, and
// Homebrew removes the folder of the old version. brewOptPath returns "" for
// another path.
func brewOptPath(p string) string {
	prefix, rest, ok := strings.Cut(filepath.ToSlash(p), "/Cellar/")
	parts := strings.SplitN(rest, "/", 3)
	if !ok || len(parts) != 3 {
		return ""
	}
	return filepath.FromSlash(prefix + "/opt/" + parts[0] + "/" + parts[2])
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

"sandpit daemon install" and the desktop app install the service. A package
or "make install" can also install the systemd user unit.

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
			switch st, _ := probeDaemon(ctx, c, answerWait); st {
			case daemonRuns:
				a.infof("The daemon runs already.")
				a.noteDaemonVersion(ctx, c)
				return nil
			case daemonHangs:
				return a.hungError()
			}
			if err := a.startDaemon(ctx, c, wait, false); err != nil {
				return err
			}
			a.noteDaemonVersion(ctx, c)
			return nil
		},
	}
	cmd.Flags().DurationVar(&wait, "timeout", startWait, "how long to wait for the daemon")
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
process (TerminateProcess), but only when its program is sandpitd.exe.

An update can change the default runtime folder. Stop then also finds the
daemon of the earlier version, which runs with the earlier folder.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			if err := a.localDaemon(cmd, c); err != nil {
				return err
			}
			return a.stopDaemon(cmd.Context(), c)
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
			info, err := a.daemonInfo(cmd.Context(), c)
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
			if info.SettingsError != nil {
				fix := "Correct the file: sandpit settings edit"
				if isAccessText(*info.SettingsError) {
					fix = "The user of the daemon has no access to the file. Correct its owner and its mode on the computer of the daemon"
					if a.isLocal(c) {
						// With f.api, the file is in another file system.
						if f, err := a.localSettings(cmd.Context(), c); err == nil && !f.api {
							fix = settingsAccessHint(f.path)
						}
					}
				}
				a.warnf("The settings file has an error: %s. The daemon uses the settings from before the error. %s",
					strings.TrimSuffix(oneLine(*info.SettingsError), "."), fix)
			}
			a.restartNote(strs(info.SettingsRestartKeys))
			if a.isLocal(c) {
				a.noteVersion(info.Version)
			}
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
		Long: `Logs shows the log of the daemon. In a terminal, each line has the time, the
level, the message and the attributes. In a pipe or a file, logs writes the
lines of the log file, which are JSON. --format json always gives the JSON
lines, and --format table always gives the text.

The daemon starts a new log file at 10 MiB and keeps two old files. Logs
shows the old files first.

With systemd, also see: journalctl --user -u sandpitd.`,
		Args: noArgs,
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
			w := a.out
			if !a.jsonOut() && (a.term.StdoutIsTerminal() || flagChanged(cmd.Flags(), "format")) {
				text := daemonlog.NewFormatter(a.out, a.useColor("auto"))
				defer func() { _ = text.Flush() }()
				w = text
			}
			old := daemonlog.Files(file)
			old = slices.DeleteFunc(old, func(name string) bool { return name == file })
			if err := writeTail(w, old, f, tail); err != nil {
				return err
			}
			if !follow {
				return nil
			}
			ctx, cancel := a.signalContext(cmd.Context())
			defer cancel()
			return followFile(ctx, w, file, f)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "wait for new lines")
	cmd.Flags().IntVarP(&tail, "tail", "n", 0, "show only the last N lines (0 shows all)")
	return cmd
}

// writeTail writes the last n lines of the log f (all lines when n is 0),
// and leaves the offset of f at the end. old are the names of the older
// files of the log, the oldest first.
func writeTail(w io.Writer, old []string, f *os.File, n int) error {
	if n <= 0 {
		for _, name := range old {
			if o, err := openShared(name); err == nil {
				_, err = io.Copy(w, o)
				o.Close()
				if err != nil {
					return err
				}
			}
		}
		_, err := io.Copy(w, f)
		return err
	}
	lines, err := lastLines(f, n)
	if err != nil {
		return err
	}
	for i := len(old) - 1; i >= 0 && len(lines) < n; i-- {
		o, err := openShared(old[i])
		if err != nil {
			break
		}
		more, err := lastLines(o, n-len(lines))
		o.Close()
		if err != nil {
			break
		}
		lines = append(more, lines...)
	}
	_, err = io.WriteString(w, strings.Join(lines, ""))
	return err
}

// lastLines returns the last n lines of f, from its last 4 MiB, and leaves
// the offset at the end.
func lastLines(f *os.File, n int) ([]string, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	const window = 4 << 20
	start := max(fi.Size()-window, 0)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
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
	return lines, nil
}

// followFile writes new data of a log file until ctx ends. The daemon
// empties the file when the log rotates, after it copied the content to
// <name>.1. A log tool can also give the file another name, and then
// followFile opens the new file. name is open with openShared, so that this
// command does not stop a rename on Windows.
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
		switch {
		case !os.SameFile(fi, cur):
			nf, err := openShared(name)
			if err != nil {
				continue
			}
			// The end of the file that has another name now.
			_, err = io.Copy(w, f)
			if f != first {
				f.Close()
			}
			f, offset = nf, 0
			if err != nil {
				return err
			}
		case fi.Size() < offset:
			// The lines that came after the last read and before the
			// rotation.
			if o, err := openShared(name + ".1"); err == nil {
				if ofi, err := o.Stat(); err == nil && ofi.Size() > offset {
					_, _ = io.Copy(w, io.NewSectionReader(o, offset, ofi.Size()-offset))
				}
				o.Close()
			}
			if offset, err = f.Seek(0, io.SeekStart); err != nil {
				return err
			}
		}
		n, err := io.Copy(w, f)
		offset += n
		if err != nil {
			return err
		}
	}
}

func (a *app) resetCmd() *cobra.Command {
	var force, all bool
	cmd := &cobra.Command{
		Use:   "reset",
		Short: "Remove all sandboxes, reset the policy and empty the registry mirror",
		Long: `Reset removes all sandboxes and their disks. It removes your rules, the
approval rules and the env rules, and sets the balanced preset. It also
empties the cache of the registry mirror, and removes the build cache and the
package caches that sandboxes share. It first stops the tasks, because a task
makes new sandboxes. Secrets, templates and the results of the tasks stay.

Reset asks first. The question gives the changes of review mode that are not
applied, the work in clone mode that is not on the host, and the checkpoints
that you made. This work is lost with the disks.

The conversations of the agents stay, in the history on this computer. Reset
first copies the conversations of the running sandboxes there. To remove
them, run: sandpit history prune --all

With --all, it removes everything: also the templates, the secrets, the
settings, the conversations in the history, the user service of the daemon
and the folders of Sandpit, as sandpit uninstall does.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if all {
				return a.uninstall(cmd, "sandpit reset --all -f", force, false)
			}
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
				l, err := a.lossesWith(ctx, c, list)
				if err != nil {
					return err
				}
				// The question is about all sandboxes, so it does not list them.
				l.running = nil
				q := l.before() + fmt.Sprintf("Remove all %d sandboxes and their disks", len(list)) + l.lose(", lose ") + ", reset the policy, empty the registry mirror and remove the package caches? The conversations of the agents stay in the history." + l.after()
				if len(active) > 0 {
					q = fmt.Sprintf("Stop %s (%s). ", plural(len(active), "task"), taskNames(active)) + q
				}
				if err := a.confirm(q, "sandpit reset -f"); err != nil {
					return err
				}
			}
			if len(active) > 0 {
				if err := a.stopTasks(ctx, c, active); err != nil {
					return err
				}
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
				a.working("Removing", names)
				rmErr = eachParallel(a, names, func(name string) (struct{}, error) {
					_, err := a.removeSandbox(ctx, c, name, true, c.RemoveSandbox)
					if client.IsNotFound(err) {
						err = nil
					}
					return struct{}{}, err
				}, func(name string, _ struct{}) {
					fmt.Fprintln(a.out, clean(name))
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
			// A daemon of an earlier version has no build cache.
			if _, err := c.ClearBuildCache(ctx); err != nil && !client.IsUnknownCall(err) {
				return err
			}
			if rmErr != nil {
				return rmErr
			}
			if mirrored {
				a.infof("Removed %d sandboxes. The policy is reset. The cache of the registry mirror is empty (%s removed).", len(names), humanSize(freed))
			} else {
				a.infof("Removed %d sandboxes. The policy is reset.", len(names))
			}
			// An earlier daemon has no history, and an error here does not
			// make the reset fail.
			if kept, err := c.ListHistory(ctx, &api.ListHistoryParams{}); err == nil && len(kept) > 0 {
				verb := "stay"
				if len(kept) == 1 {
					verb = "stays"
				}
				a.infof("%s %s in the history. To remove %s, run: sandpit history prune --all", plural(len(kept), "conversation"), verb, itThem(len(kept)))
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not ask for a confirmation")
	cmd.Flags().BoolVar(&all, "all", false, "remove everything of Sandpit, as sandpit uninstall does")
	return cmd
}

// stopTasks stops the tasks of list, because a task makes new sandboxes.
func (a *app) stopTasks(ctx context.Context, c *client.Client, list []api.Task) error {
	for _, t := range list {
		if _, err := c.StopTask(ctx, t.Id, 0); err != nil && !client.IsNotFound(err) {
			return err
		}
	}
	a.infof("Stopped %s.", plural(len(list), "task"))
	return nil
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

// fill adds the version of this CLI.
func (v *versionInfo) fill() {
	v.Client.Version = version.String()
	v.Client.API = version.APIVersion
	v.Client.Go = runtime.Version()
	v.Client.OS, v.Client.Arch = runtime.GOOS, runtime.GOARCH
}

// write writes the versions as text. noDaemon takes the place of the version
// of a daemon that gave no answer.
func (v *versionInfo) write(w io.Writer, noDaemon string) {
	fmt.Fprintf(w, "Client: %s (API %s, %s, %s/%s)\n", v.Client.Version, v.Client.API, v.Client.Go, v.Client.OS, v.Client.Arch)
	if v.Daemon == nil {
		fmt.Fprintf(w, "Daemon: %s\n", noDaemon)
		return
	}
	d := clean(v.Daemon.Version)
	if cm := str(v.Daemon.Commit); cm != "" {
		d += " (" + clean(cm) + ")"
	}
	fmt.Fprintf(w, "Daemon: %s (%s/%s)\n", d, clean(v.Daemon.Os), clean(v.Daemon.Arch))
}

func (a *app) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show the versions of the CLI and the daemon",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var v versionInfo
			v.fill()
			var derr error
			local := false
			if c, err := a.client(); err == nil {
				ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Second)
				v.Daemon, derr = c.SystemInfo(ctx)
				cancel()
				local = a.isLocal(c)
			} else {
				derr = err
			}
			if a.jsonOut() {
				return a.printJSON(v)
			}
			noDaemon := ""
			if derr != nil {
				noDaemon = "not reachable (" + clean(apiMessage(derr)) + ")"
			}
			v.write(a.out, noDaemon)
			if local && v.Daemon != nil {
				a.noteVersion(v.Daemon.Version)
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
	}, a.systemEventsCmd(), a.dialStdioCmd(), a.tlsCmd(), a.systemPluginsCmd(), a.systemSinksCmd(), a.systemProfileCmd())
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
	if l := info.NetworkLog; l != nil && l.Lost > 0 {
		t.row("Network log:", plural(int(l.Lost), "record")+" lost (see sandpit doctor)")
	}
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
