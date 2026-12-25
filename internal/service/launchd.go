package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// launchdManager manages the launchd agent of the daemon.
type launchdManager struct {
	o Options
	// unloadWait is the longest wait for the end of an unload. poll is the
	// time between two looks at the agent.
	unloadWait, poll time.Duration
}

func newLaunchd(o Options) Manager {
	return &launchdManager{o: o, unloadWait: launchdUnloadWait, poll: 100 * time.Millisecond}
}

// launchdUnloadWait is more than ExitTimeOut of the property list: launchd
// kills a daemon that does not stop before that time.
const launchdUnloadWait = (launchdExitTimeOut + 5) * time.Second

func (m *launchdManager) Kind() Kind { return KindLaunchd }

// plistPath is the property list of the agent.
func (m *launchdManager) plistPath() string {
	return filepath.Join(m.o.HomeDir, "Library", "LaunchAgents", LaunchdLabel+".plist")
}

// translocated is in the path of an app that macOS runs from a random,
// temporary folder (App Translocation). macOS does this with a downloaded app
// that the user opens in the disk image or in the Downloads folder.
const translocated = "/AppTranslocation/"

// The launchd domains of a user. The first one is there while the user has
// a graphical session (session type Aqua). The second one is there for each
// user with processes, for example on a Mac that the user reaches only with
// SSH. It takes only an agent with the session type Background.
const (
	launchdGUI  = "gui/"
	launchdUser = "user/"
)

// domain is the launchd domain of the agent. Its property list tells the
// session type. An agent that is not installed belongs to the graphical
// session.
func (m *launchdManager) domain() string {
	d := launchdGUI
	if data, err := os.ReadFile(m.plistPath()); err == nil && bytes.Contains(data, []byte(launchdBackground)) {
		d = launchdUser
	}
	return d + strconv.Itoa(m.o.UID)
}

// hasGUI tells if the user has a graphical session.
func (m *launchdManager) hasGUI(ctx context.Context) bool {
	_, err := m.o.Run.Run(ctx, "launchctl", "print", launchdGUI+strconv.Itoa(m.o.UID))
	return err == nil
}

// target names the agent in the launchd domain.
func (m *launchdManager) target() string { return m.domain() + "/" + LaunchdLabel }

// installed tells if the property list exists.
func (m *launchdManager) installed() bool {
	fi, err := os.Lstat(m.plistPath())
	return err == nil && fi.Mode().IsRegular()
}

// print returns the state of the loaded agent. ok is false when launchd
// has not loaded it.
func (m *launchdManager) print(ctx context.Context) (out string, ok bool) {
	out, err := m.o.Run.Run(ctx, "launchctl", "print", m.target())
	return out, err == nil
}

// Install writes the property list and enables the agent. When launchd
// has the agent loaded already, it keeps the old property list until Stop
// and Start (or the next login). When the user has no graphical session,
// the agent gets the session type Background. A later Install in a graphical
// session changes this.
func (m *launchdManager) Install(ctx context.Context) error {
	if m.o.privileged() {
		return ErrRoot
	}
	if strings.Contains(m.o.DaemonPath, translocated) {
		return ErrTranslocated
	}
	background := !m.hasGUI(ctx)
	data, err := LaunchdPlist(LaunchdLabel, m.o.DaemonPath, m.o.LogDir, background)
	if err != nil {
		return err
	}
	if err := m.prepareLog(); err != nil {
		return err
	}
	// An agent that runs in the other domain must not stay: two agents
	// would start two daemons.
	if m.installed() && strings.HasPrefix(m.domain(), launchdUser) != background {
		if err := m.Stop(ctx); err != nil {
			return err
		}
	}
	if _, err := writeFile(m.plistPath(), data); err != nil {
		return fmt.Errorf("write the launchd agent: %w", err)
	}
	// An earlier "launchctl disable" stops the agent at login. Undo it.
	_, err = m.o.run(ctx, "launchctl", "enable", m.target())
	return err
}

