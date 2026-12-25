package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// remoteConfig returns the values of key in repo, one for each line.
func remoteConfig(t *testing.T, repo, key string) []string {
	t.Helper()
	out, err := exec.Command("git", "-C", repo, "config", "--get-all", key).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil
		}
		t.Fatalf("git config --get-all %s: %v", key, err)
	}
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n")
}

func TestRemote(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	ctx := context.Background()
	const name, url = "sandpit-box.1", "sandpit::box.1"

	if got, err := RemoteURL(ctx, repo, name); err != nil || got != "" {
		t.Fatalf("RemoteURL before add = %q, %v", got, err)
	}
	if removed, _, err := RemoveRemote(ctx, repo, name, url); err != nil || removed {
		t.Fatalf("RemoveRemote of a missing remote = %v, %v", removed, err)
	}
	if err := AddRemote(ctx, repo, name, url); err != nil {
		t.Fatalf("AddRemote: %v", err)
	}
	if got := remoteConfig(t, repo, "remote."+name+".url"); len(got) != 1 || got[0] != url {
		t.Errorf("url = %q", got)
	}
	if got := remoteConfig(t, repo, "remote."+name+".tagopt"); len(got) != 1 || got[0] != "--no-tags" {
		t.Errorf("tagopt = %q, want --no-tags", got)
	}
	if got := remoteConfig(t, repo, "remote."+name+".fetch"); len(got) != 1 || got[0] != "+refs/heads/*:refs/remotes/"+name+"/*" {
		t.Errorf("fetch = %q", got)
	}
	// The daemon's own write must not cause an alert of a Git guard.
	config, err := os.ReadFile(filepath.Join(repo, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if keys := DangerousKeys(config); len(keys) != 0 {
		t.Errorf("dangerous keys after AddRemote: %q", keys)
	}

	// The same URL: AddRemote uses the remote again.
	if err := AddRemote(ctx, repo, name, url); err != nil {
		t.Fatalf("AddRemote again: %v", err)
	}
	if got := remoteConfig(t, repo, "remote."+name+".url"); len(got) != 1 {
		t.Errorf("url after the second AddRemote = %q", got)
	}
	if got, err := RemoteURL(ctx, repo, name); err != nil || got != url {
		t.Fatalf("RemoteURL = %q, %v", got, err)
	}

	// Another URL: a conflict, and nothing changes.
	var ce *RemoteConflictError
	if err := AddRemote(ctx, repo, name, "sandpit::other"); !errors.As(err, &ce) || ce.Name != name || ce.Repo != repo {
		t.Fatalf("AddRemote with another URL = %v, want a conflict", err)
	}
	if removed, _, err := RemoveRemote(ctx, repo, name, "sandpit::other"); removed || !errors.As(err, &ce) {
		t.Fatalf("RemoveRemote with another URL = %v, %v, want a conflict", removed, err)
	}

	// The user changes the URL: the remote stays, and no error gives the
	// URL, which can hold a password.
	git(t, repo, "remote", "set-url", name, "https://user:hunter2@example.com/r.git")
	removed, _, err := RemoveRemote(ctx, repo, name, url)
	if removed || !errors.As(err, &ce) {
		t.Fatalf("RemoveRemote after set-url = %v, %v, want a conflict", removed, err)
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "example.com") {
		t.Errorf("the error gives the URL: %v", err)
	}
	if got := remoteConfig(t, repo, "remote."+name+".url"); len(got) != 1 || !strings.Contains(got[0], "example.com") {
		t.Errorf("url after a refused remove = %q", got)
	}

	// Two URLs: RemoteURL fails, AddRemote and RemoveRemote see a
	// conflict.
	git(t, repo, "remote", "set-url", name, url)
	git(t, repo, "config", "--add", "remote."+name+".url", url)
	if _, err := RemoteURL(ctx, repo, name); err == nil {
		t.Error("RemoteURL with two URLs: no error")
	}
	if err := AddRemote(ctx, repo, name, url); !errors.As(err, &ce) {
		t.Errorf("AddRemote with two URLs = %v, want a conflict", err)
	}
	if removed, _, err := RemoveRemote(ctx, repo, name, url); removed || !errors.As(err, &ce) {
		t.Errorf("RemoveRemote with two URLs = %v, %v, want a conflict", removed, err)
	}

	// One URL again: RemoveRemote removes the remote and its
	// remote-tracking branches.
	git(t, repo, "config", "--unset-all", "remote."+name+".url")
	git(t, repo, "config", "remote."+name+".url", url)
	git(t, repo, "update-ref", "refs/remotes/"+name+"/main", "HEAD")
	git(t, repo, "update-ref", "refs/remotes/"+name+"/feature/x", "HEAD")
	// A remote with a longer name keeps its branches.
	git(t, repo, "update-ref", "refs/remotes/"+name+"0/main", "HEAD")
	if removed, _, err := RemoveRemote(ctx, repo, name, url); err != nil || !removed {
		t.Fatalf("RemoveRemote = %v, %v", removed, err)
	}
	if out := git(t, repo, "for-each-ref", "--format=%(refname)", "refs/remotes/"); out != "refs/remotes/"+name+"0/main" {
		t.Errorf("remote-tracking branches after RemoveRemote: %q", out)
	}
	if got := remoteConfig(t, repo, "remote."+name+".url"); got != nil {
		t.Errorf("url after RemoveRemote = %q", got)
	}
	if out := git(t, repo, "for-each-ref", "refs/remotes/"+name); out != "" {
		t.Errorf("remote-tracking branches after RemoveRemote: %s", out)
	}
	if removed, _, err := RemoveRemote(ctx, repo, name, url); err != nil || removed {
		t.Errorf("RemoveRemote again = %v, %v", removed, err)
	}
}

func TestRemoteBadArguments(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	ctx := context.Background()
	before, err := os.ReadFile(filepath.Join(repo, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	badNames := []string{"", "-x", ".x", "x.", "a..b", "x.lock", "a/b", "a b", "a\nb", "a\x1b[31m", "é", strings.Repeat("a", 256)}
	for _, n := range badNames {
		if err := AddRemote(ctx, repo, n, "sandpit::x"); err == nil {
			t.Errorf("AddRemote(%q): no error", n)
		}
		if _, err := RemoteURL(ctx, repo, n); err == nil {
			t.Errorf("RemoteURL(%q): no error", n)
		}
		if _, _, err := RemoveRemote(ctx, repo, n, "sandpit::x"); err == nil {
			t.Errorf("RemoveRemote(%q): no error", n)
		}
	}
	badURLs := []string{"", "-uevil", "sandpit::a\nb", "sandpit::a\x1bb", "sandpit::\xff", strings.Repeat("u", maxRemoteURL+1)}
	for _, u := range badURLs {
		err := AddRemote(ctx, repo, "sandpit-x", u)
		if err == nil {
			t.Errorf("AddRemote with URL %q: no error", u)
			continue
		}
		if u != "" && strings.Contains(err.Error(), u) {
			t.Errorf("the error gives the URL: %v", err)
		}
		if _, _, err := RemoveRemote(ctx, repo, "sandpit-x", u); err == nil {
			t.Errorf("RemoveRemote with URL %q: no error", u)
		}
	}
	for _, r := range []string{"", "relative/repo", filepath.Join(repo, "missing")} {
		if err := AddRemote(ctx, r, "sandpit-x", "sandpit::x"); err == nil {
			t.Errorf("AddRemote in %q: no error", r)
		}
		if _, err := RemoteURL(ctx, r, "sandpit-x"); err == nil {
			t.Errorf("RemoteURL in %q: no error", r)
		}
	}
	after, err := os.ReadFile(filepath.Join(repo, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("the config changed:\n%s", after)
	}
}

// TestRemoteRunsNoCommand checks that the remote functions run no command
// of the repository configuration.
func TestRemoteRunsNoCommand(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	ctx := context.Background()
	marker := filepath.Join(t.TempDir(), "ran")
	script := filepath.Join(t.TempDir(), "evil")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch "+filepath.ToSlash(marker)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(repo, ".git", "hooks")
	for _, h := range []string{"reference-transaction", "post-index-change", "pre-auto-gc"} {
		if err := os.WriteFile(filepath.Join(hooks, h), []byte("#!/bin/sh\ntouch "+filepath.ToSlash(marker)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git(t, repo, "config", "core.fsmonitor", filepath.ToSlash(script))
	if err := AddRemote(ctx, repo, "sandpit-x", "sandpit::x"); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "-c", "core.hooksPath=/dev/null", "update-ref", "refs/remotes/sandpit-x/main", "HEAD")
	if removed, _, err := RemoveRemote(ctx, repo, "sandpit-x", "sandpit::x"); err != nil || !removed {
		t.Fatalf("RemoveRemote = %v, %v", removed, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a command of the repository configuration ran")
	}
}

func TestIsTracked(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	ctx := context.Background()
	sub := filepath.Join(repo, "values")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sub, "a[b].yaml")
	if err := os.WriteFile(file, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := IsTracked(ctx, file); ok || err != nil {
		t.Errorf("a new file: %v, %v", ok, err)
	}
	// A pattern in the name is not a pattern for Git.
	if err := os.WriteFile(filepath.Join(sub, "ab.yaml"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "values/ab.yaml")
	if ok, err := IsTracked(ctx, file); ok || err != nil {
		t.Errorf("another file with a name that the pattern matches: %v, %v", ok, err)
	}
	git(t, repo, "--literal-pathspecs", "add", "values/a[b].yaml")

	// The check runs no command of the repository configuration.
	marker := filepath.Join(t.TempDir(), "ran")
	script := filepath.Join(t.TempDir(), "evil")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch "+filepath.ToSlash(marker)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "config", "core.fsmonitor", filepath.ToSlash(script))
	if ok, err := IsTracked(ctx, file); !ok || err != nil {
		t.Errorf("a file in the index: %v, %v", ok, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a command of the repository configuration ran")
	}
	if ok, err := IsTracked(ctx, filepath.Join(t.TempDir(), "x")); ok || err == nil {
		t.Errorf("a file with no work tree: %v, %v", ok, err)
	}
}

// TestRemoveRemoteLikeGit checks that RemoveRemote does what "git remote
// remove" does: it removes the branch settings that name the remote, and
// it deletes symbolic refs, not the refs that they point to.
func TestRemoveRemoteLikeGit(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	ctx := context.Background()
	const name, url = "sandpit-box", "sandpit::box"
	if err := AddRemote(ctx, repo, name, url); err != nil {
		t.Fatal(err)
	}
	head := git(t, repo, "rev-parse", "HEAD")
	git(t, repo, "update-ref", "refs/remotes/"+name+"/work", "HEAD")
	// "git remote set-head" and new versions of "git fetch" make
	// refs/remotes/<name>/HEAD.
	git(t, repo, "symbolic-ref", "refs/remotes/"+name+"/HEAD", "refs/remotes/"+name+"/work")
	git(t, repo, "symbolic-ref", "refs/remotes/"+name+"/up", "refs/heads/main")
	// "git switch work" makes a branch that tracks sandpit-box/work.
	git(t, repo, "switch", "-q", "work")
	git(t, repo, "config", "branch.Ma.in.remote", name)
	git(t, repo, "config", "branch.Ma.in.merge", "refs/heads/x")
	git(t, repo, "config", "branch.p.pushRemote", name)
	git(t, repo, "config", "remote.pushDefault", name)
	// Settings for other remotes stay.
	git(t, repo, "remote", "add", "origin", "https://example.com/r.git")
	git(t, repo, "config", "branch.main.remote", "origin")
	git(t, repo, "config", "branch.main.merge", "refs/heads/main")
	git(t, repo, "config", "branch.q.pushRemote", "origin")

	if removed, _, err := RemoveRemote(ctx, repo, name, url); err != nil || !removed {
		t.Fatalf("RemoveRemote = %v, %v", removed, err)
	}
	if out := git(t, repo, "for-each-ref", "--format=%(refname)", "refs/remotes/"+name+"/"); out != "" {
		t.Errorf("refs after RemoveRemote: %q", out)
	}
	if got := git(t, repo, "rev-parse", "refs/heads/main"); got != head {
		t.Errorf("refs/heads/main = %q, want %s", got, head)
	}
	for _, key := range []string{"branch.work.remote", "branch.work.merge", "branch.Ma.in.remote", "branch.Ma.in.merge", "branch.p.pushremote", "remote.pushdefault"} {
		if got := remoteConfig(t, repo, key); got != nil {
			t.Errorf("%s = %q after RemoveRemote", key, got)
		}
	}
	for key, want := range map[string]string{"branch.main.remote": "origin", "branch.main.merge": "refs/heads/main", "branch.q.pushremote": "origin", "remote.origin.url": "https://example.com/r.git"} {
		if got := remoteConfig(t, repo, key); len(got) != 1 || got[0] != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

// TestAddRemoteErrorHidesURL checks that the error of a failed git remote
// add does not give the URL.
func TestAddRemoteErrorHidesURL(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	// git cannot write the configuration while the lock file is there.
	lock := filepath.Join(repo, ".git", "config.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	const url = "https://user:hunter2@example.com/r.git"
	err := AddRemote(context.Background(), repo, "sandpit-x", url)
	if err == nil {
		t.Fatal("AddRemote with a locked configuration: no error")
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "example.com") {
		t.Errorf("the error gives the URL: %v", err)
	}
	if !strings.Contains(err.Error(), "sandpit-x") {
		t.Errorf("the error does not give the remote name: %v", err)
	}
}
