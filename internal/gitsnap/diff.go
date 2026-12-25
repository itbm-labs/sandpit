package gitsnap

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// maxExcludeArgs limits the size of the paths that Patch leaves out: they are
// arguments of the git command.
const maxExcludeArgs = 256 << 10

// ErrPatchLimit tells that a patch is larger than the limit of the caller.
var ErrPatchLimit = errors.New("the patch is too large")

// Change is one file that is not the same in two copies.
type Change struct {
	Path string
	// Status is 'A' for a new file, 'D' for a deleted file, 'M' for other
	// content or another mode, and 'T' for another type.
	Status byte
	// OldMode and NewMode are Git modes, for example 0o100644, or 0.
	OldMode, NewMode uint32
	// OldID and NewID are the object IDs, or "".
	OldID, NewID string
	// Added and Deleted are the numbers of lines. Binary tells that the
	// file is not text, so it has no lines.
	Added, Deleted int
	Binary         bool
}

// Load reads the description of the copy name. It has no state of the files,
// so Restore cannot use it as the current state.
func (s *Store) Load(ctx context.Context, name string) (*Snapshot, error) {
	id, err := s.resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := s.command(ctx, "cat-file", "commit", id)
	out, stderr := capBuffer{limit: maxMessage + 4<<10}, capBuffer{limit: 4 << 10}
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, gitError(ctx, "cat-file", err, stderr.String())
	}
	_, msg, _ := strings.Cut(out.String(), "\n\n")
	snap := &Snapshot{}
	if err := json.Unmarshal([]byte(msg), snap); err != nil {
		return nil, fmt.Errorf("the copy %s has a bad description: %w", name, err)
	}
	snap.Commit = id
	return snap, nil
}

// Changes compares the copies from and to, and returns at most limit
// changes, sorted by path. more tells that there are others. It leaves out
// a file that only one copy has because of SaveOptions.Include: the other
// copy cannot tell if the file was there.
func (s *Store) Changes(ctx context.Context, from, to string, limit int) (list []Change, more bool, err error) {
	c, err := s.compare(ctx, from, to)
	if err != nil {
		return nil, false, err
	}
	if len(c.added) == 0 && len(c.deleted) == 0 {
		return s.changes(ctx, c.from, c.to, limit, true)
	}
	if list, _, err = s.changes(ctx, c.from, c.to, 0, true); err != nil {
		return nil, false, err
	}
	list = slices.DeleteFunc(list, c.unknown)
	if limit > 0 && len(list) > limit {
		list, more = list[:limit], true
	}
	return list, more, nil
}

// comparison is a comparison of the commits from and to.
type comparison struct {
	from, to string
	// added and deleted are the paths of SaveOptions.Include that only the
	// copy to or only the copy from has.
	added, deleted pathSet
}

func (s *Store) compare(ctx context.Context, from, to string) (*comparison, error) {
	a, err := s.Load(ctx, from)
	if err != nil {
		return nil, err
	}
	b, err := s.Load(ctx, to)
	if err != nil {
		return nil, err
	}
	c := &comparison{from: a.Commit, to: b.Commit, added: newPathSet(b.Included), deleted: newPathSet(a.Included)}
	for p := range c.added {
		if c.deleted[p] {
			delete(c.added, p)
			delete(c.deleted, p)
		}
	}
	return c, nil
}

// unknown tells if the change is only a path that one copy did not look at.
func (c *comparison) unknown(ch Change) bool {
	return ch.Status == 'A' && c.added[ch.Path] || ch.Status == 'D' && c.deleted[ch.Path]
}

// changes compares two commits. stat also counts the lines. limit 0 means
// no limit.
func (s *Store) changes(ctx context.Context, from, to string, limit int, stat bool) ([]Change, bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	args := []string{"diff-tree", "-r", "-z", "--no-abbrev", "--no-renames", "--no-ext-diff", "--no-textconv", "--raw"}
	if stat {
		args = append(args, "--numstat")
	}
	cmd := s.command(ctx, append(args, from, to)...)
	stderr := capBuffer{limit: 4 << 10}
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	list, more, perr := parseChanges(out, limit)
	if perr != nil {
		cancel()
		_ = cmd.Wait()
		return nil, false, perr
	}
	if err := cmd.Wait(); err != nil {
		return nil, false, gitError(ctx, "diff-tree", err, stderr.String())
	}
	return list, more, nil
}

