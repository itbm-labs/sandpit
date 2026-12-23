//go:build linux || darwin || windows

package fsevents

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// notifyRec is one change record for notifyBuf.
type notifyRec struct {
	action uint32
	name   string
	// units, when set, are the UTF-16 units of the name instead of name.
	units []uint16
}

// notifyBuf makes a buffer of change records, as ReadDirectoryChangesW
// fills it: each record starts at a multiple of 4.
func notifyBuf(recs ...notifyRec) []byte {
	var out []byte
	for i, r := range recs {
		units := r.units
		if units == nil {
			units = utf16.Encode([]rune(r.name))
		}
		size := notifyHeader + 2*len(units)
		padded := (size + 3) &^ 3
		rec := make([]byte, padded)
		if i < len(recs)-1 {
			binary.LittleEndian.PutUint32(rec[0:], uint32(padded))
		}
		binary.LittleEndian.PutUint32(rec[4:], r.action)
		binary.LittleEndian.PutUint32(rec[8:], uint32(2*len(units)))
		for j, u := range units {
			binary.LittleEndian.PutUint16(rec[notifyHeader+2*j:], u)
		}
		out = append(out, rec...)
	}
	return out
}

type gotRec struct {
	action uint32
	name   string
}

func parseAll(buf []byte) ([]gotRec, error) {
	var got []gotRec
	err := parseNotify(buf, func(a uint32, n string) { got = append(got, gotRec{a, n}) })
	return got, err
}

func TestParseNotify(t *testing.T) {
	buf := notifyBuf(
		notifyRec{action: notifyAdded, name: `a\b.txt`},
		notifyRec{action: notifyRenamedOld, name: "old"},
		notifyRec{action: notifyRenamedNew, name: "new name"},
		notifyRec{action: notifyModified, name: "x\U0001F600y"},
		notifyRec{action: notifyRemoved, name: ""},
	)
	got, err := parseAll(buf)
	if err != nil {
		t.Fatal(err)
	}
	want := []gotRec{
		{notifyAdded, `a\b.txt`},
		{notifyRenamedOld, "old"},
		{notifyRenamedNew, "new name"},
		{notifyModified, "x\U0001F600y"},
		{notifyRemoved, ""},
	}
	if !slices.Equal(got, want) {
		t.Errorf("records %v, want %v", got, want)
	}

	// Unpaired surrogates give their three-byte form, so two different
	// names never give the same text.
	got, err = parseAll(notifyBuf(
		notifyRec{action: notifyAdded, units: []uint16{'a', 0xD800}},
		notifyRec{action: notifyAdded, units: []uint16{0xDC00, 'b'}},
		notifyRec{action: notifyAdded, units: []uint16{0xD83D, 'c'}},
		notifyRec{action: notifyAdded, units: []uint16{0xFFFD}},
	))
	if err != nil {
		t.Fatal(err)
	}
	want = []gotRec{
		{notifyAdded, "a\xed\xa0\x80"},
		{notifyAdded, "\xed\xb0\x80b"},
		{notifyAdded, "\xed\xa0\xbdc"},
		{notifyAdded, "\ufffd"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("records %v, want %v", got, want)
	}
}

func TestParseNotifyBad(t *testing.T) {
	good := notifyBuf(notifyRec{action: notifyAdded, name: "ab"}, notifyRec{action: notifyRemoved, name: "cd"})
	put := func(b []byte, off int, v uint32) []byte {
		b = slices.Clone(b)
		binary.LittleEndian.PutUint32(b[off:], v)
		return b
	}
	for _, c := range []struct {
		name string
		buf  []byte
		// n is the number of records before the error.
		n int
	}{
		{"empty buffer", nil, 0},
		{"short header", good[:notifyHeader-1], 0},
		{"odd name length", put(good, 8, 3), 0},
		{"name past the end", put(good, 8, 1000), 0},
		{"huge name length", put(good, 8, 0xFFFFFFFE), 0},
		{"next not aligned", put(good, 0, 18), 0},
		{"next in the record", put(good, 0, 12), 0},
		{"next past the end", put(good, 0, uint32(len(good))), 0},
		{"huge next", put(good, 0, 0xFFFFFFFC), 0},
		{"second record cut", good[:len(good)-4], 1},
		{"second record short", good[:20], 1},
	} {
		got, err := parseAll(c.buf)
		if !errors.Is(err, errNotifyRecord) {
			t.Errorf("%s: error %v, want errNotifyRecord", c.name, err)
		}
		if len(got) != c.n {
			t.Errorf("%s: %d records before the error, want %d", c.name, len(got), c.n)
		}
	}
}

// notifyStream returns a streamWatch for the roots, with a fake clock.
func notifyStream(t *testing.T, roots ...Root) (*streamWatch, *fakeClock) {
	t.Helper()
	specs, _, err := checkOptions(Options{Roots: roots}, 0)
	if err != nil {
		t.Fatal(err)
	}
	sr, err := openStreamRoots(specs, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeStreamRoots(sr) })
	w, c := testWatch(len(sr))
	c.t = time.Now()
	return &streamWatch{w: w, roots: sr}, c
}

