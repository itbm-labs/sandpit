// Package gitsource gets one commit of a Git repository into a new folder on
// this computer, for a skill or a kit that the user names with a URL.
//
// The content of the repository is untrusted. Fetch runs the git program of
// the user, because private repositories need the logins that the user has
// there, and turns off each part of git that could run a program of the
// repository or reach another place:
//
//   - Only https:// and ssh:// URLs. Git never uses another transport, also
//     not after a redirect.
//   - No hook, no file system monitor, no submodule and no large file (LFS).
//     The configuration of the new repository is the one of "git init".
//   - No question: git fails when a login is missing.
//
// The caller records the commit that Fetch returns. A later Fetch of this
// commit gives the same content, because the name of a commit is a hash of
// it.
package gitsource

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limits.
const (
	maxURL = 2048
	maxRef = 256
	// fetchTimeout limits one fetch.
	fetchTimeout = 10 * time.Minute
	gitTimeout   = 2 * time.Minute
	maxStderr    = 16 << 10
	// maxStdout limits the output of git ls-remote, which the server gives.
	maxStdout = 4 << 20
)

// Source is a Git source.
type Source struct {
	// URL is an https:// or ssh:// URL. It has no password.
	URL string
	// Ref is a branch, a tag or a full commit. Empty means the default
	// branch.
	Ref string
	// Path is a folder in the repository, with "/". Empty means its top
	// folder.
	Path string
}

// prefix starts a URL that Parse always reads as a Git source.
const prefix = "git+"

// Is tells if s names a Git repository and not a folder: git+URL, an https://
// or ssh:// URL, or the short form git@HOST:PATH.
func Is(s string) bool {
	return strings.HasPrefix(s, prefix) || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "ssh://") || isSCP(s)
}

// isSCP tells if s is the short form of an SSH URL: USER@HOST:PATH.
func isSCP(s string) bool {
	user, rest, ok := strings.Cut(s, "@")
	host, p, ok2 := strings.Cut(rest, ":")
	return ok && ok2 && user != "" && host != "" && p != "" && !strings.ContainsAny(user+host, "/\\ :") && !strings.HasPrefix(p, "/")
}

// Parse parses "URL", "git+URL", "URL#REF" or "URL#ref=REF&path=PATH". The
// short form git@HOST:PATH gives an ssh:// URL.
func Parse(s string) (Source, error) {
	var src Source
	if len(s) > maxURL || !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return src, errors.New("the Git URL is too long, or it has a space or a control character")
	}
	raw, frag, _ := strings.Cut(strings.TrimPrefix(s, prefix), "#")
	if isSCP(raw) {
		at, p, _ := strings.Cut(raw, ":")
		raw = "ssh://" + at + "/" + p
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return src, errors.New("the Git URL must have the form https://HOST/PATH or ssh://USER@HOST/PATH")
	}
	switch u.Scheme {
	case "https", "ssh":
	default:
		return src, fmt.Errorf("a Git source needs an https:// or ssh:// URL, not %q", u.Scheme)
	}
	if u.User != nil {
		if _, has := u.User.Password(); has || u.Scheme == "https" {
			return src, errors.New("the Git URL must not hold a login: git uses the logins of its credential helper")
		}
	}
	if strings.HasPrefix(u.Hostname(), "-") || strings.HasPrefix(u.User.Username(), "-") || u.RawQuery != "" {
		return src, errors.New("the Git URL has a host, a user or a query that is not allowed")
	}
	src.URL = u.String()
	if strings.Contains(frag, "=") {
		q, err := url.ParseQuery(frag)
		if err != nil {
			return src, errors.New("the part after # of the Git URL must be a ref, or ref=REF&path=PATH")
		}
		for k := range q {
			if k != "ref" && k != "path" || len(q[k]) != 1 {
				return src, errors.New("the part after # of the Git URL must be a ref, or ref=REF&path=PATH")
			}
		}
		src.Ref, src.Path = q.Get("ref"), q.Get("path")
	} else if src.Ref, err = url.PathUnescape(frag); err != nil {
		return src, errors.New("the ref of the Git URL is not valid")
	}
	return src, src.check()
}

// String returns the source in the form that Parse reads.
func (s Source) String() string {
	if s.Path == "" && !strings.Contains(s.Ref, "=") {
		if s.Ref == "" {
			return s.URL
		}
		return s.URL + "#" + url.PathEscape(s.Ref)
	}
	q := url.Values{}
	if s.Path != "" {
		q.Set("path", s.Path)
	}
	if s.Ref != "" {
		q.Set("ref", s.Ref)
	}
	return s.URL + "#" + q.Encode()
}

