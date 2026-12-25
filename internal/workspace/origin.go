package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Origin is the remote origin of a host repository, for a clone in a sandbox.
type Origin struct {
	// URL and PushURL are the URLs of the remote, with no credentials
	// (PublicRemoteURL). PushURL is empty when the remote has one URL.
	URL     string
	PushURL string
	// Head is the default branch of the remote, or empty when the host
	// repository does not know it.
	Head string
	// Branch is the branch of the work tree, and Merge the ref of the remote
	// that it follows, for example refs/heads/main. They are empty when the
	// branch does not follow a branch of origin.
	Branch string
	Merge  string
}

// ErrNoOrigin tells that the repository has no remote origin, or that its URL
// has no use in a sandbox.
var ErrNoOrigin = errors.New("the repository has no remote origin that a sandbox can use")

// HostOrigin reads the remote origin of the repository that holds the folder
// repo. The error is ErrNoOrigin when there is none, or when its URL is a
// path of the host. No error gives a URL.
func HostOrigin(ctx context.Context, repo string) (*Origin, error) {
	if err := checkRemoteRepo(repo); err != nil {
		return nil, err
	}
	urls, err := remoteURLs(ctx, repo, "origin")
	if err != nil {
		return nil, err
	}
	o := &Origin{}
	if len(urls) == 0 {
		return nil, ErrNoOrigin
	}
	ok := false
	if o.URL, ok = PublicRemoteURL(urls[0]); !ok {
		return nil, ErrNoOrigin
	}
	push, err := gitLine(ctx, repo, "config", "--get", "remote.origin.pushurl")
	if err != nil {
		return nil, err
	}
	if push, ok := PublicRemoteURL(push); ok && push != o.URL {
		o.PushURL = push
	}
	head, err := gitLine(ctx, repo, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	if err != nil {
		return nil, err
	}
	if b, ok := strings.CutPrefix(head, "refs/remotes/origin/"); ok && ValidBranch(b) {
		o.Head = b
	}
	ref, err := gitLine(ctx, repo, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return nil, err
	}
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || !ValidBranch(branch) {
		return o, nil
	}
	remote, err := gitLine(ctx, repo, "config", "--get", "branch."+branch+".remote")
	if err != nil {
		return nil, err
	}
	merge, err := gitLine(ctx, repo, "config", "--get", "branch."+branch+".merge")
	if err != nil {
		return nil, err
	}
	if b, ok := strings.CutPrefix(merge, "refs/heads/"); ok && remote == "origin" && ValidBranch(b) {
		o.Branch, o.Merge = branch, merge
	}
	return o, nil
}

// gitLine runs a git command that prints one line, and returns the line. The
// exit code 1 means no value.
func gitLine(ctx context.Context, repo string, args ...string) (string, error) {
	out, err := runGit(ctx, gitTimeout, repo, append(slices.Clone(safeGitArgs), args...)...)
	var ge *gitError
	if errors.As(err, &ge) && ge.code == 1 {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the remote origin of %s: %w", repo, err)
	}
	return strings.TrimSuffix(out, "\n"), nil
}

// PublicRemoteURL returns the URL raw of a Git remote with no credentials, or
// false for a URL that has no use in a sandbox: a path of the host, a file
// URL or a URL of a remote helper ("ext::...").
//
// It accepts http, https, ssh and git URLs, and the form "user@host:path" of
// SSH. It keeps the user name of an SSH URL, which is no secret. It removes the
// user name of an http URL, because a token can be there, and the query and
// the fragment.
func PublicRemoteURL(raw string) (string, bool) {
	if raw == "" || len(raw) > maxRemoteURL || strings.HasPrefix(raw, "-") || !utf8.ValidString(raw) ||
		strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return "", false
	}
	scheme, _, isURL := strings.Cut(raw, "://")
	if !isURL {
		return sshPath(raw)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" || strings.HasPrefix(u.Host, "-") {
		return "", false
	}
	switch strings.ToLower(scheme) {
	case "http", "https", "git":
		u.User = nil
	case "ssh", "git+ssh", "ssh+git":
		if u.User != nil {
			name := u.User.Username()
			if name == "" || strings.HasPrefix(name, "-") {
				return "", false
			}
			u.User = url.User(name)
		}
	default:
		return "", false
	}
	u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""
	return u.String(), true
}

// sshPath accepts "host:path" and "user@host:path".
func sshPath(raw string) (string, bool) {
	host, p, ok := strings.Cut(raw, ":")
	if i := strings.IndexByte(raw, '['); i >= 0 && !strings.ContainsAny(raw[:i], ":/") {
		// An IPv6 address: "user@[::1]:path".
		end := strings.Index(raw, "]:")
		if end < i {
			return "", false
		}
		host, p, ok = raw[:end+1], raw[end+2:], true
	}
	_, name, hasUser := strings.Cut(host, "@")
	if !hasUser {
		name = host
	}
	switch {
	case !ok || p == "" || strings.ContainsAny(host, `/\\`):
		// A path of the host.
		return "", false
	case len(name) < 2 || strings.HasPrefix(name, "-"):
		// A drive letter of Windows.
		return "", false
	case strings.HasPrefix(p, ":"):
		// A remote helper: "ext::command".
		return "", false
	}
	return raw, true
}
