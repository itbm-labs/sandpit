//go:build linux

package overlay

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// fuzzNames are the names that FuzzOverlayWalk uses. Some are not valid
// UTF-8 or have a backslash.
var fuzzNames = []string{"a", "b", "c.d", "é", "\xff", `x\y`, "sentinel", ".hidden", "a b", "z"}

// fuzzLinks are the link targets that FuzzOverlayWalk uses. outside is
// replaced with the folder outside the upper layer.
var fuzzLinks = []string{"outside", "../outside", ".", "..", "a", "/", "t\xfe", "a/b/c"}

// buildFuzzTree makes a tree in upper from the script. It returns the paths
// of the folders that it made opaque with the prefix of userXattr.
func buildFuzzTree(t *testing.T, upper, outside string, script []byte, userXattr bool) map[string]bool {
	own, other := xattrPrefix(userXattr), xattrPrefix(!userXattr)
	opaque := map[string]bool{}
	stack := []string{""}
	next := func(i *int) byte {
		if *i >= len(script) {
			return 0
		}
		b := script[*i]
		*i++
		return b
	}
	for i := 0; i < len(script) && i < 400; {
		op := next(&i)
		cur := stack[len(stack)-1]
		name := fuzzNames[int(next(&i))%len(fuzzNames)]
		rel := joinPath(cur, name)
		p := filepath.Join(upper, rel)
		switch op % 12 {
		case 0: // a folder, and go into it
			if len(stack) < 6 && os.Mkdir(p, 0o755) == nil {
				stack = append(stack, rel)
			}
		case 1: // leave the folder
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case 2: // a file
			size := int(next(&i)) * 37
			_ = writeFuzzFile(p, bytes.Repeat([]byte{next(&i)}, size))
		case 3: // a symbolic link
			target := fuzzLinks[int(next(&i))%len(fuzzLinks)]
			if target == "outside" {
				target = outside
			}
			_ = os.Symlink(target, p)
		case 4:
			_ = unix.Mknod(p, unix.S_IFCHR, 0)
		case 5:
			_ = unix.Mkfifo(p, 0o644)
		case 6: // an opaque attribute on the current folder
			if cur != "" {
				val := []string{"y", "x", "yes", ""}[int(next(&i))%4]
				prefix := own
				if next(&i)%2 == 1 && os.Geteuid() == 0 {
					prefix = other
				}
				if unix.Setxattr(filepath.Join(upper, cur), prefix+"opaque", []byte(val), 0) == nil && prefix == own {
					opaque[cur] = val == "y"
				}
			}
		case 7: // a whiteout of the second form
			if writeFuzzFile(p, nil) == nil {
				_ = unix.Lsetxattr(p, own+"whiteout", nil, 0)
			}
		case 8:
			if cur != "" {
				_ = unix.Setxattr(filepath.Join(upper, cur), own+"redirect", []byte("/r"), 0)
			}
		case 9:
			if writeFuzzFile(p, []byte("m")) == nil {
				_ = unix.Lsetxattr(p, own+"metacopy", nil, 0)
			}
		case 10: // a mode; the owner keeps read access
			mode := uint32(next(&i))<<4 | uint32(next(&i))
			mode &= 0o7777
			var st unix.Stat_t
			if unix.Lstat(p, &st) == nil {
				switch st.Mode & unix.S_IFMT {
				case unix.S_IFDIR:
					_ = unix.Chmod(p, mode|0o700)
				case unix.S_IFREG:
					_ = unix.Chmod(p, mode|0o400)
				}
			}
		case 11: // a hard link to a file of the folder
			_ = os.Link(filepath.Join(upper, joinPath(cur, "a")), p)
		}
	}
	return opaque
}