// check checks the ref and the path.
func (s *Source) check() error {
	if err := CheckRef(s.Ref); err != nil {
		return err
	}
	if s.Path == "" {
		return nil
	}
	p := path.Clean(strings.Trim(s.Path, "/"))
	if p == "." {
		p = ""
	}
	if len(p) > 512 || p != "" && !filepath.IsLocal(filepath.FromSlash(p)) || strings.ContainsAny(p, "\\:") || strings.ContainsFunc(p, unicode.IsControl) {
		return errors.New("the path in the Git repository must be a folder in it")
	}
	s.Path = p
	return nil
}

// CheckRef checks a branch, a tag or a commit that a user gives. The rules
// are those of git check-ref-format, and no ref can be an option of git or a
// refspec.
func CheckRef(ref string) error {
	bad := len(ref) > maxRef || !utf8.ValidString(ref) || strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") ||
		strings.HasSuffix(ref, ".lock") || strings.HasSuffix(ref, ".") || strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.Contains(ref, "@{") ||
		strings.ContainsAny(ref, " ~^:?*[\\+") || strings.ContainsFunc(ref, unicode.IsControl)
	if bad {
		return errors.New("the ref must be a branch, a tag or a full commit")
	}
	return nil
}

// IsCommit tells if ref is a full commit hash.
func IsCommit(ref string) bool {
	return (len(ref) == 40 || len(ref) == 64) && strings.Trim(ref, "0123456789abcdef") == ""
}

// Fetch gets the commit of src into the new folder dir and returns the full
// commit and the folder of src.Path. dir must not exist. A path of a
// repository can be a link that leaves it, so the caller must read the files
// with os.Root.
func Fetch(ctx context.Context, src Source, dir string) (commit, folder string, err error) {
	return fetch(ctx, src, dir, []string{"https", "ssh"})
}

func fetch(ctx context.Context, src Source, dir string, protocols []string) (commit, folder string, err error) {
	if err := src.check(); err != nil {
		return "", "", err
	}
	if _, err := exec.LookPath("git"); err != nil {
		return "", "", errors.New("the program git is not on this computer; install Git, or give a folder")
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", "", err
	}
	g := &repo{dir: dir}
	g.args = []string{
		"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "core.autocrlf=false",
		"-c", "submodule.recurse=false", "-c", "fetch.recurseSubmodules=false", "-c", "protocol.allow=never",
		"-c", "filter.lfs.smudge=", "-c", "filter.lfs.process=", "-c", "filter.lfs.required=false",
		"-c", "transfer.bundleURI=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
	}
	for _, p := range protocols {
		g.args = append(g.args, "-c", "protocol."+p+".allow=always")
	}
	if _, err := g.run(ctx, gitTimeout, "init", "-q", "--template=", "."); err != nil {
		return "", "", err
	}
	ref := src.Ref
	if ref == "" {
		ref = "HEAD"
	}
	_, err = g.run(ctx, fetchTimeout, "fetch", "-q", "--no-tags", "--depth=1", "--no-write-commit-graph", "--", src.URL, ref)
	if err != nil && IsCommit(ref) && ctx.Err() == nil {
		// Some servers give only the commits at the end of a branch or a tag.
		_, err = g.run(ctx, fetchTimeout, "fetch", "-q", "--no-write-commit-graph", "--", src.URL, "+refs/heads/*:refs/remotes/origin/*", "+refs/tags/*:refs/tags/*")
	}
	if err != nil {
		return "", "", fmt.Errorf("cannot get %s from %s: %w", refText(src.Ref), src.URL, err)
	}
	what := "FETCH_HEAD"
	if IsCommit(ref) {
		what = ref
	}
	out, err := g.run(ctx, gitTimeout, "rev-parse", "--verify", "--end-of-options", what+"^{commit}")
	if err != nil {
		return "", "", fmt.Errorf("%s has no commit %s", src.URL, refText(src.Ref))
	}
	commit = strings.TrimSpace(out)
	if !IsCommit(commit) || IsCommit(ref) && commit != ref {
		return "", "", fmt.Errorf("%s gave another commit than %s", src.URL, refText(src.Ref))
	}
	if _, err := g.run(ctx, fetchTimeout, "checkout", "-q", "--detach", "--force", commit); err != nil {
		return "", "", fmt.Errorf("cannot write the files of %s: %w", src.URL, err)
	}
	folder, err = inside(dir, src.Path)
	return commit, folder, err
}

// inside returns the folder p of the repository in dir. No part of p can be a
// link, so the folder is in dir.
func inside(dir, p string) (string, error) {
	if p == "" {
		return dir, nil
	}
	at := dir
	for part := range strings.SplitSeq(p, "/") {
		at = filepath.Join(at, part)
		if fi, err := os.Lstat(at); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("the repository has no folder %s at this ref; check the path in the URL", p)
		}
	}
	return at, nil
}

func refText(ref string) string {
	if ref == "" {
		return "the default branch"
	}
	return ref
}

