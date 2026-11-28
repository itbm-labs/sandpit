package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

const (
	gitTimeout     = 2 * time.Minute
	identTimeout   = 5 * time.Second
	maxGitOutput   = 1 << 20
	maxIdentLength = 256
)

// gitEnvDrop are variables of the daemon environment that change which
// repository Git uses.
var gitEnvDrop = []string{
	"GIT_DIR=", "GIT_WORK_TREE=", "GIT_INDEX_FILE=", "GIT_COMMON_DIR=",
	"GIT_OBJECT_DIRECTORY=", "GIT_ALTERNATE_OBJECT_DIRECTORIES=", "GIT_NAMESPACE=",
	"GIT_CEILING_DIRECTORIES=", "GIT_DISCOVERY_ACROSS_FILESYSTEM=",
}

// cappedBuffer keeps the first maxGitOutput bytes.
type cappedBuffer struct{ bytes.Buffer }

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := maxGitOutput - b.Len(); room > 0 {
		if len(p) > room {
			b.Buffer.Write(p[:room])
		} else {
			b.Buffer.Write(p)
		}
	}
	return len(p), nil
}

// gitError is a failed git command.
type gitError struct {
	args   []string
	err    error
	stderr string
	code   int
}

func (e *gitError) Error() string {
	msg := fmt.Sprintf("git %s: %v", strings.Join(e.args, " "), e.err)
	if e.stderr != "" {
		msg += ": " + e.stderr
	}
	return msg
}

func (e *gitError) Unwrap() error { return e.err }

// runGit runs the host git binary with explicit arguments, never a shell.
// dir is the working folder; empty means "/".
func runGit(ctx context.Context, timeout time.Duration, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if dir == "" {
		dir = "/"
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	cmd.Stdin = nil
	var stdout, stderr cappedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		ge := &gitError{args: args, err: err, stderr: oneLine(stderr.String()), code: -1}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			ge.code = ee.ExitCode()
		}
		return stdout.String(), ge
	}
	return stdout.String(), nil
}

func gitEnv() []string {
	var env []string
outer:
	for _, kv := range os.Environ() {
		for _, drop := range gitEnvDrop {
			if strings.HasPrefix(kv, drop) {
				continue outer
			}
		}
		if strings.HasPrefix(kv, "LC_ALL=") || strings.HasPrefix(kv, "GIT_TERMINAL_PROMPT=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")
}

// oneLine shortens git error output for an error message.
func oneLine(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 500 {
		s = s[:500] + "..."
	}
	return s
}

// safeGitArgs are options for git commands that the daemon runs in a
// repository that an agent could change: they turn off hooks and the file
// system monitor, so that the command does not run code from the
// repository configuration.
var safeGitArgs = []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull}

func createWorktree(ctx context.Context, repo, branch string) (string, error) {
	if err := checkBranchName(branch); err != nil {
		return "", err
	}
	if repo == "" {
		return "", errors.New("empty repository path")
	}
	repo, err := filepath.Abs(repo)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(repo); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("repository %s is not a folder", repo)
	}
	out, err := runGit(ctx, gitTimeout, repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%s is not in a Git work tree: %w", repo, err)
	}
	top := filepath.Clean(strings.TrimSpace(out))
	if top == "" || !filepath.IsAbs(top) {
		return "", fmt.Errorf("%s is not in a Git work tree", repo)
	}
	out, err = runGit(ctx, gitTimeout, top, "check-ref-format", "--branch", branch)
	if err != nil || strings.TrimSpace(out) != branch {
		return "", fmt.Errorf("invalid branch name %q", branch)
	}
	target := filepath.Join(top+".worktrees", filepath.FromSlash(branch))

	wts, err := listWorktrees(ctx, top)
	if err != nil {
		return "", err
	}
	prune := false
	for i, wt := range wts {
		if wt.branch != "refs/heads/"+branch {
			continue
		}
		if i == 0 {
			return "", fmt.Errorf("branch %q is checked out in the main work tree %s", branch, wt.path)
		}
		if isDirPath(wt.path) {
			return wt.path, nil
		}
		prune = true
	}
	if prune {
		if _, err := runGit(ctx, gitTimeout, top, "worktree", "prune"); err != nil {
			return "", err
		}
	}
	if fi, err := os.Lstat(target); err == nil && !(fi.IsDir() && isEmptyDir(target)) {
		return "", fmt.Errorf("folder %s exists, but it is not a worktree of branch %q", target, branch)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}

	_, err = runGit(ctx, gitTimeout, top, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	var ge *gitError
	exists := err == nil
	if err != nil && !(errors.As(err, &ge) && ge.code == 1) {
		return "", err
	}
	args := append([]string{}, safeGitArgs...)
	if exists {
		args = append(args, "worktree", "add", target, branch)
	} else {
		args = append(args, "worktree", "add", "-b", branch, target)
	}
	if _, err := runGit(ctx, gitTimeout, top, args...); err != nil {
		return "", fmt.Errorf("make worktree for branch %q: %w", branch, err)
	}
	return target, nil
}

// checkBranchName refuses branch names that git could read as an option
// or a special name. git check-ref-format checks the rest.
func checkBranchName(branch string) error {
	switch {
	case branch == "":
		return errors.New("empty branch name")
	case len(branch) > 255:
		return errors.New("the branch name is too long")
	case strings.HasPrefix(branch, "-"), strings.Contains(branch, "@{"), branch == "@", branch == "HEAD":
		return fmt.Errorf("invalid branch name %q", branch)
	}
	for _, c := range branch {
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("invalid branch name %q", branch)
		}
	}
	return nil
}

type worktree struct {
	path   string
	branch string
}

// listWorktrees runs "git worktree list --porcelain". The first entry is
// the main work tree.
func listWorktrees(ctx context.Context, top string) ([]worktree, error) {
	out, err := runGit(ctx, gitTimeout, top, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var wts []worktree
	for _, block := range strings.Split(out, "\n\n") {
		var wt worktree
		for _, line := range strings.Split(block, "\n") {
			if p, ok := strings.CutPrefix(line, "worktree "); ok {
				wt.path = filepath.Clean(p)
			} else if b, ok := strings.CutPrefix(line, "branch "); ok {
				wt.branch = b
			}
		}
		if wt.path != "" {
			wts = append(wts, wt)
		}
	}
	return wts, nil
}

func isEmptyDir(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	return err != nil && len(names) == 0
}

func isDirPath(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func gitIdentity(ctx context.Context) (string, string) {
	return gitConfigValue(ctx, "user.name"), gitConfigValue(ctx, "user.email")
}

// gitConfigValue reads a key from the global, then the system Git
// configuration. It returns "" on error or for a value with control
// characters.
func gitConfigValue(ctx context.Context, key string) string {
	for _, scope := range []string{"--global", "--system"} {
		out, err := runGit(ctx, identTimeout, "", "config", "--includes", scope, "--get", key)
		if err != nil {
			continue
		}
		v := strings.TrimRight(out, "\r\n")
		if v == "" || len(v) > maxIdentLength || strings.ContainsFunc(v, unicode.IsControl) {
			continue
		}
		return v
	}
	return ""
}
