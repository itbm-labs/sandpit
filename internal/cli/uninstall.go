package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/editor"
	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// "sandpit uninstall" and "sandpit reset --all" remove all that Sandpit has
// of the user. The daemon removes the sandboxes, because it knows how each
// backend stops them and it takes the Git remotes away. The command removes
// the rest itself, after the daemon stopped.

// Tests change these.
var (
	// folderLockWait is the longest wait for the locks of the daemon.
	folderLockWait = 5 * time.Second
	removeAllTree  = removeTree
)

const uninstallHelp = `removes all that Sandpit keeps for your user:

  - the sandboxes, their disks and their checkpoints
  - the templates, the kits and their volumes, and the registry mirror
  - the package caches, and the tasks and their results
  - the secrets, also the ones in the keychain
  - the settings, the agent files, the policy, the API tokens and the
    saved hosts
  - the conversation history and the token counts
  - the user service of the daemon, and the Include line of sandpit editor
    in ~/.ssh/config
  - the logs, and the folders of Sandpit

It shows the list and asks one question. --dry-run shows the list only.

The folders of your projects stay. The programs of Sandpit stay too: the
command tells how to remove them. When a variable such as SANDPIT_DATA_DIR
names a folder, only the files of Sandpit in it go, and the user service
stays, because it can belong to the daemon of the default folders.

It also works with files that belong to your subordinate IDs, which "rm"
cannot remove.`

func (a *app) uninstallCmd() *cobra.Command {
	var force, dryRun bool
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove all sandboxes, templates, secrets, settings and data",
		Long:  "Uninstall " + uninstallHelp,
		Example: `  sandpit uninstall --dry-run
  sandpit uninstall`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.uninstall(cmd, "sandpit uninstall -f", force, dryRun)
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not ask for a confirmation")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what goes, and remove nothing")
	return cmd
}

// uninstallPlan is what "sandpit uninstall" removes.
type uninstallPlan struct {
	paths paths.Paths
	// custom tells that a SANDPIT_*_DIR variable names a folder.
	custom bool
	// daemon tells that the daemon runs, so sandboxes is known. Else
	// offline has the names from the state files.
	daemon    bool
	sandboxes []api.Sandbox
	// builders are the builder sandboxes: the build cache, and the builds
	// that run now.
	builders []api.Sandbox
	// lost is what the remove of sandboxes takes away, and tasks are the
	// tasks that did not end.
	lost      losses
	tasks     []api.Task
	offline   []string
	templates int
	volumes   int
	bytes     int64
	secrets   []string
	// ssh is the SSH configuration file with the Include line of sandpit
	// editor.
	ssh     string
	files   editor.Files
	service service.Manager
	status  service.Status
	// folders are the base folders that exist, with no duplicates.
	folders []string
}

func (p *uninstallPlan) empty() bool {
	return !p.daemon && len(p.folders) == 0 && p.ssh == "" && (p.service == nil || p.custom)
}

func (a *app) uninstall(cmd *cobra.Command, forceCmd string, force, dryRun bool) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	if err := a.localDaemon(cmd, c); err != nil {
		return err
	}
	ctx := cmd.Context()
	plan, err := a.planUninstall(ctx, c, dryRun)
	if err != nil {
		return err
	}
	if plan.empty() {
		a.infof("There is nothing to remove.")
		return nil
	}
	list := "This removes:\n" + strings.Join(plan.lines(), "\n")
	if dryRun {
		fmt.Fprintln(a.out, list)
		return nil
	}
	if !force {
		if a.canAsk() {
			fmt.Fprintf(a.errOut, "%s\n\nThe folders of your projects stay.\n", list)
		}
		if err := a.confirm("Remove all of this? You cannot undo it.", forceCmd); err != nil {
			return err
		}
	}
	return a.runUninstall(ctx, c, plan)
}

