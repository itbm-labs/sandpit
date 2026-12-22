package guestproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

const testDigest = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func TestCleanReviewPath(t *testing.T) {
	long := strings.Repeat("a/", MaxReviewPath/2-1) + "ab" // MaxReviewPath bytes
	name := strings.Repeat("n", MaxReviewName)
	for _, p := range []string{
		"a", "a/b", "src/main.go", "é/ü", "a b", ".a", "..a", "a..", "...", "a\nb", "a:b", "a?b",
		"�", name, "x/" + name, long,
	} {
		got, err := CleanReviewPath(p)
		if err != nil || got != p {
			t.Errorf("CleanReviewPath(%q) = %q, %v", p, got, err)
		}
	}
	for _, p := range []string{
		"", "/", "/a", "a/", "a//b", "./a", "a/.", "a/./b", "a/../b", "..", ".", "../a",
		"a\x00b", `a\b`, `\`, "\xff", "a/\xc3", name + "n", "x/" + name + "n/y", long + "a",
	} {
		if got, err := CleanReviewPath(p); err == nil {
			t.Errorf("CleanReviewPath(%q) = %q, want an error", p, got)
		} else if len(p) > 3 && strings.Contains(err.Error(), p) {
			t.Errorf("the error of %q quotes the path: %v", p, err)
		}
	}
}

func TestCheckReviewEntry(t *testing.T) {
	for _, e := range []ReviewEntry{
		{Path: "a", Type: ReviewFile, Mode: 0o4755, Size: 12, SHA256: testDigest, Since: 1},
		{Path: "a", Type: ReviewFile},
		{Path: "a", Type: ReviewFile, Redirect: true, RawName: true},
		{Path: "d", Type: ReviewDirectory, Mode: 0o1777, Opaque: true, Redirect: true},
		{Path: "l", Type: ReviewSymlink, Mode: 0o777, Link: "../../etc/passwd"},
		{Path: "l", Type: ReviewSymlink, Link: strings.Repeat("x", MaxReviewPath)},
		{Path: "w", Type: ReviewWhiteout},
		{Path: "o", Type: ReviewOther, Mode: 0o644},
	} {
		if err := CheckReviewEntry(e); err != nil {
			t.Errorf("CheckReviewEntry(%+v): %v", e, err)
		}
	}
	for _, e := range []ReviewEntry{
		{Path: "", Type: ReviewFile},
		{Path: "../a", Type: ReviewFile},
		{Path: "a", Type: "fifo"},
		{Path: "a", Type: ""},
		{Path: "a", Type: ReviewFile, Mode: 0o10000},
		{Path: "a", Type: ReviewFile, Mode: 0o100644},
		{Path: "a", Type: ReviewFile, Size: -1},
		{Path: "d", Type: ReviewDirectory, Size: 4096},
		{Path: "l", Type: ReviewSymlink, Size: 3, Link: "abc"},
		{Path: "l", Type: ReviewSymlink},
		{Path: "l", Type: ReviewSymlink, Link: strings.Repeat("x", MaxReviewPath+1)},
		{Path: "l", Type: ReviewSymlink, Link: "a\x00b"},
		{Path: "l", Type: ReviewSymlink, Link: "\xff"},
		{Path: "a", Type: ReviewFile, Link: "x"},
		{Path: "a", Type: ReviewFile, Opaque: true},
		{Path: "l", Type: ReviewSymlink, Link: "x", Redirect: true},
		{Path: "w", Type: ReviewWhiteout, Redirect: true},
		{Path: "a", Type: ReviewFile, SHA256: "ab"},
		{Path: "a", Type: ReviewFile, SHA256: strings.ToUpper(testDigest)},
		{Path: "a", Type: ReviewFile, SHA256: testDigest[:63] + "g"},
		{Path: "d", Type: ReviewDirectory, SHA256: testDigest},
		{Path: "a", Type: ReviewFile, Since: -1},
	} {
		if err := CheckReviewEntry(e); err == nil {
			t.Errorf("CheckReviewEntry(%+v) passed", e)
		}
	}
}

// writeAllBatches writes entries with WriteReviewBatch until all are
// written, and returns the frames.
func writeAllBatches(t *testing.T, entries []ReviewEntry, truncated bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	for first := true; first || len(entries) > 0; first = false {
		n, err := WriteReviewBatch(&buf, entries, true, truncated)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 && len(entries) > 0 {
			t.Fatal("WriteReviewBatch wrote no entry")
		}
		entries = entries[n:]
	}
	return buf.Bytes()
}

// readAllBatches reads batches until one has Done. It checks the limits of
// each frame.
func readAllBatches(t *testing.T, data []byte) ([]ReviewEntry, bool, int) {
	t.Helper()
	r := bytes.NewReader(data)
	var all []ReviewEntry
	frames := 0
	for {
		before := r.Len()
		b, err := ReadReviewBatch(r)
		if err != nil {
			t.Fatalf("frame %d: %v", frames, err)
		}
		if size := before - r.Len() - 4; size > MaxFrame {
			t.Fatalf("frame %d has %d bytes", frames, size)
		}
		if len(b.Entries) > MaxReviewBatch {
			t.Fatalf("frame %d has %d entries", frames, len(b.Entries))
		}
		frames++
		all = append(all, b.Entries...)
		if b.Done {
			if r.Len() != 0 {
				t.Fatalf("%d bytes after the last batch", r.Len())
			}
			return all, b.Truncated, frames
		}
		if b.Truncated {
			t.Fatal("a batch before the last one is truncated")
		}
	}
}

func TestReviewBatchRoundTrip(t *testing.T) {
	var entries []ReviewEntry
	for i := range 3000 {
		e := ReviewEntry{Path: "dir/f" + strings.Repeat("x", i%50), Type: ReviewFile, Mode: 0o644, Size: int64(i), SHA256: testDigest, Since: int64(i) + 1}
		switch i % 5 {
		case 1:
			e = ReviewEntry{Path: "d" + strings.Repeat("y", i%40), Type: ReviewDirectory, Mode: 0o755, Opaque: i%2 == 0}
		case 2:
			e = ReviewEntry{Path: "lé", Type: ReviewSymlink, Mode: 0o777, Link: "<target>&"}
		case 3:
			e = ReviewEntry{Path: "w", Type: ReviewWhiteout, RawName: true}
		case 4:
			e = ReviewEntry{Path: "o", Type: ReviewOther, Mode: 0o600}
		}
		entries = append(entries, e)
	}
	for _, truncated := range []bool{false, true} {
		got, gotTrunc, frames := readAllBatches(t, writeAllBatches(t, entries, truncated))
		if !reflect.DeepEqual(got, entries) {
			t.Fatal("the entries changed in the round trip")
		}
		if gotTrunc != truncated {
			t.Fatalf("truncated = %v, want %v", gotTrunc, truncated)
		}
		if frames != 3 {
			t.Fatalf("%d frames, want 3", frames)
		}
	}
	// No entries: one empty batch that is done.
	got, trunc, frames := readAllBatches(t, writeAllBatches(t, nil, false))
	if len(got) != 0 || trunc || frames != 1 {
		t.Fatalf("empty list: %v %v %d", got, trunc, frames)
	}
}

// Entries with long paths and links that JSON escapes fill a frame before
// MaxReviewBatch entries.
func TestReviewBatchFrameLimit(t *testing.T) {
	name := strings.Repeat("\x01", MaxReviewName)
	long := strings.Repeat(name+"/", MaxReviewPath/(MaxReviewName+1))
	long = strings.TrimSuffix(long, "/")
	link := strings.Repeat("\x02", MaxReviewPath)
	e := ReviewEntry{Path: long, Type: ReviewSymlink, Link: link}
	if err := CheckReviewEntry(e); err != nil {
		t.Fatal(err)
	}
	entries := make([]ReviewEntry, 100)
	for i := range entries {
		entries[i] = e
	}
	data := writeAllBatches(t, entries, false)
	got, _, frames := readAllBatches(t, data)
	if len(got) != len(entries) || frames < 2 {
		t.Fatalf("%d entries in %d frames", len(got), frames)
	}
}

func TestWriteReviewBatchRefuses(t *testing.T) {
	var buf bytes.Buffer
	good := ReviewEntry{Path: "a", Type: ReviewFile}
	if _, err := WriteReviewBatch(&buf, []ReviewEntry{good, {Path: "../x", Type: ReviewFile}}, true, false); err == nil {
		t.Fatal("a bad entry was written")
	}
	if _, err := WriteReviewBatch(&buf, []ReviewEntry{good}, false, true); err == nil {
		t.Fatal("a truncated batch that is not done was written")
	}
	if buf.Len() != 0 {
		t.Fatalf("%d bytes written", buf.Len())
	}
	// done and truncated go only into the frame with the last entry.
	entries := make([]ReviewEntry, MaxReviewBatch+1)
	for i := range entries {
		entries[i] = good
	}
	n, err := WriteReviewBatch(&buf, entries, true, true)
	if err != nil || n != MaxReviewBatch {
		t.Fatalf("n = %d, %v", n, err)
	}
	b, err := ReadReviewBatch(&buf)
	if err != nil || b.Done || b.Truncated {
		t.Fatalf("first batch: done %v truncated %v, %v", b.Done, b.Truncated, err)
	}
}

func TestReadReviewBatchRefuses(t *testing.T) {
	many := `{"entries":[` + strings.TrimSuffix(strings.Repeat(`{"path":"a","type":"file"},`, MaxReviewBatch+1), ",") + `]}`
	for _, payload := range []string{
		``,
		`[]`,
		`{"entries":{}}`,
		`{"entries":[{"path":"/a","type":"file"}]}`,
		`{"entries":[{"path":"a","type":"file","mode":-1}]}`,
		`{"entries":[{"path":"a","type":"file","size":"1"}]}`,
		`{"entries":[null]}`,
		`{"entries":[],"entries":[]}`,
		`{"entries":[],"truncated":true}`,
		`{"entries":[],"done":1}`,
		`{"entries":[]} {}`,
		`{"entries":[]`,
		many,
	} {
		if _, err := ReadReviewBatch(bytes.NewReader(fsFrameOf([]byte(payload)))); err == nil {
			t.Errorf("ReadReviewBatch(%.60q) passed", payload)
		} else if len(payload) > 20 && strings.Contains(err.Error(), payload[:20]) {
			t.Errorf("the error quotes the frame: %v", err)
		}
	}
	for _, payload := range []string{
		`{"entries":null}`,
		`{"entries":[],"done":true,"truncated":true,"extra":[1,2]}`,
		`{"done":true}`,
		`{"entries":[{"path":"a","type":"dir","unknown":"x"}],"done":null}`,
	} {
		if _, err := ReadReviewBatch(bytes.NewReader(fsFrameOf([]byte(payload)))); err != nil {
			t.Errorf("ReadReviewBatch(%q): %v", payload, err)
		}
	}
	// A frame over MaxFrame is refused before it is read.
	var hdr [4]byte
	hdr[0], hdr[1], hdr[2], hdr[3] = 0, 0x10, 0, 1
	if _, err := ReadReviewBatch(bytes.NewReader(hdr[:])); err == nil {
		t.Error("a frame of more than MaxFrame bytes was read")
	}
	if _, err := ReadReviewBatch(bytes.NewReader(nil)); !errors.Is(err, io.EOF) {
		t.Errorf("an empty stream gave %v, want io.EOF", err)
	}
}

func TestCheckReviewPrune(t *testing.T) {
	for _, p := range []ReviewPrune{
		{Path: "a", Type: ReviewFile, SHA256: testDigest},
		{Path: "a", Type: ReviewFile},
		{Path: "d", Type: ReviewDirectory},
		{Path: "l", Type: ReviewSymlink, Link: "t"},
		{Path: "w", Type: ReviewWhiteout},
		{Path: "o", Type: ReviewOther},
	} {
		if err := CheckReviewPrune(p); err != nil {
			t.Errorf("CheckReviewPrune(%+v): %v", p, err)
		}
	}
	for _, p := range []ReviewPrune{
		{Path: "", Type: ReviewFile},
		{Path: "a/../b", Type: ReviewFile},
		{Path: "a", Type: "x"},
		{Path: "a", Type: ReviewFile, SHA256: "xyz"},
		{Path: "d", Type: ReviewDirectory, SHA256: testDigest},
		{Path: "l", Type: ReviewSymlink},
		{Path: "l", Type: ReviewSymlink, Link: "\xff"},
		{Path: "a", Type: ReviewFile, Link: "t"},
	} {
		if err := CheckReviewPrune(p); err == nil {
			t.Errorf("CheckReviewPrune(%+v) passed", p)
		}
	}
}

func writeTemp(t *testing.T, data string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), ReviewPruneName)
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReviewPruneRoundTrip(t *testing.T) {
	list := []ReviewPrune{
		{Path: "a/b", Type: ReviewFile, SHA256: testDigest},
		{Path: "d", Type: ReviewDirectory},
		{Path: "l", Type: ReviewSymlink, Link: "../t"},
		{Path: "w", Type: ReviewWhiteout},
	}
	b, err := MarshalReviewPrune(list)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadReviewPrune(writeTemp(t, string(b)))
	if err != nil || !reflect.DeepEqual(got, list) {
		t.Fatalf("ReadReviewPrune = %+v, %v", got, err)
	}
	if b, err := MarshalReviewPrune(nil); err != nil || string(b) != "[]" {
		t.Fatalf("MarshalReviewPrune(nil) = %s, %v", b, err)
	}
	for _, data := range []string{"", " \n", "[]", "null", " [ ] "} {
		got, err := ReadReviewPrune(writeTemp(t, data))
		if err != nil || len(got) != 0 {
			t.Errorf("ReadReviewPrune(%q) = %v, %v", data, got, err)
		}
	}
	if _, err := MarshalReviewPrune([]ReviewPrune{{Path: "/x", Type: ReviewFile}}); err == nil {
		t.Error("MarshalReviewPrune took a bad item")
	}
	if _, err := MarshalReviewPrune(make([]ReviewPrune, MaxReviewPrune+1)); err == nil {
		t.Error("MarshalReviewPrune took too many items")
	}
}

func TestReadReviewPruneRefuses(t *testing.T) {
	for _, data := range []string{
		"{}", `"a"`, "[1]", `[{"path":"/a","type":"file"}]`, `[{"path":"a","type":"file"}] []`,
		`[{"path":"a","type":"file"}`, `[{"path":"a","type":"bad"}]`, "nul",
	} {
		if _, err := ReadReviewPrune(writeTemp(t, data)); err == nil {
			t.Errorf("ReadReviewPrune(%q) passed", data)
		}
	}
	many := "[" + strings.TrimSuffix(strings.Repeat(`{"path":"a","type":"dir"},`, MaxReviewPrune+1), ",") + "]"
	if _, err := ReadReviewPrune(writeTemp(t, many)); err == nil {
		t.Error("too many items were read")
	}
	big := writeTemp(t, "")
	if err := os.Truncate(big, MaxReviewPruneFile+1); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadReviewPrune(big); err == nil {
		t.Error("a file of more than MaxReviewPruneFile bytes was read")
	}
	good := writeTemp(t, "[]")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadReviewPrune(link); err == nil {
		t.Error("ReadReviewPrune followed a symbolic link")
	}
	if _, err := ReadReviewPrune(filepath.Join(t.TempDir(), "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file gave %v", err)
	}
}

func FuzzCleanReviewPath(f *testing.F) {
	for _, s := range []string{"a", "a/b", "/a", "a/../b", "a//b", "a/", ".", "..", "\xff", `a\b`, "a\x00", "é", strings.Repeat("a", 300)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		got, err := CleanReviewPath(p)
		if err != nil {
			if got != "" {
				t.Fatalf("an error with the result %q", got)
			}
			return
		}
		if got != p {
			t.Fatalf("CleanReviewPath(%q) = %q", p, got)
		}
		if p == "" || len(p) > MaxReviewPath || path.IsAbs(p) || path.Clean(p) != p ||
			!filepath.IsLocal(p) || !utf8.ValidString(p) || strings.ContainsAny(p, "\x00\\") {
			t.Fatalf("CleanReviewPath took %q", p)
		}
		for _, name := range strings.Split(p, "/") {
			if name == "" || name == "." || name == ".." || len(name) > MaxReviewName {
				t.Fatalf("CleanReviewPath took %q with the name %q", p, name)
			}
		}
	})
}

func FuzzReadReviewBatch(f *testing.F) {
	f.Add([]byte(`{"entries":[{"path":"a/b","type":"file","mode":420,"size":3,"sha256":"` + testDigest + `","since":5}],"done":true}`))
	f.Add([]byte(`{"entries":[{"path":"d","type":"dir","opaque":true,"redirect":true},{"path":"l","type":"symlink","link":"../x"}],"done":true,"truncated":true}`))
	f.Add([]byte(`{"entries":[{"path":"w","type":"whiteout","raw_name":true},{"path":"o","type":"other"}]}`))
	f.Add([]byte(`{"entries":null,"x":[{}]}`))
	f.Add([]byte(`{"entries":[{"path":"é\ud800","type":"file"}]}`))
	f.Add([]byte(`{"entries":[],"entries":[]}`))
	f.Fuzz(func(t *testing.T, payload []byte) {
		_, _ = ReadReviewBatch(bytes.NewReader(payload))
		b, err := ReadReviewBatch(bytes.NewReader(fsFrameOf(payload)))
		if err != nil {
			return
		}
		if len(b.Entries) > MaxReviewBatch {
			t.Fatalf("%d entries", len(b.Entries))
		}
		if b.Truncated && !b.Done {
			t.Fatal("truncated but not done")
		}
		for i, e := range b.Entries {
			if err := CheckReviewEntry(e); err != nil {
				t.Fatalf("entry %d: %v", i, err)
			}
		}
		// The batch comes back with no change.
		var buf bytes.Buffer
		n, err := WriteReviewBatch(&buf, b.Entries, b.Done, b.Truncated)
		if err != nil {
			t.Fatal(err)
		}
		if n != len(b.Entries) {
			t.Fatalf("WriteReviewBatch wrote %d of %d entries", n, len(b.Entries))
		}
		if buf.Len()-4 > MaxFrame {
			t.Fatalf("a frame of %d bytes", buf.Len()-4)
		}
		back, err := ReadReviewBatch(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if len(b.Entries) == 0 {
			b.Entries = nil
		}
		if len(back.Entries) == 0 {
			back.Entries = nil
		}
		if !reflect.DeepEqual(back, b) {
			t.Fatalf("round trip: %+v, want %+v", back, b)
		}
	})
}

func FuzzReadReviewPrune(f *testing.F) {
	f.Add([]byte(`[{"path":"a/b","type":"file","sha256":"` + testDigest + `"},{"path":"l","type":"symlink","link":"t"}]`))
	f.Add([]byte(`[{"path":"d","type":"dir"},{"path":"w","type":"whiteout"},{"path":"o","type":"other"}]`))
	f.Add([]byte(`null`))
	f.Add([]byte(``))
	f.Add([]byte(`[{"path":"../x","type":"file"}]`))
	f.Add([]byte(`[] []`))
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, data []byte) {
		p := filepath.Join(dir, ReviewPruneName)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		list, err := ReadReviewPrune(p)
		if err != nil {
			return
		}
		if len(list) > MaxReviewPrune {
			t.Fatalf("%d items", len(list))
		}
		for i, it := range list {
			if err := CheckReviewPrune(it); err != nil {
				t.Fatalf("item %d: %v", i, err)
			}
		}
		b, err := MarshalReviewPrune(list)
		if err != nil {
			t.Fatal(err)
		}
		if !json.Valid(b) {
			t.Fatal("MarshalReviewPrune gave JSON that is not valid")
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		back, err := ReadReviewPrune(p)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) == 0 && len(back) == 0 {
			return
		}
		if !reflect.DeepEqual(back, list) {
			t.Fatalf("round trip: %+v, want %+v", back, list)
		}
	})
}
