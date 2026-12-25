package workspace

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// commitFile commits a file and returns the commit.
func commitFile(t *testing.T, repo, name, body string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "--", name)
	git(t, repo, "commit", "-q", "-m", "add "+name)
	return git(t, repo, "rev-parse", "HEAD")
}

// cloneOf makes a clone of repo as a sandbox in clone mode has it.
func cloneOf(t *testing.T, repo string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "clone")
	git(t, repo, "clone", "-q", "--no-hardlinks", "--origin", "source", repo, dst)
	return dst
}

// fetchBundle makes a bundle in the clone and imports it into the store.
func fetchBundle(t *testing.T, s *ObjectStore, clone string, revs ...string) (*Bundle, error) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"bundle", "create", "-q", "-"}, revs...)...)
	cmd.Dir = clone
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("git bundle: %v %s", err, errOut.String())
	}
	r := bufio.NewReader(&out)
	b, err := ReadBundle(r)
	if err != nil {
		t.Fatal(err)
	}
	return b, s.ImportPack(context.Background(), r, 1<<30)
}

func openStore(t *testing.T, repo string) *ObjectStore {
	t.Helper()
	s, err := OpenObjects(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func refNames(t *testing.T, repo, prefix string) []string {
	t.Helper()
	return strings.Fields(git(t, repo, "for-each-ref", "--format=%(refname)", prefix))
}

// evilRepo makes each command of the repository configuration that Git
// could run write a file, and returns a function that checks it.
func evilRepo(t *testing.T, repo string) func() {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	script := filepath.Join(dir, "evil")
	body := []byte("#!/bin/sh\necho \"$0 $*\" >> " + marker + "\nexit 1\n")
	if err := os.WriteFile(script, body, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"reference-transaction", "post-index-change", "pre-auto-gc", "post-rewrite"} {
		if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", h), body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, kv := range [][2]string{
		{"core.fsmonitor", script}, {"core.alternateRefsCommand", script}, {"core.sshCommand", script}, {"core.pager", script},
		{"gpg.program", script}, {"log.showSignature", "true"}, {"uploadpack.packObjectsHook", script},
		{"protocol.ext.allow", "always"}, {"remote.evil.url", "ext::" + script}, {"remote.evil.promisor", "true"},
		{"extensions.partialClone", "evil"}, {"core.repositoryformatversion", "1"},
	} {
		git(t, repo, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "config", kv[0], kv[1])
	}
	_ = os.Remove(marker)
	return func() {
		t.Helper()
		if b, err := os.ReadFile(marker); err == nil {
			t.Errorf("a command of the repository configuration ran: %s", b)
		}
	}
}

func TestFetchFromClone(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	base := git(t, repo, "rev-parse", "HEAD")
	clone := cloneOf(t, repo)
	one := commitFile(t, clone, "one", "1")
	git(t, clone, "switch", "-q", "-c", "feature/x")
	two := commitFile(t, clone, "two", "2")
	checkEvil := evilRepo(t, repo)

	s := openStore(t, repo)
	refs, err := Refs(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	_, others := SplitRefs(refs, "sandpit-x")
	if ids := Objects(others); len(ids) != 1 || ids[0] != base {
		t.Fatalf("refs %+v", refs)
	}
	if have, err := s.HasCommits(ctx, []string{base, one, two}); err != nil || !have[base] || have[one] || have[two] {
		t.Fatalf("commits before the fetch: %v %v", have, err)
	}
	if err := s.CheckConnected(ctx, []string{two}, []string{base}); err == nil {
		t.Error("CheckConnected of a missing commit: no error")
	}
	b, err := fetchBundle(t, s, clone, "--branches", "HEAD", "--not", "--remotes=source")
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Prerequisites) != 1 || b.Prerequisites[0] != base {
		t.Errorf("prerequisites %v", b.Prerequisites)
	}
	if err := s.CheckConnected(ctx, []string{one, two}, []string{base}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountCommits(ctx, []string{one, two}, []string{base, id1}); err != nil || n != 2 {
		t.Errorf("CountCommits = %d, %v", n, err)
	}
	failed, err := s.SetRemoteBranches(ctx, "sandpit-x", []Ref{{Name: "main", Object: one}, {Name: "feature/x", Object: two}, {Name: "bad..name", Object: two}})
	if err != nil || len(failed) != 1 || failed[0].Name != "bad..name" {
		t.Fatalf("SetRemoteBranches: %v, failed %v", err, failed)
	}
	if n, err := UnmergedCommits(ctx, repo, "sandpit-x"); err != nil || n != 2 {
		t.Errorf("UnmergedCommits = %d, %v", n, err)
	}
	checkEvil()
	// evilRepo makes git itself fail, so read the refs with a plain copy
	// of the configuration.
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte("[core]\n\tbare = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"reference-transaction", "post-index-change"} {
		os.Remove(filepath.Join(repo, ".git", "hooks", h))
	}
	if got := git(t, repo, "rev-parse", "sandpit-x/main", "sandpit-x/feature/x"); got != one+"\n"+two {
		t.Errorf("remote branches: %s", got)
	}
	git(t, repo, "fsck", "--strict")

	// The user merges one branch: only the other commit is left.
	git(t, repo, "merge", "-q", "sandpit-x/main")
	if n, err := UnmergedCommits(ctx, repo, "sandpit-x"); err != nil || n != 1 {
		t.Errorf("UnmergedCommits after a merge = %d, %v", n, err)
	}
	// A rename of a branch: the old name goes, because the new one has its
	// commit. "feature" and "feature/x" cannot exist at the same time.
	if failed, err := s.SetRemoteBranches(ctx, "sandpit-x", []Ref{{Name: "main", Object: one}, {Name: "feature", Object: two}}); err != nil || len(failed) > 0 {
		t.Fatalf("SetRemoteBranches: %v, failed %v", err, failed)
	}
	if got := refNames(t, repo, "refs/remotes/sandpit-x"); !slices.Equal(got, []string{"refs/remotes/sandpit-x/feature", "refs/remotes/sandpit-x/main"}) {
		t.Errorf("branches after a rename: %v", got)
	}
	// The sandbox deleted the branch: its ref stays, because no other ref
	// has the commit. A branch that needs the same path fails.
	failed, err = s.SetRemoteBranches(ctx, "sandpit-x", []Ref{{Name: "main", Object: base}, {Name: "feature/y", Object: one}, {Name: "z", Object: one}})
	if err != nil || len(failed) != 1 || failed[0].Name != "feature/y" {
		t.Fatalf("SetRemoteBranches: %v, failed %v", err, failed)
	}
	if got := git(t, repo, "rev-parse", "sandpit-x/feature", "sandpit-x/main", "sandpit-x/z"); got != two+"\n"+base+"\n"+one {
		t.Errorf("branches after a delete in the clone: %s", got)
	}
}

// TestImportPackLarge imports more objects than unpackLimit, which stay in
// a pack, and checks the limit and a pack that is not complete.
func TestImportPackLarge(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	base := git(t, repo, "rev-parse", "HEAD")
	clone := cloneOf(t, repo)
	for i := range 2 * unpackLimit {
		if err := os.WriteFile(filepath.Join(clone, fmt.Sprintf("f%d", i)), []byte(strings.Repeat(fmt.Sprint(i), 100)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, clone, "add", ".")
	git(t, clone, "commit", "-q", "-m", "many files")
	tip := git(t, clone, "rev-parse", "HEAD")
	s := openStore(t, repo)
	cmd := exec.Command("git", "bundle", "create", "-q", "-", "main", "--not", "--remotes=source")
	cmd.Dir = clone
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	read := func(d []byte) *bufio.Reader {
		r := bufio.NewReader(bytes.NewReader(d))
		if _, err := ReadBundle(r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if err := s.ImportPack(ctx, read(data), 1000); err == nil {
		t.Error("a pack over the limit: no error")
	}
	if err := s.ImportPack(ctx, read(data[:len(data)-100]), 1<<30); err == nil {
		t.Error("a pack that is not complete: no error")
	}
	if err := s.ImportPack(ctx, bytes.NewReader([]byte("no pack at all")), 1<<30); err == nil {
		t.Error("no pack: no error")
	}
	if have, _ := s.HasCommits(ctx, []string{tip}); have[tip] {
		t.Fatal("a bad pack added the commit")
	}
	if err := s.ImportPack(ctx, read(data), 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckConnected(ctx, []string{tip}, []string{base}); err != nil {
		t.Error(err)
	}
	if packs, _ := filepath.Glob(filepath.Join(repo, ".git", "objects", "pack", "*.pack")); len(packs) != 1 {
		t.Errorf("packs %v", packs)
	}
}

// TestImportPackRefusesBadObjects checks that a tree with a ".git" entry,
// which Git could check out over the Git folder, does not come in.
func TestImportPackRefusesBadObjects(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	clone := cloneOf(t, repo)
	blob := git(t, clone, "rev-parse", "HEAD:README")
	mktree := exec.Command("git", "mktree")
	mktree.Dir = clone
	mktree.Stdin = strings.NewReader("100644 blob " + blob + "\t.git\n")
	tree, err := mktree.Output()
	if err != nil {
		t.Fatal(err)
	}
	commit := git(t, clone, "commit-tree", "-m", "evil", "-p", "HEAD", strings.TrimSpace(string(tree)))
	git(t, clone, "update-ref", "refs/heads/evil", commit)
	s := openStore(t, repo)
	if _, err := fetchBundle(t, s, clone, "evil", "--not", "--remotes=source"); err == nil {
		t.Error("the pack has a tree with .git: no error")
	}
}

func TestRemoveRemoteKeepsCommits(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	if err := AddRemote(ctx, repo, "sandpit-x", "sandpit::x"); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "switch", "-q", "-c", "tmp")
	one := commitFile(t, repo, "one", "1")
	two := commitFile(t, repo, "two", "2")
	git(t, repo, "switch", "-q", "main")
	git(t, repo, "update-ref", "refs/remotes/sandpit-x/work", two)
	git(t, repo, "update-ref", "refs/remotes/sandpit-x/main", "main")
	git(t, repo, "symbolic-ref", "refs/remotes/sandpit-x/HEAD", "refs/remotes/sandpit-x/work")
	git(t, repo, "branch", "-q", "-D", "tmp")

	removed, kept, err := RemoveRemote(ctx, repo, "sandpit-x", "sandpit::x")
	if err != nil || !removed {
		t.Fatalf("RemoveRemote = %v, %v", removed, err)
	}
	if !slices.Equal(kept, []RemoteRef{{Branch: "work", Object: two, Commits: 2}}) {
		t.Errorf("kept %+v", kept)
	}
	if got := refNames(t, repo, "refs/remotes"); !slices.Equal(got, []string{"refs/remotes/sandpit-x/work"}) {
		t.Errorf("refs after the remove: %v", got)
	}
	if got := git(t, repo, "remote"); got != "" {
		t.Errorf("remotes after the remove: %q", got)
	}

	// DropRemoteRefs deletes only the refs at the commits, and none while a
	// remote has the name.
	git(t, repo, "update-ref", "refs/remotes/sandpit-x/later", one)
	git(t, repo, "remote", "add", "sandpit-x", "sandpit::x")
	if n, err := DropRemoteRefs(ctx, repo, "sandpit-x", []string{one}); err != nil || n != 0 {
		t.Errorf("DropRemoteRefs with a remote = %d, %v", n, err)
	}
	git(t, repo, "config", "--remove-section", "remote.sandpit-x")
	if n, err := DropRemoteRefs(ctx, repo, "sandpit-x", []string{one, strings.Repeat("a", 40)}); err != nil || n != 1 {
		t.Errorf("DropRemoteRefs = %d, %v", n, err)
	}
	if got := refNames(t, repo, "refs/remotes"); !slices.Equal(got, []string{"refs/remotes/sandpit-x/work"}) {
		t.Errorf("refs after DropRemoteRefs: %v", got)
	}

	// A new remote with the name: the kept branch moves out of its way.
	name, moved, err := KeepRemoteRefs(ctx, repo, "sandpit-x")
	if err != nil || name != "sandpit-x_1" || len(moved) != 1 || moved[0].Branch != "work" {
		t.Fatalf("KeepRemoteRefs = %q, %+v, %v", name, moved, err)
	}
	git(t, repo, "update-ref", "refs/remotes/sandpit-x/work", one)
	git(t, repo, "update-ref", "refs/remotes/sandpit-x/main", "main")
	git(t, repo, "update-ref", "-d", "refs/remotes/sandpit-x_1/work")
	git(t, repo, "update-ref", "refs/remotes/sandpit-x_1/other", two)
	if name, _, err = KeepRemoteRefs(ctx, repo, "sandpit-x"); err != nil || name != "" {
		t.Fatalf("KeepRemoteRefs of refs with no commits of their own = %q, %v", name, err)
	}
	if got := refNames(t, repo, "refs/remotes"); !slices.Equal(got, []string{"refs/remotes/sandpit-x_1/other"}) {
		t.Errorf("refs %v", got)
	}
	// Merged: the next remove deletes the branch.
	git(t, repo, "update-ref", "refs/remotes/sandpit-x/work", two)
	if err := AddRemote(ctx, repo, "sandpit-x", "sandpit::x"); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "merge", "-q", "sandpit-x/work")
	if _, kept, err := RemoveRemote(ctx, repo, "sandpit-x", "sandpit::x"); err != nil || len(kept) != 0 {
		t.Errorf("RemoveRemote after a merge kept %+v, %v", kept, err)
	}
}

// TestObjectStoreShallow counts in a repository that misses old commits.
func TestObjectStoreShallow(t *testing.T) {
	needGit(t)
	isolateGit(t)
	full := newRepo(t)
	commitFile(t, full, "one", "1")
	commitFile(t, full, "two", "2")
	repo := filepath.Join(t.TempDir(), "shallow")
	git(t, full, "clone", "-q", "--depth=1", "file://"+full, repo)
	tip := commitFile(t, repo, "three", "3")
	s := openStore(t, repo)
	if n, err := s.CountCommits(context.Background(), []string{tip}, nil); err != nil || n != 2 {
		t.Errorf("CountCommits = %d, %v", n, err)
	}
	if err := s.CheckConnected(context.Background(), []string{tip}, nil); err != nil {
		t.Error(err)
	}
}

func TestRefsFingerprint(t *testing.T) {
	repo := newRepo(t)
	common := filepath.Join(repo, ".git")
	last := RefsFingerprint(common)
	if last == "" || last != RefsFingerprint(common) {
		t.Fatalf("fingerprint %q", last)
	}
	head := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	for _, args := range [][]string{
		{"branch", "topic"},
		{"update-ref", "refs/remotes/sandpit-cl/main", head},
		{"pack-refs", "--all"},
		{"update-ref", "-d", "refs/remotes/sandpit-cl/main"},
		{"switch", "-q", "topic"},
		{"commit", "-q", "--allow-empty", "-m", "x"},
	} {
		// The time stamps of a file system can have a coarse step.
		time.Sleep(20 * time.Millisecond)
		git(t, repo, args...)
		now := RefsFingerprint(common)
		if now == "" || now == last {
			t.Errorf("git %v: the fingerprint stays %q", args, now)
		}
		last = now
	}
	if got := RefsFingerprint(filepath.Join(repo, "missing")); got != "" {
		t.Errorf("a missing folder: %q", got)
	}
}
