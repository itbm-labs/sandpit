package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm/sandpit/internal/version"
	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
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

const unitName = "sandpitd.service"

// hasUserUnit tells if systemd knows the user unit of the daemon.
func (a *app) hasUserUnit() bool {
	if _, err := a.probes.lookPath("systemctl"); err != nil {
		return false
	}
	_, err := a.probes.run("systemctl", "--user", "cat", unitName)
	return err == nil
}

// daemonBinary finds sandpitd: next to the CLI binary, then in PATH.
func (a *app) daemonBinary() (string, error) {
	if exe, err := a.probes.executable(); err == nil {
		if r, err := filepath.EvalSymlinks(exe); err == nil {
			exe = r
		}
		p := filepath.Join(filepath.Dir(exe), "sandpitd")
		if fi, err := a.probes.stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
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
	if filepath.Clean(c.Socket()) == filepath.Clean(p.Socket()) {
		return nil
	}
	return &sandpitError{
		msg: fmt.Sprintf("%s manages only the local daemon at %s, not the daemon at %s (from --host or SANDPIT_HOST)",
			cmd.CommandPath(), p.Socket(), c.Socket()),
		hint: "Remove --host and SANDPIT_HOST. To run sandpitd with another socket, set SANDPIT_RUNTIME_DIR for sandpitd and for the CLI.",
	}
}

func (a *app) daemonStartCmd() *cobra.Command {
	var wait time.Duration
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start the daemon",
		Long: `Start starts sandpitd. If the systemd user unit sandpitd.service exists,
start uses "systemctl --user start sandpitd". Else it starts sandpitd in the
background, with its output in the daemon log. Start waits until the daemon
answers.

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
			if a.hasUserUnit() {
				a.infof("Starting %s with systemd...", unitName)
				if out, err := a.probes.run("systemctl", "--user", "start", "sandpitd"); err != nil {
					return &sandpitError{msg: "systemctl --user start sandpitd failed: " + strings.TrimSpace(out), hint: "journalctl --user -u sandpitd"}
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
				if err := os.MkdirAll(p.StateDir, 0o700); err != nil {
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
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			if err := a.localDaemon(cmd, c); err != nil {
				return err
			}
			if a.hasUserUnit() {
				if _, err := a.probes.run("systemctl", "--user", "is-active", "--quiet", "sandpitd"); err == nil {
					if out, err := a.probes.run("systemctl", "--user", "stop", "sandpitd"); err != nil {
						return &sandpitError{msg: "systemctl --user stop sandpitd failed: " + strings.TrimSpace(out)}
					}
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
			comm, ok := a.processName(pid)
			if !ok {
				return &sandpitError{msg: fmt.Sprintf("cannot see if process %d of the PID file is sandpitd", pid), hint: fmt.Sprintf("Stop the daemon by hand: kill %d", pid)}
			}
			if !strings.HasPrefix(comm, "sandpitd") {
				return &sandpitError{msg: fmt.Sprintf("process %d of the PID file is not sandpitd", pid), hint: "Remove the old PID file " + p.PIDFile()}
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
			fmt.Fprintf(a.out, "The daemon runs: version %s, PID %s, socket %s.\n", clean(info.Version), pid, c.Socket())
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
			f, err := os.Open(file)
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
// file again when the log rotates.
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
			nf, err := os.Open(name)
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
		Short: "Show the disk usage of templates and sandboxes",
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
		Short: "Remove all sandboxes and reset the policy",
		Long:  "Reset removes all sandboxes and their disks, removes all user rules and sets the balanced preset. Secrets and templates stay.",
		Args:  noArgs,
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
			if !force {
				q := fmt.Sprintf("Remove all %d sandboxes and their disks, and reset the policy?", len(list))
				if err := a.confirm(q, "sandpit reset -f"); err != nil {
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
			if rmErr != nil {
				return rmErr
			}
			a.infof("Removed %d sandboxes. The policy is reset.", len(names))
			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not ask for a confirmation")
	return cmd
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
	}, laterCmd("dial-stdio", "Connect stdin and stdout to the daemon, for remote hosts (phase 4)", "Remote host access (ssh:// and tcp://)", 4))
	return cmd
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

// firstLine returns the first line of s.
func firstLine(s string) string {
	sc := bufio.NewScanner(strings.NewReader(s))
	if sc.Scan() {
		return strings.TrimSpace(sc.Text())
	}
	return ""
}
