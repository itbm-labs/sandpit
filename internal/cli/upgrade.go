package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/update"
	"github.com/itbm-labs/sandpit/internal/version"
)

// This file has "sandpit upgrade". Package internal/update finds, checks
// and installs a release. This command selects the way that fits the
// install, tells the user what happens, and starts the new daemon.

// installURLEnv is the variable with another place of the releases. The
// installer script reads it too.
const installURLEnv = "SANDPIT_INSTALL_URL"

// newUpdater makes the updater. Tests replace it, because a build from
// source has no release key.
var newUpdater = update.New

// upgradeRefreshTimeout limits the daily look for a new version.
const upgradeRefreshTimeout = time.Minute

type upgradeOpts struct {
	check, rollback, restart, background bool
}

// upgradeResult is the JSON output of upgrade.
type upgradeResult struct {
	// Current is the version before the update.
	Current string `json:"current"`
	// Latest is the version of the latest release. It is empty for
	// --rollback.
	Latest string `json:"latest,omitempty"`
	// UpdateAvailable tells that Latest is newer than Current. It is false
	// for a build that is not a release.
	UpdateAvailable bool `json:"update_available"`
	// Install is how Sandpit came to this computer: an update.Kind.
	Install update.Kind `json:"install"`
	// Command updates Sandpit. It is empty when no command can do that.
	Command string `json:"command,omitempty"`
	// Notes is the page of the latest release.
	Notes string `json:"notes,omitempty"`
	// Version is the version that is installed now.
	Version string `json:"version"`
	// DaemonRestarted tells that the daemon runs with Version now.
	DaemonRestarted bool `json:"daemon_restarted"`
}

// upgradeRun is one run of upgrade.
type upgradeRun struct {
	a   *app
	o   upgradeOpts
	src *update.Source
	in  update.Install
	res upgradeResult
}

func (a *app) upgradeCmd() *cobra.Command {
	var o upgradeOpts
	cmd := &cobra.Command{
		Use:   "upgrade [--check | --rollback] [--restart]",
		Short: "Install the latest version of Sandpit on this computer",
		Long: `Upgrade asks GitHub for the latest release of Sandpit, and updates this
computer when the release is newer. The request has no data about you or
about this computer.

The way of the update depends on the install:

  - The installer script or the tarball: upgrade downloads the new version,
    checks its signature and its SHA-256, and exchanges the folder of the
    programs in one step. The old version stays next to it, and
    "sandpit upgrade --rollback" goes back.
  - The .deb or .rpm package: upgrade downloads the new package, checks it
    and shows the command that installs it. In a terminal, upgrade also
    offers to run the command. With the apt or dnf repository of Sandpit,
    "apt upgrade" and "dnf upgrade" also install new versions.
  - Another way, for example Homebrew or winget: upgrade shows the command
    or the steps.

The sandboxes keep running during an update. The daemon uses the old version
until it starts again. Upgrade asks before it starts the daemon again. The
terminals that are open in the sandboxes then connect again. When the new
daemon does not start, upgrade puts the old version of a tarball back.

Upgrade checks the signature with the public key of the project, which is in
the release builds, or with the program cosign. It does not install a
release with no good signature.

To see a hint when there is a new version, set the key updates.check. The
hint is off by default.`,
		Example: `  sandpit upgrade --check
  sandpit upgrade
  sandpit upgrade --restart
  sandpit upgrade --rollback`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if o.check && (o.rollback || o.restart) {
				return usagef(cmd, "--check changes nothing, so it does not work with --rollback or --restart")
			}
			if a.host != "" && a.host != hostcreds.Local {
				return usagef(cmd, "upgrade updates only this computer; to update another host, run the command there")
			}
			// SANDPIT_HOST and the current host of "sandpit host use" can
			// name another computer.
			a.host = hostcreds.Local
			ctx, stop := a.signalContext(cmd.Context())
			defer stop()
			r := &upgradeRun{a: a, o: o}
			err := r.run(ctx)
			if ctx.Err() != nil && cmd.Context().Err() == nil && !o.background {
				fmt.Fprintf(a.errOut, "Stopped. The installed version is %s.\n", clean(r.res.Version))
				return &exitError{code: signalExit(os.Interrupt)}
			}
			return err
		},
	}
	f := cmd.Flags()
	f.BoolVar(&o.check, "check", false, "only tell if there is a newer version")
	f.BoolVar(&o.rollback, "rollback", false, "go back to the version before the last update (only an install from the tarball)")
	f.BoolVar(&o.restart, "restart", false, "start the daemon again after the update, and do not ask")
	// The daily look for a new version runs this command (updatehint.go).
	f.BoolVar(&o.background, "background", false, "write the latest version to the state folder, and print nothing")
	_ = f.MarkHidden("background")
	return cmd
}

