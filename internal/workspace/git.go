package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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
	return runGitInput(ctx, timeout, dir, env, nil, args...)
}

// runGitInput is runGitEnv with stdin. A nil stdin is the null device.
func runGitInput(ctx context.Context, timeout time.Duration, dir string, env []string, stdin io.Reader, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if dir == "" {
		dir = "/"
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = stdin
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

// plainConfigKeys are the keys of the repository configuration that a
// private Git directory keeps (plainConfig). They change how Git reads and
// writes the files of the work tree, or the permissions of the object files,
// and none runs a command. Each function returns the value to keep, or "" for
// a value that it does not accept.
var plainConfigKeys = map[string]func(e cfgEntry) string{
	"core.autocrlf": func(e cfgEntry) string {
		if strings.EqualFold(e.value, "input") {
			return "input"
		}
		return gitBool(e)
	},
	"core.checkstat":          func(e cfgEntry) string { return oneOf(e, "default", "minimal") },
	"core.eol":                func(e cfgEntry) string { return oneOf(e, "lf", "crlf", "native") },
	"core.filemode":           gitBool,
	"core.ignorecase":         gitBool,
	"core.precomposeunicode":  gitBool,
	"core.sharedrepository":   sharedRepository,
	"core.symlinks":           gitBool,
	"core.trustctime":         gitBool,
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

// sharedRepository returns the value of core.sharedRepository when Git
// accepts it, else "".
func sharedRepository(e cfgEntry) string {
	if v := oneOf(e, "umask", "group", "all", "world", "everybody"); v != "" {
		return v
	}
	if v := e.value; len(v) >= 3 && len(v) <= 5 && strings.Trim(v, "01234567") == "" {
		return v
	}
	return gitBool(e)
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
	priv, err := privateGitDir(commit, plainConfig(filepath.Join(common, "config")))
	if err != nil {
		return err
	}
	defer os.RemoveAll(priv)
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
// checkoutPlain, ObjectStore and HostTree: the keys of plainConfigKeys that
// the config file of the repository sets to a value that the map accepts. The
// file is untrusted.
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
	for _, k := range slices.Sorted(maps.Keys(set)) {
		if v := set[k]; v != "" && strings.HasPrefix(k, "core.") {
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

// Limits of the remote functions.
const (
	maxRemoteName = 255
	maxRemoteURL  = 4096
)

// RemoteConflictError tells that a remote of a Git repository has a URL
// that is not the URL that the caller expects. The user or another program
// changed the remote, so Sandpit does not use it or remove it. The error
// does not give the URL, because a URL can hold a password.
type RemoteConflictError struct {
	// Repo is the folder of the repository.
	Repo string
	// Name is the name of the remote.
	Name string
}

func (e *RemoteConflictError) Error() string {
	return fmt.Sprintf("the Git repository %s has a remote %s with another URL", e.Repo, e.Name)
}

// AddRemote adds the remote name with the URL url to the Git repository
// that holds the folder repo. It runs "git remote add --no-tags". So a
// fetch from the remote gets no tags, and the default refspec writes only
// refs/remotes/<name>/*.
//
// When the remote has url as its only URL, AddRemote changes nothing and
// returns nil. When the remote has another URL or more than one URL,
// AddRemote returns a *RemoteConflictError. The git commands run with
// hooks and core.fsmonitor off, because an agent can change the
// repository configuration.
func AddRemote(ctx context.Context, repo, name, url string) error {
	if err := checkRemote(repo, name, url); err != nil {
		return err
	}
	urls, err := remoteURLs(ctx, repo, name)
	if err != nil {
		return err
	}
	switch {
	case len(urls) == 1 && urls[0] == url:
		return nil
	case len(urls) > 0:
		return &RemoteConflictError{Repo: repo, Name: name}
	}
	args := append(slices.Clone(safeGitArgs), "remote", "add", "--no-tags", "--", name, url)
	if _, err := runGit(ctx, gitTimeout, repo, args...); err != nil {
		return fmt.Errorf("add the Git remote %s: %w", name, hideURL(err, url))
	}
	return nil
}

// hideURL returns err with the URL url removed from the arguments and the
// output of a failed git command, so that the error does not give the URL.
func hideURL(err error, url string) error {
	var ge *gitError
	if !errors.As(err, &ge) {
		return err
	}
	c := *ge
	c.args = slices.Clone(ge.args)
	for i, a := range c.args {
		if a == url {
			c.args[i] = "URL"
		}
	}
	c.stderr = strings.ReplaceAll(c.stderr, url, "URL")
	return &c
}

// RemoteURL returns the URL of the remote name (remote.<name>.url) of the
// Git repository that holds the folder repo. It returns "" and no error
// when the remote has no URL. It returns an error when the remote has more
// than one URL.
//
// The URL is untrusted text: an agent in a direct-mode sandbox of the
// same repository can change it. Do not put it in a log or a message,
// because it can hold a password.
func RemoteURL(ctx context.Context, repo, name string) (string, error) {
	if err := checkRemoteRepo(repo); err != nil {
		return "", err
	}
	if err := checkRemoteName(name); err != nil {
		return "", err
	}
	urls, err := remoteURLs(ctx, repo, name)
	switch {
	case err != nil:
		return "", err
	case len(urls) == 0:
		return "", nil
	case len(urls) > 1:
		return "", fmt.Errorf("the Git remote %s has %d URLs", name, len(urls))
	}
	return urls[0], nil
}

// RemoveRemote removes the remote name from the Git repository that holds
// the folder repo, but only when url is its only URL. It does what "git
// remote remove" does. It removes the settings of the repository
// configuration that name the remote: branch.<branch>.remote and
// branch.<branch>.merge, branch.<branch>.pushRemote and
// remote.pushDefault. It deletes the refs refs/remotes/<name>/*. For a
// symbolic ref, such as refs/remotes/<name>/HEAD, it deletes the symbolic
// ref and not the ref that it points to. Then it removes the section
// remote.<name>. It tells if it removed the remote.
//
// Unlike "git remote remove", it keeps each ref refs/remotes/<name>/* with
// commits that no other ref of the repository has, and returns these refs:
// they can be the only copy of the work of a sandbox. It returns them also
// when a later step fails.
//
// When the remote has no URL, RemoveRemote changes nothing and returns
// false and no error. When the remote has another URL or more than one
// URL, the user changed it: RemoveRemote keeps it, and returns false and a
// *RemoteConflictError.
func RemoveRemote(ctx context.Context, repo, name, url string) (removed bool, kept []RemoteRef, err error) {
	if err := checkRemote(repo, name, url); err != nil {
		return false, nil, err
	}
	urls, err := remoteURLs(ctx, repo, name)
	switch {
	case err != nil:
		return false, nil, err
	case len(urls) == 0:
		return false, nil, nil
	case len(urls) > 1 || urls[0] != url:
		return false, nil, &RemoteConflictError{Repo: repo, Name: name}
	}
	// The refs come first: when Sandpit cannot tell which refs have the
	// only copy of a commit, the remote stays as it is.
	del, kept, err := remoteRefsToDelete(ctx, repo, name)
	if err != nil {
		return false, nil, fmt.Errorf("list the branches of the Git remote %s: %w", name, err)
	}
	// Do not use "git remote remove": it reads no core.hooksPath, so it
	// runs the reference-transaction hook of the repository. git
	// update-ref reads core.hooksPath, and git config runs no hook.
	keys, err := remoteSettings(ctx, repo, name)
	if err != nil {
		return false, kept, err
	}
	for _, key := range keys {
		args := append(slices.Clone(safeGitArgs), "config", "--local", "--unset-all", key)
		_, err := runGit(ctx, gitTimeout, repo, args...)
		var ge *gitError
		if err != nil && !(errors.As(err, &ge) && ge.code == 5) {
			// Exit code 5 is a key that is not set.
			return false, kept, fmt.Errorf("remove the setting %s of the Git remote %s: %w", key, name, err)
		}
	}
	if err := updateRefs(ctx, repo, del); err != nil {
		return false, kept, fmt.Errorf("delete the branches of the Git remote %s: %w", name, err)
	}
	args := append(slices.Clone(safeGitArgs), "config", "--remove-section", "remote."+name)
	if _, err := runGit(ctx, gitTimeout, repo, args...); err != nil {
		return false, kept, fmt.Errorf("remove the Git remote %s: %w", name, err)
	}
	return true, kept, nil
}

// remoteRefsToDelete returns the commands of git update-ref that delete the
// refs refs/remotes/<name>/* of repo, and the refs that RemoveRemote keeps.
func remoteRefsToDelete(ctx context.Context, repo, name string) (del string, kept []RemoteRef, err error) {
	refs, err := Refs(ctx, repo)
	if err != nil {
		return "", nil, err
	}
	own, others := SplitRefs(refs, name)
	if len(own) == 0 {
		return "", nil, nil
	}
	s, err := OpenObjects(ctx, repo)
	if err != nil {
		return "", nil, err
	}
	defer s.Close()
	if kept, err = s.uniqueRefs(ctx, name, own, others); err != nil {
		return "", nil, err
	}
	keep := map[string]bool{}
	for _, r := range kept {
		keep[remotePrefix(name)+r.Branch] = true
	}
	var b strings.Builder
	for _, r := range own {
		if !keep[r.Name] {
			b.WriteString("delete " + r.Name + "\n")
		}
	}
	return b.String(), kept, nil
}

// remoteSettings returns the keys of the repository configuration that
// "git remote remove" removes with the remote name: branch.<branch>.remote
// and branch.<branch>.merge of each branch that has name as its remote,
// and each branch.<branch>.pushRemote and remote.pushDefault with the
// value name. It ignores a key with a control character: Git does not
// accept such a branch name.
func remoteSettings(ctx context.Context, repo, name string) ([]string, error) {
	args := append(slices.Clone(safeGitArgs), "config", "--local", "-z", "--get-regexp",
		`^(branch\..+\.(remote|pushremote)|remote\.pushdefault)$`)
	out, err := runGit(ctx, gitTimeout, repo, args...)
	var ge *gitError
	if errors.As(err, &ge) && ge.code == 1 {
		// Exit code 1: no key matches.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the branch settings of the Git remote %s: %w", name, err)
	}
	var keys []string
	for _, entry := range strings.Split(out, "\x00") {
		key, val, ok := strings.Cut(entry, "\n")
		if !ok || val != name || !utf8.ValidString(key) || strings.ContainsFunc(key, unicode.IsControl) {
			continue
		}
		keys = append(keys, key)
		if branch, ok := strings.CutSuffix(key, ".remote"); ok && strings.HasPrefix(branch, "branch.") {
			keys = append(keys, branch+".merge")
		}
	}
	return keys, nil
}

// remoteURLs returns the values of remote.<name>.url in the configuration
// that Git uses in repo.
func remoteURLs(ctx context.Context, repo, name string) ([]string, error) {
	args := append(slices.Clone(safeGitArgs), "config", "-z", "--get-all", "remote."+name+".url")
	out, err := runGit(ctx, gitTimeout, repo, args...)
	var ge *gitError
	if errors.As(err, &ge) && ge.code == 1 {
		// Exit code 1: the key is not set.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the URL of the Git remote %s: %w", name, err)
	}
	out = strings.TrimSuffix(out, "\x00")
	if out == "" {
		return []string{""}, nil
	}
	return strings.Split(out, "\x00"), nil
}

func checkRemote(repo, name, url string) error {
	if err := checkRemoteRepo(repo); err != nil {
		return err
	}
	if err := checkRemoteName(name); err != nil {
		return err
	}
	return checkRemoteURL(url)
}

func checkRemoteRepo(repo string) error {
	if repo == "" || !filepath.IsAbs(repo) {
		return fmt.Errorf("the repository path %q is not an absolute path", repo)
	}
	if fi, err := os.Stat(repo); err != nil || !fi.IsDir() {
		return fmt.Errorf("repository %s is not a folder", repo)
	}
	return nil
}

// checkRemoteName accepts a remote name of letters, digits, "-", "_" and
// ".". The name starts with a letter or a digit, and it is a valid
// component of a Git reference name. Git itself also accepts other names,
// for example names with "/".
func checkRemoteName(name string) error {
	bad := name == "" || len(name) > maxRemoteName || !isAlnumByte(name[0]) ||
		strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") || strings.Contains(name, "..")
	for i := 0; i < len(name) && !bad; i++ {
		c := name[i]
		bad = !isAlnumByte(c) && c != '-' && c != '_' && c != '.'
	}
	if bad {
		return fmt.Errorf("invalid Git remote name %q", name)
	}
	return nil
}

// checkRemoteURL refuses a URL that git could read as an option, and a
// URL with control characters. The error does not give the URL.
func checkRemoteURL(url string) error {
	switch {
	case url == "":
		return errors.New("empty Git remote URL")
	case len(url) > maxRemoteURL:
		return errors.New("the Git remote URL is too long")
	case strings.HasPrefix(url, "-"), !utf8.ValidString(url), strings.ContainsFunc(url, unicode.IsControl):
		return errors.New("the Git remote URL is not valid")
	}
	return nil
}

func isAlnumByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
