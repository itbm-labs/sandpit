// Package workspace prepares host folders for sandboxes and protects the
// host from changes that can run code later.
//
// Rules for all modes:
//
//   - Linked worktrees: when the workspace is a linked Git worktree, Sandpit
//     also mounts the main Git directory at its own path, so that Git works
//     in the sandbox.
//   - Protected Git paths: in direct-mount mode, a GitGuard on the host
//     watches the hooks and config of each Git directory that the sandbox
//     can write: the repository, its submodules and linked worktrees, and
//     each other repository in the workspace. It restores each hook that
//     the agent adds or changes, and sends an alert for config keys that run
//     commands, such as core.fsmonitor, core.hooksPath and core.sshCommand.
//   - Hard links: a warning when a workspace file has more than one link.
//   - Network folders: a warning when the workspace is on network or
//     cloud-synced storage.
//   - Parallel agents: CreateWorktree makes a Git worktree and a branch on
//     the host. InspectWorktree tells what the removal of a worktree would
//     delete, and WorktreeStatus.Remove removes it.
//   - Clone mode: AddRemote, RemoteURL and RemoveRemote manage the remote
//     of a sandbox in the host repository. The git commands run with hooks
//     and core.fsmonitor off. RemoveRemote removes a remote only when its
//     URL is still the URL of the sandbox. No error of these functions
//     gives a URL, because a URL can hold a password. The GitGuard
//     reports remote.<name>.vcs as a config key that runs commands.
package workspace

import (
	"context"
	"io/fs"
)

// Info describes a workspace folder.
type Info struct {
	// Path is the clean absolute path that the user gave. The guest sees the
	// workspace at this path.
	Path string `json:"path"`
	// RealPath is Path with symbolic links resolved. It is the mount source.
	RealPath string `json:"real_path"`
	// GitDir is the Git directory of the workspace, if it is a Git work tree.
	// It can be outside the workspace: for a linked worktree, a submodule,
	// or a workspace in a subfolder of a work tree.
	GitDir string `json:"git_dir,omitempty"`
	// CommonDir is the main Git directory of a linked worktree. It is empty
	// for a normal repository.
	CommonDir string `json:"common_dir,omitempty"`
	// WorkTree is the top folder of the Git work tree that holds the
	// workspace. It is RealPath, or a parent of RealPath when the workspace
	// is a subfolder of a work tree. Git in the sandbox does not find the
	// repository of such a subfolder unless the parent is also mounted.
	WorkTree string `json:"work_tree,omitempty"`
}

// Inspect resolves a workspace path. The folder must exist.
//
// Inspect finds the Git directory as Git does: it looks for ".git" in
// RealPath and in each parent folder, and it stops at a file system
// boundary. A ".git" file ("gitdir: <path>") gives the Git directory of a
// linked worktree or a submodule; the "commondir" file in that directory
// gives CommonDir. The Git paths are the paths that Git recorded, so that
// a mount at the same path in the guest works.
func Inspect(path string) (Info, error) { return inspect(path) }

