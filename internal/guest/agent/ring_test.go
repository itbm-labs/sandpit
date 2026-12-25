//go:build linux

package agent

import (
	"bytes"
	"math/rand/v2"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func ringBytes(r *outputRing) (all []byte, types []byte) {
	for _, c := range r.snapshot() {
		all = append(all, c.data...)
		for range c.data {
			types = append(types, c.typ)
		}
	}
	return all, types
}

func TestRingKeepsOrderAndStreams(t *testing.T) {
	r := newOutputRing(16)
	r.write(guestproto.FrameStdout, []byte("abc"))
	r.write(guestproto.FrameStderr, []byte("de"))
	r.write(guestproto.FrameStdout, []byte("f"))
	snap := r.snapshot()
	if len(snap) != 3 || string(snap[0].data) != "abc" || snap[1].typ != guestproto.FrameStderr || string(snap[2].data) != "f" {
		t.Fatalf("bad snapshot %+v", snap)
	}
	if r.len() != 6 {
		t.Fatalf("len %d", r.len())
	}
}

func TestRingDropsOldest(t *testing.T) {
	r := newOutputRing(10)
	r.write(guestproto.FrameStdout, []byte("0123456789"))
	r.write(guestproto.FrameStderr, []byte("abc"))
	all, types := ringBytes(r)
	if string(all) != "3456789abc" {
		t.Fatalf("got %q", all)
	}
	if !bytes.Equal(types, []byte{1, 1, 1, 1, 1, 1, 1, 2, 2, 2}) {
		t.Fatalf("types %v", types)
	}
	// A write larger than the ring keeps only its end.
	r.write(guestproto.FrameStdout, []byte("ABCDEFGHIJKLMNOP"))
	all, _ = ringBytes(r)
	if string(all) != "GHIJKLMNOP" || r.len() != 10 {
		t.Fatalf("got %q", all)
	}
}

func TestRingSnapshotIsACopy(t *testing.T) {
	r := newOutputRing(100)
	r.write(guestproto.FrameStdout, []byte("abc"))
	snap := r.snapshot()
	snap[0].data[0] = 'X'
	r.write(guestproto.FrameStdout, []byte("d"))
	all, _ := ringBytes(r)
	if string(all) != "abcd" {
		t.Fatalf("got %q", all)
	}
}

func TestRingMatchesModel(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	r := newOutputRing(ringSize)
	var model, modelTypes []byte
	for i := 0; i < 600; i++ {
		n := rng.IntN(70000)
		if rng.IntN(10) == 0 {
			n = rng.IntN(10)
		}
		typ := byte(1 + rng.IntN(2))
		p := make([]byte, n)
		for j := range p {
			p[j] = byte(rng.Uint32())
		}
		r.write(typ, p)
		model = append(model, p...)
		for range p {
			modelTypes = append(modelTypes, typ)
		}
		if len(model) > ringSize {
			model = model[len(model)-ringSize:]
			modelTypes = modelTypes[len(modelTypes)-ringSize:]
		}
		if i%100 == 0 {
			all, types := ringBytes(r)
			if !bytes.Equal(all, model) || !bytes.Equal(types, modelTypes) {
				t.Fatalf("step %d: ring differs from the model", i)
			}
			for _, c := range r.snapshot() {
				if len(c.data) > maxChunk {
					t.Fatalf("chunk of %d bytes", len(c.data))
				}
			}
		}
	}
	if r.len() != len(model) {
		t.Fatalf("len %d, want %d", r.len(), len(model))
	}
}

// TestRingDropped checks that the output that leaves the ring and the
// output in the ring are together all the output.
func TestRingDropped(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	r := newOutputRing(5000)
	var model, dropped []byte
	r.dropped = func(p []byte) { dropped = append(dropped, p...) }
	for range 400 {
		p := make([]byte, rng.IntN(1000))
		if rng.IntN(20) == 0 {
			p = make([]byte, 4990+rng.IntN(5000))
		}
		for j := range p {
			p[j] = byte(rng.Uint32())
		}
		r.write(byte(1+rng.IntN(2)), p)
		model = append(model, p...)
		all, _ := ringBytes(r)
		if !bytes.Equal(append(bytes.Clone(dropped), all...), model) {
			t.Fatalf("after %d bytes: %d bytes left the ring, and %d are in it", len(model), len(dropped), len(all))
		}
		if r.lost != (len(dropped) > 0) {
			t.Fatalf("lost = %v with %d dropped bytes", r.lost, len(dropped))
		}
	}
}
