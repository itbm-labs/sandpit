package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The parts of a work that Git keeps outside the commits: the files of
// submodules and of other repositories in a work tree, and the content of the
// files of Git LFS. A branch does not have them, so the user must know.

const (
	// maxRepoChecks is the largest number of submodules whose files
	// ChangedRepos compares, and maxRepoDepth the largest depth of
	// submodules in submodules.
	maxRepoChecks = 500
	maxRepoDepth  = 5
	// minLFSPointer and maxLFSPointer are the limits for the size of a
	// pointer file of Git LFS. The specification sets the maximum.
	minLFSPointer = 100
	maxLFSPointer = 1024
	// lfsVersion is the first line of a pointer file.
	lfsVersion = "version https://git-lfs.github.com/spec/v1\n"
)

// ChangedRepos returns the submodules of the base whose folder in the work
// tree top has another commit or changed files. sub selects a folder of the
// work tree, or is empty for all. A submodule that Git cannot read counts as
// a change. A submodule with an empty folder is not in use, so it has no
// change.
//
// An agent can change the Git directory of a submodule. So ChangedRepos
// compares the files as WorkFiles does, and no command from the configuration
// of the submodule runs.
func (t *Tree) ChangedRepos(ctx context.Context, top, sub string) ([]string, error) {
	left := maxRepoChecks
	return t.changedRepos(ctx, top, sub, &left, 0)
}