// repo runs git in one new repository.
type repo struct {
	dir  string
	args []string
	// env is the environment of git (environ).
	env []string
}

// envDrop are the variables that change where git reads its repository, its
// configuration of one command or its programs.
var envDrop = []string{"GIT_DIR=", "GIT_WORK_TREE=", "GIT_INDEX_FILE=", "GIT_OBJECT_DIRECTORY=", "GIT_ALTERNATE_OBJECT_DIRECTORIES=",
	"GIT_COMMON_DIR=", "GIT_NAMESPACE=", "GIT_CONFIG_PARAMETERS=", "GIT_CONFIG_COUNT=", "GIT_ALLOW_PROTOCOL=", "GIT_PROTOCOL_FROM_USER=",
	"GIT_TEMPLATE_DIR=", "GIT_TERMINAL_PROMPT=", "GIT_LFS_SKIP_SMUDGE=", "LC_ALL="}

func (g *repo) run(ctx context.Context, limit time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append(append([]string{}, g.args...), args...)...)
	cmd.Dir = g.dir
	cmd.WaitDelay = 5 * time.Second
	if g.env == nil {
		g.env = environ(ctx, g.dir)
	}
	cmd.Env = g.env
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &limited{b: &out, max: maxStdout}, &limited{b: &stderr, max: maxStderr}
	err := cmd.Run()
	switch {
	case err == nil:
		return out.String(), nil
	case ctx.Err() != nil:
		return "", fmt.Errorf("git %s did not end: %w", args[0], ctx.Err())
	}
	if msg := clean(stderr.String()); msg != "" {
		return "", errors.New(msg)
	}
	return "", err
}

// environ returns the environment of git in the folder dir. ssh asks nothing,
// except when the user has an SSH command for git.
func environ(ctx context.Context, dir string) []string {
	var env []string
outer:
	for _, kv := range os.Environ() {
		for _, d := range envDrop {
			if strings.HasPrefix(kv, d) {
				continue outer
			}
		}
		env = append(env, kv)
	}
	env = append(env, "LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1")
	if os.Getenv("GIT_SSH_COMMAND") != "" || os.Getenv("GIT_SSH") != "" {
		return env
	}
	// GIT_SSH_COMMAND would win over this key of the Git configuration.
	cmd := exec.CommandContext(ctx, "git", "config", "--get", "core.sshCommand")
	cmd.Dir, cmd.Env = dir, env
	if out, err := cmd.Output(); err == nil && len(bytes.TrimSpace(out)) > 0 {
		return env
	}
	return append(env, "GIT_SSH_COMMAND=ssh -oBatchMode=yes")
}

// limited keeps the first part of the output of git.
type limited struct {
	b   *bytes.Buffer
	max int
}

func (l *limited) Write(p []byte) (int, error) {
	l.b.Write(p[:min(len(p), max(0, l.max-l.b.Len()))])
	return len(p), nil
}

// clean makes the error output of git safe for one line: a part of it can come
// from the server.
func clean(s string) string {
	s = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(s, "?"), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if r := []rune(s); len(r) > 500 {
		s = string(r[:500]) + "..."
	}
	return s
}

// Resolve returns the full commit that the ref of src names now. It makes one
// request to the server and writes no file.
func Resolve(ctx context.Context, src Source) (string, error) {
	return resolve(ctx, src, []string{"https", "ssh"})
}

func resolve(ctx context.Context, src Source, protocols []string) (string, error) {
	if err := src.check(); err != nil {
		return "", err
	}
	if IsCommit(src.Ref) {
		return src.Ref, nil
	}
	if _, err := exec.LookPath("git"); err != nil {
		return "", errors.New("the program git is not on this computer; install Git, or give a folder")
	}
	dir, err := os.MkdirTemp("", "sandpit-git-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	g := &repo{dir: dir, args: []string{"-c", "protocol.allow=never"}}
	for _, p := range protocols {
		g.args = append(g.args, "-c", "protocol."+p+".allow=always")
	}
	want := []string{"HEAD"}
	if src.Ref != "" {
		// "^{}" is the commit of an annotated tag.
		want = []string{"refs/heads/" + src.Ref, "refs/tags/" + src.Ref + "^{}", "refs/tags/" + src.Ref, src.Ref}
	}
	out, err := g.run(ctx, gitTimeout, append([]string{"ls-remote", "-q", "--", src.URL}, want...)...)
	if err != nil {
		return "", fmt.Errorf("cannot look for %s in %s: %w", refText(src.Ref), src.URL, err)
	}
	found := map[string]string{}
	for line := range strings.Lines(out) {
		commit, name, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && IsCommit(commit) {
			found[name] = commit
		}
	}
	for _, name := range want {
		if c := found[name]; c != "" {
			return c, nil
		}
	}
	return "", fmt.Errorf("%s has no branch or tag %s", src.URL, refText(src.Ref))
}
