package unpack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
)

func gzipped(t testing.TB, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zstded(t testing.TB, b []byte, opts ...zstd.EOption) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// testBlob is a blob in memory that counts its opens and closes.
type testBlob struct {
	io.Reader
	closed *atomic.Int64
}

func (b testBlob) Close() error { b.closed.Add(1); return nil }

func randomBytes(seed uint64, n int) []byte {
	b := make([]byte, n)
	r := rand.NewChaCha8([32]byte{byte(seed), byte(seed >> 8)})
	_, _ = r.Read(b)
	// Half of it compresses.
	clear(b[:n/2])
	return b
}

// TestReadAhead checks that the layers come in order and complete, with a
// memory that is smaller than the layers, and that each blob is opened and
// closed one time.
func TestReadAhead(t *testing.T) {
	var want [][]byte
	var blobs [][]byte
	for i := range 9 {
		b := randomBytes(uint64(i), []int{0, 1, aheadChunk - 1, aheadChunk, aheadChunk + 1, 7 * aheadChunk, 3 << 20, 100, 5}[i])
		want = append(want, b)
		switch i % 3 {
		case 0:
			blobs = append(blobs, gzipped(t, b))
		case 1:
			blobs = append(blobs, zstded(t, b))
		default:
			blobs = append(blobs, b)
		}
	}
	for _, memory := range []int64{0, 1, 2 << 20} {
		var opened, closed atomic.Int64
		a := NewReadAhead(t.Context(), len(blobs), memory, func(i int) (io.ReadCloser, error) {
			opened.Add(1)
			return testBlob{bytes.NewReader(blobs[i]), &closed}, nil
		})
		for i := range blobs {
			r, err := a.Next()
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(r)
			if err != nil || !bytes.Equal(got, want[i]) {
				t.Fatalf("memory %d, layer %d: %d bytes (%v), want %d", memory, i, len(got), err, len(want[i]))
			}
		}
		if _, err := a.Next(); !errors.Is(err, io.EOF) {
			t.Errorf("Next after the last layer = %v", err)
		}
		a.Close()
		if o, c := opened.Load(), closed.Load(); o != int64(len(blobs)) || c != o {
			t.Errorf("%d blobs opened, %d closed", o, c)
		}
		if a.waiting != 0 {
			t.Errorf("%d bytes still wait", a.waiting)
		}
	}
}

// TestReadAheadParallel checks that the next layers are decompressed while
// the reader is at the first one, and that the memory stays in its limit.
func TestReadAheadParallel(t *testing.T) {
	const n = 3
	blob := gzipped(t, make([]byte, 32<<20))
	a := NewReadAhead(t.Context(), n, 4<<20, func(int) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(blob)), nil
	})
	defer a.Close()
	r, err := a.Next()
	if err != nil {
		t.Fatal(err)
	}
	ready := func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		want := min(n, a.workers)
		for _, l := range a.layers[:want] {
			if len(l.chunks) == 0 {
				return false
			}
		}
		return true
	}
	for deadline := time.Now().Add(20 * time.Second); !ready(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the next layers have no data before the first layer ends")
		}
	}
	a.mu.Lock()
	waiting := a.waiting
	a.mu.Unlock()
	if limit := int64(4<<20 + n*aheadOwn); waiting > limit {
		t.Errorf("%d bytes wait, the limit is %d", waiting, limit)
	}
	for i := range n {
		if i > 0 {
			if r, err = a.Next(); err != nil {
				t.Fatal(err)
			}
		}
		if m, err := io.Copy(io.Discard, r); err != nil || m != 32<<20 {
			t.Fatalf("layer %d: %d bytes, %v", i, m, err)
		}
	}
}

// TestReadAheadErrors checks that the error of a layer comes at its place,
// after the data before it.
func TestReadAheadErrors(t *testing.T) {
	good := gzipped(t, []byte("good"))
	large := randomBytes(1, 2<<20)
	cut := gzipped(t, large)
	cut = cut[:len(cut)-100]
	errOpen := errors.New("no such blob")
	blobs := [][]byte{good, cut, nil, append([]byte{0x1f, 0x8b}, "bad"...)}
	a := NewReadAhead(t.Context(), len(blobs), 0, func(i int) (io.ReadCloser, error) {
		if blobs[i] == nil {
			return nil, errOpen
		}
		return io.NopCloser(bytes.NewReader(blobs[i])), nil
	})
	defer a.Close()
	r, err := a.Next()
	if err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(r); err != nil || string(b) != "good" {
		t.Errorf("layer 0 = %q, %v", b, err)
	}
	if r, err = a.Next(); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(r); !errors.Is(err, io.ErrUnexpectedEOF) || !bytes.HasPrefix(large, b) || len(b) == 0 {
		t.Errorf("a cut layer gives %d bytes and %v", len(b), err)
	}
	if _, err := a.Next(); !errors.Is(err, errOpen) {
		t.Errorf("a blob that does not open: %v", err)
	}
	if _, err := a.Next(); err == nil || !strings.Contains(err.Error(), "gzip") {
		t.Errorf("a bad gzip header: %v", err)
	}
}

