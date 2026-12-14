package move

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

// span is a range [off, end).
type span struct{ off, end int64 }

// naiveRanges returns the runs of blocks of ExtentAlign bytes of data that
// are not all zeros, one block at a time.
func naiveRanges(data []byte) []span {
	var out []span
	for i := 0; i < len(data); i += ExtentAlign {
		end := min(i+ExtentAlign, len(data))
		if bytes.Equal(data[i:end], make([]byte, end-i)) {
			continue
		}
		if n := len(out); n > 0 && out[n-1].end == int64(i) {
			out[n-1].end = int64(end)
			continue
		}
		out = append(out, span{int64(i), int64(end)})
	}
	return out
}

// collect returns the ranges that zeroRanges gives for data.
func collect(t testing.TB, data []byte) []span {
	t.Helper()
	var got []span
	err := zeroRanges(bytes.NewReader(data), int64(len(data)), func(off, end int64) error {
		got = append(got, span{off, end})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// pattern returns size bytes of zeros with a non-zero byte at each offset
// in at.
func pattern(size int, at ...int) []byte {
	b := make([]byte, size)
	for _, i := range at {
		b[i] = 0x5a
	}
	return b
}

func TestZeroRanges(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want []span
	}{
		{"empty", nil, nil},
		{"all zeros", make([]byte, 3*scanBuf+100), nil},
		{"first byte", pattern(4*ExtentAlign, 0), []span{{0, ExtentAlign}}},
		{"last byte of a block", pattern(4*ExtentAlign, ExtentAlign-1), []span{{0, ExtentAlign}}},
		{"two runs", pattern(5*ExtentAlign, 0, 2*ExtentAlign+7, 3*ExtentAlign), []span{{0, ExtentAlign}, {2 * ExtentAlign, 4 * ExtentAlign}}},
		{"across the buffer", pattern(2*scanBuf, scanBuf-1, scanBuf), []span{{scanBuf - ExtentAlign, scanBuf + ExtentAlign}}},
		{"short last block", pattern(3*ExtentAlign+100, 3*ExtentAlign+99), []span{{3 * ExtentAlign, 3*ExtentAlign + 100}}},
		{"short file", pattern(10, 9), []span{{0, 10}}},
		{"data at the end of the buffer", pattern(scanBuf+ExtentAlign, scanBuf-1), []span{{scanBuf - ExtentAlign, scanBuf}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := collect(t, c.data)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("ranges = %v, want %v", got, c.want)
			}
			if n := naiveRanges(c.data); !reflect.DeepEqual(got, n) && !(len(got) == 0 && len(n) == 0) {
				t.Fatalf("ranges = %v, the naive scan gives %v", got, n)
			}
		})
	}
}

// shortReaderAt gives fewer bytes than it has.
type shortReaderAt struct{ n int64 }

func (s shortReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= s.n {
		return 0, io.EOF
	}
	n := min(int64(len(p)), s.n-off)
	clear(p[:n])
	return int(n), nil
}

func TestZeroRangesErrors(t *testing.T) {
	add := func(off, end int64) error { return nil }
	if err := zeroRanges(shortReaderAt{n: 100}, 200, add); err == nil {
		t.Fatal("no error for a file that is shorter than its size")
	}
	stop := errors.New("stop")
	err := zeroRanges(bytes.NewReader(pattern(100, 1)), 100, func(off, end int64) error { return stop })
	if !errors.Is(err, stop) {
		t.Fatalf("error of add: %v", err)
	}
}

func TestJoiner(t *testing.T) {
	type rng struct{ off, end int64 }
	cases := []struct {
		name string
		size int64
		in   []rng
		want []Extent
	}{
		{"aligned", 8 * ExtentAlign, []rng{{0, ExtentAlign}, {2 * ExtentAlign, 3 * ExtentAlign}},
			[]Extent{{0, ExtentAlign}, {2 * ExtentAlign, ExtentAlign}}},
		{"rounds out", 8 * ExtentAlign, []rng{{100, 200}, {ExtentAlign*3 + 1, ExtentAlign*4 + 1}},
			[]Extent{{0, ExtentAlign}, {3 * ExtentAlign, 2 * ExtentAlign}}},
		{"joins touching", 8 * ExtentAlign, []rng{{0, ExtentAlign}, {ExtentAlign, 2 * ExtentAlign}},
			[]Extent{{0, 2 * ExtentAlign}}},
		{"joins after rounding", 8 * ExtentAlign, []rng{{0, 10}, {ExtentAlign + 10, ExtentAlign + 20}},
			[]Extent{{0, 2 * ExtentAlign}}},
		{"joins in one block", 8 * ExtentAlign, []rng{{0, 10}, {20, 30}},
			[]Extent{{0, ExtentAlign}}},
		{"clamps to the size", ExtentAlign + 10, []rng{{ExtentAlign, ExtentAlign + 10}},
			[]Extent{{ExtentAlign, 10}}},
		{"none", ExtentAlign, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got []Extent
			j := &joiner{size: c.size, fn: func(e Extent) error { got = append(got, e); return nil }}
			for _, r := range c.in {
				if err := j.add(r.off, r.end); err != nil {
					t.Fatal(err)
				}
			}
			if err := j.flush(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("extents = %v, want %v", got, c.want)
			}
		})
	}
	bad := []struct {
		name string
		in   []rng
	}{
		{"negative", []rng{{-1, 10}}},
		{"empty", []rng{{10, 10}}},
		{"reversed", []rng{{10, 5}}},
		{"after the end", []rng{{0, 8*ExtentAlign + 1}}},
		{"going back", []rng{{2 * ExtentAlign, 3 * ExtentAlign}, {0, 10}}},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			j := &joiner{size: 8 * ExtentAlign, fn: func(Extent) error { return nil }}
			var err error
			for _, r := range c.in {
				if err = j.add(r.off, r.end); err != nil {
					break
				}
			}
			if err == nil {
				t.Fatal("no error")
			}
		})
	}
}

