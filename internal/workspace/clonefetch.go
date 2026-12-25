package workspace

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The host part of the fetch from a clone in a sandbox (clone mode): the
// commits of the clone go into the object store of the host repository, and
// its branches become the refs refs/remotes/<remote>/*.
//
// An agent in another sandbox can change the configuration of the host
// repository, and the data from the clone is untrusted. So the commands that
// read or write objects run with a private Git directory (ObjectStore), as
// checkoutPlain does: no hook, no filter, no fetch from a promisor remote
// and no other command of the repository configuration runs. The commands
// that read or write refs run in the repository with safeGitArgs, and git
// for-each-ref and git update-ref run no command of the configuration.

const (
	// maxRefsOutput is the largest output of git for-each-ref.
	maxRefsOutput = 64 << 20
	// unpackLimit is the number of objects from which a fetch keeps the
	// pack, as fetch.unpackLimit in Git. The objects of a smaller pack
	// become loose objects, so that many small fetches do not make many
	// packs.
	unpackLimit = 100
	// maxShallow is the largest file of the shallow commits.
	maxShallow = 16 << 20
	// gitWaitDelay is the time that a git command gets to end its input
	// and output after a cancel.
	gitWaitDelay = 5 * time.Second
	// maxKeptNames is the largest number of names that KeepRemoteRefs tries.
	maxKeptNames = 1000
)

// ObjectStore runs git commands on the objects of a repository, with a
// private Git directory. Its configuration has only the keys of plainConfig,
// and it has no refs: the caller gives object IDs.
type ObjectStore struct {
	repo   string
	common string
	priv   string
	env    []string
	sha256 bool
}

// OpenObjects opens the object store of the Git repository that holds the
// folder repo. The caller closes it.
func OpenObjects(ctx context.Context, repo string) (*ObjectStore, error) {
	if err := checkRemoteRepo(repo); err != nil {
		return nil, err
	}
	out, err := runGit(ctx, gitTimeout, repo, append(slices.Clone(safeGitArgs), "rev-parse", "--path-format=absolute", "--git-common-dir")...)
	if err != nil {
		return nil, fmt.Errorf("find the Git directory of %s: %w", repo, err)
	}
	common := strings.TrimRight(out, "\n")
	if !filepath.IsAbs(common) {
		return nil, fmt.Errorf("cannot find the Git directory of %s", repo)
	}
	common = filepath.Clean(common)
	conf := plainConfig(filepath.Join(common, "config"))
	priv, err := privateGitDir("ref: refs/heads/none", conf)
	if err != nil {
		return nil, err
	}
	s := &ObjectStore{repo: repo, common: common, priv: priv, sha256: bytes.Contains(conf, []byte("objectformat = sha256"))}
	// A shallow repository misses the parents of these commits.
	if err := copyShallow(filepath.Join(common, "shallow"), filepath.Join(priv, "shallow")); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("read the shallow commits of %s: %w", repo, err)
	}
	s.env = append(gitEnv(),
		"GIT_DIR="+priv,
		"GIT_OBJECT_DIRECTORY="+filepath.Join(common, "objects"),
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_NO_LAZY_FETCH=1",
	)
	return s, nil
}

// Close removes the private Git directory.
func (s *ObjectStore) Close() error { return os.RemoveAll(s.priv) }

// privateGitDir makes a Git directory in the temporary folder with the
// given HEAD and configuration, and no refs. Its objects folder is empty:
// the caller names the objects with GIT_OBJECT_DIRECTORY.
func privateGitDir(head string, conf []byte) (string, error) {
	priv, err := os.MkdirTemp("", "sandpit-git-")
	if err != nil {
		return "", err
	}
	err = os.Mkdir(filepath.Join(priv, "refs"), 0o700)
	if err == nil {
		err = os.Mkdir(filepath.Join(priv, "objects"), 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(priv, "HEAD"), []byte(head+"\n"), 0o600)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(priv, "config"), conf, 0o600)
	}
	if err != nil {
		_ = os.RemoveAll(priv)
		return "", err
	}
	return priv, nil
}