// writeFuzzFile writes a regular file. It never follows a symbolic link
// and never waits for the reader of a FIFO.
func writeFuzzFile(p string, data []byte) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o644)
	if err != nil {
		return err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return os.ErrInvalid
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// snapshot gives the names and the data of the files in dir.
func snapshot(t *testing.T, dir string) string {
	var b strings.Builder
	err := filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		b.WriteString(p + " " + fi.Mode().String() + "\n")
		if fi.Mode().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			b.Write(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// FuzzOverlayWalk builds synthetic upper layers and checks Walk,
// ReviewList, ReviewTar and Prune on them.
func FuzzOverlayWalk(f *testing.F) {
	f.Add([]byte{0, 0, 2, 1, 5, 'x', 1, 0, 2, 3, 2, 0, 3, 1, 4, 2}, uint8(0), false)
	f.Add([]byte{0, 4, 6, 0, 0, 0, 0, 1, 2, 2, 1, 1, 3, 0, 0, 3, 3, 1}, uint8(3), true)
	f.Add([]byte{0, 0, 0, 1, 0, 2, 7, 0, 9, 1, 8, 0, 1, 1, 10, 0, 0x4f, 0xff}, uint8(2), false)
	f.Add([]byte{0, 5, 2, 0, 9, 'q', 11, 1, 1, 0, 0, 6, 6, 0, 1, 4, 3}, uint8(1), true)
	f.Fuzz(func(t *testing.T, script []byte, maxEntries uint8, userXattr bool) {
		if os.Geteuid() != 0 {
			// Trusted attributes need root.
			userXattr = true
		}
		base := t.TempDir()
		upper, outside, lower := filepath.Join(base, "upper"), filepath.Join(base, "outside"), filepath.Join(base, "lower")
		for _, d := range []string{upper, outside, lower} {
			if err := os.Mkdir(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(outside, "sentinel"), 0o755); err != nil {
			t.Fatal(err)
		}
		before := snapshot(t, outside)
		opaque := buildFuzzTree(t, upper, outside, script, userXattr)

		all, trunc := walkAll(t, upper, WalkOptions{UserXattr: userXattr})
		if trunc {
			t.Fatal("truncated with no limit")
		}
		list := paths(all)
		checkOrder(t, list)
		links := map[string]bool{}
		for _, e := range all {
			if e.Type == TypeSymlink {
				links[e.Path] = true
			}
			if e.Type == TypeDir && e.Opaque != opaque[e.Path] {
				t.Fatalf("%q: opaque %v, want %v", e.Path, e.Opaque, opaque[e.Path])
			}
			if e.Opaque && e.Type != TypeDir || e.Metacopy && e.Type != TypeFile {
				t.Fatalf("%q: %+v", e.Path, e)
			}
		}
		for _, p := range list {
			for dir, _ := splitPath(p); dir != ""; dir, _ = splitPath(dir) {
				if links[dir] {
					t.Fatalf("%q is under the symbolic link %q", p, dir)
				}
			}
		}

		// The limit.
		if maxEntries > 0 {
			some, trunc := walkAll(t, upper, WalkOptions{UserXattr: userXattr, MaxEntries: int(maxEntries)})
			if trunc != (len(all) > int(maxEntries)) || len(some) != min(len(all), int(maxEntries)) {
				t.Fatalf("max %d of %d: %d entries, truncated %v", maxEntries, len(all), len(some), trunc)
			}
			for i := range some {
				if some[i].Path != all[i].Path {
					t.Fatalf("entry %d: %q, want %q", i, some[i].Path, all[i].Path)
				}
			}
		}

		// ReviewList gives valid entries that go through the codec.
		var entries []guestproto.ReviewEntry
		if _, err := ReviewList(context.Background(), upper, ReviewOptions{UserXattr: userXattr}, func(e guestproto.ReviewEntry) error {
			entries = append(entries, e)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(entries) != len(all) {
			t.Fatalf("ReviewList gave %d entries, Walk %d", len(entries), len(all))
		}
		var buf bytes.Buffer
		for rest := entries; ; {
			n, err := guestproto.WriteReviewBatch(&buf, rest, true, false)
			if err != nil {
				t.Fatal(err)
			}
			rest = rest[n:]
			if len(rest) == 0 {
				break
			}
		}
		var back []guestproto.ReviewEntry
		for {
			b, err := guestproto.ReadReviewBatch(&buf)
			if err != nil {
				t.Fatal(err)
			}
			back = append(back, b.Entries...)
			if b.Done {
				break
			}
		}
		if len(back) != len(entries) {
			t.Fatalf("the codec gave %d of %d entries", len(back), len(entries))
		}

		// ReviewTar sends each file, folder and link that review mode
		// can name, with the data that ReviewList hashed.
		var want []guestproto.ReviewEntry
		var names []string
		for _, e := range entries {
			if e.RawName || e.Redirect {
				continue
			}
			switch e.Type {
			case guestproto.ReviewFile, guestproto.ReviewDirectory, guestproto.ReviewSymlink:
				want = append(want, e)
				names = append(names, e.Path)
			}
		}
		buf.Reset()
		if err := ReviewTar(context.Background(), upper, names, userXattr, &buf); err != nil {
			t.Fatal(err)
		}
		got := readTar(t, buf.Bytes())
		if len(got) != len(want) {
			t.Fatalf("ReviewTar gave %d of %d entries", len(got), len(want))
		}
		for i, e := range want {
			h := got[i].hdr
			name := e.Path
			if e.Type == guestproto.ReviewDirectory {
				name += "/"
			}
			if h.Name != name || h.Mode != int64(e.Mode) {
				t.Fatalf("tar entry %d: %q mode %o, want %q mode %o", i, h.Name, h.Mode, name, e.Mode)
			}
			if e.Type == guestproto.ReviewFile && (h.Size != e.Size || e.SHA256 != "" && sum(got[i].data) != e.SHA256) {
				t.Fatalf("tar entry %q: the data does not match the list", e.Path)
			}
			if e.Type == guestproto.ReviewSymlink && h.Linkname != e.Link {
				t.Fatalf("tar entry %q: the link does not match the list", e.Path)
			}
		}
		if strings.Contains(buf.String(), "secret") {
			t.Fatal("ReviewTar sent the data of a file outside the upper layer")
		}

		// Prune with all entries as items never fails and never touches
		// anything outside the upper layer.
		var items []guestproto.ReviewPrune
		for _, e := range entries {
			if e.RawName {
				continue
			}
			items = append(items, guestproto.ReviewPrune{Path: e.Path, Type: e.Type, SHA256: e.SHA256, Link: e.Link})
		}
		fd := openPath(t, lower)
		n, err := Prune(upper, fd, items, userXattr)
		if err != nil {
			t.Fatal(err)
		}
		if n > len(all) {
			t.Fatalf("Prune removed %d of %d entries", n, len(all))
		}
		if after, _ := walkAll(t, upper, WalkOptions{UserXattr: userXattr}); len(after) != len(all)-n {
			t.Fatalf("%d entries after Prune removed %d of %d", len(after), n, len(all))
		}
		if snapshot(t, outside) != before {
			t.Fatal("a function changed a file outside the upper layer")
		}
	})
}
