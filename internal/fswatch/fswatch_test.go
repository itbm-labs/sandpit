package fswatch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

// inTime runs fn and fails the test when it does not end.
func inTime(t *testing.T, what string, fn func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s does not end", what)
	}
}

// Add and Remove must work while many events wait. With fsnotify alone,
// they block for ever on Windows.
func TestAddWithManyEvents(t *testing.T) {
	dir, second := t.TempDir(), t.TempDir()
	w, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.Add(dir); err != nil {
		t.Fatal(err)
	}
	const files = 300
	for i := range files {
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	inTime(t, "Add", func() error { return w.Add(second) })
	if l := w.List(); len(l) != 2 || !slices.Contains(l, second) {
		t.Errorf("List = %q", l)
	}
	inTime(t, "Remove", func() error { return w.Remove(second) })
	if l := w.List(); !slices.Equal(l, []string{dir}) {
		t.Errorf("List after Remove = %q", l)
	}

	last := filepath.Join(dir, strconv.Itoa(files-1))
	timeout := time.After(10 * time.Second)
	for {
		select {
		case <-w.Wake():
		case <-timeout:
			t.Fatalf("no event for %s", last)
		}
		names, err := w.Take()
		// An overflow in the kernel is allowed: the caller then checks all.
		if err != nil || slices.Contains(names, last) {
			return
		}
	}
}

func TestTakeLimit(t *testing.T) {
	w := &Watcher{wake: make(chan struct{}, 1), names: map[string]struct{}{}}
	for i := range maxNames {
		w.add(fmt.Sprint(i), nil)
	}
	w.add("0", nil) // A name that it has already.
	names, err := w.Take()
	if len(names) != maxNames || err != nil {
		t.Fatalf("%d names, %v", len(names), err)
	}
	for i := range maxNames + 1 {
		w.add(fmt.Sprint(i), nil)
	}
	if names, err := w.Take(); len(names) != maxNames || !errors.Is(err, ErrTooMany) {
		t.Fatalf("%d names, %v", len(names), err)
	}
	if names, err := w.Take(); len(names) != 0 || err != nil {
		t.Fatalf("second Take: %q, %v", names, err)
	}
}

func TestNil(t *testing.T) {
	var w *Watcher
	names, err := w.Take()
	if w.Wake() != nil || w.Add("x") != nil || w.Remove("x") != nil || w.List() != nil || names != nil || err != nil || w.Close() != nil {
		t.Error("a nil Watcher does something")
	}
}