// parseChanges reads the output of "git diff-tree -z --raw --numstat": first
// the raw records, then the line counts in the same order.
func parseChanges(r io.Reader, limit int) (list []Change, more bool, err error) {
	bad := errors.New("git diff-tree gave a bad record")
	br := bufio.NewReaderSize(r, 64<<10)
	byPath := map[string]int{}
	for {
		rec, err := readField(br)
		if errors.Is(err, io.EOF) {
			return list, more, nil
		}
		if err != nil {
			return nil, false, err
		}
		raw, ok := strings.CutPrefix(rec, ":")
		if !ok {
			f := strings.SplitN(rec, "\t", 3)
			if len(f) != 3 {
				return nil, false, bad
			}
			i, ok := byPath[f[2]]
			if !ok {
				if more {
					continue
				}
				return nil, false, bad
			}
			if f[0] == "-" && f[1] == "-" {
				list[i].Binary = true
				continue
			}
			add, e1 := strconv.Atoi(f[0])
			del, e2 := strconv.Atoi(f[1])
			if e1 != nil || e2 != nil || add < 0 || del < 0 {
				return nil, false, bad
			}
			list[i].Added, list[i].Deleted = add, del
			continue
		}
		c, ok := parseRaw(raw)
		if !ok {
			return nil, false, bad
		}
		if c.Path, err = readField(br); err != nil || !validPath(c.Path) {
			return nil, false, bad
		}
		if limit > 0 && len(list) >= limit {
			more = true
			continue
		}
		byPath[c.Path] = len(list)
		list = append(list, c)
	}
}

// parseRaw reads "<old mode> <new mode> <old ID> <new ID> <status>".
func parseRaw(s string) (c Change, ok bool) {
	f := strings.Split(s, " ")
	if len(f) != 5 || !validObjectID(f[2]) || !validObjectID(f[3]) || len(f[4]) != 1 {
		return c, false
	}
	om, e1 := strconv.ParseUint(f[0], 8, 32)
	nm, e2 := strconv.ParseUint(f[1], 8, 32)
	if e1 != nil || e2 != nil {
		return c, false
	}
	c = Change{Status: f[4][0], OldMode: uint32(om), NewMode: uint32(nm), OldID: f[2], NewID: f[3]}
	switch c.Status {
	case 'A':
		c.OldID = ""
	case 'D':
		c.NewID = ""
	case 'M', 'T':
	default:
		return c, false
	}
	return c, true
}

// Patch writes the difference between the copies from and to in the format
// of "git diff" to w, at most limit bytes. The error is ErrPatchLimit when
// there is more. It has the files of Changes. The patch is data of the guest.
func (s *Store) Patch(ctx context.Context, from, to string, w io.Writer, limit int64) error {
	c, err := s.compare(ctx, from, to)
	if err != nil {
		return err
	}
	args := []string{"diff-tree", "-r", "-p", "--full-index", "--binary", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-color", c.from, c.to}
	if len(c.added) > 0 || len(c.deleted) > 0 {
		list, _, err := s.changes(ctx, c.from, c.to, 0, false)
		if err != nil {
			return err
		}
		size := 0
		args = append(args, "--", ".")
		for _, ch := range list {
			if c.unknown(ch) {
				size += len(ch.Path) + 32
				args = append(args, ":(top,exclude,literal)"+ch.Path)
			}
		}
		if size > maxExcludeArgs {
			return ErrPatchLimit
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := s.command(ctx, args...)
	stderr := capBuffer{limit: 4 << 10}
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	_, cerr := io.Copy(w, io.LimitReader(out, limit))
	if cerr == nil {
		var one [1]byte
		if n, _ := out.Read(one[:]); n > 0 {
			cerr = ErrPatchLimit
		}
	}
	if cerr != nil {
		cancel()
		_ = cmd.Wait()
		return cerr
	}
	if err := cmd.Wait(); err != nil {
		return gitError(ctx, "diff-tree", err, stderr.String())
	}
	return nil
}
