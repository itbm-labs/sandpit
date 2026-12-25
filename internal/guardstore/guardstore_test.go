package guardstore

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var web = Sandbox{ID: "id-web", Name: "web"}

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func hook(path, content string) (Alert, Contents) {
	return Alert{Kind: "git-hook-restored", Path: path, File: filepath.Base(path), Message: "removed " + path,
		Old: &Copy{Mode: 0o755, Size: int64(len(content)), SHA256: fmt.Sprintf("%x", content)}}, Contents{Old: []byte(content)}
}

// The copy and the index are on the disk when Keep returns, and another
// process reads them.
func TestKeepAndReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "guard")
	s := open(t, dir)
	a, c := hook("/repo/.git/hooks/pre-push", "#!/bin/sh\necho mine\n")
	got, err := s.Keep(web, a, c)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateOpen || got.Count != 1 || got.Sandbox != "web" || !validID(got.ID) {
		t.Fatalf("Keep = %+v", got)
	}
	fi, err := os.Stat(s.CopyPath(got))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o111 != 0 {
		t.Fatalf("the copy has the mode %v: a program can run it", fi.Mode())
	}

	s = open(t, dir)
	b, cs, err := s.Contents(got.ID)
	if err != nil || string(cs.Old) != string(c.Old) || cs.New != nil || b.Message != a.Message {
		t.Fatalf("Contents = %+v %q %v", b, cs.Old, err)
	}
	if err := s.Remove(got.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, got.ID)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the copy stays after Remove: %v", err)
	}
	if _, err := s.Get(got.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Remove: %v", err)
	}
	if _, _, err := open(t, dir).Contents("../../etc"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Contents of a bad ID: %v", err)
	}
}

// The same change again is the same alert, and the user sees it again. A
// closed alert does not hide a new one.
func TestRepeats(t *testing.T) {
	s := open(t, t.TempDir())
	now := time.Now()
	s.now = func() time.Time { return now }
	a, c := hook("/repo/.git/hooks/pre-push", "x")
	first, _ := s.Keep(web, a, c)
	if got := s.TakeUnseen(web.ID); len(got) != 1 {
		t.Fatalf("TakeUnseen = %+v", got)
	}
	if got := s.TakeUnseen(web.ID); len(got) != 0 {
		t.Fatalf("the second TakeUnseen = %+v", got)
	}
	now = now.Add(time.Minute)
	again, err := s.Keep(web, a, c)
	if err != nil || again.ID != first.ID || again.Count != 2 || !again.LastAt.After(first.LastAt) || again.Seen {
		t.Fatalf("Keep again = %+v %v", again, err)
	}
	other, c2 := hook("/repo/.git/hooks/pre-push", "y")
	if got, _ := s.Keep(web, other, c2); got.ID == first.ID {
		t.Fatal("another content is the same alert")
	}
	if got, _ := s.Keep(Sandbox{ID: "id-2", Name: "two"}, a, c); got.ID == first.ID {
		t.Fatal("another sandbox has the same alert")
	}
	if _, err := s.Update(first.ID, func(a *Alert) { a.State = StateRestored }); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Keep(web, a, c); got.ID == first.ID {
		t.Fatal("a closed alert counts a new one")
	}
	if got := s.List(web.ID, false); len(got) != 2 {
		t.Fatalf("List = %d alerts, want 2", len(got))
	}
	if got := s.List(web.ID, true); len(got) != 3 {
		t.Fatalf("List with closed = %d alerts, want 3", len(got))
	}
	if got := s.List("", true); len(got) != 4 {
		t.Fatalf("List of all = %d alerts, want 4", len(got))
	}
}

// Alerts that only repeat do not write the index each time.
func TestRepeatsWriteSeldom(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	now := time.Now()
	s.now = func() time.Time { return now }
	a, c := hook("/repo/.git/hooks/pre-push", "x")
	got, _ := s.Keep(web, a, c)
	for range 5 {
		_, _ = s.Keep(web, a, c)
	}
	if n := open(t, dir).List("", true)[0].Count; n != 1 {
		t.Fatalf("count on the disk = %d, want 1", n)
	}
	now = now.Add(saveInterval)
	_, _ = s.Keep(web, a, c)
	if n := open(t, dir).List("", true)[0].Count; n != 7 {
		t.Fatalf("count on the disk after the interval = %d, want 7", n)
	}
	_, _ = s.Keep(web, a, c)
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if b, _ := open(t, dir).Get(got.ID); b.Count != 8 {
		t.Fatalf("count on the disk after Flush = %d, want 8", b.Count)
	}
}