// memWriterAt is an io.WriterAt in memory that records the writes.
type memWriterAt struct {
	buf    []byte
	writes []span
	err    error
}

func (m *memWriterAt) WriteAt(p []byte, off int64) (int, error) {
	if m.err != nil {
		return 0, m.err
	}
	if end := off + int64(len(p)); end > int64(len(m.buf)) {
		m.buf = append(m.buf, make([]byte, end-int64(len(m.buf)))...)
	}
	copy(m.buf[off:], p)
	m.writes = append(m.writes, span{off, off + int64(len(p))})
	return len(p), nil
}

func TestWriteSparse(t *testing.T) {
	const off = 3 * ExtentAlign
	data := pattern(2*scanBuf+ExtentAlign+123, 5, scanBuf-1, scanBuf, scanBuf+3*ExtentAlign, 2*scanBuf+ExtentAlign+122)
	dst := &memWriterAt{}
	if err := WriteSparse(dst, off, bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dst.buf[off:], data) || !bytes.Equal(dst.buf[:off], make([]byte, off)) {
		t.Fatal("the written data is not the same")
	}
	var written int64
	for _, w := range dst.writes {
		rel := data[w.off-off : w.end-off]
		for i := 0; i < len(rel); i += ExtentAlign {
			if isZero(rel[i:min(i+ExtentAlign, len(rel))]) {
				t.Fatalf("the write %v has a block of zeros at %d", w, w.off+int64(i))
			}
		}
		written += w.end - w.off
	}
	if written > 8*ExtentAlign {
		t.Fatalf("WriteSparse wrote %d bytes, want at most %d", written, 8*ExtentAlign)
	}
}

func TestWriteSparseEdges(t *testing.T) {
	dst := &memWriterAt{}
	if err := WriteSparse(dst, 0, bytes.NewReader(nil), 0); err != nil || len(dst.writes) != 0 {
		t.Fatalf("zero bytes: %v, %d writes", err, len(dst.writes))
	}
	if err := WriteSparse(dst, 0, bytes.NewReader(make([]byte, 3*ExtentAlign)), 3*ExtentAlign); err != nil || len(dst.writes) != 0 {
		t.Fatalf("only zeros: %v, %d writes", err, len(dst.writes))
	}
	if err := WriteSparse(dst, -1, bytes.NewReader(nil), 0); err == nil {
		t.Fatal("no error for a negative offset")
	}
	if err := WriteSparse(dst, 0, bytes.NewReader(nil), -1); err == nil {
		t.Fatal("no error for a negative size")
	}
	err := WriteSparse(dst, 0, bytes.NewReader(pattern(100, 1)), 200)
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("short data: %v, want ErrTruncated", err)
	}
	err = WriteSparse(dst, 0, bytes.NewReader(nil), 200)
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("no data: %v, want ErrTruncated", err)
	}
	failing := &memWriterAt{err: errors.New("disk full")}
	if err := WriteSparse(failing, 0, bytes.NewReader(pattern(100, 1)), 100); err == nil {
		t.Fatal("no error when the write fails")
	}
	rerr := errors.New("read failed")
	if err := WriteSparse(dst, 0, errReader{rerr}, 100); !errors.Is(err, rerr) {
		t.Fatalf("read error: %v", err)
	}
}