// TestReadAheadCancel checks that the end of the context and Close stop the
// readers and the workers.
func TestReadAheadCancel(t *testing.T) {
	blob := gzipped(t, make([]byte, 64<<20))
	ctx, cancel := context.WithCancel(t.Context())
	a := NewReadAhead(ctx, 8, 1, func(int) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(blob)), nil
	})
	r, err := a.Next()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := io.Copy(io.Discard, r); !errors.Is(err, context.Canceled) {
			t.Errorf("the reader ended with %v", err)
		}
	})
	cancel()
	wg.Wait()
	if _, err := a.Next(); !errors.Is(err, context.Canceled) {
		t.Errorf("Next = %v", err)
	}
	a.Close()

	// Close with no read, while all the workers wait for memory.
	a = NewReadAhead(t.Context(), 8, 1, func(int) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(blob)), nil
	})
	a.Close()
}

// TestReadAheadBigWindow checks that a layer with a large zstd window waits
// for its turn, because its decoder needs much memory.
func TestReadAheadBigWindow(t *testing.T) {
	// The content must be larger than the window, else the frame has no
	// window and a small size.
	data := make([]byte, 40<<20)
	big := zstded(t, data, zstd.WithWindowSize(32<<20), zstd.WithEncoderConcurrency(1))
	var h zstd.Header
	if err := h.Decode(big); err != nil || h.WindowSize <= zstdBigWindow {
		t.Fatalf("window = %d, %v", h.WindowSize, err)
	}
	blobs := [][]byte{gzipped(t, []byte("one")), big}
	a := NewReadAhead(t.Context(), 2, 0, func(i int) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(blobs[i])), nil
	})
	defer a.Close()
	r, err := a.Next()
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	a.mu.Lock()
	early := a.layers[1].opened
	a.mu.Unlock()
	if early {
		t.Error("the large window layer did not wait")
	}
	if _, err := io.Copy(io.Discard, r); err != nil {
		t.Fatal(err)
	}
	if r, err = a.Next(); err != nil {
		t.Fatal(err)
	}
	if n, err := io.Copy(io.Discard, r); err != nil || n != int64(len(data)) {
		t.Errorf("%d bytes, %v", n, err)
	}
}

// TestFolders checks that Folders calls the target of each folder with
// layers one time, in order, and that the limits apply to all the folders
// together.
func TestFolders(t *testing.T) {
	blobs := writeLayers(t, mkTar(t, file("a", "1")), mkTar(t, file("b", "22")), mkTar(t, file("c", "333")))
	base := t.TempDir()
	folders := []Folder{
		{Dir: base + "/0"},
		{Dir: base + "/1", Layers: blobs[:2]},
		{Dir: base + "/2", Layers: blobs[2:]},
	}
	var calls []string
	target := func(i int) (string, func() error, error) {
		calls = append(calls, fmt.Sprint("open ", i))
		return folders[i].Dir, func() error { calls = append(calls, fmt.Sprint("done ", i)); return nil }, nil
	}
	if err := Folders(t.Context(), folders, Options{SkipDevices: true}, target); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, ", "); got != "open 1, done 1, open 2, done 2" {
		t.Errorf("calls = %s", got)
	}
	wantTree(t, base+"/1", "a=1", "b=22")
	wantTree(t, base+"/2", "c=333")

	err := Folders(t.Context(), folders, Options{SkipDevices: true, MaxBytes: 5}, target)
	if !errors.Is(err, errTooLarge) || !strings.Contains(err.Error(), "layer 3 of 3") {
		t.Errorf("the limit of all the folders: %v", err)
	}

	errDone := errors.New("cannot unmount")
	err = Folders(t.Context(), folders, Options{SkipDevices: true}, func(i int) (string, func() error, error) {
		return folders[i].Dir, func() error { return errDone }, nil
	})
	if !errors.Is(err, errDone) {
		t.Errorf("the error of done: %v", err)
	}
}