func copyShallow(from, to string) error {
	f, err := openNoBlock(from)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxShallow+1))
	switch {
	case err != nil:
		return err
	case len(b) > maxShallow:
		return errors.New("the file is too large")
	case len(b) == 0:
		return nil
	}
	return os.WriteFile(to, b, 0o600)
}

// run runs a git command on the object store.
func (s *ObjectStore) run(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
	return runGitStream(ctx, s.priv, s.env, stdin, stdout, args...)
}

// runGitStream runs git with explicit arguments and copies its output to
// stdout. An error has the end of stderr.
func runGitStream(ctx context.Context, dir string, env []string, stdin io.Reader, stdout io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.WaitDelay = gitWaitDelay
	var stderr cappedBuffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		ge := &gitError{args: args, err: err, stderr: oneLine(stderr.String()), code: -1}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			ge.code = ee.ExitCode()
		}
		return ge
	}
	return nil
}

// Refs returns the refs of the repository that holds the folder repo, and
// the HEAD of each of its work trees as a ref with the name "HEAD".
func Refs(ctx context.Context, repo string) ([]Ref, error) {
	if err := checkRemoteRepo(repo); err != nil {
		return nil, err
	}
	refs, err := forEachRef(ctx, repo)
	if err != nil {
		return nil, err
	}
	out, err := runGit(ctx, gitTimeout, repo, append(slices.Clone(safeGitArgs), "worktree", "list", "--porcelain")...)
	if err != nil {
		return nil, fmt.Errorf("list the work trees of %s: %w", repo, err)
	}
	for _, line := range strings.Split(out, "\n") {
		if id, ok := strings.CutPrefix(line, "HEAD "); ok && ValidObjectID(id) {
			refs = append(refs, Ref{Name: "HEAD", Object: id})
		}
	}
	return refs, nil
}

func forEachRef(ctx context.Context, repo string, patterns ...string) ([]Ref, error) {
	var buf limitBuffer
	args := append(slices.Clone(safeGitArgs), "for-each-ref", "--format=%(objectname) %(refname) %(symref)", "--")
	args = append(args, patterns...)
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	if err := runGitStream(ctx, repo, gitEnv(), nil, &buf, args...); err != nil {
		return nil, fmt.Errorf("list the refs of %s: %w", repo, err)
	}
	var refs []Ref
	for line := range strings.Lines(buf.String()) {
		id, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		name, target, _ := strings.Cut(rest, " ")
		if ValidObjectID(id) && strings.HasPrefix(name, "refs/") {
			refs = append(refs, Ref{Name: name, Object: id, Symbolic: target != ""})
		}
	}
	return refs, nil
}

// limitBuffer is a buffer that refuses more than maxRefsOutput bytes.
type limitBuffer struct{ bytes.Buffer }

func (b *limitBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > maxRefsOutput {
		return 0, errors.New("the output of git is too long")
	}
	return b.Buffer.Write(p)
}

// remotePrefix is the prefix of the refs of the remote name.
func remotePrefix(remote string) string { return "refs/remotes/" + remote + "/" }

// SplitRefs splits refs into the refs of the remote and the other refs.
func SplitRefs(refs []Ref, remote string) (own, others []Ref) {
	prefix := remotePrefix(remote)
	for _, r := range refs {
		if strings.HasPrefix(r.Name, prefix) {
			own = append(own, r)
		} else {
			others = append(others, r)
		}
	}
	return own, others
}

// Objects returns the object IDs of refs, each one time.
func Objects(refs []Ref) []string {
	seen := make(map[string]bool, len(refs))
	var out []string
	for _, r := range refs {
		if !seen[r.Object] {
			seen[r.Object] = true
			out = append(out, r.Object)
		}
	}
	return out
}

// revInput is the stdin of git rev-list: tips, and not with "^".
func revInput(tips, not []string) io.Reader {
	var b strings.Builder
	for _, id := range tips {
		b.WriteString(id + "\n")
	}
	for _, id := range not {
		b.WriteString("^" + id + "\n")
	}
	return strings.NewReader(b.String())
}