// prepareLog makes the log folder (mode 0700) and the daemon log (mode
// 0600). launchd opens StandardOutPath when it starts the daemon. It does
// not make the folder, and it makes a new file that other users can read.
func (m *launchdManager) prepareLog() error {
	if err := os.MkdirAll(m.o.LogDir, 0o700); err != nil {
		return fmt.Errorf("make the log folder: %w", err)
	}
	f, err := os.OpenFile(m.o.logFile(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open the daemon log: %w", err)
	}
	return f.Close()
}

func (m *launchdManager) Uninstall(ctx context.Context) error {
	if err := m.Stop(ctx); err != nil {
		return err
	}
	if err := os.Remove(m.plistPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the launchd agent: %w", err)
	}
	return nil
}

func (m *launchdManager) Start(ctx context.Context) error {
	if !m.installed() {
		return ErrNotInstalled
	}
	if err := m.prepareLog(); err != nil {
		return err
	}
	kickstart := func() error {
		_, err := m.o.run(ctx, "launchctl", "kickstart", m.target())
		return err
	}
	if _, ok := m.print(ctx); ok {
		// Start the daemon when the agent is loaded but the daemon does not
		// run. Without -k, kickstart does not stop a daemon that runs.
		err := kickstart()
		if err == nil {
			return nil
		}
		if _, ok := m.print(ctx); ok {
			return err
		}
		// The agent was in the unload of a stop, which ended now.
	}
	// Load the agent. RunAtLoad starts the daemon.
	if _, err := m.o.run(ctx, "launchctl", "bootstrap", m.domain(), m.plistPath()); err != nil {
		return err
	}
	return kickstart()
}

func (m *launchdManager) Stop(ctx context.Context) error {
	if _, ok := m.print(ctx); !ok {
		return ctx.Err()
	}
	// bootout unloads the agent, so KeepAlive does not start the daemon
	// again. AbandonProcessGroup keeps the sandbox helpers running. Start
	// loads the agent again.
	args := []string{"bootout", m.target()}
	if out, err := m.o.Run.Run(ctx, "launchctl", args...); err != nil && !launchdInProgress(out, err) {
		return commandError("launchctl", args, out, err)
	}
	return m.waitUnloaded(ctx)
}

// launchdInProgress tells if bootout failed with EINPROGRESS: "Boot-out
// failed: 36: Operation now in progress". The daemon then got SIGTERM, and
// launchd unloads the agent when the daemon ends.
func launchdInProgress(out string, err error) bool {
	const inProgress = 36 // EINPROGRESS of macOS
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == inProgress || strings.Contains(out, "failed: 36:")
}

// waitUnloaded waits until launchd has unloaded the agent. A Start before
// that would find the old agent, which goes away a moment later.
func (m *launchdManager) waitUnloaded(ctx context.Context) error {
	deadline := time.Now().Add(m.unloadWait)
	for {
		if _, ok := m.print(ctx); !ok {
			// A look that the end of ctx stopped tells nothing.
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("launchd did not stop the daemon within %s", m.unloadWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.poll):
		}
	}
}

func (m *launchdManager) Status(ctx context.Context) (Status, error) {
	st := Status{Kind: KindLaunchd, Path: m.plistPath()}
	st.Installed = m.installed()
	if st.Installed {
		st.Enabled = true
		if out, err := m.o.Run.Run(ctx, "launchctl", "print-disabled", m.domain()); err == nil && launchdDisabled(out, LaunchdLabel) {
			st.Enabled = false
			st.Detail = "launchd has the agent disabled, so it does not start at login"
		}
	}
	if out, ok := m.print(ctx); ok {
		st.Running = launchdRunning(out)
	}
	return st, nil
}

// launchdDisabled tells if the output of "launchctl print-disabled"
// marks the label as disabled. macOS 11 and later write
// `"label" => disabled`; older versions write `"label" => true`.
func launchdDisabled(out, label string) bool {
	want := `"` + label + `"`
	for line := range strings.Lines(out) {
		name, value, ok := strings.Cut(strings.TrimSpace(line), "=>")
		if !ok || strings.TrimSpace(name) != want {
			continue
		}
		switch strings.TrimSpace(value) {
		case "disabled", "true":
			return true
		}
		return false
	}
	return false
}

// launchdRunning tells if the output of "launchctl print" shows a job
// that runs. The top-level block has the line "state = running".
func launchdRunning(out string) bool {
	for line := range strings.Lines(out) {
		if strings.TrimSpace(line) == "state = running" {
			return true
		}
	}
	return false
}