func (t *Tree) changedRepos(ctx context.Context, top, sub string, left *int, depth int) ([]string, error) {
	if len(t.links) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(top)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var list []string
	for _, p := range slices.Sorted(maps.Keys(t.links)) {
		if sub != "" && p != sub && !strings.HasPrefix(p, sub+"/") {
			continue
		}
		used, err := inUse(root, p)
		if err == nil && !used {
			continue
		}
		changed := true
		if *left--; err == nil && *left >= 0 && depth < maxRepoDepth {
			changed, err = repoChanged(ctx, filepath.Join(top, filepath.FromSlash(p)), t.links[p], left, depth)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil || changed {
			list = append(list, p)
		}
	}
	return list, nil
}

// inUse tells if the folder of the submodule p has files. A folder that is
// gone is an error.
func inUse(root *os.Root, p string) (bool, error) {
	fi, err := root.Lstat(filepath.FromSlash(p))
	if err != nil {
		return false, err
	}
	if !fi.IsDir() {
		return false, errors.New("the submodule is not a folder")
	}
	d, err := root.Open(filepath.FromSlash(p))
	if err != nil {
		return false, err
	}
	defer d.Close()
	_, err = d.ReadDir(1)
	if errors.Is(err, io.EOF) {
		return false, nil
	}
	return true, err
}

// repoChanged tells if the repository in the folder dir has another commit
// than commit, or files that are not in its commit.
func repoChanged(ctx context.Context, dir, commit string, left *int, depth int) (bool, error) {
	// For a folder with no repository of its own, Git gives the commit of
	// the parent repository.
	head, _, err := HeadOf(ctx, dir)
	if err != nil || head != commit {
		return true, err
	}
	info, err := Inspect(dir)
	if err != nil {
		return true, err
	}
	store, err := OpenObjects(ctx, dir)
	if err != nil {
		return true, err
	}
	defer store.Close()
	tree, err := store.NewTree(ctx, head)
	if err != nil {
		return true, err
	}
	defer tree.Close()
	files, repos, err := tree.WorkFiles(ctx, dir, info.GitDir, "")
	if err != nil || len(files)+len(repos) > 0 {
		return true, err
	}
	repos, err = tree.changedRepos(ctx, dir, "", left, depth+1)
	return len(repos) > 0, err
}

// Outside has the paths of the changes between two commits whose content is
// not in the commits. The paths are sorted, and they are untrusted.
type Outside struct {
	// Repos are the submodules and the other repositories. A commit has only
	// the ID of their commit.
	Repos []string
	// LFS are the files of Git LFS whose content the repository has, and
	// LFSMissing the ones whose content it does not have. A commit has only
	// a pointer to the content.
	LFS, LFSMissing []string
}

// Outside finds the changes from the commit from to the commit to whose
// content is not in the commits.
func (s *ObjectStore) Outside(ctx context.Context, from, to string) (Outside, error) {
	var o Outside
	if !ValidObjectID(from) || !ValidObjectID(to) {
		return o, errors.New("bad object ID")
	}
	files := map[string][]string{}
	old := map[string]bool{}
	meta := ""
	list := &records{max: maxRefsOutput, fn: func(rec string) error {
		if meta == "" {
			meta = rec
			return nil
		}
		f := strings.Fields(strings.TrimPrefix(meta, ":"))
		meta = ""
		if len(f) != 5 {
			return errors.New("git diff-tree gave a bad record")
		}
		old[f[2]] = true
		switch {
		case f[1] == "160000":
			o.Repos = append(o.Repos, rec)
		case strings.HasPrefix(f[1], "100"):
			files[f[3]] = append(files[f[3]], rec)
		}
		return nil
	}}
	if err := s.run(ctx, nil, list, "diff-tree", "-r", "-z", "--raw", "--no-abbrev", "--no-renames", from, to); err != nil {
		return o, err
	}
	if err := list.end(); err != nil {
		return o, err
	}
	// A file that only has another name or mode is not new.
	maps.DeleteFunc(files, func(id string, _ []string) bool { return old[id] })
	ids, err := s.smallFiles(ctx, slices.Sorted(maps.Keys(files)))
	if err != nil {
		return o, err
	}
	err = s.readFiles(ctx, ids, func(id string, content []byte) {
		oid, ok := parseLFSPointer(content)
		if !ok {
			return
		}
		// The place of the content in the Git directory (git lfs env).
		if _, err := os.Stat(filepath.Join(s.common, "lfs", "objects", oid[:2], oid[2:4], oid)); err == nil {
			o.LFS = append(o.LFS, files[id]...)
		} else {
			o.LFSMissing = append(o.LFSMissing, files[id]...)
		}
	})
	slices.Sort(o.LFS)
	slices.Sort(o.LFSMissing)
	return o, err
}

// smallFiles returns the IDs of ids whose file has the size of a pointer of
// Git LFS.
func (s *ObjectStore) smallFiles(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out limitBuffer
	if err := s.run(ctx, strings.NewReader(strings.Join(ids, "\n")+"\n"), &out, "cat-file", "--batch-check=%(objectname) %(objectsize)", "--buffer"); err != nil {
		return nil, err
	}
	var small []string
	for line := range strings.Lines(out.String()) {
		id, size, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if n, err := strconv.Atoi(size); err == nil && n >= minLFSPointer && n <= maxLFSPointer {
			small = append(small, id)
		}
	}
	return small, nil
}

// readFiles calls fn with the content of each file of ids. The files must be
// small.
func (s *ObjectStore) readFiles(ctx context.Context, ids []string, fn func(id string, content []byte)) error {
	if len(ids) == 0 {
		return nil
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		pw.CloseWithError(s.run(ctx, strings.NewReader(strings.Join(ids, "\n")+"\n"), pw, "cat-file", "--batch=%(objectname) %(objectsize)", "--buffer"))
	}()
	br := bufio.NewReader(pr)
	for range ids {
		head, err := br.ReadString('\n')
		if err != nil {
			return err
		}
		id, size, _ := strings.Cut(strings.TrimSuffix(head, "\n"), " ")
		n, err := strconv.Atoi(size)
		if err != nil || n < 0 || n > maxLFSPointer {
			return errors.New("git cat-file gave a bad record")
		}
		b := make([]byte, n+1)
		if _, err := io.ReadFull(br, b); err != nil {
			return err
		}
		fn(id, b[:n])
	}
	return nil
}

// parseLFSPointer returns the ID of the content that a pointer file of Git LFS
// names. The file is untrusted.
func parseLFSPointer(b []byte) (oid string, ok bool) {
	rest, ok := bytes.CutPrefix(b, []byte(lfsVersion))
	if !ok || len(b) > maxLFSPointer {
		return "", false
	}
	for line := range bytes.Lines(rest) {
		v, ok := bytes.CutPrefix(bytes.TrimRight(line, "\r\n"), []byte("oid sha256:"))
		if !ok {
			continue
		}
		if sum, err := hex.DecodeString(string(v)); err != nil || len(sum) != 32 {
			return "", false
		}
		return strings.ToLower(string(v)), true
	}
	return "", false
}