// planUninstall finds what goes. It starts the daemon when there are
// sandboxes and the daemon does not run.
func (a *app) planUninstall(ctx context.Context, c *client.Client, dryRun bool) (*uninstallPlan, error) {
	p, err := a.d.Paths()
	if err != nil {
		return nil, err
	}
	plan := &uninstallPlan{paths: p}
	for _, b := range p.Bases() {
		plan.custom = plan.custom || a.d.Getenv(b.Env) != ""
		if _, err := os.Lstat(b.Dir); err == nil && !slices.Contains(plan.folders, b.Dir) {
			plan.folders = append(plan.folders, b.Dir)
		}
	}

	state, perr := probeDaemon(ctx, c, answerWait)
	switch state {
	case daemonRuns:
		plan.daemon = true
	case daemonHangs:
		return nil, a.hungError()
	case daemonRefuses:
		return nil, &sandpitError{msg: perr.Error()}
	case daemonMissing:
		unlock, err := lockFolders(ctx, p)
		if err != nil {
			return nil, err
		}
		unlock()
		plan.offline = sandboxFiles(p)
		if len(plan.offline) == 0 || dryRun || !a.autostart() {
			break
		}
		if err := a.startDaemon(ctx, c, startWait, true); err != nil {
			a.warnf("the daemon did not start, so Sandpit only removes the files of the sandboxes: %s", oneLine(err.Error()))
			break
		}
		plan.daemon = true
	}
	if plan.daemon {
		if plan.sandboxes, err = c.ListSandboxes(ctx, nil); err != nil {
			return nil, err
		}
		if plan.lost, err = a.lossesWith(ctx, c, plan.sandboxes); err != nil {
			return nil, err
		}
		if plan.builders, err = listBuilders(ctx, c); err != nil {
			return nil, err
		}
		if plan.tasks, err = activeTasks(ctx, c); err != nil {
			return nil, err
		}
		if u, err := c.DiskUsage(ctx); err == nil {
			plan.bytes = u.TotalBytes
			if u.Volumes != nil {
				plan.volumes = len(*u.Volumes)
			}
		}
		if l, err := c.ListTemplates(ctx); err == nil {
			plan.templates = len(l)
		}
	} else if ids := liveSandboxes(ctx, p); len(ids) > 0 && !dryRun {
		return nil, &sandpitError{
			msg:  fmt.Sprintf("there are sandboxes that run (%s), and there is no daemon to stop them", strings.Join(ids, ", ")),
			hint: "Start the daemon with: sandpit daemon start. Then run the command again.",
		}
	}

	for _, idx := range []string{p.SecretsIndexFile(), hostcreds.IndexFile(p)} {
		list, err := secrets.Stored(idx)
		if err != nil {
			continue // runUninstall tells the error.
		}
		for _, e := range list {
			if e.Scope != secrets.ScopeSystem {
				plan.secrets = append(plan.secrets, e.Scope+"/"+e.Name)
			}
		}
	}
	if m, st, ok := a.daemonService(ctx, c); ok && st.Installed {
		plan.service, plan.status = m, st
	}
	plan.files = editor.DefaultFiles(p)
	if cfg, err := editor.UserConfigPath(a.d.Getenv, ""); err == nil {
		if has, err := editor.HasIncludeLine(cfg, plan.files); err == nil && has {
			plan.ssh = cfg
		}
	}
	return plan, nil
}

// serviceText names the user service of the daemon.
func (p *uninstallPlan) serviceText() string {
	s := "the user service of the daemon"
	if p.status.Path != "" {
		s += " (" + clean(p.status.Path) + ")"
	}
	return s
}

// maxUninstallNames limits the names in one line of the list.
const maxUninstallNames = 20

// someNames joins at most maxUninstallNames names.
func someNames(names []string) string {
	more := ""
	if n := len(names) - maxUninstallNames; n > 0 {
		names, more = names[:maxUninstallNames], fmt.Sprintf(" and %d more", n)
	}
	return clean(strings.Join(names, ", ")) + more
}