// Warning is a workspace warning.
type Warning struct {
	// Kind is events.AlertHardLink or events.AlertNetworkFolder.
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// Check returns warnings for the workspace. It walks at most limit files
// (0 means 50000) and skips .git and shadowed folders.
//
// A network warning comes from the file system type (NFS, SMB, FUSE, 9P,
// AFS, Ceph, Lustre and others) or from a cloud-synced folder in the home
// folder (Dropbox, OneDrive, Google Drive, iCloud and others). A hard link
// warning names the first files with more than one link. A shadow is a
// path relative to the workspace, or a guest path in the workspace.
func Check(ctx context.Context, path string, shadows []string, limit int) []Warning {
	return check(ctx, path, shadows, limit)
}

// GitIdentity returns user.name and user.email from the host Git
// configuration: the global configuration first, then the system
// configuration. A value is empty when git fails or the value has control
// characters.
func GitIdentity(ctx context.Context) (name, email string) { return gitIdentity(ctx) }

// IsTracked tells if Git tracks the file: the file is in the index of its
// work tree. The command runs with hooks and core.fsmonitor off. An error
// means that Git cannot tell, for example because the file is not in a Git
// work tree.
func IsTracked(ctx context.Context, file string) (bool, error) { return isTracked(ctx, file) }

// Alert is sent by a GitGuard.
type Alert struct {
	// Kind is events.AlertGitHookRestored or events.AlertGitConfig.
	Kind    string            `json:"kind"`
	Message string            `json:"message"`
	Details map[string]string `json:"details,omitempty"`
	// Taken is what the guard took out of the Git directory, or nil.
	Taken *TakenFile `json:"-"`
}

// TakenFile is a hook or a config value that a GitGuard took out of a Git
// directory. Its content is untrusted.
type TakenFile struct {
	// GitDir is the Git directory, and File the path in it: "config" or for
	// example "hooks/pre-push".
	GitDir, File string
	// Key is the config key, or empty for a hook. The content is then a Git
	// config file that has only the values of this key.
	Key string
	// Mode has the permission bits of a hook. For a symbolic link,
	// fs.ModeSymlink is set and Target is its target.
	Mode   fs.FileMode
	Target string
	// Content is the content of the file. It is only set for
	// GuardConfig.Keep.
	Content []byte
	Size    int64
	SHA256  string
	// Action is what the guard does: "removed", "restored" when it writes the
	// earlier hook or value again, or "lost" when it cannot do that.
	Action string
	// UID is the owner of the file, or -1 when it is not known.
	UID int
	// ID names the copy, and Copy is its path. GuardConfig.Keep sets them. A
	// symbolic link has no path. When Keep failed, Copy is the path in the Git
	// directory where the guard moved the file, and InGitDir is set.
	ID, Copy string
	InGitDir bool
}

// GitGuard watches the hooks and config of Git directories.
type GitGuard struct{ impl *guard }

// GuardConfig configures a GitGuard.
type GuardConfig struct {
	// Dirs are the Git directories of the sandbox. The guard trusts their
	// state now: the snapshot keeps their hooks and config values. When
	// the path of one of them names another folder, the guard sends an
	// alert.
	Dirs []string
	// Found are more Git directories whose state the guard trusts, for
	// example the ones that FindGitDirs found before the sandbox started.
	// When one of them is gone, the guard drops it with no alert.
	Found []string
	// New are Git directories that the guard does not trust, for example
	// ones that appeared while no guard ran. Their snapshot keeps only the
	// hooks folder and its *.sample files, which Git never runs, so the
	// first check removes each other hook. Each dangerous config value
	// in them sends an alert. A Git directory in New must be in Roots.
	New []string
	// Roots are the folders that the sandbox can write. The guard looks in
	// them for Git directories that are not in the lists above (see
	// FindGitDirs) and guards them as New. It opens each Git directory in
	// a root through the root, so that a symbolic link cannot lead out of
	// it.
	Roots []string
	// Skip are folders in Roots that the guard does not search, for
	// example shadow folders, which the sandbox cannot see.
	Skip []string
	// Alert is called for each alert.
	Alert func(Alert)
	// Keep stores a copy of a file or a config value before the guard removes
	// it, and sets ID and Copy of t. When it fails, the guard renames the file
	// to "sandpit-quarantine-<name>-<time>" in the Git directory, where Git
	// does not use it. With no Keep, the guard always does this.
	Keep func(t *TakenFile) error
	// RevertConfig makes the guard remove each new dangerous value from the
	// config files, and write the trusted value again when one changed. The
	// guard moves a file away that it cannot check or edit. Else the guard only
	// sends an alert.
	RevertConfig bool
	// Known are the config files that the guard trusts in a Git directory of
	// Dirs or Found, by the path of the Git directory and the name of the
	// config file. For a Git directory that is not in the map, the guard
	// trusts the config files as they are now.
	Known map[string]map[string]KnownConfig
}

// KnownConfig is a config file of a Git directory at an earlier snapshot.
type KnownConfig struct {
	// Dangerous has the dangerous values, as DangerousConfig returned them.
	Dangerous []byte
	// Content is the content of the file, or nil when it is not known. The
	// guard writes it again when it must move the file away.
	Content []byte
	// Link is the target when the file was a symbolic link.
	Link string
}

// NewGitGuard takes a snapshot of the hooks folder and the config file of
// each Git directory. alert is called for each alert. It is NewGuard with
// only Dirs, and an error for a path that is not a folder.
func NewGitGuard(gitDirs []string, alert func(Alert)) (*GitGuard, error) {
	return newGitGuard(gitDirs, alert)
}

// NewGuard takes a snapshot of the hooks folder and the config files of
// each Git directory of cfg.
//
// The snapshot has each file and folder under hooks/ (content, mode and
// owner) and the dangerous keys of "config" and "config.worktree". The guard
// opens each Git directory once. All restores go through that folder, so
// that a symbolic link can never send a write out of it.
//
// When the guard cannot read a hooks folder (rootless, guest root can make
// a folder that the user can search but not read), it moves the folder to
// "sandpit-quarantine-hooks-<time>" in the Git directory, where Git does
// not use it, and sends an alert. When it can neither read nor move the
// folder, or cannot open a Git directory, it sends an alert with the
// action "failed": the user must not run Git there. A missing Git
// directory is left out. The config checks of a Git directory do not
// depend on its hooks folder.
func NewGuard(cfg GuardConfig) *GitGuard { return newGuard(cfg) }

// CheckOnce runs one check, as Run does at its start: it looks for new Git
// directories, checks each one and restores its hooks. Then it releases
// the guard, which cannot Run any more. It tells if it verified each Git
// directory (no "failed" alert).
func (g *GitGuard) CheckOnce() bool { return g.impl.checkOnce() }

// Verified tells if the last check of each Git directory verified its
// hooks, and could undo each change of its config files: no Git directory has
// an open "failed" alert. Call it after Run returned.
func (g *GitGuard) Verified() bool { return g.impl.verified() }

// Run watches until ctx ends. It also checks again every 10 seconds, in case
// the watcher misses an event.
//
// Run checks once when it starts. Then it checks a Git directory 0.2
// seconds after the first event of a burst. A check does these steps:
//
//   - It takes each file under hooks/ that is not in the snapshot out of the
//     folder, including new *.sample files. It never deletes one with no
//     copy (GuardConfig.Keep).
//   - It writes again each changed or removed file of the snapshot, with its
//     mode. It keeps a copy of a changed file.
//   - It replaces a hooks folder that became a symbolic link or a file.
//     When it cannot read the folder, or cannot remove or write a file in
//     it, it moves the folder away and makes it again from the snapshot.
//   - It finds each dangerous config value that is new, also a value that
//     comes back after it was removed. With GuardConfig.RevertConfig, it
//     keeps a copy, and writes the config file again with no such value, or
//     with the value of the snapshot. It holds the lock file of Git for this
//     time. When the file is too large for a check, became a symbolic link or
//     has a form that the guard cannot edit, the guard renames it to
//     "sandpit-quarantine-<name>-<time>" and writes the content of the last
//     good check again. Else, or when it cannot write the file, it sends an
//     AlertGitConfig alert for each key and does not change the file. After an
//     error, it tries again at each check. The alert never has the value,
//     because a value can hold a secret.
//   - It sends one AlertGitConfig alert when the Git directory path names
//     another folder than at the snapshot.
//
// At the start, every 10 seconds and when modules/ or worktrees/ appears,
// the guard looks for new submodule and worktree Git directories under the
// Git directories. At the start, every 30 seconds and at the end, it also
// walks the roots for new Git directories. It guards each new one as New.
// When ctx ends, Run checks a last time.
//
// Run returns nil when ctx ends. A guard runs only once.
func (g *GitGuard) Run(ctx context.Context) error { return g.impl.run(ctx) }

// CheckNow makes Run check each Git directory now, and does not wait for the
// timer. It returns after the check, or when ctx ends. The alerts of the check
// are sent then. When Run does not run, it does nothing.
func (g *GitGuard) CheckNow(ctx context.Context) { g.impl.checkNow(ctx) }

// DangerousKeys returns the keys in a Git config file that can run commands
// on the host, or make Git write files outside the work tree
// (core.worktree), for example core.fsmonitor, core.hooksPath, core.sshCommand,
// core.pager, core.editor, core.askPass, credential.helper, diff.external,
// diff.*.textconv, filter.*.clean, filter.*.smudge, filter.*.process,
// merge.*.driver, sequence.editor, gpg.program, gpg.*.program,
// uploadpack.packObjectsHook, include.path, includeIf.*.path,
// tar.*.command, gc.recentObjectsHook, init.templateDir, and alias.* values
// that start with "!" or that have an option that runs a program.
//
// It also returns core.gitProxy, core.alternateRefsCommand,
// credential.*.helper, diff.*.command, mergetool.*.cmd, difftool.*.cmd,
// gpg.ssh.defaultKeyCommand, remote.*.uploadpack, remote.*.receivepack,
// remote.*.vcs, protocol.allow and protocol.ext.allow with "always" or
// "user", pager.* values that are not booleans, interactive.diffFilter,
// submodule.*.update values that start with "!", trailer.*.command,
// hook.*.command, imap.tunnel, instaweb.httpd and some more. core.fsmonitor
// with a boolean value is safe.
//
// A key is "section.subsection.name": the section and the name are in
// lower case, and the subsection keeps its case. The keys are sorted, with
// no duplicates. The parser reads the file as Git does. Where Git refuses a
// line, the parser skips the line and goes on.
func DangerousKeys(config []byte) []string { return dangerousKeys(config) }

// DangerousConfig returns the dangerous variables of a Git config file (see
// DangerousKeys) with their values, as a Git config file. The values are
// untrusted, and can have a password.
func DangerousConfig(config []byte) []byte { return writeGitConfig(dangerousEntries(config)) }

// Hold calls f while no check of the guard runs. f must not call Hold of the
// same guard.
func (g *GitGuard) Hold(f func()) {
	g.impl.checkMu.Lock()
	defer g.impl.checkMu.Unlock()
	f()
}

// Trust makes a hook or config values, which the user wants back, part of
// the snapshot of the Git directory t.GitDir. t is a TakenFile with its
// Content. The caller writes them in the function of Hold, and calls Trust
// there too. Trust returns false when the guard does not guard the Git
// directory.
func (g *GitGuard) Trust(t TakenFile) bool { return g.impl.trust(t) }

// PutBack writes a hook or config values back into the Git directory
// t.GitDir, where the guard took them. roots are as in OpenGitDir. When there
// is another hook with the name, or another value of the key, PutBack replaces
// it: it first gives it to keep, as a guard does, and then returns it.
func PutBack(t TakenFile, roots []string, keep func(*TakenFile) error) (*TakenFile, error) {
	return putBack(t, roots, keep)
}
