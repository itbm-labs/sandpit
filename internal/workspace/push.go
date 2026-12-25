package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The push of a branch with the credentials of the user.
//
// Push runs "git push" with the private Git directory of an ObjectStore, so
// no hook and no command of the repository configuration runs: an agent can
// have changed them. The configuration of the user applies, with its
// credential helpers and its SSH settings. The push never forces, and it
// changes only the one branch.

// Remote is a remote of a repository. The values come from the configuration
// file of the repository.
type Remote struct {
	Name string
	// URL is the URL for a push.
	URL string
	// Head is the default branch of the remote, or "" when the repository
	// does not know it.
	Head string
}

// Remotes are the remotes of a repository.
type Remotes struct {
	List []Remote
	// Refused are the remotes that Push cannot use, by name, and why. The
	// remotes of sandboxes are not in it.
	Refused map[string]string
	// Default is the remote for a push of the setting remote.pushDefault, or
	// "".
	Default string
	// Ignored are the settings of the repository that change how Git
	// connects, and that Push does not use.
	Ignored []string
}

// connectConfig are the starts of the settings that change how Git connects.
var connectConfig = []string{"core.sshcommand", "core.gitproxy", "core.askpass", "credential.", "http.", "https.", "ssh.", "url.", "include.", "includeif.", "remote."}

// ListRemotes reads the remotes of the repository that holds the folder repo.
// It leaves out the remotes of sandboxes, and a remote with a URL that Push
// refuses.
func ListRemotes(ctx context.Context, repo string) (*Remotes, error) {
	s, err := OpenObjects(ctx, repo)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	f, err := openNoBlock(filepath.Join(s.common, "config"))
	if err != nil {
		return nil, fmt.Errorf("read the configuration of %s: %w", repo, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigFile))
	if err != nil {
		return nil, fmt.Errorf("read the configuration of %s: %w", repo, err)
	}
	out := &Remotes{}
	urls, push := map[string]string{}, map[string]string{}
	var names []string
	for _, e := range parseGitConfig(data) {
		if e.key == "remote.pushdefault" {
			out.Default = e.value
			continue
		}
		if rest, ok := strings.CutPrefix(e.key, "remote."); ok {
			if name, ok := strings.CutSuffix(rest, ".pushurl"); ok {
				push[name] = e.value
				continue
			}
			if name, ok := strings.CutSuffix(rest, ".url"); ok {
				if urls[name] == "" {
					urls[name] = e.value
					names = append(names, name)
				}
				continue
			}
			if !strings.HasSuffix(rest, ".proxy") && !strings.HasSuffix(rest, ".receivepack") && !strings.HasSuffix(rest, ".vcs") {
				continue
			}
		}
		if slices.ContainsFunc(connectConfig, func(p string) bool { return e.key == p || strings.HasSuffix(p, ".") && strings.HasPrefix(e.key, p) }) &&
			!slices.Contains(out.Ignored, e.key) {
			out.Ignored = append(out.Ignored, e.key)
		}
	}
	heads, err := s.remoteHeads(ctx)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		u := urls[n]
		if push[n] != "" {
			u = push[n]
		}
		err := CheckPushURL(u)
		switch {
		case err == nil:
			out.List = append(out.List, Remote{Name: n, URL: u, Head: heads[n]})
		case !strings.HasPrefix(u, "sandpit::"):
			if out.Refused == nil {
				out.Refused = map[string]string{}
			}
			out.Refused[n] = err.Error()
		}
	}
	return out, nil
}

// remoteHeads returns the default branches of the remotes.
func (s *ObjectStore) remoteHeads(ctx context.Context) (map[string]string, error) {
	out, err := runGit(ctx, gitTimeout, s.repo, append(slices.Clone(safeGitArgs), "for-each-ref", "--format=%(refname) %(symref)", "refs/remotes")...)
	if err != nil {
		return nil, fmt.Errorf("list the remote branches of %s: %w", s.repo, err)
	}
	heads := map[string]string{}
	for line := range strings.Lines(out) {
		ref, target, _ := strings.Cut(strings.TrimSpace(line), " ")
		name, ok := strings.CutSuffix(strings.TrimPrefix(ref, "refs/remotes/"), "/HEAD")
		if b, ok2 := strings.CutPrefix(target, "refs/remotes/"+name+"/"); ok && ok2 && ValidBranch(b) {
			heads[name] = b
		}
	}
	return heads, nil
}

