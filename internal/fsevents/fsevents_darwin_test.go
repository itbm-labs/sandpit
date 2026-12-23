//go:build darwin && cgo

package fsevents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// waitEvents reads the batches of w until done tells true for the events
// so far. It fails after 10 s.
func waitEvents(t *testing.T, w *Watch, what string, done func([]guestproto.FSEvent) bool) []guestproto.FSEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var all []guestproto.FSEvent
	for !done(all) {
		b, err := w.Next(ctx)
		if err != nil {
			t.Fatalf("%s: %v; events %+v", what, err, all)
		}
		all = append(all, b...)
	}
	return all
}

func hasEvent(evs []guestproto.FSEvent, p string, kinds ...string) bool {
	for _, e := range evs {
		if e.Path != p {
			continue
		}
		for _, k := range kinds {
			if e.Kind == k {
				return true
			}
		}
	}
	return false
}

func TestKernelPath(t *testing.T) {
	f, err := os.Open("/tmp")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	p, err := kernelPath(f)
	if err != nil || p != "/private/tmp" {
		t.Errorf("kernelPath(/tmp) = %q, %v", p, err)
	}
}

func TestFSEventsSource(t *testing.T) {
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dir := t.TempDir()
	streamMkdir(t, filepath.Join(dir, "node_modules"))
	streamMkdir(t, filepath.Join(dir, "keep"))
	w, err := s.Watch(Options{Roots: []Root{{Path: dir, Exclude: []string{"node_modules"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if w.Watches() != 1 || w.Limited() {
		t.Errorf("watches %d, limited %v", w.Watches(), w.Limited())
	}

	streamWrite(t, filepath.Join(dir, "f.txt"))
	waitEvents(t, w, "the write of f.txt", func(evs []guestproto.FSEvent) bool {
		return hasEvent(evs, "f.txt", guestproto.FSCreate, guestproto.FSWrite)
	})

	streamWrite(t, filepath.Join(dir, "node_modules", "x.js"))
	streamWrite(t, filepath.Join(dir, "keep", "k.txt"))
	evs := waitEvents(t, w, "the write of keep/k.txt", func(evs []guestproto.FSEvent) bool {
		return hasEvent(evs, "keep/k.txt", guestproto.FSCreate, guestproto.FSWrite)
	})
	for _, e := range evs {
		if strings.HasPrefix(e.Path, "node_modules") {
			t.Errorf("an event in an excluded folder: %+v", e)
		}
	}

	if err := os.Remove(filepath.Join(dir, "f.txt")); err != nil {
		t.Fatal(err)
	}
	waitEvents(t, w, "the remove of f.txt", func(evs []guestproto.FSEvent) bool {
		return hasEvent(evs, "f.txt", guestproto.FSRemove)
	})

	// A folder that moves into the root gives an event for its entries.
	out := t.TempDir()
	streamMkdir(t, filepath.Join(out, "m", "sub"))
	streamWrite(t, filepath.Join(out, "m", "sub", "g.txt"))
	if err := os.Rename(filepath.Join(out, "m"), filepath.Join(dir, "m")); err != nil {
		t.Fatal(err)
	}
	waitEvents(t, w, "the entries of a folder that moved in", func(evs []guestproto.FSEvent) bool {
		return hasEvent(evs, "m/sub/g.txt", guestproto.FSCreate)
	})

	// Close of the Watch, then of the Source.
	w2, err := s.Watch(Options{Roots: []Root{{Path: dir}}})
	if err != nil {
		t.Fatal(err)
	}
	w2.Close()
	if _, err := w2.Next(context.Background()); !errors.Is(err, ErrClosed) {
		t.Errorf("Next after Close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Next(context.Background()); !errors.Is(err, ErrClosed) {
		t.Errorf("Next after the Close of the Source: %v", err)
	}
	if w.Watches() != 0 {
		t.Errorf("watches %d after Close", w.Watches())
	}
	if _, err := s.Watch(Options{Roots: []Root{{Path: dir}}}); !errors.Is(err, ErrClosed) {
		t.Errorf("Watch after Close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Error(err)
	}
}