func (r *upgradeRun) run(ctx context.Context) error {
	a := r.a
	src, err := update.NewSource(a.d.Getenv(installURLEnv))
	if err != nil {
		return &sandpitError{msg: err.Error()}
	}
	r.src = src
	if r.o.background {
		return r.refresh(ctx)
	}
	exe, err := a.probes.executable()
	if err != nil {
		return &sandpitError{msg: "cannot find the path of the sandpit program: " + err.Error()}
	}
	r.in = update.Detect(update.Host{GOOS: a.probes.goos, Run: a.probes.run, LookPath: a.probes.lookPath}, a.realPath(exe), version.Version)
	// On Linux, os.Executable follows this process to the folder of the old
	// version after the update. The new daemon is at the path from before.
	a.probes.executable = func() (string, error) { return r.in.Program, nil }
	r.res = upgradeResult{Current: version.Version, Version: version.Version, Install: r.in.Kind}
	if r.o.rollback {
		err = r.rollback(ctx)
	} else {
		err = r.update(ctx)
	}
	if err != nil {
		return r.explain(err)
	}
	if a.jsonOut() {
		return a.printJSON(r.res)
	}
	return nil
}

// update compares the versions, and installs the latest release.
func (r *upgradeRun) update(ctx context.Context) error {
	a := r.a
	latest, err := r.src.Latest(ctx)
	if err != nil {
		return err
	}
	a.rememberLatest(latest)
	r.res.Latest, r.res.Notes = latest.String(), r.src.Page(latest)
	current, released := update.Release(version.Version)
	newer := released && latest.Compare(current) > 0
	r.res.UpdateAvailable = newer
	steps, command := r.steps()
	r.res.Command = command
	if a.jsonOut() && r.o.check {
		return nil
	}
	say := a.infof
	if r.o.check {
		// The answer is the output of --check.
		say = func(format string, args ...any) { fmt.Fprintf(a.out, format+"\n", args...) }
	}
	switch {
	case !released:
		say("This is Sandpit %s, which is not a release. The latest release is %s.", clean(version.Version), latest)
		say("%s", steps)
		return nil
	case !newer && latest.Compare(current) < 0:
		say("This is Sandpit %s. It is newer than the latest release, which is %s.", current, latest)
	case !newer:
		say("Sandpit %s is the latest version.", current)
	case r.o.check:
		say("Sandpit %s is available. This is Sandpit %s.", latest, current)
		say("What is new: %s", r.res.Notes)
		say("%s", steps)
	}
	if r.o.check {
		return nil
	}
	if !newer {
		r.removeDownloads()
		return r.daemon(ctx, false)
	}
	a.infof("This is Sandpit %s. The latest version is %s: %s", current, latest, r.res.Notes)
	switch r.in.Kind {
	case update.KindTarball:
		return r.tarball(ctx, latest)
	case update.KindDeb, update.KindRPM:
		return r.packageFile(ctx, latest)
	}
	a.infof("%s", steps)
	return nil
}