// lines returns the list of what goes, one item on each line.
func (p *uninstallPlan) lines() []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, "  - "+fmt.Sprintf(format, args...)) }
	more := func(format string, args ...any) { out = append(out, "    "+fmt.Sprintf(format, args...)) }
	switch {
	case len(p.sandboxes) > 0:
		add("%s with the disks: %s", plural(len(p.sandboxes), "sandbox"), someNames(sandboxNames(p.sandboxes)))
		l := p.lost
		if len(l.running) > 0 {
			more("Running now: %s.", someNames(l.running))
		}
		are := func(number string) string {
			if strings.HasPrefix(number, "1 ") {
				return "is"
			}
			return "are"
		}
		if len(l.review) > 0 {
			more("%s of review mode that you did not apply %s lost (%s).", l.changes, are(l.changes), someNames(l.review))
		}
		if len(l.made) > 0 {
			more("%s that you made %s lost (%s).", l.checkpoints, are(l.checkpoints), someNames(l.made))
		}
		if len(l.work) > 0 {
			more("Work of clone mode that is not on the host is lost (%s).", someNames(l.work))
		}
		if len(l.clones) > 0 {
			more("The commits of clone mode that you did not fetch are lost (%s).", someNames(l.clones))
		}
	case len(p.offline) > 0:
		add("%s with the disks: %s", plural(len(p.offline), "sandbox"), someNames(p.offline))
	}
	if len(p.tasks) > 0 {
		add("%s that did not end: %s", plural(len(p.tasks), "task"), taskNames(p.tasks))
	}
	switch {
	case p.templates > 0 && p.volumes > 0:
		add("%s and %s of kits", plural(p.templates, "template"), plural(p.volumes, "volume"))
	case p.templates > 0:
		add("%s", plural(p.templates, "template"))
	case p.volumes > 0:
		add("%s of kits", plural(p.volumes, "volume"))
	}
	if len(p.builders) > 0 {
		add("the build cache")
	}
	if len(p.secrets) > 0 {
		add("%s: %s", plural(len(p.secrets), "secret"), someNames(p.secrets))
	}
	if len(p.folders) > 0 {
		add("the settings, the agent files, the network policy, the hooks, the API tokens, the saved hosts, the conversation history, the token counts, the package caches, the results of tasks and the logs")
	}
	if p.service != nil && !p.custom {
		add("%s", p.serviceText())
	}
	if p.ssh != "" {
		add("the Include line of sandpit editor in %s", p.ssh)
	}
	if len(p.folders) > 0 {
		size := ""
		if p.bytes > 0 {
			size = " (" + humanSize(p.bytes) + ")"
		}
		what := "the folders of Sandpit"
		if p.custom {
			what = "the files of Sandpit in these folders"
		}
		add("%s%s:", what, size)
		for _, d := range p.folders {
			out = append(out, "      "+d)
		}
	}
	return out
}