// HasCommits tells for each ID of ids if the object store has a commit with
// it.
func (s *ObjectStore) HasCommits(ctx context.Context, ids []string) (map[string]bool, error) {
	have := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return have, nil
	}
	for _, id := range ids {
		if !ValidObjectID(id) {
			return nil, errors.New("bad object ID")
		}
	}
	var out limitBuffer
	in := strings.NewReader(strings.Join(ids, "\n") + "\n")
	if err := s.run(ctx, in, &out, "cat-file", "--batch-check=%(objectname) %(objecttype)", "--buffer"); err != nil {
		return nil, err
	}
	for line := range strings.Lines(out.String()) {
		if id, ok := strings.CutSuffix(strings.TrimSuffix(line, "\n"), " commit"); ok {
			have[id] = true
		}
	}
	return have, nil
}

// CountCommits returns the number of commits that tips reach and not does
// not reach. The object store must have the commits of tips. It ignores an
// ID of not that is not in the store.
func (s *ObjectStore) CountCommits(ctx context.Context, tips, not []string) (int, error) {
	if len(tips) == 0 {
		return 0, nil
	}
	var out limitBuffer
	if err := s.run(ctx, revInput(tips, not), &out, "rev-list", "--count", "--ignore-missing", "--stdin"); err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil || n < 0 {
		return 0, errors.New("git rev-list gave no number")
	}
	return n, nil
}

// CheckConnected checks that the object store has all the objects that tips
// reach and not does not reach.
func (s *ObjectStore) CheckConnected(ctx context.Context, tips, not []string) error {
	if len(tips) == 0 {
		return nil
	}
	// --ignore-missing also ignores a missing object of tips.
	have, err := s.HasCommits(ctx, append(slices.Clone(tips), not...))
	if err != nil {
		return err
	}
	for _, id := range tips {
		if !have[id] {
			return fmt.Errorf("the commit %s is missing", id)
		}
	}
	not = slices.DeleteFunc(slices.Clone(not), func(id string) bool { return !have[id] })
	return s.run(ctx, revInput(tips, not), io.Discard, "rev-list", "--objects", "--quiet", "--stdin")
}

// ImportPack adds the objects of a pack to the object store. The pack is
// untrusted, and it can have deltas of objects that the store has (a thin
// pack). git checks each object, and refuses a pack of more than max bytes.
func (s *ObjectStore) ImportPack(ctx context.Context, pack io.Reader, max int64) error {
	r := bufio.NewReader(pack)
	head, err := r.Peek(12)
	if err != nil || string(head[:4]) != "PACK" {
		return errors.New("the data is not a Git pack")
	}
	limit := "--max-input-size=" + strconv.FormatInt(max, 10)
	if binary.BigEndian.Uint32(head[8:]) < unpackLimit {
		return s.run(ctx, r, io.Discard, "unpack-objects", "-q", "--strict", limit)
	}
	return s.run(ctx, r, io.Discard, "index-pack", "--stdin", "--fix-thin", "--strict", limit)
}

// SHA256 tells if the object IDs of the store are SHA-256.
func (s *ObjectStore) SHA256() bool { return s.sha256 }