// steps tells how to update this install, and gives the command for it.
// command is empty when there is no command.
func (r *upgradeRun) steps() (text, command string) {
	switch r.in.Kind {
	case update.KindTarball, update.KindDeb, update.KindRPM:
		if _, released := update.Release(version.Version); !released {
			break
		}
		return "To update, run: sandpit upgrade", "sandpit upgrade"
	case update.KindBrew:
		command = "brew upgrade sandpit"
		return "Homebrew installed Sandpit. To update, run: " + command +
			"\nIf you made the tap yourself, first copy the formula of the new release into it: " + docInstall + "#install-with-homebrew", command
	case update.KindWindows:
		command = "winget upgrade --id Sandpit.Sandpit -e"
		return "To update, run: " + command + "\nOr install the new MSI file from the page of the release.", command
	case update.KindPacman:
		return "pacman installed Sandpit. Update it in the same way as you installed it, for example with your AUR helper.", ""
	case update.KindNix:
		return "Nix installed Sandpit. Update the flake that has it. For a Nix profile, run: nix profile upgrade sandpit", ""
	case update.KindApp:
		return "This program is a part of the Sandpit app. To update, open the app and go to Settings > Updates.", ""
	case update.KindSource:
		return "To update a build from source, get the new source and build it again: " + docInstall + "#install-from-source", ""
	}
	command = r.src.InstallCommand()
	return "To install the latest release with the installer script, run: " + command, command
}

// tarball replaces the programs with the release v.
func (r *upgradeRun) tarball(ctx context.Context, v update.Version) error {
	a, dir := r.a, r.in.Dir
	if err := update.CheckTarball(dir); err != nil {
		return err
	}
	u, err := r.updater("Downloading Sandpit " + v.String())
	if err != nil {
		return err
	}
	if err := u.InstallTarball(ctx, dir, v); err != nil {
		return err
	}
	r.res.Version = v.String()
	a.infof("Sandpit %s is installed in %s. Its signature is good.", v, clean(dir))
	a.infof("The old version stays in %s. To go back to it, run: sandpit upgrade --rollback", clean(update.OldDir(dir)))
	return r.daemon(ctx, true)
}

// packageFile downloads the package of the release v, and offers to install
// it with the package manager.
func (r *upgradeRun) packageFile(ctx context.Context, v update.Version) error {
	a := r.a
	dir, err := r.downloads()
	if err != nil {
		return err
	}
	if err := paths.MakeDir(filepath.Dir(dir)); err != nil {
		return err
	}
	u, err := r.updater("Downloading the package of Sandpit " + v.String())
	if err != nil {
		return err
	}
	file, err := u.Package(ctx, r.in.Kind, v, dir)
	if err != nil {
		return err
	}
	argv := r.packageManager(file)
	run, able := a.asRoot(argv, a.canAsk())
	show, _ := a.asRoot(argv, true)
	line := shellQuote(show)
	r.res.Command = line
	a.infof("The package is in %s. Its signature is good.", clean(file))
	yes := false
	switch {
	case !able:
		a.infof("To install it, run this command as root:")
	case a.canAsk():
		a.infof("This command installs it:")
		a.infof("  %s", clean(line))
		if yes, err = a.askDefault(ctx, "Run it now?", true); err != nil {
			return err
		}
		if !yes {
			a.infof("Nothing changed. You can run the command later.")
			return nil
		}
	default:
		a.infof("To install it, run this command:")
	}
	if !yes {
		if !a.jsonOut() {
			fmt.Fprintln(a.out, clean(line))
		}
		return nil
	}
	term := a.probes.terminal
	if term == nil {
		term = runTerminal
	}
	if err := term(ctx, run, a.stdin, a.errOut); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &cmdError{msg: "the command failed (" + err.Error() + "): " + line, hint: "Correct the problem, then run the command again."}
	}
	out, err := a.probes.stdout(r.in.Program, "--version")
	if f := strings.Fields(out); err != nil || len(f) < 3 || f[2] != v.String() {
		return &cmdError{msg: fmt.Sprintf("the package manager ended, but %s does not have the version %s", r.in.Program, v), hint: "Look at the messages of the package manager above."}
	}
	r.res.Version = v.String()
	r.removeDownloads()
	a.infof("Sandpit %s is installed.", v)
	return r.daemon(ctx, false)
}

