package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/nsexec"
	"github.com/itbm-labs/sandpit/internal/ownership"
)

// giveBackFiles gives the files of subordinate IDs back to the user, with
// sandpit-vmm. It is the default of Deps.GiveBack.
func giveBackFiles(ctx context.Context, paths []string, o ownership.Options) (ownership.Report, error) {
	vmm, err := nsexec.FindBinary("sandpit-vmm", "")
	if err != nil {
		return ownership.Report{}, err
	}
	return ownership.GiveBack(ctx, vmm, paths, o)
}

// ownershipResult is the JSON output of fix-ownership.
type ownershipResult struct {
	Paths      []string `json:"paths"`
	DryRun     bool     `json:"dry_run"`
	Files      int      `json:"files"`
	Examples   []string `json:"examples"`
	Failed     int      `json:"failed"`
	Incomplete bool     `json:"incomplete"`
}

func (a *app) fixOwnershipCmd() *cobra.Command {
	var dryRun, yes bool
	cmd := &cobra.Command{
		Use:   "fix-ownership [PATH...]",
		Short: "Give files that root made in a sandbox back to you",
		Long: `Fix-ownership makes you the owner of files that you cannot change or delete,
because a sandbox made them as root or as another user. This happens on Linux
with the gVisor backend, when the daemon does not run as root. Without PATH,
it looks at the current folder and all folders in it.

Sandpit does this by itself for the files of root when a sandbox stops. Use the
command for the files of other users, for example of a database that ran in a
container in the sandbox, and for files of an older version of Sandpit. It
works also when the sandbox is gone, and needs no daemon.

Rootless Podman and rootless Docker on the host use the same user IDs. A
container that still uses a file can fail when the file gets another owner. So
the command asks first when there are files of other users than root. It never
follows a symbolic link, and does not enter another mount.`,
		Example: `  sandpit fix-ownership --dry-run
  sandpit fix-ownership ~/src/my-app/data`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if a.remote() {
				return &sandpitError{msg: "fix-ownership works only on this computer", hint: "Run it on the host of the daemon, in the folder of the workspace."}
			}
			paths, err := a.ownershipPaths(args)
			if err != nil {
				return err
			}
			look := func(o ownership.Options) (rep ownership.Report, err error) {
				err = a.slow("Looking at the files", func() error {
					rep, err = a.d.GiveBack(cmd.Context(), paths, o)
					return err
				})
				return rep, err
			}
			rep, err := look(ownership.Options{DryRun: true, RootOnly: true})
			if errors.Is(err, ownership.ErrUnsupported) {
				a.infof("There is nothing to do: %s.", err)
				if a.jsonOut() {
					return a.printOwnership(paths, dryRun, rep)
				}
				return nil
			}
			if err != nil {
				return &sandpitError{msg: "cannot look at the files: " + oneLine(err.Error()),
					hint: "To change the owner with the rights of root, run: " + sudoChown(paths)}
			}
			other, example := rep.Other, ""
			if other > 0 && len(rep.OtherPaths) > 0 {
				example = ", for example " + oneLine(rep.OtherPaths[0])
			}
			rep.Given += other
			rep.GivenPaths = append(rep.GivenPaths, rep.OtherPaths...)
			if dryRun || rep.Given == 0 {
				return a.printOwnership(paths, true, rep)
			}
			if other > 0 && !yes {
				verb := "are"
				if other == 1 {
					verb = "is"
				}
				q := fmt.Sprintf("%s in %s %s of another user of a sandbox or a container%s. A container that uses the files can fail. Take the files?",
					plural(other, "file"), clean(strings.Join(paths, ", ")), verb, example)
				if err := a.confirm(q, "sandpit fix-ownership --yes "+shellWords(paths)); err != nil {
					return err
				}
			}
			if rep, err = look(ownership.Options{}); err != nil {
				return &sandpitError{msg: "cannot change the owner of the files: " + oneLine(err.Error())}
			}
			return a.printOwnership(paths, false, rep)
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show the files, and change nothing")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "take also the files of other users than root, and do not ask")
	return cmd
}

func (a *app) printOwnership(paths []string, dryRun bool, rep ownership.Report) error {
	var err error
	if rep.Failed > 0 {
		failed := make([]string, 0, len(rep.FailedPaths))
		for _, p := range rep.FailedPaths {
			failed = append(failed, oneLine(p))
		}
		err = &sandpitError{msg: fmt.Sprintf("cannot change the owner of %s, for example %s: %s", plural(rep.Failed, "file"), strings.Join(failed[:min(len(failed), 3)], ", "), oneLine(rep.Error)),
			hint: "Change it with the rights of root: " + sudoChown(paths)}
	} else if rep.Incomplete {
		msg := "cannot look at all files"
		if rep.Error != "" {
			msg += ": " + oneLine(rep.Error)
		}
		err = &sandpitError{msg: msg, hint: "Run the command again, with the path of a folder that has the files."}
	}
	if a.jsonOut() {
		out := ownershipResult{Paths: paths, DryRun: dryRun, Files: rep.Given, Examples: append([]string{}, rep.GivenPaths...), Failed: rep.Failed, Incomplete: rep.Incomplete}
		return errors.Join(a.printJSON(out), err)
	}
	where := clean(strings.Join(paths, ", "))
	switch {
	case rep.Given == 0:
		if err == nil {
			a.infof("All files in %s belong to you or to users that this command cannot change.", where)
		}
		return err
	case a.quiet:
		return err
	case dryRun:
		fmt.Fprintf(a.out, "%s in %s would change the owner to you:\n", plural(rep.Given, "file"), where)
	default:
		fmt.Fprintf(a.out, "%s in %s changed the owner to you:\n", plural(rep.Given, "file"), where)
	}
	for _, p := range rep.GivenPaths[:min(len(rep.GivenPaths), 10)] {
		fmt.Fprintln(a.out, "  "+oneLine(p))
	}
	fmt.Fprintln(a.out, "A folder in this list stands for all its files. The list has at most 10 paths.")
	return err
}

// ownershipPaths returns the real paths of the arguments, with the current
// folder as the default. It refuses a folder that has the containers or the
// sandboxes of the user: they need the owners of their files.
func (a *app) ownershipPaths(args []string) ([]string, error) {
	wd, err := a.d.Getwd()
	if err != nil {
		return nil, fmt.Errorf("find the current folder: %w", err)
	}
	if len(args) == 0 {
		args = []string{wd}
	}
	protected, home, err := a.ownershipProtected()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, arg := range args {
		p := arg
		if !filepath.IsAbs(p) {
			p = filepath.Join(wd, p)
		}
		real, err := filepath.EvalSymlinks(p)
		if errors.Is(err, fs.ErrPermission) {
			return nil, &sandpitError{msg: "cannot open " + clean(arg) + ": permission denied", hint: "Give the first folder of the path that belongs to you."}
		}
		if err != nil {
			return nil, &sandpitError{msg: "cannot find " + clean(arg) + ": " + oneLine(err.Error())}
		}
		if inFolder(home, real) {
			return nil, &sandpitError{msg: clean(real) + " is your home folder or a folder above it, and the files of your containers are there", hint: "Give the folder of the workspace."}
		}
		for _, dir := range protected {
			if inFolder(real, dir) || inFolder(dir, real) {
				return nil, &sandpitError{msg: clean(real) + " has files of sandboxes or containers (" + clean(dir) + "), which need the owners of their files", hint: "Give the folder of the workspace."}
			}
		}
		out = append(out, real)
	}
	return out, nil
}

// ownershipProtected returns the folders whose files of subordinate IDs must
// keep their owner: the data of Sandpit, and the storage of rootless Podman and
// Docker.
func (a *app) ownershipProtected() (dirs []string, home string, err error) {
	p, err := a.d.Paths()
	if err != nil {
		return nil, "", err
	}
	home = a.d.Getenv("HOME")
	if home == "" {
		if home, err = os.UserHomeDir(); err != nil {
			return nil, "", fmt.Errorf("find the home folder: %w", err)
		}
	}
	data := a.d.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		data = filepath.Join(home, ".local", "share")
	}
	for _, d := range []string{p.DataDir, p.StateDir, filepath.Join(data, "containers"), filepath.Join(data, "docker")} {
		if real, err := filepath.EvalSymlinks(d); err == nil {
			d = real
		}
		dirs = append(dirs, d)
	}
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	return dirs, home, nil
}

// inFolder tells if p is dir or is in dir.
func inFolder(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && filepath.IsLocal(rel)
}

// sudoChown is the command that changes the owner of paths with the rights of
// root of the host.
func sudoChown(paths []string) string {
	return `sudo chown -hR "$(id -u):$(id -g)" ` + shellWords(paths)
}

// shellWords writes paths as words of a shell command.
func shellWords(list []string) string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		out = append(out, shellWord(oneLine(s)))
	}
	return strings.Join(out, " ")
}