// runUninstall removes what plan has. A part that it cannot remove does not
// stop it, unless a sandbox or a daemon still uses the files.
func (a *app) runUninstall(ctx context.Context, c *client.Client, plan *uninstallPlan) error {
	if plan.daemon {
		if len(plan.tasks) > 0 {
			if err := a.stopTasks(ctx, c, plan.tasks); err != nil {
				return err
			}
			// A task can have made a sandbox since the first list.
			list, err := c.ListSandboxes(ctx, nil)
			if err != nil {
				return err
			}
			plan.sandboxes = list
		}
		if err := a.removeEach(ctx, c, plan.sandboxes); err != nil {
			return err
		}
		if err := a.removeBuilders(ctx, c, plan.builders); err != nil {
			return err
		}
		if err := a.stopDaemonOf(ctx, c, !plan.custom); err != nil {
			return err
		}
	}
	problems := 0
	problem := func(format string, args ...any) {
		problems++
		a.warnf(format, args...)
	}
	if plan.service != nil {
		if plan.custom {
			a.infof("Sandpit does not remove %s, because it can belong to the daemon of the default folders.", plan.serviceText())
		} else if err := plan.service.Uninstall(ctx); err != nil {
			problem("cannot remove the user service of the daemon: %s", oneLine(err.Error()))
		}
	}
	unlock, err := lockFolders(ctx, plan.paths)
	if err != nil {
		return err
	}
	defer unlock()

	// The keychain items. With an error, the index stays, so that the same
	// command can try again.
	keep := map[string]bool{}
	for _, s := range a.secretStores(plan) {
		if _, err := secrets.RemoveAll(s.opts, s.others...); err != nil {
			keep[s.opts.IndexPath] = true
			problem("some secrets stay in the keychain, as items of %q: %s. The list of the secrets stays in %s for a new try.", s.service, oneLine(err.Error()), s.opts.IndexPath)
		}
	}
	if plan.ssh != "" {
		_, err := editor.DropInclude(plan.ssh, plan.files)
		switch {
		case errors.Is(err, editor.ErrLinkedConfig):
			path, _ := plan.files.IncludePath()
			a.warnf("%s is a symbolic link, so Sandpit did not change it. Remove this line from the file:\n  %s", plan.ssh, editor.IncludeLine(path))
		case err != nil:
			problem("cannot remove the Include line of sandpit editor from %s: %s", plan.ssh, oneLine(err.Error()))
		}
	}

	if len(plan.folders) > 0 {
		a.infof("Removing the files...")
	}
	bases := plan.paths.Bases()
	for _, b := range bases {
		if m := mountsBelow(b.Dir); len(m) > 0 {
			return &sandpitError{
				msg:  fmt.Sprintf("%s is a mount point in a folder of Sandpit, and Sandpit does not remove the files of a mount", clean(m[0])),
				hint: "Unmount it with: umount " + quoteArgs(m[:1]) + ". Then run the command again.",
			}
		}
	}
	failed := map[string]bool{}
	for _, b := range bases {
		for _, f := range ownFiles(b, a.d.Getenv) {
			// The locks go last: no daemon can start until then.
			if keep[f] || slices.Contains(plan.paths.LockFiles(), f) {
				continue
			}
			if err := removeAllTree(ctx, plan.paths, f); err != nil {
				failed[f] = true
				problem("cannot remove %s: %s", f, oneLine(err.Error()))
			}
		}
	}
	unlock()
	for _, f := range plan.paths.LockFiles() {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			problem("cannot remove %s: %s", f, oneLine(err.Error()))
		}
	}
	for f := range failed {
		keep[f] = true
	}
	for _, d := range plan.folders {
		a.removeBase(d, keep)
	}
	if problems > 0 {
		hint := "Correct the problem, and run the command again."
		if len(failed) > 0 && runtime.GOOS != "windows" {
			list := make([]string, 0, len(failed))
			for f := range failed {
				list = append(list, f)
			}
			sort.Strings(list)
			hint = "Remove the files as root: sudo rm -rf " + quoteArgs(list)
		}
		return &cmdError{msg: "some parts of Sandpit stay (see the warnings)", hint: hint}
	}
	a.infof("Removed the data of Sandpit.")
	a.infof("%s", a.removePrograms())
	return nil
}

// removeEach removes the sandboxes with force. An error of a sandbox that
// does not run is not a problem: its files go with the folders.
func (a *app) removeEach(ctx context.Context, c *client.Client, list []api.Sandbox) error {
	names := sandboxNames(list)
	if len(names) == 0 {
		return nil
	}
	a.infof("Removing %s...", plural(len(names), "sandbox"))
	rmErr := eachParallel(a, names, func(name string) (struct{}, error) {
		_, err := a.removeSandbox(ctx, c, name, true, c.RemoveSandbox)
		if client.IsNotFound(err) {
			err = nil
		}
		return struct{}{}, err
	}, func(string, struct{}) {})
	if rmErr == nil {
		return nil
	}
	left, err := c.ListSandboxes(ctx, nil)
	if err != nil {
		return err
	}
	for _, sb := range left {
		if sb.State != api.SandboxStateStopped && sb.State != api.SandboxStateError {
			return rmErr
		}
	}
	return nil
}

