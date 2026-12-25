package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the commands that install and remove the per-user service
// of the daemon (package service). sandpit setup also uses them.

// folderVars are the variables that move the folders of Sandpit. A service
// manager starts the daemon with no variable of the shell. So with one of
// these variables, the CLI and a daemon of the service use other folders,
// and the CLI does not find the daemon.
var folderVars = []string{"SANDPIT_CONFIG_DIR", "SANDPIT_DATA_DIR", "SANDPIT_STATE_DIR", "SANDPIT_RUNTIME_DIR"}

// movedFolders returns the variables of folderVars that are set.
func (a *app) movedFolders() []string {
	var out []string
	for _, v := range folderVars {
		if a.d.Getenv(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

// runSub runs another command of the CLI, with its default flags and no
// arguments, as a part of this command.
func runSub(ctx context.Context, cmd *cobra.Command) error {
	cmd.SetContext(ctx)
	return cmd.RunE(cmd, nil)
}

// kindText names the kind of service for the user.
func kindText(k service.Kind) string {
	switch k {
	case service.KindSystemd:
		return "systemd user service"
	case service.KindLaunchd:
		return "launchd agent"
	case service.KindStartup:
		return "start-up entry of Windows"
	}
	return "background process"
}

// noServiceError tells why this computer or this shell cannot have the
// per-user service of the daemon. "sandpit daemon start" can work there.
type noServiceError struct{ err *sandpitError }

func noService(hint, format string, args ...any) error {
	return &noServiceError{&sandpitError{msg: fmt.Sprintf(format, args...), hint: hint}}
}

func (e *noServiceError) Error() string { return e.err.msg }
func (e *noServiceError) Unwrap() error { return e.err }

// checkMovedFolders gives a *noServiceError when a daemon of the service
// would use other folders than this command.
func (a *app) checkMovedFolders() error {
	if vars := a.movedFolders(); len(vars) > 0 {
		return noService("Remove the variables and run the command again, or start the daemon with: sandpit daemon start",
			"the service does not get %s from this shell, so its daemon would use other folders than this command", strings.Join(vars, ", "))
	}
	return nil
}

// serviceManager returns the manager of the per-user service and the state
// of the service, for install and uninstall. It gives a *noServiceError
// when there can be no service.
func (a *app) serviceManager(ctx context.Context, c *client.Client) (service.Manager, service.Status, error) {
	m, st, ok := a.daemonService(ctx, c)
	if !ok {
		return nil, st, &sandpitError{msg: "cannot read the state of the daemon service", hint: "Start the daemon with: sandpit daemon start"}
	}
	if st.Kind == service.KindProcess {
		msg := "this computer has no per-user service manager"
		if st.Detail != "" {
			msg += ": " + clean(st.Detail)
		}
		return nil, st, noService("Start the daemon with: sandpit daemon start. It then does not start at login.", "%s", msg)
	}
	return m, st, nil
}

// installService installs the per-user service and makes it run the
// daemon. A daemon that runs in the background, from "sandpit daemon
// start", stops first: two daemons cannot use the same folders. The
// sandboxes keep running. changed is false when the service ran before.
func (a *app) installService(ctx context.Context, c *client.Client) (st service.Status, changed bool, err error) {
	if err := a.checkMovedFolders(); err != nil {
		return st, false, err
	}
	m, st, err := a.serviceManager(ctx, c)
	if err != nil {
		return st, false, err
	}
	before := st
	if !st.Installed {
		// A package can give the systemd unit. Else Install needs the path
		// of the daemon.
		if _, err := a.daemonBinary(); err != nil {
			return st, false, err
		}
	}
	if err := m.Install(ctx); err != nil {
		if errors.Is(err, service.ErrRoot) {
			return st, false, noService("Run the command as your own user, with no sudo.", "%s", err)
		}
		return st, false, &sandpitError{msg: err.Error()}
	}
	running := healthy(ctx, c)
	if running && serviceManaged(st.Kind) {
		if st, err = m.Status(ctx); err != nil {
			return st, true, &sandpitError{msg: err.Error()}
		}
		if !st.Running {
			a.infof("The daemon runs in the background. Setting it up as a service...")
			if err := runSub(ctx, a.daemonStopCmd()); err != nil {
				return st, true, err
			}
			running = false
		}
	}
	if !running {
		if err := runSub(ctx, a.daemonStartCmd()); err != nil {
			return st, true, err
		}
	}
	if st, err = m.Status(ctx); err != nil {
		return st, true, &sandpitError{msg: err.Error()}
	}
	return st, !before.Installed || !before.Enabled || !before.Running, nil
}

// serviceResult is the JSON output of daemon install and daemon uninstall.
type serviceResult struct {
	service.Status
	// Linger tells if lingering is on. It is nil when the host has no
	// lingering, or does not tell.
	Linger *bool `json:"linger,omitempty"`
}

// lingerState returns the lingering of the user, or nil when it is not
// known.
func (a *app) lingerState(ctx context.Context, c *client.Client) (service.Lingerer, *bool) {
	m, _, ok := a.daemonService(ctx, c)
	if !ok {
		return nil, nil
	}
	l, ok := m.(service.Lingerer)
	if !ok {
		return nil, nil
	}
	if on, known := l.Linger(ctx); known {
		return l, &on
	}
	return l, nil
}

// lingerCommand is the command of an administrator that turns on
// lingering, with no sudo in it.
func (a *app) lingerCommand() []string {
	return []string{"loginctl", "enable-linger", a.probes.username()}
}

func (a *app) daemonInstallCmd() *cobra.Command {
	var linger bool
	cmd := &cobra.Command{
		Use:   "install [--linger]",
		Short: "Install the daemon as a service of your user, and start it",
		Long: `Install makes the daemon start at each login, and starts it now:

  - Linux: the systemd user unit sandpitd.service. When a package gave the
    unit, install enables it. Else install writes the unit to
    ~/.config/systemd/user. It does not change a unit that you wrote.
  - macOS: a launchd agent in ~/Library/LaunchAgents.
  - Windows: the start-up entry "Sandpit Daemon" of your user.

The service needs no administrator rights, and it is never a service of
root. When the daemon runs in the background already, install stops it and
the service starts a new one. The sandboxes keep running. A second install
changes nothing, or writes the new path of the daemon after it moved.

On Linux, systemd stops the daemon and the sandboxes when your last session
ends. With --linger, they keep running after you log out. Use it on a
server.

The service does not get the variables of your shell. Install refuses to
work when SANDPIT_CONFIG_DIR, SANDPIT_DATA_DIR, SANDPIT_STATE_DIR or
SANDPIT_RUNTIME_DIR is set. On a system with no service manager, for
example in a container, use "sandpit daemon start".`,
		Example: `  sandpit daemon install
  sandpit daemon install --linger`,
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
			st, changed, err := a.installService(ctx, c)
			if err != nil {
				return err
			}
			l, on := a.lingerState(ctx, c)
			if linger {
				if l == nil {
					return &cmdError{msg: "the service is installed, but this system has no lingering", hint: "Run the command without --linger."}
				}
				if on == nil || !*on {
					if err := l.EnableLinger(ctx); err != nil {
						return &cmdError{msg: "the service is installed, but lingering is off: " + err.Error(), hint: "Run: sudo " + shellQuote(a.lingerCommand())}
					}
					on = ptr(true)
				}
			}
			if a.jsonOut() {
				return a.printJSON(serviceResult{Status: st, Linger: on})
			}
			verb := "is installed"
			if !changed {
				verb = "was installed already"
			}
			fmt.Fprintf(a.out, "The daemon %s as a %s, and it runs.\n", verb, kindText(st.Kind))
			if st.Path != "" {
				a.infof("Service: %s", clean(st.Path))
			}
			a.noteOtherVersion(ctx, c)
			switch {
			case linger:
				a.infof("Lingering is on: the daemon and the sandboxes keep running after you log out.")
			case on != nil && !*on && headless(a.d.Getenv, a.probes.goos):
				a.infof("systemd stops the daemon and the sandboxes when you log out. To keep them running: sandpit daemon install --linger")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&linger, "linger", false, "keep the daemon and the sandboxes running after you log out (Linux with systemd)")
	return cmd
}

// noteOtherVersion tells the user to restart a daemon that has another
// version than the CLI, for example after an update.
func (a *app) noteOtherVersion(ctx context.Context, c *client.Client) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	info, err := c.SystemInfo(ctx)
	if err != nil || info.Version == "" || info.Version == version.Version {
		return
	}
	a.warnf("the daemon that runs has version %s, and this command has version %s. Restart the daemon with: sandpit daemon stop, then sandpit daemon start. The sandboxes keep running.",
		clean(info.Version), version.Version)
}

func (a *app) daemonUninstallCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Remove the service of the daemon",
		Long: `Uninstall removes the service that "sandpit daemon install" or the desktop
app made. The daemon then does not start at login. With systemd and launchd,
uninstall also stops the daemon. The sandboxes keep running, and your
settings, secrets and templates stay.

A systemd unit that a package installed, or that you wrote, stays on the
disk. Uninstall only turns it off. Lingering also stays as it is.`,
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
			m, st, err := a.serviceManager(ctx, c)
			if err != nil {
				return err
			}
			was, ran := st.Installed && (st.Enabled || st.Running), st.Running
			if st.Installed {
				if err := m.Uninstall(ctx); err != nil {
					return &sandpitError{msg: err.Error()}
				}
				if st, err = m.Status(ctx); err != nil {
					return &sandpitError{msg: err.Error()}
				}
			}
			if a.jsonOut() {
				_, on := a.lingerState(ctx, c)
				return a.printJSON(serviceResult{Status: st, Linger: on})
			}
			switch {
			case !was:
				a.infof("The daemon service is not installed.")
				return nil
			case st.Installed:
				fmt.Fprintf(a.out, "The %s is off. Its file %s stays, because Sandpit did not write it.\n", kindText(st.Kind), clean(st.Path))
			default:
				fmt.Fprintf(a.out, "The %s is removed.\n", kindText(st.Kind))
			}
			if ran && serviceManaged(st.Kind) {
				a.infof("The daemon is stopped, and the sandboxes keep running. To start it again: sandpit daemon start")
			}
			return nil
		},
	}
}
