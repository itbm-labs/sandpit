//go:build linux

package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// randomBytes returns n bytes that do not compress.
func randomBytes(r *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// inTime runs f and fails when it does not end.
func inTime(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("no end after 30 s")
	}
}

// Each layer gets exactly its bytes of the stream, with less memory than
// the layers need, and when all the layers are read at the same time.
func TestLayerSplit(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var blobs [][]byte
	for _, n := range []int{0, 1, splitChunk - 1, splitChunk, splitChunk + 1, 0, 5*splitChunk + 7, 3, 9 * splitChunk, 0} {
		blobs = append(blobs, randomBytes(r, n))
	}
	stream := slices.Concat(blobs...)
	for _, memory := range []int{1, splitChunk, 3 * splitChunk, 100 * splitChunk} {
		for name, in := range map[string]io.Reader{
			"whole": bytes.NewReader(stream), "half": iotest.HalfReader(bytes.NewReader(stream)),
			"data with the error": iotest.DataErrReader(bytes.NewReader(stream)),
		} {
			t.Run(fmt.Sprintf("%d/%s", memory, name), func(t *testing.T) {
				s := newLayerSplit(layersOf("m", blobs...), in, memory)
				defer s.close()
				errs := make(chan error, len(blobs))
				for i := range blobs {
					go func() {
						rc, _ := s.open(i)
						got, err := io.ReadAll(rc)
						if err == nil && !bytes.Equal(got, blobs[i]) {
							err = fmt.Errorf("layer %d: %d bytes that are not the %d bytes of the layer", i, len(got), len(blobs[i]))
						}
						if err == nil && s.unread(i) != 0 {
							err = fmt.Errorf("layer %d: %d bytes not read", i, s.unread(i))
						}
						errs <- err
					}()
				}
				inTime(t, func() {
					for range blobs {
						if err := <-errs; err != nil {
							t.Error(err)
						}
					}
				})
			})
		}
	}
}

// A layer that the reader closes early does not block the layers after it,
// and unread tells how much it left.
func TestLayerSplitCloseLayer(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	a, b := randomBytes(r, 7*splitChunk), randomBytes(r, 100)
	s := newLayerSplit(layersOf("m", a, b), bytes.NewReader(slices.Concat(a, b)), 2*splitChunk)
	defer s.close()
	inTime(t, func() {
		first, _ := s.open(0)
		if _, err := io.ReadFull(first, make([]byte, 10)); err != nil {
			t.Error(err)
		}
		first.Close()
		second, _ := s.open(1)
		if got, err := io.ReadAll(second); err != nil || !bytes.Equal(got, b) {
			t.Errorf("the second layer: %d bytes, %v", len(got), err)
		}
	})
	if n := s.unread(0); n != 6*splitChunk {
		t.Errorf("unread: %d, want %d", n, 6*splitChunk)
	}
}

// A stream that ends early, or that has an error, ends its layer and the
// layers after it, but not the layers before it.
func TestLayerSplitErrors(t *testing.T) {
	a, b, c := []byte("first"), []byte("second"), []byte("third")
	errRead := errors.New("the connection is broken")
	for _, tc := range []struct {
		name string
		in   io.Reader
		want string
	}{
		{"short", strings.NewReader("firstsec"), "the stream ended after 3 of 6 bytes"},
		{"short at the start of a layer", strings.NewReader("first"), "the stream ended after 0 of 6 bytes"},
		{"error", io.MultiReader(strings.NewReader("firstsec"), iotest.ErrReader(errRead)), errRead.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newLayerSplit(layersOf("m", a, b, c), tc.in, splitMemory)
			defer s.close()
			inTime(t, func() {
				for i, want := range []string{"", tc.want, "e"} {
					rc, _ := s.open(i)
					_, err := io.ReadAll(rc)
					if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
						t.Errorf("layer %d: %v, want %q", i, err, want)
					}
				}
			})
		})
	}
}

// close ends a read that waits for the stream.
func TestLayerSplitClose(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	s := newLayerSplit([]guestproto.Layer{{MediaType: "m", Size: 10}}, pr, splitMemory)
	rc, _ := s.open(0)
	got := make(chan error, 1)
	go func() {
		_, err := rc.Read(make([]byte, 1))
		got <- err
	}()
	time.Sleep(20 * time.Millisecond)
	s.close()
	inTime(t, func() {
		if err := <-got; !errors.Is(err, errSplitClosed) {
			t.Errorf("got %v, want %v", err, errSplitClosed)
		}
	})
}

// A disk build with many layers that are larger than the memory of the
// queues gives each file, and the last layer wins.
func TestUnpackStreamManyLayers(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	var blobs [][]byte
	want := map[string]string{}
	for i := range 12 {
		own, body := fmt.Sprintf("own%d", i), string(randomBytes(r, 1+r.IntN(3*splitChunk)))
		l := makeTar(t, []tarEntry{
			{name: "d/", typ: tar.TypeDir, mode: 0o755},
			{name: "d/" + own, typ: tar.TypeReg, body: body},
			{name: "d/last", typ: tar.TypeReg, body: own},
		})
		want["d/"+own], want["d/last"] = body, own
		switch i % 3 {
		case 0:
			l = gzipBytes(t, l)
		case 1:
			l = zstdBytes(t, l)
		}
		blobs = append(blobs, l)
	}
	dir := t.TempDir()
	inTime(t, func() {
		err := unpackStream(context.Background(), layersOf("m", blobs...), iotest.HalfReader(bytes.NewReader(slices.Concat(blobs...))), dir, 1<<30)
		if err != nil {
			t.Error(err)
		}
	})
	for p, body := range want {
		if got, err := os.ReadFile(filepath.Join(dir, p)); err != nil || string(got) != body {
			t.Errorf("%s: %d bytes, %v; want %d bytes", p, len(got), err, len(body))
		}
	}
}

// A bad layer in the middle ends the build with its number, also when the
// daemon still has bytes to send, and the layers before it are complete.
func TestUnpackStreamBadLayer(t *testing.T) {
	good := makeTar(t, []tarEntry{{name: "a", typ: tar.TypeReg, body: "a"}})
	bad := gzipBytes(t, good)
	bad[len(bad)-5] ^= 0xff // the CRC
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() {
		_, _ = pw.Write(slices.Concat(good, bad))
		// The daemon does not send the third layer, and does not close.
	}()
	dir := t.TempDir()
	inTime(t, func() {
		err := unpackStream(context.Background(), layersOf("m", good, bad, good), pr, dir, 1<<30)
		if err == nil || !strings.HasPrefix(err.Error(), "layer 2 of 3: ") {
			t.Errorf("got %v, want an error of layer 2 of 3", err)
		}
	})
	if got, err := os.ReadFile(filepath.Join(dir, "a")); err != nil || string(got) != "a" {
		t.Errorf("a: %q, %v", got, err)
	}
}