// removeBuilders removes the builder sandboxes, also the ones that a build
// uses now: the daemon must have no sandbox that runs when it stops.
func (a *app) removeBuilders(ctx context.Context, c *client.Client, list []api.Sandbox) error {
	if len(list) == 0 {
		return nil
	}
	a.infof("Removing the build cache...")
	return eachParallel(a, sandboxNames(list), func(name string) (struct{}, error) {
		_, err := a.removeSandbox(ctx, c, name, true, c.RemoveSandbox)
		if client.IsNotFound(err) {
			err = nil
		}
		return struct{}{}, err
	}, func(string, struct{}) {})
}

// removeBase removes the base folder dir when it is empty. Else it tells what
// is in it. told is the files that a warning of the caller names.
func (a *app) removeBase(dir string, told map[string]bool) {
	target, err := realpath.Eval(dir)
	if err != nil {
		// A link to a folder that does not exist, or no folder.
		_ = os.Remove(dir)
		return
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return
	}
	var stay []string
	for _, e := range entries {
		if !told[filepath.Join(dir, e.Name())] {
			stay = append(stay, e.Name())
		}
	}
	if len(stay) > 0 {
		a.infof("The folder %s stays, because it has files that are not of Sandpit: %s.", dir, someNames(stay))
	}
	if len(entries) > 0 {
		return
	}
	_ = os.Remove(target)
	if target != dir {
		_ = os.Remove(dir)
	}
	// The four folders of Windows are in one folder, and the runtime folder
	// of macOS is ~/.sandpit/run.
	up := filepath.Dir(dir)
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Base(up), "sandpit") ||
		filepath.Base(dir) == "run" && filepath.Base(up) == ".sandpit" {
		_ = os.Remove(up)
	}
}

// removePrograms tells how to remove the programs.
func (a *app) removePrograms() string {
	const stay = "The programs of Sandpit stay. "
	if a.probes.goos == "windows" {
		return stay + "To remove them, use the Apps page of the Windows settings, or run: winget uninstall --id Sandpit.Sandpit -e"
	}
	exe, err := a.probes.executable()
	if err == nil && a.probes.goos != "darwin" {
		for _, p := range []struct{ tool, query, remove string }{
			{"dpkg", "-S", "sudo apt remove sandpit"},
			{"rpm", "-qf", "sudo dnf remove sandpit"},
			{"pacman", "-Qo", "sudo pacman -R sandpit-bin"},
		} {
			if _, err := a.probes.lookPath(p.tool); err != nil {
				continue
			}
			if _, err := a.probes.run(p.tool, p.query, exe); err == nil {
				return stay + "To remove them, run: " + p.remove
			}
		}
	}
	return stay + "To remove them, see \"Remove Sandpit\" in docs/install.md."
}

// secretStore is a secret store of the user.
type secretStore struct {
	opts    secrets.Options
	service string
	// others is the index files of other folders that use the same items.
	others []string
}

// secretStores returns the store of the daemon and the store of the saved
// hosts.
func (a *app) secretStores(plan *uninstallPlan) []secretStore {
	p := plan.paths
	list := []secretStore{
		{opts: secrets.Options{FilePath: p.SecretsFile(), IndexPath: p.SecretsIndexFile()}, service: secrets.DefaultService},
		{opts: secrets.Options{FilePath: hostcreds.SecretsFile(p), IndexPath: hostcreds.IndexFile(p), Service: hostcreds.KeychainService}, service: hostcreds.KeychainService},
	}
	if std, err := paths.Standard(); err == nil && plan.custom {
		list[0].others = []string{std.SecretsIndexFile()}
		list[1].others = []string{hostcreds.IndexFile(std)}
	}
	return list
}

