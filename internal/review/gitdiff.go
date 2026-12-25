package review

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The changes of a sandbox in clone mode. Git makes the list and the patch,
// in the guest or on the host. The package only reads the list, because the
// commits are the way to the host: nothing applies these changes.

// CloneRange tells what the changes of a sandbox in clone mode compare.
type CloneRange struct {
	// Base is the newest commit of the clone that the host repository also
	// has outside the remote of the sandbox, or empty.
	Base string
	// Head is the commit of HEAD, or empty for a clone with no commits, and
	// Branch the branch, or empty for a detached HEAD.
	Head   string
	Branch string
	// Commits is the number of commits from Base to Head.
	Commits int
	// Uncommitted tells that the changes have the files that are not
	// committed.
	Uncommitted bool
}

// maxGitRecord is the longest record of the output of git diff -z that
// ParseGitDiff reads: a path of guestproto.MaxReviewPath bytes and the numbers.
const maxGitRecord = guestproto.MaxReviewPath + 512

var errGitDiff = errors.New("git gave a list of changes that is not valid")

// ParseGitDiff reads the output of "git diff --raw --numstat --no-renames -z"
// and returns the changes, sorted by path. The output can come from the guest,
// so it is untrusted. A path that guestproto.CleanReviewPath refuses is not in
// the list: a warning counts these paths. When Git lists more than
// guestproto.MaxReviewEntries changes, the list is truncated.
//
// The sides have no size, and the changes no digests: Git gives only object
// IDs, and none for a file that is not committed.
func ParseGitDiff(r io.Reader) (*Diff, error) {
	d := &Diff{}
	index := map[string]int{}
	bad := 0
	br := bufio.NewReaderSize(r, maxGitRecord)
	next := func() (string, error) {
		b, err := br.ReadSlice(0)
		if errors.Is(err, io.EOF) && len(b) == 0 {
			return "", io.EOF
		}
		if err != nil {
			// A record that is too long or that has no end.
			return "", errGitDiff
		}
		return string(b[:len(b)-1]), nil
	}
	for {
		rec, err := next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if raw, ok := strings.CutPrefix(rec, ":"); ok {
			p, err := next()
			if err != nil {
				return nil, errGitDiff
			}
			c, err := gitChange(raw)
			if err != nil {
				return nil, err
			}
			if _, err := guestproto.CleanReviewPath(p); err != nil {
				bad++
				continue
			}
			c.Path = p
			if i, ok := index[p]; ok {
				// A file with a merge conflict has two records. The one with
				// both sides is complete.
				if d.Changes[i].Old == nil || c.Kind == KindDeleted {
					d.Changes[i] = c
				}
				continue
			}
			if len(d.Changes) >= guestproto.MaxReviewEntries {
				d.Truncated = true
				continue
			}
			index[p] = len(d.Changes)
			d.Changes = append(d.Changes, c)
			continue
		}
		added, rest, ok := strings.Cut(rec, "\t")
		deleted, p, ok2 := strings.Cut(rest, "\t")
		if !ok || !ok2 {
			return nil, errGitDiff
		}
		i, known := index[p]
		if added == "-" && deleted == "-" {
			if known {
				d.Changes[i].Binary = true
			}
			continue
		}
		a, err1 := gitCount(added)
		x, err2 := gitCount(deleted)
		if err1 != nil || err2 != nil {
			return nil, errGitDiff
		}
		if known {
			d.Changes[i].LinesAdded, d.Changes[i].LinesDeleted = a, x
		}
	}
	slices.SortFunc(d.Changes, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	if bad > 0 {
		d.Warnings = append(d.Warnings, fmt.Sprintf("The list does not have %d paths, because their names are not valid UTF-8, have a backslash or are too long.", bad))
	}
	return d, nil
}

// gitChange reads "<old mode> <new mode> <old ID> <new ID> <status>".
func gitChange(raw string) (Change, error) {
	f := strings.Fields(raw)
	if len(f) != 5 || f[4] == "" {
		return Change{}, errGitDiff
	}
	before, err := gitSide(f[0])
	if err != nil {
		return Change{}, err
	}
	after, err := gitSide(f[1])
	if err != nil {
		return Change{}, err
	}
	c := Change{Old: before, New: after}
	switch f[4][0] {
	case 'A':
		c.Kind = KindAdded
	case 'D':
		c.Kind = KindDeleted
	case 'T':
		c.Kind = KindTypeChanged
	case 'M', 'U':
		c.Kind = KindModified
	default:
		return Change{}, errGitDiff
	}
	if c.Kind == KindModified && before != nil && after != nil && before.Type == TypeFile && before.Mode != after.Mode {
		c.Notes = append(c.Notes, NoteMode)
		if after.Mode&0o111 != 0 {
			c.Notes = append(c.Notes, NoteExecutable)
		}
	}
	return c, nil
}

// gitSide converts a mode of Git. The mode 0 means no entry.
func gitSide(mode string) (*Side, error) {
	n, err := strconv.ParseUint(mode, 8, 32)
	if err != nil {
		return nil, errGitDiff
	}
	switch n & 0o170000 {
	case 0:
		return nil, nil
	case 0o100000:
		return &Side{Type: TypeFile, Mode: fs.FileMode(n & 0o777)}, nil
	case 0o120000:
		return &Side{Type: TypeSymlink}, nil
	case 0o160000:
		// The commit of a submodule.
		return &Side{Type: TypeOther}, nil
	}
	return nil, errGitDiff
}

func gitCount(s string) (int, error) {
	n, err := strconv.ParseUint(s, 10, 31)
	return int(n), err
}
