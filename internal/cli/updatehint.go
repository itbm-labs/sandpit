package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/update"
	"github.com/itbm-labs/sandpit/internal/version"
)

// This file has the hint about a new version. It is off by default: the
// user turns it on with the key updates.check, or in sandpit setup.
//
// A command never waits for the network. When it is time for a look, the
// command starts "sandpit upgrade --background" and ends. That process
// writes the latest version to the state folder, and a later command shows
// it. So the CLI asks GitHub at most one time each day, also when it has no
// network, and it shows at most one hint each day.

// noHintCommands are the commands that show no hint: they are about the
// version already, or their output is for a program.
var noHintCommands = []string{"upgrade", "setup", "completion", "help", "version"}

// updateHint shows the hint after a command. cmd is the command that ran,
// and code is its exit code. After an error, the error is more important.
func (a *app) updateHint(cmd *cobra.Command, code int) {
	current, released := update.Release(version.Version)
	if code != exitOK || !released || cmd == nil || !cmd.HasParent() || a.quiet || a.noInput || a.jsonOut() || a.d.Getenv("CI") != "" || !a.errTerminal() {
		return
	}
	for c := cmd; c.HasParent(); c = c.Parent() {
		if c.Hidden || !c.Parent().HasParent() && slices.Contains(noHintCommands, c.Name()) {
			return
		}
	}
	file, on := a.updatesCheck()
	if !on {
		return
	}
	st, now := update.LoadState(file), time.Now()
	latest, show := st.Hint(current, now)
	look := st.CheckDue(now)
	if !show && !look {
		return
	}
	if show {
		st.Hinted = now
	}
	if look {
		st.Checked = now
	}
	// With no state, each command would show the hint and ask GitHub.
	if err := st.Save(file); err != nil {
		return
	}
	if show {
		fmt.Fprintf(a.errOut, "\nSandpit %s is available. This is Sandpit %s. To update, run: sandpit upgrade\n", latest, current)
		fmt.Fprintln(a.errOut, "To turn this hint off, run: sandpit settings set updates.check false")
	}
	if look {
		a.lookForUpdate()
	}
}

// lookForUpdate starts a process that writes the latest version to the
// state folder. It does not wait for the process.
func (a *app) lookForUpdate() {
	exe, err := a.probes.executable()
	if err != nil {
		return
	}
	c := exec.Command(exe, "upgrade", "--background")
	c.Dir = "/"
	detach(c)
	if a.probes.start(c) == nil && c.Process != nil {
		_ = c.Process.Release()
	}
}

// refresh is the work of that process. It is silent: the next look is in a
// day, also after an error.
func (r *upgradeRun) refresh(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, upgradeRefreshTimeout)
	defer cancel()
	if latest, err := r.src.Latest(ctx); err == nil {
		r.a.rememberLatest(latest)
	}
	return nil
}

// updatesCheck tells if the user turned the hint on, and gives the file of
// its state.
func (a *app) updatesCheck() (stateFile string, on bool) {
	p, err := a.d.Paths()
	if err != nil {
		return "", false
	}
	s, err := config.Load(p.SettingsFile())
	if err != nil || !s.Updates.Check {
		return "", false
	}
	return update.StateFile(p.StateDir), true
}

// rememberLatest writes the latest version to the state, when the hint is
// on.
func (a *app) rememberLatest(v update.Version) {
	file, on := a.updatesCheck()
	if !on {
		return
	}
	st := update.LoadState(file)
	st.Checked, st.Latest = time.Now(), v.String()
	_ = st.Save(file)
}

// errTerminal tells if stderr is a terminal.
func (a *app) errTerminal() bool {
	if a.probes.errTerminal != nil {
		return a.probes.errTerminal()
	}
	f, ok := a.errOut.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