// lockFolders takes the locks of the daemon on the folders of p, so that no
// daemon uses them. It returns an error when a daemon has them, for example
// one with another runtime folder.
func lockFolders(ctx context.Context, p paths.Paths) (unlock func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, folderLockWait)
	defer cancel()
	var held []func()
	unlock = func() {
		for _, f := range held {
			f()
		}
		held = nil
	}
	for _, f := range p.LockFiles() {
		if _, err := os.Stat(filepath.Dir(f)); err != nil {
			continue
		}
		_, lerr := os.Lstat(f)
		u, err := lockFile(ctx, f, nil)
		if err != nil {
			unlock()
			if !errors.Is(err, context.DeadlineExceeded) {
				return nil, &sandpitError{msg: "lock " + f + ": " + err.Error()}
			}
			return nil, &sandpitError{
				msg:  fmt.Sprintf("%s uses the folder %s", lockOwner(f), filepath.Dir(f)),
				hint: "Stop it, or quit the program that starts it, for example the desktop app. Then run the command again.",
			}
		}
		if lerr != nil {
			// Do not leave a file that was not there.
			u0, name := u, f
			u = func() { u0(); _ = os.Remove(name) }
		}
		held = append(held, u)
	}
	return unlock, nil
}

// lockOwner tells which daemon holds the lock file f.
func lockOwner(f string) string {
	var o struct {
		PID    int    `json:"pid"`
		Socket string `json:"socket"`
	}
	b, err := os.ReadFile(f)
	if err != nil || json.Unmarshal(b, &o) != nil || o.PID <= 0 {
		return "another daemon"
	}
	return fmt.Sprintf("the daemon with the PID %d and the socket %s", o.PID, clean(o.Socket))
}

// maxStateFile limits the state file that sandboxFiles reads.
const maxStateFile = 4 << 20

// sandboxFiles returns the names of the sandboxes in the data folder, from
// their state files. A folder with no state file that it can read gives its
// ID.
func sandboxFiles(p paths.Paths) []string {
	entries, _ := os.ReadDir(p.SandboxesDir())
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		var st struct {
			Sandbox struct {
				Name string `json:"name"`
			} `json:"sandbox"`
		}
		file := filepath.Join(p.SandboxDataDir(name), "sandbox.json")
		if fi, err := os.Lstat(file); err == nil && fi.Mode().IsRegular() && fi.Size() <= maxStateFile {
			if b, err := os.ReadFile(file); err == nil && json.Unmarshal(b, &st) == nil && st.Sandbox.Name != "" {
				name = st.Sandbox.Name
			}
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// liveSandboxes returns the IDs of the sandboxes whose helper runs: its
// socket answers, or it holds the lock of the data folder. The socket can be
// in the runtime folder of an earlier version, or in a runtime folder that p
// does not name.
func liveSandboxes(ctx context.Context, p paths.Paths) []string {
	var out []string
	add := func(id string) {
		if id = clean(id); !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, d := range append([]string{p.SandboxRuntimeDir("x")}, p.EarlierSandboxRuntimeDirs("x")...) {
		dir := filepath.Dir(d)
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			conn, err := net.DialTimeout("unix", filepath.Join(dir, e.Name(), vmmconf.SocketFile), time.Second)
			if err != nil {
				continue
			}
			conn.Close()
			add(e.Name())
		}
	}
	entries, _ := os.ReadDir(p.SandboxesDir())
	for _, e := range entries {
		if errors.Is(vmmconf.WaitUnlocked(ctx, p.SandboxDataDir(e.Name()), 0), vmmconf.ErrLocked) {
			add(e.Name())
		}
	}
	return out
}

// ownFiles returns the files and the folders in b that uninstall removes: all
// in a folder that Sandpit made, else only the ones with the names of
// Sandpit.
func ownFiles(b paths.Base, getenv func(string) string) []string {
	fi, err := os.Lstat(b.Dir)
	if err != nil {
		return nil
	}
	whole := fi.IsDir() && b.Whole(getenv)
	entries, _ := os.ReadDir(b.Dir)
	var out []string
	for _, e := range entries {
		if whole || b.Owns(e.Name()) {
			out = append(out, filepath.Join(b.Dir, e.Name()))
		}
	}
	return out
}

// makeRemovable gives the user write access to the folders of tree, so that a
// remove of the files works. It does not follow links.
func makeRemovable(tree string) {
	_ = filepath.WalkDir(tree, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
}