// notifyDrain returns the waiting events of w in path order, and removes
// them.
func notifyDrain(w *Watch) []guestproto.FSEvent {
	w.mu.Lock()
	b := w.events
	w.events, w.overflow = nil, false
	clear(w.index)
	w.mu.Unlock()
	slices.SortFunc(b, func(x, y guestproto.FSEvent) int {
		if x.Root != y.Root {
			return int(x.Root) - int(y.Root)
		}
		return strings.Compare(x.Path, y.Path)
	})
	return b
}

func notifyMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func notifyWrite(t *testing.T, p string) {
	t.Helper()
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHandleNotify(t *testing.T) {
	dir := t.TempDir()
	notifyMkdir(t, filepath.Join(dir, "a"))
	notifyMkdir(t, filepath.Join(dir, "node_modules"))
	notifyWrite(t, filepath.Join(dir, "a", "f"))
	notifyWrite(t, filepath.Join(dir, "node_modules", "x"))
	sw, _ := notifyStream(t, Root{Path: dir, Exclude: []string{"node_modules"}})
	for _, c := range []struct {
		action uint32
		name   string
		want   []guestproto.FSEvent
	}{
		{notifyAdded, `a\f`, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSCreate, false)}},
		{notifyModified, `a\f`, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSWrite, false)}},
		{notifyRenamedNew, `a\f`, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSRename, false)}},
		{notifyRenamedOld, `a\old`, []guestproto.FSEvent{ev(0, "a/old", guestproto.FSRemove, false)}},
		{notifyRemoved, `a\gone`, []guestproto.FSEvent{ev(0, "a/gone", guestproto.FSRemove, false)}},
		// Removed and there again: the item is new.
		{notifyRemoved, `a\f`, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSCreate, false)}},
		{notifyModified, `a`, []guestproto.FSEvent{ev(0, "a", guestproto.FSWrite, true)}},
		{notifyModified, ``, []guestproto.FSEvent{ev(0, ".", guestproto.FSWrite, true)}},
		// A stream of a file is a change of the file.
		{notifyAdded, `a\f:Zone.Identifier`, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSWrite, false)}},
		{notifyModified, `a\f:s:$DATA`, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSWrite, false)}},
		// A name that is not valid UTF-16 gives an event for its folder.
		{notifyAdded, "a\\\xed\xa0\x80", []guestproto.FSEvent{ev(0, "a", guestproto.FSWrite, true)}},
		{notifyAdded, "a\\b\x00", []guestproto.FSEvent{ev(0, "a", guestproto.FSWrite, true)}},
		{notifyAdded, `a\\f`, nil},
		{notifyAdded, `..\x`, nil},
		{notifyModified, `node_modules\x`, nil},
		{notifyModified, `node_modules`, nil},
		{99, `a\f`, nil},
		{0, `a\f`, nil},
	} {
		sw.handleNotify(0, c.action, c.name)
		if got := notifyDrain(sw.w); !slices.Equal(got, c.want) {
			t.Errorf("handleNotify(%d, %q) = %v, want %v", c.action, c.name, got, c.want)
		}
	}

	// A root index past the roots gives no event.
	sw.handleNotify(1, notifyAdded, `a\f`)
	if got := notifyDrain(sw.w); len(got) != 0 {
		t.Errorf("events of an unknown root: %v", got)
	}

	// A path event adds nothing to a waiting FSOverflow event.
	sw.w.addOverflow()
	sw.handleNotify(0, notifyModified, `a\f`)
	if got := notifyDrain(sw.w); !slices.Equal(got, []guestproto.FSEvent{{Kind: guestproto.FSOverflow}}) {
		t.Errorf("events after an overflow: %v", got)
	}
}