// scpURL is the short form of an SSH URL: [user@]host:path.
var scpURL = regexp.MustCompile(`^(?:[A-Za-z0-9._-]+@)?(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9][A-Za-z0-9._-]*):([^:].*)$`)

// CheckPushURL refuses a URL that can run a command (a remote helper such as
// ext::), that Git reads as an option, or that is a relative path.
func CheckPushURL(u string) error {
	for _, r := range u {
		if r < 0x20 || r == 0x7f {
			return errors.New("the URL has a control character")
		}
	}
	if filepath.IsAbs(u) {
		return nil
	}
	if scheme, rest, ok := strings.Cut(u, "://"); ok {
		switch scheme {
		case "https", "http", "ssh", "git", "file":
			if scheme != "file" && (rest == "" || strings.HasPrefix(rest, "-")) {
				return errors.New("the URL has no host")
			}
			return nil
		}
		return fmt.Errorf("the scheme of the URL is not https, ssh, http, git or file")
	}
	if !strings.HasPrefix(u, "-") && !strings.Contains(u, "::") && scpURL.MatchString(u) {
		return nil
	}
	return errors.New("the URL is a relative path, or it has a form that Sandpit does not use")
}

// HostedRepo is a repository on a web service.
type HostedRepo struct{ Host, Owner, Name string }

// ParseHosted reads the host, the owner and the name from the URL of a
// remote. The owner has more than one part for a group in a group.
func ParseHosted(u string) (HostedRepo, bool) {
	var host, p string
	if strings.Contains(u, "://") {
		v, err := url.Parse(u)
		if err != nil || v.Scheme == "file" {
			return HostedRepo{}, false
		}
		host, p = v.Hostname(), v.Path
		if v.Port() != "" && (v.Scheme == "https" || v.Scheme == "http") {
			host = v.Host
		}
	} else if m := scpURL.FindStringSubmatch(u); m != nil && !filepath.IsAbs(u) {
		host, p = m[1], m[2]
	}
	p = strings.TrimSuffix(strings.Trim(p, "/"), ".git")
	i := strings.LastIndexByte(p, '/')
	r := HostedRepo{Host: strings.ToLower(host)}
	if i > 0 {
		r.Owner, r.Name = p[:i], p[i+1:]
	}
	if !hostedPart.MatchString(r.Name) || r.Host == "" || strings.HasPrefix(r.Host, "-") {
		return HostedRepo{}, false
	}
	for part := range strings.SplitSeq(r.Owner, "/") {
		if !hostedPart.MatchString(part) {
			return HostedRepo{}, false
		}
	}
	return r, true
}

var hostedPart = regexp.MustCompile(`^[A-Za-z0-9_~][A-Za-z0-9._~-]*$`)

// pushEnvDrop are the variables that would change the repository, the
// objects or the configuration of Push.
var pushEnvDrop = []string{"GIT_DIR=", "GIT_WORK_TREE=", "GIT_INDEX_FILE=", "GIT_OBJECT_DIRECTORY=", "GIT_ALTERNATE_OBJECT_DIRECTORIES=",
	"GIT_COMMON_DIR=", "GIT_NAMESPACE=", "GIT_PREFIX=", "GIT_REPLACE_REF_BASE=", "GIT_NO_REPLACE_OBJECTS=", "GIT_SHALLOW_FILE=", "GIT_GRAFT_FILE="}

// Push pushes the commit to the branch of the repository at u, with the
// configuration and the credentials of the user. It never forces. Git can ask
// the user for a password on the terminal. progress gets the messages of Git
// and of the server, which are untrusted.
func (s *ObjectStore) Push(ctx context.Context, u, commit, branch string, progress io.Writer) error {
	if err := CheckPushURL(u); err != nil {
		return err
	}
	if !ValidObjectID(commit) || !ValidBranch(branch) {
		return errors.New("bad commit or branch")
	}
	cmd := s.remoteCommand(ctx, "-c", "push.recurseSubmodules=no", "-c", "push.followTags=false",
		"push", "--no-verify", "--no-force", "--no-mirror", "--", u, commit+":refs/heads/"+branch)
	cmd.Stdout, cmd.Stderr = progress, progress
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("git push: %w", err)
	}
	return nil
}