// packageManager returns the command that installs a package file.
func (r *upgradeRun) packageManager(file string) []string {
	if r.in.Kind == update.KindDeb {
		return []string{"apt-get", "install", file}
	}
	for _, m := range [][]string{{"dnf", "install"}, {"yum", "install"}, {"zypper", "install", "--allow-unsigned-rpm"}} {
		if _, err := r.a.probes.lookPath(m[0]); err == nil {
			return append(m, file)
		}
	}
	return []string{"rpm", "-U", file}
}

// downloads is the folder for the packages.
func (r *upgradeRun) downloads() (string, error) {
	p, err := r.a.d.Paths()
	if err != nil {
		return "", err
	}
	return filepath.Join(p.StateDir, "updates"), nil
}

// removeDownloads removes a package that nothing needs now.
func (r *upgradeRun) removeDownloads() {
	if dir, err := r.downloads(); err == nil {
		_ = os.RemoveAll(dir)
	}
}

// updater makes the updater, and shows the progress of the download.
func (r *upgradeRun) updater(what string) (*update.Updater, error) {
	a := r.a
	u, err := newUpdater(r.src)
	if err != nil {
		return nil, err
	}
	if !u.CanVerify() {
		return nil, update.ErrNoKey
	}
	switch {
	case a.quiet:
	case a.errTerminal():
		u.Progress = a.showProgress(what)
	default:
		a.infof("%s...", what)
	}
	return u, nil
}

// showProgress returns a function that shows the state of a download on one
// line of the terminal.
func (a *app) showProgress(what string) func(done, total int64) {
	var last time.Time
	return func(done, total int64) {
		end := done == total
		if now := time.Now(); !end && now.Sub(last) < 200*time.Millisecond {
			return
		} else {
			last = now
		}
		state := humanSize(done)
		if total > 0 {
			state = fmt.Sprintf("%3d%%", done*100/total)
		}
		fmt.Fprintf(a.errOut, "\r%s: %s ", what, state)
		if end {
			fmt.Fprintln(a.errOut)
		}
	}
}

// rollback puts the version before the last update back.
func (r *upgradeRun) rollback(ctx context.Context) error {
	a := r.a
	other := "To install another version, run: " + r.src.InstallCommand() + " -s -- --version VERSION"
	if r.in.Kind != update.KindTarball {
		return &cmdError{msg: "only an install from the tarball keeps the version before the update", hint: other}
	}
	v, err := update.Rollback(ctx, r.in.Dir)
	if errors.Is(err, update.ErrNoRollback) {
		return &cmdError{msg: "there is no older version in " + update.OldDir(r.in.Dir), hint: other}
	}
	if err != nil {
		return err
	}
	r.res.Version = v
	a.infof("Sandpit %s is back in %s. To undo this, run the command again.", clean(v), clean(r.in.Dir))
	return r.daemon(ctx, false)
}

