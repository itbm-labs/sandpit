package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	return runGitEnv(ctx, timeout, dir, gitEnv(), args...)
}

// runGitEnv is runGit with the environment env.
func runGitEnv(ctx context.Context, timeout time.Duration, dir string, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if dir == "" {
		dir = "/"
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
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
	// The worktree is made with --no-checkout: a checkout by git
	// worktree add would use the repository configuration, which an
	// agent can change after the manager checked it, and a filter driver
	// there runs a command on the host. checkoutPlain fills it.
	args := append([]string{}, safeGitArgs...)
	if exists {
		args = append(args, "worktree", "add", "--no-checkout", target, branch)
	} else {
		args = append(args, "worktree", "add", "--no-checkout", "-b", branch, target)
	}
	if _, err := runGit(ctx, gitTimeout, top, args...); err != nil {
		return "", fmt.Errorf("make worktree for branch %q: %w", branch, err)
	}
	if err := checkoutPlain(ctx, top, target, branch); err != nil {
		undoWorktree(ctx, top, target, branch, !exists)
		return "", fmt.Errorf("check out branch %q: %w", branch, err)
	}
	return target, nil
}

// plainConfigKeys are the keys of the repository configuration that
// checkoutPlain keeps. They change how Git writes the files of the work
// tree, and none runs a command. Each function returns the value to keep,
// or "" for a value that it does not accept.
var plainConfigKeys = map[string]func(e cfgEntry) string{
	"core.autocrlf": func(e cfgEntry) string {
		if strings.EqualFold(e.value, "input") {
			return "input"
		}
		return gitBool(e)
	},
	"core.eol":                func(e cfgEntry) string { return oneOf(e, "lf", "crlf", "native") },
	"core.symlinks":           gitBool,
	"extensions.objectformat": func(e cfgEntry) string { return oneOf(e, "sha1", "sha256") },
}

// gitBool returns "true" or "false" for a variable that Git reads as a
// boolean, else "".
func gitBool(e cfgEntry) string {
	if !e.hasValue {
		return "true"
	}
	switch strings.ToLower(e.value) {
	case "true", "yes", "on", "1":
		return "true"
	case "false", "no", "off", "0", "":
		return "false"
	}
	return ""
}

func oneOf(e cfgEntry, values ...string) string {
	if v := strings.ToLower(e.value); e.hasValue && slices.Contains(values, v) {
		return v
	}
	return ""
}

// checkoutPlain checks out branch in the new worktree target, which git
// worktree add made with --no-checkout, and writes the index of the
// worktree. git read-tree checks it out with a private Git directory: its
// configuration has no filter driver, and only the keys of
// plainConfigKeys from the repository configuration. The objects come
// from the repository. Git LFS keeps its pointer files, because a fetch
// would use the remote of the repository configuration.
func checkoutPlain(ctx context.Context, top, target, branch string) error {
	out, err := runGit(ctx, gitTimeout, target, append(slices.Clone(safeGitArgs), "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")...)
	if err != nil {
		return err
	}
	dirs := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(dirs) != 2 || !filepath.IsAbs(dirs[0]) || !filepath.IsAbs(dirs[1]) {
		return errors.New("cannot find the Git directory of the worktree")
	}
	gitDir, common := filepath.Clean(dirs[0]), filepath.Clean(dirs[1])
	out, err = runGit(ctx, gitTimeout, top, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return err
	}
	commit := strings.TrimSpace(out)
	if commit == "" || strings.Trim(commit, "0123456789abcdef") != "" {
		return fmt.Errorf("cannot read the commit of branch %q", branch)
	}
	priv, err := os.MkdirTemp("", "sandpit-checkout-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(priv)
	if err := os.Mkdir(filepath.Join(priv, "refs"), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(priv, "HEAD"), []byte(commit+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(priv, "config"), plainConfig(filepath.Join(common, "config")), 0o600); err != nil {
		return err
	}
	env := append(gitEnv(),
		"GIT_DIR="+priv,
		"GIT_WORK_TREE="+target,
		"GIT_INDEX_FILE="+filepath.Join(gitDir, "index"),
		"GIT_OBJECT_DIRECTORY="+filepath.Join(common, "objects"),
		"GIT_LFS_SKIP_SMUDGE=1",
	)
	args := append(slices.Clone(safeGitArgs), "-c", "submodule.recurse=false", "read-tree", "--reset", "-u", "--no-recurse-submodules", commit)
	_, err = runGitEnv(ctx, gitTimeout, target, env, args...)
	return err
}

// plainConfig returns the configuration of the private Git directory of
// checkoutPlain: the keys of plainConfigKeys that the config file of the
// repository sets to a value that the map accepts. The file is untrusted.
func plainConfig(file string) []byte {
	var data []byte
	if f, err := openNoBlock(file); err == nil {
		if fi, err := f.Stat(); err == nil && fi.Mode().IsRegular() {
			data, _ = io.ReadAll(io.LimitReader(f, maxConfigFile))
		}
		f.Close()
	}
	set := map[string]string{}
	for _, e := range parseGitConfig(data) {
		if f := plainConfigKeys[e.key]; f != nil {
			// The last value wins, as in Git.
			set[e.key] = f(e)
		}
	}
	var b strings.Builder
	version := "0"
	if set["extensions.objectformat"] != "" {
		version = "1"
	}
	fmt.Fprintf(&b, "[core]\n\trepositoryformatversion = %s\n\tbare = false\n", version)
	for _, k := range []string{"core.autocrlf", "core.eol", "core.symlinks"} {
		if v := set[k]; v != "" {
			fmt.Fprintf(&b, "\t%s = %s\n", strings.TrimPrefix(k, "core."), v)
		}
	}
	if v := set["extensions.objectformat"]; v != "" {
		fmt.Fprintf(&b, "[extensions]\n\tobjectformat = %s\n", v)
	}
	return []byte(b.String())
}

// undoWorktree removes a worktree that createWorktree made, and the
// branch when it made the branch. It runs no command that reads the files
// of the worktree.
func undoWorktree(ctx context.Context, top, target, branch string, newBranch bool) {
	_ = os.RemoveAll(target)
	_, _ = runGit(ctx, gitTimeout, top, append(slices.Clone(safeGitArgs), "worktree", "prune")...)
	if newBranch {
		_, _ = runGit(ctx, gitTimeout, top, append(slices.Clone(safeGitArgs), "branch", "-D", "--", branch)...)
	}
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
