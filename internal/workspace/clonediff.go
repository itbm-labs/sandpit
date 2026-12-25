package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// CloneDiffOptions select the output of git diff for a clone.
type CloneDiffOptions struct {
	// List gives the list of the changes in the form that
	// review.ParseGitDiff reads, and no patch.
	List bool
	// Context is the number of context lines of the patch, and Binary puts
	// the content of the binary files in it.
	Context int
	Binary  bool
}

// CloneDiffArgs returns the options of git, with the command diff, for a diff
// of a clone. The commits and the paths follow it. The options replace the
// configuration of the user or of the agent: they give paths with the prefixes
// a/ and b/, no colour and no renames, and they run no external diff and no
// text conversion. No option needs quotes in a shell.
func CloneDiffArgs(o CloneDiffOptions) []string {
	args := []string{
		"-c", "core.quotePath=true", "--literal-pathspecs", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames",
		"--src-prefix=a/", "--dst-prefix=b/", "--submodule=short",
	}
	if o.List {
		return append(args, "--raw", "--numstat", "--no-abbrev", "-z")
	}
	args = append(args, "--patch", "--full-index", fmt.Sprintf("--unified=%d", o.Context))
	if o.Binary {
		args = append(args, "--binary")
	}
	return args
}

// EmptyTree returns the ID of the tree with no entries.
func (s *ObjectStore) EmptyTree() string {
	if s.sha256 {
		return "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
	}
	return "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
}

// MergeBase returns the newest commit that head and a commit of others have in
// common, or "" when there is none. The object store must have all of them.
func (s *ObjectStore) MergeBase(ctx context.Context, head string, others []string) (string, error) {
	if len(others) == 0 {
		return "", nil
	}
	for _, id := range append([]string{head}, others...) {
		if !ValidObjectID(id) {
			return "", errors.New("bad object ID")
		}
	}
	var out limitBuffer
	err := s.run(ctx, nil, &out, append([]string{"merge-base", head}, others...)...)
	var ge *gitError
	if errors.As(err, &ge) && ge.code == 1 {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(out.String())
	if !ValidObjectID(id) {
		return "", errors.New("git merge-base gave no commit")
	}
	return id, nil
}

// Diff writes the difference between the trees from and to for the paths to
// w. No paths means all.
func (s *ObjectStore) Diff(ctx context.Context, w io.Writer, o CloneDiffOptions, from, to string, paths []string) error {
	if !ValidObjectID(from) || !ValidObjectID(to) {
		return errors.New("bad object ID")
	}
	args := append(CloneDiffArgs(o), from, to, "--")
	return s.run(ctx, nil, w, append(args, paths...)...)
}
