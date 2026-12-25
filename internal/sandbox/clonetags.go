package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The commits of a clone that no branch has.
//
// A program in the sandbox can make a commit that only a tag or a detached HEAD
// has. The check gives such commits the name of a branch, so that the fetch
// gets them and a remove asks about them. It does not make a tag in the host
// repository: a tag has the same name in all remotes.
//
// A tag counts only when no branch, no remote of the clone and no ref of the
// host has its commit. So the tags of the repository do not count, and the tags
// that a git fetch in the sandbox got do not count when a branch of the remote
// has their commits.

const (
	// cloneTagsExecID starts the IDs of the guest execs that read the tags
	// (see cloneProbeExecID).
	cloneTagsExecID = guestproto.QuietExecPrefix + "tags-"
	// tagsBranch is the first part of the names of the branches that the fetch
	// makes for the tags, and detachedBranch is the name of the branch for a
	// detached HEAD. A branch of the clone can have the name: see freeName.
	tagsBranch     = "tags"
	detachedBranch = "detached-HEAD"
)

// cloneTagsScript prints the commits of the tag objects after $1, one line for
// each. An object that is no commit gives a line that is not a commit ID. After
// a NUL byte, it prints all commits that the tags have and that the arguments
// after --not do not have.
const cloneTagsScript = `IFS= read -r _ || exit 3
c=$1
shift
cd "$c" || exit 3
g() { git --git-dir="$c/.git" --work-tree="$c" "$@"; }
command -v git >/dev/null || exit 127
for t in "$@"; do
  [ "$t" = --not ] && break
  echo "$t^{commit}"
done | g cat-file --batch-check='%(objectname)' || exit 4
printf '\0'
g rev-list --ignore-missing "$@" --`

// addTags adds a branch for each new tag with commits that nothing else has,
// and the number of these commits. tips are commits that the host has. They do
// not have the commits of the remote of the sandbox: a tag that an earlier fetch
// got stays in the list of the branches.
func (r *cloneRun) addTags(ctx context.Context, store *workspace.ObjectStore, res *cloneCheckResult, tips []string) *Error {
	if len(res.tags) == 0 {
		return nil
	}
	ids := make([]string, 0, len(res.tags))
	for _, t := range res.tags {
		ids = append(ids, t.Object)
	}
	args := slices.Concat([]string{r.clone.Path}, ids, []string{"--not", "--branches", "--remotes"})
	if res.head != "" {
		args = append(args, res.head)
	}
	p := &tagsParser{want: len(ids), only: map[string]bool{}}
	code, msg, xerr := r.m.guestScript(ctx, r.rt, r.name, cloneTagsExecID+randHex(4), cloneTagsScript, append(args, tips...), p)
	switch {
	case xerr != nil:
		return xerr
	case code != 0:
		return r.gitFailed("read the tags of the clone", code, msg)
	}
	if err := p.finish(); err != nil {
		return newError(CodeInternal, "", "git in sandbox %s gave an answer that is not valid: %s", r.name, err)
	}
	prefix := freeName(tagsBranch, res.branches) + "/"
	for i, t := range res.tags {
		if id := p.commits[i]; p.only[id] {
			res.branches = append(res.branches, workspace.Ref{Name: prefix + t.Name, Object: id})
			res.tagRefs = append(res.tagRefs, "refs/tags/"+t.Name)
			res.tagCommits = append(res.tagCommits, id)
		}
	}
	// The number is for a host that does not have the commits.
	have, err := store.HasCommits(ctx, res.tagCommits)
	if err != nil {
		return newError(CodeInternal, "", "cannot read the commits in %s: %s", r.clone.Source, cleanText(err.Error(), maxErrText))
	}
	if slices.ContainsFunc(res.tagCommits, func(id string) bool { return !have[id] }) {
		res.commits += p.count
	}
	if res.moreTags {
		res.partial = true
		res.setNote(fmt.Sprintf("The clone has more than %d tags that the host does not have. Sandpit looked at the first %d of them.", maxCloneTags, maxCloneTags))
	}
	return nil
}

// nameHead adds a branch for the commits of a detached HEAD that no branch has.
func (r *cloneCheckResult) nameHead() {
	if r.head == "" || r.branch != "" || r.detached != "" || slices.ContainsFunc(r.branches, func(b workspace.Ref) bool { return b.Object == r.head }) {
		return
	}
	r.detached = freeName(detachedBranch, r.branches)
	r.branches = append(r.branches, workspace.Ref{Name: r.detached, Object: r.head})
}

// dropHead removes the branch of nameHead when another branch, or a ref of
// the host, has all its commits. The host has the commits.
func (r *cloneCheckResult) dropHead(ctx context.Context, store *workspace.ObjectStore, others []workspace.Ref) error {
	i := slices.IndexFunc(r.branches, func(b workspace.Ref) bool { return b.Name == r.detached })
	if r.detached == "" || i < 0 {
		return nil
	}
	rest := slices.Delete(slices.Clone(r.branches), i, i+1)
	n, err := store.CountCommits(ctx, []string{r.branches[i].Object}, workspace.Objects(append(slices.Clone(rest), others...)))
	if err == nil && n == 0 {
		r.branches = rest
	}
	return err
}

// freeName returns name, or name with a number when a branch has the name or is
// in a folder with the name. It ignores the case, because the file system of the
// host can ignore it.
func freeName(name string, branches []workspace.Ref) string {
	free := name
	for i := 2; slices.ContainsFunc(branches, func(b workspace.Ref) bool {
		first, _, _ := strings.Cut(b.Name, "/")
		return strings.EqualFold(first, free)
	}); i++ {
		free = name + "-" + strconv.Itoa(i)
	}
	return free
}

// tagsParser reads the output of cloneTagsScript for want tags. The output is
// untrusted, and the number of commits has no limit.
type tagsParser struct {
	want int
	// commits are the commits of the tags, or "" for an object that is no
	// commit. only tells for each of them if nothing else has it, and count is
	// the number of all commits that nothing else has.
	commits []string
	only    map[string]bool
	count   int

	line []byte
	list bool
	err  error
}

func (p *tagsParser) Write(b []byte) (int, error) {
	n := len(b)
	for len(b) > 0 && p.err == nil {
		i := bytes.IndexAny(b, "\n\x00")
		part := b
		if i >= 0 {
			part = b[:i]
		}
		if len(p.line)+len(part) > maxCloneEntry {
			p.err = errors.New("a line is too long")
			break
		}
		p.line = append(p.line, part...)
		if i < 0 {
			break
		}
		p.end(b[i])
		b = b[i+1:]
	}
	return n, nil
}

func (p *tagsParser) end(sep byte) {
	s := string(p.line)
	p.line = p.line[:0]
	switch {
	case p.list && (sep != '\n' || !workspace.ValidObjectID(s)):
		p.err = errors.New("bad commit ID")
	case p.list:
		if p.count < maxCloneCount {
			p.count++
		}
		if _, ok := p.only[s]; ok {
			p.only[s] = true
		}
	case sep == 0:
		p.list = true
		if s != "" || len(p.commits) != p.want {
			p.err = errors.New("bad number of tags")
		}
	case len(p.commits) >= p.want:
		p.err = errors.New("too many tags")
	case workspace.ValidObjectID(s):
		p.commits = append(p.commits, s)
		p.only[s] = false
	default:
		p.commits = append(p.commits, "")
	}
}

func (p *tagsParser) finish() error {
	if p.err == nil && (!p.list || len(p.line) > 0) {
		return errors.New("the answer is not complete")
	}
	return p.err
}
