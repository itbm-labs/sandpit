// Package workspace prepares host folders for sandboxes and protects the
// host from changes that can run code later.
//
// Rules for all modes:
//
//   - Linked worktrees: when the workspace is a linked Git worktree, Sandpit
//     also mounts the main Git directory at its own path, so that Git works
//     in the sandbox.
//   - Protected Git paths: in direct-mount mode, a GitGuard on the host
//     watches .git/hooks and .git/config. It restores each hook that the
//     agent adds or changes, and sends an alert for .git/config keys that run
//     commands, such as core.fsmonitor, core.hooksPath and core.sshCommand.
//   - Hard links: a warning when a workspace file has more than one link.
//   - Network folders: a warning when the workspace is on network or
//     cloud-synced storage.
//   - Parallel agents: CreateWorktree makes a Git worktree and a branch on
//     the host.
package workspace

import "context"

// Info describes a workspace folder.
type Info struct {
	// Path is the clean absolute path that the user gave. The guest sees the
	// workspace at this path.
	Path string `json:"path"`
	// RealPath is Path with symbolic links resolved. It is the mount source.
	RealPath string `json:"real_path"`
	// GitDir is the Git directory of the workspace, if it is a Git work tree.
	GitDir string `json:"git_dir,omitempty"`
	// CommonDir is the main Git directory of a linked worktree. It is empty
	// for a normal repository.
	CommonDir string `json:"common_dir,omitempty"`
}

// Inspect resolves a workspace path. The folder must exist.
func Inspect(path string) (Info, error) { return inspect(path) }

// Warning is a workspace warning.
type Warning struct {
	// Kind is events.AlertHardLink or events.AlertNetworkFolder.
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// Check returns warnings for the workspace. It walks at most limit files
// (0 means 50000) and skips .git and shadowed folders.
func Check(ctx context.Context, path string, shadows []string, limit int) []Warning {
	return check(ctx, path, shadows, limit)
}

// CreateWorktree makes a Git worktree for branch next to the repository, in
// "<repo>.worktrees/<branch>". It makes the branch when it does not exist.
// It returns the worktree path. It runs the host git binary.
func CreateWorktree(ctx context.Context, repo, branch string) (string, error) {
	return createWorktree(ctx, repo, branch)
}

// GitIdentity returns user.name and user.email from the host Git
// configuration.
func GitIdentity(ctx context.Context) (name, email string) { return gitIdentity(ctx) }

// Alert is sent by a GitGuard.
type Alert struct {
	// Kind is events.AlertGitHookRestored or events.AlertGitConfig.
	Kind    string            `json:"kind"`
	Message string            `json:"message"`
	Details map[string]string `json:"details,omitempty"`
}

// GitGuard watches the hooks and config of Git directories.
type GitGuard struct{ impl *guard }

// NewGitGuard takes a snapshot of the hooks folder and the config file of
// each Git directory. alert is called for each alert.
func NewGitGuard(gitDirs []string, alert func(Alert)) (*GitGuard, error) {
	return newGitGuard(gitDirs, alert)
}

// Run watches until ctx ends. It also checks again every 10 seconds, in case
// the watcher misses an event.
func (g *GitGuard) Run(ctx context.Context) error { return g.impl.run(ctx) }

// DangerousKeys returns the keys in a Git config file that can run commands
// on the host, for example core.fsmonitor, core.hooksPath, core.sshCommand,
// core.pager, core.editor, core.askPass, credential.helper, diff.external,
// diff.*.textconv, filter.*.clean, filter.*.smudge, filter.*.process,
// merge.*.driver, sequence.editor, gpg.program, gpg.*.program,
// uploadpack.packObjectsHook, include.path, includeIf.*.path, and alias.*
// values that start with "!".
func DangerousKeys(config []byte) []string { return dangerousKeys(config) }