// SetRemoteBranches makes the refs refs/remotes/<remote>/* of the
// repository the branches. The name of a branch is its short name, for
// example "main". The object store must have the commits (CheckConnected).
//
// A ref of a branch that is not in the list goes, but only when other refs
// have all its commits. The caller holds a lock, so that no other call
// changes the refs of the remote. SetRemoteBranches returns the branches
// that it could not write, for example because the name is not valid, or
// because a ref that stays has the name of a folder of it.
func (s *ObjectStore) SetRemoteBranches(ctx context.Context, remote string, branches []Ref) (failed []Ref, err error) {
	if err := checkRemoteName(remote); err != nil {
		return nil, err
	}
	refs, err := Refs(ctx, s.repo)
	if err != nil {
		return nil, err
	}
	own, others := SplitRefs(refs, remote)
	prefix := remotePrefix(remote)
	want := map[string]string{}
	var tips []string
	for _, b := range branches {
		if !ValidBranch(b.Name) || !ValidObjectID(b.Object) {
			failed = append(failed, b)
			continue
		}
		want[prefix+b.Name] = b.Object
		tips = append(tips, b.Object)
	}
	// The old refs go first: a ref "a" stops a ref "a/b".
	var del strings.Builder
	for _, r := range own {
		if want[r.Name] != "" {
			continue
		}
		n, err := s.CountCommits(ctx, []string{r.Object}, append(Objects(others), tips...))
		if err == nil && n == 0 {
			del.WriteString("delete " + r.Name + " " + r.Object + "\n")
		}
	}
	if err := updateRefs(ctx, s.repo, del.String()); err != nil {
		return nil, fmt.Errorf("delete the old branches of the Git remote %s: %w", remote, err)
	}
	have := map[string]string{}
	for _, r := range own {
		have[r.Name] = r.Object
	}
	var set []string
	for name, id := range want {
		if have[name] != id {
			set = append(set, "update "+name+" "+id+"\n")
		}
	}
	slices.Sort(set)
	if err := updateRefs(ctx, s.repo, strings.Join(set, "")); err != nil {
		// One ref stops the whole transaction. Write the others.
		for _, l := range set {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			_ = updateRefs(ctx, s.repo, l)
		}
	}
	// Read the refs again. On a file system that ignores the case, two
	// branches can have the same file.
	now, err := forEachRef(ctx, s.repo, prefix)
	if err != nil {
		return nil, err
	}
	clear(have)
	for _, r := range now {
		have[r.Name] = r.Object
	}
	for _, b := range branches {
		if id := want[prefix+b.Name]; id != "" && have[prefix+b.Name] != id {
			failed = append(failed, b)
		}
	}
	return failed, nil
}

// updateRefs runs git update-ref with the commands of its stdin. --no-deref
// changes a symbolic ref itself, and not the ref that it points to.
func updateRefs(ctx context.Context, repo, commands string) error {
	if commands == "" {
		return nil
	}
	args := append(slices.Clone(safeGitArgs), "update-ref", "--no-deref", "--stdin")
	_, err := runGitInput(ctx, gitTimeout, repo, gitEnv(), strings.NewReader(commands), args...)
	return err
}

// RemoteRef is a ref refs/remotes/<remote>/<Branch>.
type RemoteRef struct {
	Branch string
	Object string
	// Commits is the number of commits of the ref that no ref outside of
	// the remote has.
	Commits int
}

// uniqueRefs returns the refs of own with commits that no ref of others has.
// It leaves out the symbolic refs: the ref that they name has the commits.
func (s *ObjectStore) uniqueRefs(ctx context.Context, remote string, own, others []Ref) ([]RemoteRef, error) {
	not := Objects(others)
	var out []RemoteRef
	for _, r := range own {
		if r.Symbolic {
			continue
		}
		n, err := s.CountCommits(ctx, []string{r.Object}, not)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			out = append(out, RemoteRef{Branch: strings.TrimPrefix(r.Name, remotePrefix(remote)), Object: r.Object, Commits: n})
		}
	}
	return out, nil
}

// UnmergedCommits returns the number of commits that only the refs
// refs/remotes/<remote>/* of the repository that holds the folder repo have.
func UnmergedCommits(ctx context.Context, repo, remote string) (int, error) {
	if err := checkRemoteName(remote); err != nil {
		return 0, err
	}
	refs, err := Refs(ctx, repo)
	if err != nil {
		return 0, err
	}
	own, others := SplitRefs(refs, remote)
	if len(own) == 0 {
		return 0, nil
	}
	s, err := OpenObjects(ctx, repo)
	if err != nil {
		return 0, err
	}
	defer s.Close()
	return s.CountCommits(ctx, Objects(own), Objects(others))
}

