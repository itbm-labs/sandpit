package gitsnap

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The cache of the last copy.
//
// A Save does not read a file again when its state is the state that the
// last Save saw. The file "stat" of the store has the commit of that Save
// and one record for each file: the mode, the size, the times, the inode
// and the path. The object IDs come from the tree of the commit, so a record
// of a commit that the store does not have has no use.

const cacheFile = "stat"

// cached is a file of the last copy.
type cached struct {
	key fileKey
	id  string
}

// writeCache writes the cache for the copy snap. start is the time at which
// the Save began. An error only makes the next Save slower.
func (s *Store) writeCache(snap *Snapshot, start time.Time) {
	limit := start.Add(-keySlack).UnixNano()
	f, err := os.CreateTemp(s.dir, "index-stat-")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	w := bufio.NewWriterSize(f, 256<<10)
	_, _ = io.WriteString(w, snap.Commit+"\x00")
	for p, k := range snap.keys {
		if !k.mode.IsRegular() || k.ctime == 0 || k.ctime > limit || k.mtime > limit {
			continue
		}
		fmt.Fprintf(w, "%o %d %d %d %d %s\x00", uint32(k.mode), k.size, k.mtime, k.ctime, k.ino, p)
	}
	err = w.Flush()
	if cerr := f.Close(); err != nil || cerr != nil {
		return
	}
	_ = os.Rename(f.Name(), filepath.Join(s.dir, cacheFile))
}

// readCache returns the files of the last copy, or nil.
func (s *Store) readCache(ctx context.Context) map[string]cached {
	f, err := os.Open(filepath.Join(s.dir, cacheFile))
	if err != nil {
		return nil
	}
	defer f.Close()
	commit, keys, err := parseCache(f)
	if err != nil || len(keys) == 0 {
		return nil
	}
	// Only a copy that still has its ref keeps its objects.
	out, err := s.run(ctx, nil, "for-each-ref", "--format=%(refname)", "--points-at="+commit, refPrefix)
	if err != nil || strings.TrimSpace(out) == "" {
		return nil
	}
	ids, err := s.tree(ctx, commit)
	if err != nil {
		return nil
	}
	old := make(map[string]cached, len(keys))
	for p, k := range keys {
		if id := ids[p]; id != "" {
			old[p] = cached{key: k, id: id}
		}
	}
	return old
}

// parseCache reads a cache file.
func parseCache(r io.Reader) (commit string, keys map[string]fileKey, err error) {
	br := bufio.NewReaderSize(r, 64<<10)
	if commit, err = readField(br); err != nil {
		return "", nil, err
	}
	if !validObjectID(commit) {
		return "", nil, errors.New("the cache has a bad commit")
	}
	keys = map[string]fileKey{}
	for {
		rec, err := readField(br)
		if errors.Is(err, io.EOF) {
			return commit, keys, nil
		}
		if err != nil {
			return "", nil, err
		}
		f := strings.SplitN(rec, " ", 6)
		if len(f) != 6 || !validPath(f[5]) {
			return "", nil, errors.New("the cache has a bad record")
		}
		mode, e1 := strconv.ParseUint(f[0], 8, 32)
		size, e2 := strconv.ParseInt(f[1], 10, 64)
		mtime, e3 := strconv.ParseInt(f[2], 10, 64)
		ctime, e4 := strconv.ParseInt(f[3], 10, 64)
		ino, e5 := strconv.ParseUint(f[4], 10, 64)
		if err := errors.Join(e1, e2, e3, e4, e5); err != nil || size < 0 {
			return "", nil, errors.New("the cache has a bad record")
		}
		keys[f[5]] = fileKey{mode: fs.FileMode(mode), size: size, mtime: mtime, ctime: ctime, ino: ino}
	}
}

// tree returns the object ID of each regular file of a commit, by path.
func (s *Store) tree(ctx context.Context, commit string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := s.command(ctx, "ls-tree", "-r", "-z", "--full-tree", commit)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ids := map[string]string{}
	br := bufio.NewReaderSize(out, 64<<10)
	var rerr error
	for {
		var rec string
		if rec, rerr = readField(br); rerr != nil {
			break
		}
		// "<mode> blob <id>\t<path>"
		meta, p, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		if ok && len(f) == 3 && strings.HasPrefix(f[0], "100") && validObjectID(f[2]) {
			ids[p] = f[2]
		}
	}
	if !errors.Is(rerr, io.EOF) {
		cancel()
		_ = cmd.Wait()
		return nil, rerr
	}
	return ids, cmd.Wait()
}