func TestCreateSparse(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "disk.img")
	f, err := CreateSparse(p, 3*ExtentAlign+5)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != 3*ExtentAlign+5 {
		t.Fatalf("size = %d", fi.Size())
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", fi.Mode().Perm())
	}
	b := make([]byte, fi.Size())
	if _, err := f.ReadAt(b, 0); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, make([]byte, len(b))) {
		t.Fatal("a new file does not read as zeros")
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// An existing file stays as it is.
	if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateSparse(p, 100); err == nil {
		t.Fatal("no error for an existing file")
	}
	if got, _ := os.ReadFile(p); string(got) != "keep" {
		t.Fatalf("the existing file has %q", got)
	}
	if _, err := CreateSparse(filepath.Join(dir, "neg.img"), -1); err == nil {
		t.Fatal("no error for a negative size")
	}
	if _, err := os.Lstat(filepath.Join(dir, "neg.img")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a file was made for a negative size: %v", err)
	}
	if _, err := CreateSparse(filepath.Join(dir, "no", "such", "folder"), 100); err == nil {
		t.Fatal("no error for a missing folder")
	}
}

func TestCreateSparseSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need extra rights on Windows")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateSparse(link, 100); err == nil {
		t.Fatal("no error for a dangling symbolic link")
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("CreateSparse followed the link: %v", err)
	}
}

// checkExtents checks the invariants of the extents of data.
func checkExtents(t testing.TB, data []byte, got []Extent) {
	t.Helper()
	size := int64(len(data))
	covered := make([]bool, len(data))
	var end int64 = -1
	for _, e := range got {
		switch {
		case e.Offset%ExtentAlign != 0:
			t.Fatalf("the extent %v does not start on a boundary", e)
		case e.Size <= 0 || e.Offset+e.Size > size:
			t.Fatalf("the extent %v is outside the file of %d bytes", e, size)
		case (e.Offset+e.Size)%ExtentAlign != 0 && e.Offset+e.Size != size:
			t.Fatalf("the extent %v does not end on a boundary or at the end", e)
		case e.Offset <= end:
			t.Fatalf("the extent %v overlaps or touches the extent before it", e)
		}
		end = e.Offset + e.Size
		for i := e.Offset; i < end; i++ {
			covered[i] = true
		}
	}
	for i, c := range data {
		if c != 0 && !covered[i] {
			t.Fatalf("the byte at %d has data but is in no extent", i)
		}
	}
}

func TestExtentsFile(t *testing.T) {
	dir := t.TempDir()
	const size = 8 << 20
	p := filepath.Join(dir, "disk.img")
	f, err := CreateSparse(p, size)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, off := range []int64{0, 4095, 1 << 20, 3<<20 + 17, size - 1} {
		if _, err := f.WriteAt([]byte{1}, off); err != nil {
			t.Fatal(err)
		}
	}
	var got []Extent
	if err := Extents(f, func(e Extent) error { got = append(got, e); return nil }); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	checkExtents(t, data, got)

	stop := errors.New("stop")
	if err := Extents(f, func(Extent) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("error of fn: %v", err)
	}
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := Extents(d, func(Extent) error { return nil }); err == nil {
		t.Fatal("no error for a folder")
	}
}

func TestExtentsEmptyFile(t *testing.T) {
	f, err := CreateSparse(filepath.Join(t.TempDir(), "empty.img"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n := 0
	if err := Extents(f, func(Extent) error { n++; return nil }); err != nil || n != 0 {
		t.Fatalf("empty file: %v, %d extents", err, n)
	}
}