// KeepRemoteRefs moves the refs refs/remotes/<remote>/* with commits that no
// other ref has to refs/remotes/<remote>_<N>/*, and deletes the others. A
// new remote with the same name then does not overwrite them. It returns the
// new remote name and the refs that it moved, or "" when it moved none.
func KeepRemoteRefs(ctx context.Context, repo, remote string) (string, []RemoteRef, error) {
	if err := checkRemoteName(remote); err != nil {
		return "", nil, err
	}
	refs, err := Refs(ctx, repo)
	if err != nil {
		return "", nil, err
	}
	own, others := SplitRefs(refs, remote)
	if len(own) == 0 {
		return "", nil, nil
	}
	s, err := OpenObjects(ctx, repo)
	if err != nil {
		return "", nil, err
	}
	defer s.Close()
	unique, err := s.uniqueRefs(ctx, remote, own, others)
	if err != nil {
		return "", nil, err
	}
	name := ""
	var cmds strings.Builder
	if len(unique) > 0 {
		for i := 1; name == "" && i <= maxKeptNames; i++ {
			try := remote + "_" + strconv.Itoa(i)
			if used, _ := SplitRefs(refs, try); len(used) == 0 {
				name = try
			}
		}
		if name == "" {
			return "", nil, fmt.Errorf("the repository has %d copies of the branches of the Git remote %s", maxKeptNames, remote)
		}
		for _, r := range unique {
			cmds.WriteString("create " + remotePrefix(name) + r.Branch + " " + r.Object + "\n")
		}
		if err := updateRefs(ctx, repo, cmds.String()); err != nil {
			return "", nil, fmt.Errorf("keep the branches of the Git remote %s: %w", remote, err)
		}
		cmds.Reset()
	}
	for _, r := range own {
		cmds.WriteString("delete " + r.Name + "\n")
	}
	if err := updateRefs(ctx, repo, cmds.String()); err != nil {
		return "", nil, fmt.Errorf("delete the old branches of the Git remote %s: %w", remote, err)
	}
	return name, unique, nil
}

// DropRemoteRefs deletes the refs refs/remotes/<remote>/* of repo that are at one
// of the commits. It changes nothing while the repository has a remote with
// the name: the refs are then the refs of a sandbox that exists. It returns
// the number of the refs that it deleted.
func DropRemoteRefs(ctx context.Context, repo, remote string, commits []string) (int, error) {
	if err := checkRemoteName(remote); err != nil {
		return 0, err
	}
	if urls, err := remoteURLs(ctx, repo, remote); err != nil || len(urls) > 0 {
		return 0, err
	}
	refs, err := Refs(ctx, repo)
	if err != nil {
		return 0, err
	}
	own, _ := SplitRefs(refs, remote)
	n := 0
	var cmds strings.Builder
	for _, r := range own {
		if slices.Contains(commits, r.Object) {
			cmds.WriteString("delete " + r.Name + "\n")
			n++
		}
	}
	if err := updateRefs(ctx, repo, cmds.String()); err != nil {
		return 0, fmt.Errorf("delete the branches of the Git remote %s: %w", remote, err)
	}
	return n, nil
}

// maxFingerprintDirs is the largest number of folders that RefsFingerprint
// reads.
const maxFingerprintDirs = 20000

// RefsFingerprint returns a short text that changes when a ref of the
// repository with the main Git directory common changes. It reads only the
// times and the sizes of files and folders, so it is fast. It returns ""
// when it cannot read them, or when the repository has too many folders of
// refs.
func RefsFingerprint(common string) string {
	h := sha256.New()
	stat := func(p string) bool {
		fi, err := os.Lstat(p)
		if err != nil {
			fmt.Fprintf(h, "%s -\n", p)
			return errors.Is(err, os.ErrNotExist)
		}
		fmt.Fprintf(h, "%s %d %d %v\n", p, fi.ModTime().UnixNano(), fi.Size(), fi.Mode())
		return true
	}
	for _, name := range []string{"HEAD", "packed-refs", "reftable/tables.list"} {
		if !stat(filepath.Join(common, name)) {
			return ""
		}
	}
	// Git writes a loose ref with a rename, so the time of its folder
	// changes.
	n := 0
	err := filepath.WalkDir(filepath.Join(common, "refs"), func(p string, d os.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case !d.IsDir():
			return nil
		}
		if n++; n > maxFingerprintDirs || !stat(p) {
			return errors.New("too many folders")
		}
		return nil
	})
	if err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}
