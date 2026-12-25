package review

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// This file reads two Git formats: the paths of an index, and the parents
// of the commits that the sandbox made. The commits come from the guest, so
// the reads have limits, and a bad object only makes the count unknown.

// GitDir is the name of the private Git folder of a work tree.
const GitDir = ".git"

// errIndex is the error for an index that indexPaths cannot read.
var errIndex = errors.New("the Git index is not valid")

// indexPaths gives the paths of a Git index (gitformat-index(5)), sorted. It
// reads the versions 2, 3 and 4. It does not read a split index, which has
// only a part of the paths.
func indexPaths(data []byte, sha256Repo bool) ([]string, error) {
	hash := sha1.Size
	if sha256Repo {
		hash = sha256.Size
	}
	if len(data) < 12+hash || string(data[:4]) != "DIRC" {
		return nil, errIndex
	}
	version := binary.BigEndian.Uint32(data[4:])
	count := binary.BigEndian.Uint32(data[8:])
	if version < 2 || version > 4 {
		return nil, errIndex
	}
	// The index ends with its hash.
	b := data[12 : len(data)-hash]
	// The fixed part of an entry: the stat data, the object ID and the
	// flags.
	fixed := 40 + hash + 2
	if uint64(count)*uint64(fixed) > uint64(len(b)) {
		return nil, errIndex
	}
	paths := make([]string, 0, count)
	prev := ""
	for range count {
		if len(b) < fixed {
			return nil, errIndex
		}
		mode := binary.BigEndian.Uint32(b[24:])
		flags := binary.BigEndian.Uint16(b[fixed-2:])
		head := fixed
		if version >= 3 && flags&0x4000 != 0 {
			head += 2
		}
		if len(b) < head {
			return nil, errIndex
		}
		keep := 0
		if version == 4 {
			n, size := indexVarint(b[head:])
			if size == 0 || n > uint64(len(prev)) {
				return nil, errIndex
			}
			head += size
			keep = len(prev) - int(n)
		}
		end := bytes.IndexByte(b[head:], 0)
		if end < 0 {
			return nil, errIndex
		}
		name := prev[:keep] + string(b[head:head+end])
		if name == "" {
			return nil, errIndex
		}
		size := head + end + 1
		if version < 4 {
			size = (head + end + 8) &^ 7
			if size > len(b) {
				return nil, errIndex
			}
		}
		b, prev = b[size:], name
		// A sparse index has an entry for a folder, which ends with "/".
		if mode != 0o40000 {
			paths = append(paths, name)
		}
	}
	// An extension with a lower-case name is necessary to read the index.
	// The two that Git has are "link" (a split index) and "sdir" (a sparse
	// index).
	for len(b) >= 8 {
		size := binary.BigEndian.Uint32(b[4:])
		if string(b[:4]) == "link" || uint64(size) > uint64(len(b)-8) {
			return nil, errIndex
		}
		b = b[8+size:]
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

// indexVarint reads the number at the start of b in the offset encoding of
// pack files. It gives the size 0 when the number has no end.
func indexVarint(b []byte) (n uint64, size int) {
	for i, c := range b {
		if i == 9 {
			return 0, 0
		}
		if i > 0 {
			n++
		}
		n = n<<7 | uint64(c&0x7f)
		if c&0x80 == 0 {
			return n, i + 1
		}
	}
	return 0, 0
}

// GitChanges tells what the sandbox has in the Git folders that apply never
// copies.
type GitChanges struct {
	// Changes is the number of changes in the .git folders of the sandbox.
	Changes int `json:"changes"`
	// Commits is the number of commits of the branches and of HEAD that the
	// host does not have. CountCommits sets it. CommitsUnknown tells that
	// the sandbox can have more commits.
	Commits        int  `json:"commits,omitempty"`
	CommitsUnknown bool `json:"commits_unknown,omitempty"`
	// Stash tells that the sandbox has a new git stash.
	Stash bool `json:"stash,omitempty"`
}

// Limits of CountCommits.
const (
	// maxCommitObject is the largest size of an object file that
	// CountCommits reads, and the part of the object that it reads.
	maxCommitObject int64 = 64 << 10
	// maxCommits is the largest number of commits that CountCommits reads.
	maxCommits = 10000
	// maxCommitRounds is the largest number of times that CountCommits gets
	// files from the sandbox.
	maxCommitRounds = 20
	// maxGitRefs is the largest number of branches of the sandbox that
	// CountCommits reads.
	maxGitRefs = 1000
	// maxGitRefFile is the largest size of a file with branches, and of the
	// log of HEAD.
	maxGitRefFile int64 = 4 << 20
)

// CountCommits counts the commits that the sandbox made in the Git folder
// at the top of the workspace, and sets the fields of d.Git. It reads the
// loose objects of the upper layer: from HEAD and from each branch that the
// sandbox changed, along the parents, to the commits that the host has. It
// does not read pack files, so a sandbox that packed its commits gives
// CommitsUnknown. With no change in a .git folder, it reads nothing.
//
// The commits come from the guest, so the number is only for the user. An
// error of f gives CommitsUnknown, and only the end of ctx gives an error.
func CountCommits(ctx context.Context, d *Diff, f Fetcher) error {
	if d == nil || d.Git.Changes == 0 {
		return nil
	}
	cc := &commitCounter{ctx: ctx, d: d, f: f, seen: map[string]bool{}}
	d.Git.Commits, d.Git.CommitsUnknown = 0, false
	err := cc.run()
	d.Git.Commits, d.Git.Stash = cc.commits, cc.stash
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || cc.unknown {
		d.Git.CommitsUnknown = true
	}
	return nil
}

// commitCounter is the state of one CountCommits call.
type commitCounter struct {
	ctx     context.Context
	d       *Diff
	f       Fetcher
	seen    map[string]bool
	commits int
	unknown bool
	stash   bool
}

// file gives the upper file at the path p in the Git folder, or nil.
func (cc *commitCounter) file(p string, max int64) *guestproto.ReviewEntry {
	e := cc.d.entries[GitDir+"/"+p]
	if e == nil || e.Type != guestproto.ReviewFile || e.RawName || e.Redirect || e.Size > max {
		return nil
	}
	return e
}

// read gets the files es, and calls fn with each content.
func (cc *commitCounter) read(es []*guestproto.ReviewEntry, max int64, fn func(p string, data []byte)) error {
	if len(es) == 0 {
		return nil
	}
	changes := make([]*Change, 0, len(es))
	for _, e := range es {
		changes = append(changes, &Change{Path: e.Path, entry: e})
	}
	return forEachContent(cc.ctx, changes, cc.f, max, func(c *Change) bool { return c.entry.Size > 0 }, func(c *Change, data []byte) error {
		fn(strings.TrimPrefix(c.Path, GitDir+"/"), data)
		return nil
	})
}

func (cc *commitCounter) run() error {
	packed := false
	var files []*guestproto.ReviewEntry
	add := func(e *guestproto.ReviewEntry) {
		if e != nil {
			files = append(files, e)
		}
	}
	add(cc.file("HEAD", 4096))
	add(cc.file("packed-refs", maxGitRefFile))
	add(cc.file("logs/HEAD", maxGitRefFile))
	add(cc.file("refs/stash", 4096))
	refs := 0
	for p, e := range cc.d.entries {
		switch {
		case strings.HasPrefix(p, GitDir+"/refs/heads/") && e.Type == guestproto.ReviewFile && e.Size <= 4096:
			if refs++; refs > maxGitRefs {
				cc.unknown = true
				continue
			}
			files = append(files, e)
		case strings.HasPrefix(p, GitDir+"/objects/pack/") && strings.HasSuffix(p, ".pack") && e.Type == guestproto.ReviewFile:
			packed = true
		}
	}
	slices.SortFunc(files, func(a, b *guestproto.ReviewEntry) int { return strings.Compare(a.Path, b.Path) })
	var tips, hints []string
	err := cc.read(files, maxGitRefFile, func(p string, data []byte) {
		switch p {
		case "logs/HEAD":
			hints = append(hints, logIDs(data)...)
		case "packed-refs":
			ids, stash := packedRefs(data)
			tips = append(tips, ids...)
			cc.newStash(stash)
		default:
			// "ref: refs/heads/main" in HEAD is not an ID.
			id := strings.TrimSpace(string(data))
			switch {
			case !isObjectID(id):
			case p == "refs/stash":
				cc.newStash(id)
			default:
				tips = append(tips, id)
			}
		}
	})
	if err != nil {
		return err
	}
	// Each round reads the parents of the last round. The log of HEAD gives
	// most of the commits in the first round.
	parents := map[string][]string{}
	want := tips
	for round := 0; len(want) > 0; round++ {
		if round == maxCommitRounds {
			cc.unknown = true
			break
		}
		if round == 0 {
			want = append(slices.Clone(want), hints...)
		}
		if err := cc.objects(want, parents); err != nil {
			return err
		}
		want = cc.walk(tips, parents, packed)
	}
	return nil
}

// newStash sets cc.stash when the sandbox made the stash commit id.
func (cc *commitCounter) newStash(id string) {
	if id != "" && cc.file("objects/"+id[:2]+"/"+id[2:], maxCommitObject) != nil {
		cc.stash = true
	}
}

// objects reads the commits ids that are loose objects of the upper layer,
// and sets their parents.
func (cc *commitCounter) objects(ids []string, parents map[string][]string) error {
	var es []*guestproto.ReviewEntry
	for _, id := range ids {
		if cc.seen[id] {
			continue
		}
		cc.seen[id] = true
		if len(cc.seen) > maxCommits {
			cc.unknown = true
			break
		}
		if e := cc.file("objects/"+id[:2]+"/"+id[2:], maxCommitObject); e != nil {
			es = append(es, e)
		}
	}
	return cc.read(es, maxCommitObject, func(p string, data []byte) {
		if ps, ok := commitParents(data); ok {
			parents[strings.ReplaceAll(strings.TrimPrefix(p, "objects/"), "/", "")] = ps
		}
	})
}

// walk counts the known commits from tips, and gives the IDs that no round
// read yet. An ID with no loose object is a commit of the host, or a commit
// in a pack file of the sandbox (packed).
func (cc *commitCounter) walk(tips []string, parents map[string][]string, packed bool) []string {
	var missing []string
	done := map[string]bool{}
	cc.commits = 0
	next := slices.Clone(tips)
	for len(next) > 0 {
		id := next[len(next)-1]
		next = next[:len(next)-1]
		if done[id] {
			continue
		}
		done[id] = true
		if ps, ok := parents[id]; ok {
			cc.commits++
			next = append(next, ps...)
			continue
		}
		if !cc.seen[id] {
			missing = append(missing, id)
		} else if packed {
			cc.unknown = true
		}
	}
	return missing
}

// isObjectID tells if s is a full object ID, SHA-1 or SHA-256.
func isObjectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// packedRefs gives the object IDs of the branches in a packed-refs file, and
// the ID of the stash or "".
func packedRefs(data []byte) (heads []string, stash string) {
	for line := range strings.Lines(string(data)) {
		id, ref, ok := strings.Cut(strings.TrimRight(line, "\n"), " ")
		switch {
		case !ok || !isObjectID(id):
		case ref == "refs/stash":
			stash = id
		case strings.HasPrefix(ref, "refs/heads/") && len(heads) < maxCommits:
			heads = append(heads, id)
		}
	}
	return heads, stash
}

// logIDs gives the new object ID of each line of a reflog.
func logIDs(data []byte) []string {
	var ids []string
	for line := range strings.Lines(string(data)) {
		f := strings.SplitN(line, " ", 3)
		if len(f) == 3 && isObjectID(f[1]) {
			ids = append(ids, f[1])
		}
	}
	if n := len(ids) - maxCommits/2; n > 0 {
		ids = ids[n:]
	}
	return ids
}

// commitParents gives the parents of the loose object data. It gives false
// when data is not a commit. It reads at most maxCommitObject bytes of the
// object.
func commitParents(data []byte) ([]string, bool) {
	zr, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, false
	}
	defer zr.Close()
	// Read the type first, so that a large blob costs little.
	head := make([]byte, len("commit "))
	if _, err := io.ReadFull(zr, head); err != nil || string(head) != "commit " {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(zr, maxCommitObject))
	if err != nil {
		return nil, false
	}
	_, text, ok := bytes.Cut(body, []byte{0})
	if !ok || !bytes.HasPrefix(text, []byte("tree ")) {
		return nil, false
	}
	var ps []string
	for line := range bytes.Lines(text) {
		line = bytes.TrimSuffix(line, []byte("\n"))
		if len(line) == 0 {
			break
		}
		if id, ok := bytes.CutPrefix(line, []byte("parent ")); ok {
			if !isObjectID(string(id)) {
				return nil, false
			}
			ps = append(ps, string(id))
		}
	}
	return ps, true
}