// A folder that comes later gives an FSCreate event for each entry in it.
func TestHandleNotifyTree(t *testing.T) {
	dir := t.TempDir()
	notifyMkdir(t, filepath.Join(dir, "n", "m"))
	notifyWrite(t, filepath.Join(dir, "n", "m", "g"))
	notifyWrite(t, filepath.Join(dir, "n", "h"))
	sw, _ := notifyStream(t, Root{Path: dir})
	sw.handleNotify(0, notifyRenamedNew, "n")
	want := []guestproto.FSEvent{
		ev(0, "n", guestproto.FSRename, true),
		ev(0, "n/h", guestproto.FSCreate, false),
		ev(0, "n/m", guestproto.FSCreate, true),
		ev(0, "n/m/g", guestproto.FSCreate, false),
	}
	if got := notifyDrain(sw.w); !slices.Equal(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
}

// The replay in the guest can change the metadata of a file. A modified
// record with no newer write time is then an echo.
func TestHandleNotifyEcho(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "f")
	notifyWrite(t, f)
	sw, c := notifyStream(t, Root{Path: dir})
	old := c.t.Add(-time.Minute)
	if err := os.Chtimes(f, old, old); err != nil {
		t.Fatal(err)
	}
	sw.w.Replayed([]guestproto.FSEvent{ev(0, "f", guestproto.FSWrite, false)})
	c.add(time.Second)
	sw.handleNotify(0, notifyModified, "f")
	if got := notifyDrain(sw.w); len(got) != 0 {
		t.Errorf("an echo gives %v", got)
	}
	newer := c.t
	if err := os.Chtimes(f, newer, newer); err != nil {
		t.Fatal(err)
	}
	sw.handleNotify(0, notifyModified, "f")
	if got := notifyDrain(sw.w); !slices.Equal(got, []guestproto.FSEvent{ev(0, "f", guestproto.FSWrite, false)}) {
		t.Errorf("a write after the replay gives %v", got)
	}
}

// FuzzParseNotify checks that no buffer makes parseNotify panic, that each
// record that it gives fits in the buffer, and that a buffer that
// notifyBuf makes from the names gives the names back.
func FuzzParseNotify(f *testing.F) {
	f.Add(notifyBuf(notifyRec{action: notifyAdded, name: `a\b`}, notifyRec{action: notifyRemoved, name: "c"}), "x", "y")
	f.Add(notifyBuf(notifyRec{action: notifyModified, units: []uint16{0xD800, 'a'}}), "\U0001F600", "")
	f.Add([]byte{12, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0}, `d\e`, "f g")
	f.Fuzz(func(t *testing.T, buf []byte, a, b string) {
		n, total := 0, 0
		_ = parseNotify(buf, func(_ uint32, name string) {
			n++
			total += len(name)
		})
		if n > len(buf)/notifyHeader {
			t.Fatalf("%d records from %d bytes", n, len(buf))
		}
		if total > 3*len(buf)/2 {
			t.Fatalf("%d name bytes from %d bytes", total, len(buf))
		}

		// A valid buffer gives its names back. notifyBuf encodes each
		// byte that is not valid UTF-8 as U+FFFD, as []rune does.
		got, err := parseAll(notifyBuf(notifyRec{action: notifyAdded, name: a}, notifyRec{action: notifyRenamedNew, name: b}))
		if err != nil {
			t.Fatal(err)
		}
		want := []gotRec{{notifyAdded, string([]rune(a))}, {notifyRenamedNew, string([]rune(b))}}
		if !slices.Equal(got, want) {
			t.Fatalf("records %v, want %v", got, want)
		}
	})
}