// A sandbox cannot fill the disk, and it cannot push the copies of the user
// out of the store.
func TestLimits(t *testing.T) {
	s := open(t, t.TempDir())
	big := bytes.Repeat([]byte("a"), maxBytes/4)
	var ids []string
	for i := range 4 {
		a, _ := hook(fmt.Sprintf("/repo/.git/hooks/h%d", i), "")
		a.Old.Size = int64(len(big))
		got, err := s.Keep(web, a, Contents{Old: big})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, got.ID)
	}
	a, c := hook("/repo/.git/hooks/more", "x")
	if _, err := s.Keep(web, a, c); !errors.Is(err, ErrFull) {
		t.Fatalf("Keep over the limit: %v", err)
	}
	if _, err := s.Keep(Sandbox{ID: "id-2", Name: "two"}, a, c); err != nil {
		t.Fatalf("Keep for another sandbox: %v", err)
	}
	// A closed alert makes room.
	_, _ = s.Update(ids[2], func(a *Alert) { a.State = StateAccepted })
	if _, err := s.Keep(web, a, c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ids[2]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the closed alert stays: %v", err)
	}
	if _, err := s.Get(ids[0]); err != nil {
		t.Fatalf("an open alert is gone: %v", err)
	}

	s = open(t, t.TempDir())
	for i := range MaxAlerts {
		if _, err := s.Keep(web, Alert{Kind: "git-config", Path: "/c", Key: fmt.Sprint(i)}, Contents{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Keep(web, Alert{Kind: "git-config", Path: "/c", Key: "x"}, Contents{}); !errors.Is(err, ErrFull) {
		t.Fatalf("alert %d: %v", MaxAlerts+1, err)
	}
	long, err := s.Keep(Sandbox{ID: "id-3"}, Alert{Path: strings.Repeat("ä", maxName), Message: strings.Repeat("m", 2*maxText)}, Contents{})
	if err != nil || len(long.Path) > maxName || len(long.Message) > maxText {
		t.Fatalf("a long alert has %d and %d bytes: %v", len(long.Path), len(long.Message), err)
	}
}

// A removed sandbox leaves only the alerts with a copy.
func TestSandboxRemovedAndPrune(t *testing.T) {
	s := open(t, t.TempDir())
	now := time.Now()
	s.now = func() time.Time { return now }
	a, c := hook("/repo/.git/hooks/pre-push", "x")
	kept, _ := s.Keep(web, a, c)
	link, _ := s.Keep(web, Alert{Path: "/repo/.git/hooks/l", Old: &Copy{Mode: uint32(fs.ModeSymlink), Target: "../x"}}, Contents{})
	moved, _ := s.Keep(web, Alert{Path: "/repo/.git/hooks", Moved: "/repo/.git/sandpit-quarantine-hooks-1"}, Contents{})
	gone, _ := s.Keep(web, Alert{Path: "/repo/.git/config", Key: "core.fsmonitor"}, Contents{})
	s.SandboxRemoved(web.ID)
	for id, want := range map[string]bool{kept.ID: true, link.ID: true, moved.ID: true, gone.ID: false} {
		if _, err := s.Get(id); (err == nil) != want {
			t.Errorf("alert %s after the remove: %v, want %v", id, err, want)
		}
	}
	_, _ = s.Update(kept.ID, func(a *Alert) { a.State = StateAccepted })
	s.Prune()
	if _, err := s.Get(kept.ID); err != nil {
		t.Fatalf("Prune removed a new alert: %v", err)
	}
	now = now.Add(closedAge + time.Hour)
	s.Prune()
	if _, err := s.Get(kept.ID); err == nil {
		t.Fatal("Prune did not remove a closed alert")
	}
	if _, err := s.Get(link.ID); err != nil {
		t.Fatalf("Prune removed an open alert: %v", err)
	}
}

// A broken index does not stop the daemon, and the copies stay.
func TestBadIndex(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	a, c := hook("/repo/.git/hooks/pre-push", "x")
	got, _ := s.Keep(web, a, c)
	if err := os.WriteFile(filepath.Join(dir, indexFile), []byte(`{"alerts": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err == nil || s == nil {
		t.Fatalf("Open = %v %v", s, err)
	}
	if _, err := s.Keep(web, a, c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, got.ID, oldFile)); err != nil {
		t.Fatalf("the copy is gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, indexFile+".bad")); err != nil {
		t.Fatal(err)
	}
	// An alert with a bad ID is not used: the ID is a folder name.
	if err := os.WriteFile(filepath.Join(dir, indexFile), []byte(`{"version":1,"alerts":[null,{"id":"../x","state":"open"},{"id":"g-0000000g","state":"open"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := open(t, dir).List("", true); len(got) != 0 {
		t.Fatalf("List = %+v", got)
	}
}

// The results share no memory with the store: a client reads them while a
// guard updates the alert.
func TestResultsAreCopies(t *testing.T) {
	s := open(t, t.TempDir())
	details := []string{"one"}
	a := Alert{Kind: "host-file", Path: "/w/a", Details: details, Old: &Copy{Mode: 0o644, Target: "t"}, New: &Copy{Missing: true}}
	kept, err := s.Keep(Sandbox{ID: "1", Name: "one"}, a, Contents{Old: []byte("x")})
	if err != nil {
		t.Fatal(err)
	}
	details[0], a.Old.Target = "caller", "caller"
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 50 {
			if _, err := s.Update(kept.ID, func(a *Alert) { a.Details[0], a.Old.Target, a.New.Size = fmt.Sprint(i), fmt.Sprint(i), int64(i) }); err != nil {
				t.Error(err)
			}
		}
	}()
	read := func(a Alert) {
		if a.Details[0] == "caller" || a.Old.Target == "caller" || a.New.Size < 0 {
			t.Errorf("the store shares the memory of its caller: %+v", a)
		}
		a.Details[0], a.Old.Target, a.New.Size = "reader", "reader", 1000
	}
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		for _, a := range s.List("", true) {
			read(a)
		}
		got, err := s.Get(kept.ID)
		if err != nil {
			t.Fatal(err)
		}
		read(got)
		if got, _, err = s.Contents(kept.ID); err != nil {
			t.Fatal(err)
		}
		read(got)
		for _, a := range s.TakeUnseen("1") {
			read(a)
		}
	}
	if got, _ := s.Get(kept.ID); got.Details[0] != "49" || got.Old.Target != "49" || got.New.Size != 49 {
		t.Errorf("a reader changed the store: %+v, %+v, %+v", got.Details, got.Old, got.New)
	}
}
