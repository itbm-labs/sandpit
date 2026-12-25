package workspace

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestCheckPushURL(t *testing.T) {
	for u, want := range map[string]bool{
		"https://github.com/acme/app.git": true, "git@github.com:acme/app.git": true, "ssh://git@h:22/acme/app": true, "host:app": true, "file:///srv/x": true,
		"ext::sh -c id": false, "sandpit::box": false, "-oProxyCommand=id:x": false, "ssh://-oProxyCommand=id/x": false, "../other": false, "": false,
		"https://": false, "ftp://h/x": false, "h:a\nb": false, "foo::bar:baz": false,
	} {
		if err := CheckPushURL(u); (err == nil) != want {
			t.Errorf("CheckPushURL(%q) = %v", u, err)
		}
	}
	if runtime.GOOS != "windows" && CheckPushURL("/srv/x.git") != nil {
		t.Error("an absolute path is refused")
	}
}

func TestParseHosted(t *testing.T) {
	for u, want := range map[string]HostedRepo{
		"https://GitHub.com/acme/app.git":          {"github.com", "acme", "app"},
		"https://user:pw@gitlab.com/a/b/c":         {"gitlab.com", "a/b", "c"},
		"git@github.com:acme/app.git":              {"github.com", "acme", "app"},
		"ssh://git@git.example.com:2222/acme/app/": {"git.example.com", "acme", "app"},
		"https://git.example.com:8443/acme/app":    {"git.example.com:8443", "acme", "app"},
		"https://github.com/app":                   {},
		"https://github.com/acme/-x":               {},
		"https://github.com/../app":                {},
		"file:///srv/acme/app":                     {},
		"/srv/acme/app":                            {},
	} {
		if got, ok := ParseHosted(u); ok != (want != HostedRepo{}) || got != want {
			t.Errorf("ParseHosted(%q) = %+v, %t", u, got, ok)
		}
	}
}

// The check of a branch asks the user nothing, because the push asks.
func TestHasRemoteBranchAsksNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the askpass program is a shell script")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/gone") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	dir := t.TempDir()
	mark := filepath.Join(dir, "asked")
	ask := filepath.Join(dir, "askpass")
	write(t, ask, "#!/bin/sh\ntouch "+mark+"\necho x\n")
	if err := os.Chmod(ask, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_ASKPASS", ask)
	t.Setenv("SSH_ASKPASS", ask)
	t.Setenv("NO_PROXY", "127.0.0.1")
	t.Setenv("no_proxy", "127.0.0.1")
	s, err := OpenObjects(t.Context(), newRepo(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out bytes.Buffer
	if _, err := s.HasRemoteBranch(t.Context(), srv.URL+"/app.git", "main", &out); !errors.Is(err, ErrRemoteAsks) || out.Len() != 0 {
		t.Errorf("error %v, output %q", err, out.String())
	}
	// Another error shows its text.
	if _, err := s.HasRemoteBranch(t.Context(), srv.URL+"/gone.git", "main", &out); err == nil || errors.Is(err, ErrRemoteAsks) || !strings.Contains(out.String(), "gone.git") {
		t.Errorf("error %v, output %q", err, out.String())
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("git asked for a login")
	}
}

func TestAskFilter(t *testing.T) {
	for _, c := range []struct {
		in, out string
		asks    bool
	}{
		{"a line\nmore", "a line\nmore", false},
		{"hello\ngit@h: Permission denied (publickey).\r\nfatal: Could not read\n", "hello\n", true},
		{"Host key verification failed.", "", true},
		{"fatal: Permission denied\n", "fatal: Permission denied\n", false},
	} {
		var out bytes.Buffer
		f := &askFilter{w: &out}
		for i := range c.in {
			if n, err := f.Write([]byte(c.in[i : i+1])); n != 1 || err != nil {
				t.Fatal(n, err)
			}
		}
		_ = f.flush()
		if out.String() != c.out || (f.held != nil) != c.asks {
			t.Errorf("%q: output %q, held %q", c.in, out.String(), f.held)
		}
	}
}

// Push must run nothing that a repository names.
func TestPush(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hook is a shell script")
	}
	ctx := context.Background()
	repo := newRepo(t)
	run := func(args ...string) string { t.Helper(); return git(t, repo, args...) }
	bare := filepath.Join(t.TempDir(), "bare.git")
	run("init", "-q", "--bare", bare)
	mark := filepath.Join(t.TempDir(), "ran")
	write(t, filepath.Join(repo, ".git", "hooks", "pre-push"), "#!/bin/sh\ntouch "+mark+"\n")
	if err := os.Chmod(filepath.Join(repo, ".git", "hooks", "pre-push"), 0o755); err != nil {
		t.Fatal(err)
	}
	run("remote", "add", "origin", "https://example.com/acme/app")
	run("config", "remote.origin.pushurl", bare)
	run("remote", "add", "sandpit-box", "sandpit::box")
	run("remote", "add", "near", "../near.git")
	run("config", "core.sshCommand", "touch "+mark)
	run("config", "remote.pushDefault", "origin")
	run("update-ref", "refs/remotes/origin/main", "HEAD")
	run("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	rs, err := ListRemotes(ctx, repo)
	want := &Remotes{List: []Remote{{Name: "origin", URL: bare, Head: "main"}}, Default: "origin", Ignored: []string{"core.sshcommand"},
		Refused: map[string]string{"near": "the URL is a relative path, or it has a form that Sandpit does not use"}}
	if err != nil || !reflect.DeepEqual(rs, want) {
		t.Fatalf("remotes %+v, want %+v: %v", rs, want, err)
	}
	head, _, err := HeadOf(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenObjects(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out bytes.Buffer
	if err := s.Push(ctx, bare, head, "sandpit/x", &out); err != nil {
		t.Fatalf("push: %v\n%s", err, out.String())
	}
	if got := git(t, bare, "rev-parse", "refs/heads/sandpit/x"); got != head+"\n" && got != head {
		t.Errorf("remote branch %q, want %s", got, head)
	}
	git(t, bare, "update-ref", "refs/keep/refs/heads/next", head)
	for branch, want := range map[string]bool{"sandpit/x": true, "x": false, "next": false} {
		if has, err := s.HasRemoteBranch(ctx, bare, branch, &out); err != nil || has != want {
			t.Errorf("the remote has the branch %s: %v, want %v: %v", branch, has, want, err)
		}
	}
	if _, err := s.HasRemoteBranch(ctx, bare+"-gone", "x", &out); err == nil {
		t.Error("a remote that does not exist gave an answer")
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("the push ran a command of the repository")
	}
	// An older commit does not replace a newer one.
	old := head
	write(t, filepath.Join(repo, "more"), "x")
	run("add", "more")
	run("commit", "-q", "-m", "more")
	head, _, _ = HeadOf(ctx, repo)
	if err := s.Push(ctx, bare, head, "sandpit/x", &out); err != nil {
		t.Fatal(err)
	}
	if err := s.Push(ctx, bare, old, "sandpit/x", &out); err == nil {
		t.Error("the push of an older commit passed")
	}
}
