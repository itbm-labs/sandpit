package workspace

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestPublicRemoteURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://github.com/o/r.git":                        "https://github.com/o/r.git",
		"https://user:ghp_secret@github.com/o/r.git":        "https://github.com/o/r.git",
		"https://ghp_secret@github.com/o/r":                 "https://github.com/o/r",
		"https://x-access-token:s%40@host:8443/r?token=s#s": "https://host:8443/r",
		"HTTP://user@host/r":                                "http://host/r",
		"ssh://git@github.com/o/r.git":                      "ssh://git@github.com/o/r.git",
		"ssh://git:secret@host:22/r":                        "ssh://git@host:22/r",
		"ssh://host/r":                                      "ssh://host/r",
		"git://host/r":                                      "git://host/r",
		"git@github.com:o/r.git":                            "git@github.com:o/r.git",
		"github.com:o/r.git":                                "github.com:o/r.git",
		"git@[2001:db8::1]:o/r":                             "git@[2001:db8::1]:o/r",
		"":                                                  "",
		"/srv/git/r.git":                                    "",
		"../r":                                              "",
		"./a:b":                                             "",
		"file:///srv/git/r":                                 "",
		"ext::sh -c touch% x":                               "",
		"ext::sh":                                           "",
		"sandpit::box":                                      "",
		"C:/src/r":                                          "",
		`C:\\src\\r`:                                        "",
		"-oProxyCommand=x:y":                                "",
		"ssh://-oProxyCommand=x/y":                          "",
		"ssh://-x@host/y":                                   "",
		"-x@host:y":                                         "",
		"git@-host:y":                                       "",
		"https://host/a\nb":                                 "",
		"https:///r":                                        "",
		"ftp://host/r":                                      "",
		"git@[::1":                                          "",
		"https://host/" + strings.Repeat("a", maxRemoteURL+1): "",
	} {
		got, ok := PublicRemoteURL(raw)
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v, want %q", raw, got, ok, want)
		}
	}
}

func FuzzPublicRemoteURL(f *testing.F) {
	for _, s := range []string{"https://u:p@h/r?x#y", "git@h:p", "u@[::1]:p", "ext::x", "ssh://a@b/c"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		got, ok := PublicRemoteURL(raw)
		if !ok {
			if got != "" {
				t.Errorf("%q: refused with %q", raw, got)
			}
			return
		}
		if checkRemoteURL(got) != nil || strings.Contains(got, "://") && strings.ContainsAny(got, "?#") {
			t.Errorf("%q: %q", raw, got)
		}
		// The result is stable.
		if again, ok := PublicRemoteURL(got); !ok || again != got {
			t.Errorf("%q: %q, then %q %v", raw, got, again, ok)
		}
	})
}

func TestHostOrigin(t *testing.T) {
	ctx := context.Background()
	repo := newRepo(t)
	if _, err := HostOrigin(ctx, repo); !errors.Is(err, ErrNoOrigin) {
		t.Errorf("no remote: %v", err)
	}
	git(t, repo, "remote", "add", "origin", "/srv/secret-path")
	if _, err := HostOrigin(ctx, repo); !errors.Is(err, ErrNoOrigin) || strings.Contains(err.Error(), "secret-path") {
		t.Errorf("a path of the host: %v", err)
	}
	git(t, repo, "remote", "set-url", "origin", "https://u:secret@example.com/o/r.git")
	if o, err := HostOrigin(ctx, repo); err != nil || *o != (Origin{URL: "https://example.com/o/r.git"}) {
		t.Errorf("origin %+v %v", o, err)
	}
	head := git(t, repo, "rev-parse", "HEAD")
	branch := strings.TrimSpace(git(t, repo, "symbolic-ref", "--short", "HEAD"))
	git(t, repo, "update-ref", "refs/remotes/origin/dev", strings.TrimSpace(head))
	git(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/dev")
	git(t, repo, "branch", "-q", "--set-upstream-to=origin/dev")
	git(t, repo, "config", "remote.origin.pushurl", "git@example.com:me/r.git")
	want := Origin{URL: "https://example.com/o/r.git", PushURL: "git@example.com:me/r.git", Head: "dev", Branch: branch, Merge: "refs/heads/dev"}
	if o, err := HostOrigin(ctx, repo); err != nil || *o != want {
		t.Errorf("origin %+v %v, want %+v", o, err, want)
	}
	// Another remote, and a detached HEAD.
	git(t, repo, "config", "branch."+branch+".remote", "fork")
	want.Branch, want.Merge = "", ""
	if o, err := HostOrigin(ctx, repo); err != nil || *o != want {
		t.Errorf("another remote: %+v %v", o, err)
	}
	git(t, repo, "switch", "-q", "--detach")
	if o, err := HostOrigin(ctx, repo); err != nil || *o != want {
		t.Errorf("a detached HEAD: %+v %v", o, err)
	}
}