// daemon starts the daemon again when it runs with another version than the
// programs on the disk. It asks first, or --restart answers. With back, a
// new daemon that does not start brings the old version back.
func (r *upgradeRun) daemon(ctx context.Context, back bool) error {
	a, want := r.a, r.res.Version
	if a.probes.goos != "windows" && a.probes.uid() == 0 && a.d.Getenv("SUDO_USER") != "" {
		a.infof("The daemon belongs to your own user. When it runs, restart it with no sudo: sandpit daemon restart")
		return nil
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	running := r.daemonVersion(ctx)
	if running == "" || running == want {
		return nil
	}
	yes := r.o.restart
	if !yes && a.canAsk() {
		q := fmt.Sprintf("The daemon that runs has version %s. Start the daemon again with version %s? The sandboxes keep running, and the terminals that are open in them connect again.", running, want)
		if yes, err = a.askDefault(ctx, q, true); err != nil {
			return err
		}
	}
	if !yes {
		a.infof("The daemon still has version %s. To start version %s, run: %s", clean(running), clean(want), a.restartText(c))
		return nil
	}
	// The paths of the programs do not change, so this process starts the
	// new daemon.
	if err := a.stopDaemon(ctx, c); err != nil {
		return err
	}
	err = a.startDaemon(ctx, c, startWait, false)
	if err == nil {
		if got := r.daemonVersion(ctx); got != want && got != "" {
			return &cmdError{msg: fmt.Sprintf("the daemon has version %s after the start, and not %s", got, want),
				hint: "Another install of Sandpit can have the daemon. Look at: sandpit doctor"}
		}
		r.res.DaemonRestarted = true
		return nil
	}
	if !back || ctx.Err() != nil {
		return err
	}
	_, msg, hint := classify(err)
	a.warnf("The daemon of version %s does not start: %s", clean(want), clean(oneLine(msg)))
	old, rerr := update.Rollback(ctx, r.in.Dir)
	if rerr != nil {
		return &sandpitError{msg: "cannot put the old version back: " + rerr.Error(), hint: hint}
	}
	r.res.Version = old
	// The new daemon can still be on its way, for example on a slow computer.
	if err := a.stopDaemon(ctx, c); err != nil {
		return err
	}
	if err := a.startDaemon(ctx, c, startWait, false); err != nil {
		return err
	}
	return &cmdError{msg: fmt.Sprintf("the daemon of version %s does not start, so version %s is back, and its daemon runs", want, old),
		hint: cmp.Or(hint, "Look at the log: sandpit daemon logs --tail 50")}
}

// daemonVersion returns the version of the daemon that runs, or an empty
// text.
func (r *upgradeRun) daemonVersion(ctx context.Context) string {
	c, err := r.a.client()
	if err != nil || !healthy(ctx, c) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, setupInfoTimeout)
	defer cancel()
	info, err := c.SystemInfo(ctx)
	if err != nil {
		return ""
	}
	return info.Version
}

// explain adds what to do next to the errors of package update.
func (r *upgradeRun) explain(err error) error {
	a := r.a
	var pe *update.PermissionError
	switch {
	case errors.Is(err, context.Canceled):
		return err
	case errors.Is(err, update.ErrNoRelease):
		if v, released := update.Release(version.Version); released && v.Prerelease() {
			return &cmdError{msg: "there is no final release of Sandpit yet. This is the pre-release " + v.String(),
				hint: "To install another pre-release, use the command on its page: " + r.src.Releases()}
		}
		return &cmdError{msg: err.Error(), hint: "Look for a release later. To use Sandpit now, build it from source: " + docInstall + "#install-from-source"}
	case errors.Is(err, update.ErrBusy):
		return &cmdError{msg: err.Error(), hint: "Wait until it ends, then run the command again."}
	case errors.Is(err, update.ErrNoKey):
		return &sandpitError{msg: err.Error(),
			hint: "Install cosign, then run the command again. Or use the installer script, which checks the SHA-256 of the download: " + r.src.InstallCommand()}
	case errors.As(err, &pe):
		verb := "upgrade"
		if r.o.rollback {
			verb += " --rollback"
		}
		if pe.Owner != "" && pe.Owner != "root" {
			return &sandpitError{msg: err.Error(), hint: "Run the command as this user, with no sudo: sandpit " + verb}
		}
		argv, ok := a.asRoot([]string{r.in.Program}, true)
		hint := "Run: " + shellQuote(argv) + " " + verb
		if !ok {
			hint = "Run as root: " + shellQuote(argv) + " " + verb
		}
		return &sandpitError{msg: err.Error(), hint: hint}
	}
	var se *sandpitError
	var ce *cmdError
	if errors.As(err, &se) || errors.As(err, &ce) {
		return err
	}
	return &sandpitError{msg: strings.TrimSuffix(err.Error(), ".")}
}