// ErrRemoteAsks tells that Git cannot connect to a remote without a question
// for the user, for example for a password.
var ErrRemoteAsks = errors.New("git must ask for a login or a host key")

// askTexts are in the error of a connection that cannot ask: of git, and of ssh
// in the batch mode. No program translates them.
var askTexts = [][]byte{[]byte("terminal prompts disabled"), []byte("Permission denied ("), []byte("Host key verification failed")}

// askFilter writes the lines of Git to w. It holds the lines from the first one
// with an ask text on.
type askFilter struct {
	w          io.Writer
	line, held []byte
}

func (f *askFilter) Write(p []byte) (int, error) {
	for part := range bytes.Lines(p) {
		if f.line = append(f.line, part...); part[len(part)-1] == '\n' || len(f.line) > maxGitOutput {
			if err := f.flush(); err != nil {
				return 0, err
			}
		}
	}
	return len(p), nil
}

// flush writes or holds the present line.
func (f *askFilter) flush() error {
	line := f.line
	f.line = nil
	if f.held != nil || slices.ContainsFunc(askTexts, func(s []byte) bool { return bytes.Contains(line, s) }) {
		f.held = append(f.held, line[:min(len(line), maxGitOutput-len(f.held))]...)
		return nil
	}
	_, err := f.w.Write(line)
	return err
}

// HasRemoteBranch tells if the repository at u has the branch. It connects in
// the same way as Push, but Git and ssh do not ask the user: the push after it
// would ask the same again. The error is then ErrRemoteAsks. A user with an SSH
// command of their own can still get a question. progress gets the other
// messages of Git and of the server, which are untrusted.
func (s *ObjectStore) HasRemoteBranch(ctx context.Context, u, branch string, progress io.Writer) (bool, error) {
	if err := CheckPushURL(u); err != nil {
		return false, err
	}
	if !ValidBranch(branch) {
		return false, errors.New("bad branch")
	}
	ref := "refs/heads/" + branch
	cmd := s.remoteCommand(ctx, "ls-remote", "--", u, ref)
	// An empty GIT_ASKPASS also turns off core.askPass and SSH_ASKPASS.
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=")
	if !s.ownSSH(ctx) {
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -oBatchMode=yes")
	}
	var out cappedBuffer
	filter := &askFilter{w: progress}
	cmd.Stdout, cmd.Stderr = &out, filter
	err := cmd.Run()
	_ = filter.flush()
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if filter.held != nil {
			return false, ErrRemoteAsks
		}
		return false, fmt.Errorf("git ls-remote: %w", err)
	}
	// Git also gives a ref that ends with the name, such as
	// refs/remotes/x/refs/heads/main.
	for line := range strings.Lines(out.String()) {
		if id, name, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok && name == ref && ValidObjectID(id) {
			return true, nil
		}
	}
	return false, nil
}

// ownSSH tells if the user has an SSH command for Git. GIT_SSH_COMMAND would
// win over the key of the configuration.
func (s *ObjectStore) ownSSH(ctx context.Context) bool {
	if os.Getenv("GIT_SSH_COMMAND") != "" || os.Getenv("GIT_SSH") != "" {
		return true
	}
	out, err := s.remoteCommand(ctx, "config", "--get", "core.sshCommand").Output()
	return err == nil && len(bytes.TrimSpace(out)) > 0
}

// remoteCommand returns a git command that connects to a remote with the
// configuration and the credentials of the user, and with no setting of the
// repository.
func (s *ObjectStore) remoteCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false"}, args...)...)
	cmd.Dir = s.priv
	for _, kv := range os.Environ() {
		if !slices.ContainsFunc(pushEnvDrop, func(p string) bool { return strings.HasPrefix(kv, p) }) {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_DIR="+s.priv, "GIT_OBJECT_DIRECTORY="+filepath.Join(s.common, "objects"), "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1")
	cmd.Stdin = os.Stdin
	cmd.WaitDelay = gitWaitDelay
	return cmd
}
