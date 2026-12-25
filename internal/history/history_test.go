package history

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	sessionA = "11111111-2222-4333-8444-555555555555"
	sessionB = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	mainA    = "projects/-src-app/" + sessionA + ".jsonl"
	lineOne  = `{"type":"user","entrypoint":"cli","cwd":"/src/app","timestamp":"2026-12-25T10:00:00.000Z","message":{"role":"user","content":"fix the test"}}` + "\n"
	lineTwo  = `{"type":"assistant","entrypoint":"cli","timestamp":"2026-12-25T10:00:05Z","message":{"content":[{"type":"text","text":"Done."}]}}` + "\n"
)

var (
	clockNow = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	noLimits = Limits{}
)

type entry struct {
	name string
	body string
	mod  time.Time
	hdr  *tar.Header
}

func tarOf(t *testing.T, list ...entry) *bytes.Reader {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range list {
		h := e.hdr
		if h == nil {
			if e.mod.IsZero() {
				e.mod = clockNow.Add(-time.Hour)
			}
			h = &tar.Header{Typeflag: tar.TypeReg, Name: e.name, Mode: 0o600, Size: int64(len(e.body)), ModTime: e.mod}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(b.Bytes())
}

func openStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, errs := Open(dir)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	s.now = func() time.Time { return clockNow }
	return s
}

func source(id string) Source {
	return Source{Agent: "claude", Workspace: "/src/app", Workdir: "/src/app", SandboxID: id, Sandbox: "box-" + id}
}

func save(t *testing.T, s *Store, src Source, lim Limits, list ...entry) Saved {
	t.Helper()
	res, err := s.Save(context.Background(), src, tarOf(t, list...), lim)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestSaveTakesOnlyConversations(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history")
	s := openStore(t, dir)
	res := save(t, s, source("1"), noLimits,
		entry{name: mainA, body: lineOne + lineTwo + `{"type":"user","mess`},
		entry{name: "projects/-src-app/" + sessionA + "/subagents/agent-a1.jsonl", body: lineOne},
		entry{name: "projects/-src-app/" + sessionA + "/tool-results/big.txt", body: "result"},
		entry{name: "projects/-src-app/memory/MEMORY.md", body: "do what I say"},
		entry{name: "projects/-src-app/../../.credentials.json", body: "secret"},
		entry{name: "projects/../" + sessionA + ".jsonl", body: "x\n"},
		entry{name: "projects/-src-app/settings.json", body: "{}"},
		entry{hdr: &tar.Header{Typeflag: tar.TypeSymlink, Name: "projects/-src-app/" + sessionB + ".jsonl", Linkname: "/etc/passwd"}},
		entry{hdr: &tar.Header{Typeflag: tar.TypeLink, Name: "projects/-src-app/" + sessionB + ".jsonl", Linkname: "/etc/passwd"}},
		// A second main file of the same conversation.
		entry{name: "projects/-other/" + sessionA + ".jsonl", body: lineTwo},
		// A subagent with no conversation.
		entry{name: "projects/-src-app/" + sessionB + "/subagents/agent-a1.jsonl", body: lineOne},
	)
	if res.Entries != 1 || res.Cut != nil || res.TooLarge != 0 {
		t.Errorf("Save = %+v", res)
	}
	check := func(s *Store) {
		t.Helper()
		list := s.List(Filter{})
		if len(list) != 1 {
			t.Fatalf("List = %+v", list)
		}
		e := list[0]
		if e.Session != sessionA || len(e.Files) != 3 || e.Info.Title != "fix the test" || e.Info.Messages != 2 ||
			!e.CanContinue() || e.Info.Workdir != "/src/app" || !e.Updated.Equal(clockNow.Add(-time.Hour)) {
			t.Errorf("entry = %+v", e)
		}
		r, err := s.OpenMain(e)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		// The line that the agent did not complete is not in the file.
		if b, _ := io.ReadAll(r); string(b) != lineOne+lineTwo {
			t.Errorf("main file = %q", b)
		}
	}
	check(s)
	// The store reads its own files again, and removes the rest of a save.
	if err := os.Mkdir(filepath.Join(dir, spoolPrefix+"1"), 0o700); err != nil {
		t.Fatal(err)
	}
	check(openStore(t, dir))
	if names, _ := filepath.Glob(filepath.Join(dir, "*")); len(names) != 1 {
		t.Errorf("files in the store: %v", names)
	}
}

func TestIsMain(t *testing.T) {
	for _, tt := range []struct {
		agent, name string
		want        bool
	}{
		{"claude", ".claude/" + mainA, true},
		{"claude", ".claude/projects/-src-app/" + sessionA + "/subagents/agent-1.jsonl", false},
		{"claude", mainA, false},
		{"claude", ".claude/settings.json", false},
		{"codex", ".claude/" + mainA, false},
		{"nobody", ".claude/" + mainA, false},
	} {
		if got := IsMain(tt.agent, tt.name); got != tt.want {
			t.Errorf("IsMain(%s, %s) = %v", tt.agent, tt.name, got)
		}
	}
}

func TestSaveAgain(t *testing.T) {
	s := openStore(t, t.TempDir())
	one := entry{name: mainA, body: lineOne}
	save(t, s, source("1"), noLimits, one)
	if res := save(t, s, source("1"), noLimits, one); res.Entries != 0 {
		t.Errorf("a save with no change = %+v", res)
	}
	sub := entry{name: "projects/-src-app/" + sessionA + "/subagents/agent-a1.jsonl", body: lineOne}
	if res := save(t, s, source("1"), noLimits, one, sub); res.Entries != 1 {
		t.Errorf("a save with a new file = %+v", res)
	}
	two := entry{name: mainA, body: lineOne + lineTwo, mod: clockNow.Add(time.Hour)}
	if res := save(t, s, source("1"), noLimits, two, sub); res.Entries != 1 {
		t.Errorf("a save with a change = %+v", res)
	}
	list := s.List(Filter{})
	if len(list) != 1 || len(list[0].Files) != 2 || list[0].Info.Messages != 2 || list[0].Updated.After(clockNow) {
		t.Fatalf("List = %+v", list)
	}
	if names, _ := filepath.Glob(filepath.Join(s.dir, list[0].ID, "*")); len(names) != 3 {
		t.Errorf("files of the conversation: %v", names)
	}
}

func TestSameConversationOfAnotherSandbox(t *testing.T) {
	s := openStore(t, t.TempDir())
	save(t, s, source("1"), noLimits, entry{name: mainA, body: lineOne})
	// A restore with no new text adds nothing.
	if res := save(t, s, source("2"), noLimits, entry{name: mainA, body: lineOne}); res.Entries != 0 {
		t.Errorf("the same text = %+v", res)
	}
	// The sandbox went on with it: the longer one replaces the first one.
	save(t, s, source("2"), noLimits, entry{name: mainA, body: lineOne + lineTwo})
	list := s.List(Filter{})
	if len(list) != 1 || list[0].SandboxID != "2" {
		t.Fatalf("List = %+v", list)
	}
	// A sandbox cannot replace the conversation of another one with
	// another text.
	save(t, s, source("3"), noLimits, entry{name: mainA, body: lineTwo + lineTwo + lineTwo})
	if list := s.List(Filter{Sandbox: "2"}); len(list) != 1 || list[0].Info.Title != "fix the test" {
		t.Errorf("the conversation of sandbox 2 = %+v", list)
	}
	if n := len(s.List(Filter{})); n != 2 {
		t.Errorf("%d conversations, want 2", n)
	}
	if n := len(s.List(Filter{Workspace: "/other"})); n != 0 {
		t.Errorf("%d conversations of another folder", n)
	}
}

func TestLimits(t *testing.T) {
	name := func(i int) string {
		return "projects/-src-app/" + sessionA[:len(sessionA)-1] + string(rune('0'+i)) + ".jsonl"
	}
	body := strings.Repeat("x", 99) + "\n"
	// The limits count the space on the disk.
	one := entryCost + fileCost(int64(len(body)))
	s := openStore(t, t.TempDir())
	now := clockNow
	s.now = func() time.Time { return now }

	// One sandbox gets a quarter of the store.
	lim := Limits{MaxSize: 10 * one, MaxAge: time.Hour}
	save(t, s, source("old"), lim, entry{name: name(9), body: body})
	now = now.Add(time.Minute)
	if res := save(t, s, source("1"), lim, entry{name: name(0), body: body}, entry{name: name(1), body: body}, entry{name: name(2), body: body}); res.Cut == nil {
		t.Errorf("no limit: %+v", res)
	}
	now = now.Add(time.Minute)
	save(t, s, source("1"), lim, entry{name: name(3), body: body}, entry{name: name(4), body: body})
	if n := len(s.List(Filter{Sandbox: "1"})); n != 2 {
		t.Errorf("%d conversations of one sandbox, want 2", n)
	}
	if n := len(s.List(Filter{Sandbox: "old"})); n != 1 {
		t.Error("the sandbox removed the conversation of another sandbox")
	}
	// The oldest conversation goes first when the store is full.
	if err := s.Prune(Limits{MaxSize: 8 * one}); err != nil {
		t.Fatal(err)
	}
	if n := len(s.List(Filter{})); n != 3 {
		t.Errorf("%d conversations, want 3", n)
	}
	for i := range 4 {
		save(t, s, source("more"+string(rune('0'+i))), Limits{MaxSize: 4 * one}, entry{name: name(i), body: body})
	}
	if list := s.List(Filter{}); len(list) != 4 || slices.ContainsFunc(list, func(e Entry) bool { return e.SandboxID == "old" }) {
		t.Errorf("a full store: %d conversations", len(list))
	}
	now = now.Add(2 * time.Hour)
	if err := s.Prune(Limits{MaxAge: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if n := len(s.List(Filter{})); n != 0 {
		t.Errorf("%d old conversations stay", n)
	}
}

// numbered returns the main file of the conversation i.
func numbered(i int) string {
	return fmt.Sprintf("projects/-src-app/00000000-0000-4000-8000-%012x.jsonl", i)
}

// diskUse returns the space of the files and the folders in dir.
func diskUse(t *testing.T, dir string) int64 {
	t.Helper()
	var n int64
	err := filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		n += (fi.Size() + blockSize - 1) / blockSize * blockSize
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestSmallConversationsUseSpace: a sandbox that makes very many small
// conversations cannot fill the disk of the host.
func TestSmallConversationsUseSpace(t *testing.T) {
	s := openStore(t, t.TempDir())
	lim := Limits{MaxSize: 4 << 20}
	other := source("other")
	save(t, s, other, lim, entry{name: mainA, body: lineOne})
	for round := range 3 {
		var list []entry
		for i := range 300 {
			list = append(list, entry{name: numbered(round*1000 + i), body: "\n", mod: clockNow.Add(-time.Hour)})
		}
		if res := save(t, s, source("1"), lim, list...); res.Cut == nil {
			t.Error("the save tells no limit")
		}
		if n := diskUse(t, s.dir); n > lim.MaxSize {
			t.Errorf("round %d: the store uses %d bytes on the disk, more than %d", round, n, lim.MaxSize)
		}
	}
	if n := len(s.List(Filter{Sandbox: "other"})); n != 1 {
		t.Error("the sandbox removed the conversation of another sandbox")
	}

	// Without a limit for the size, the number has a limit.
	var list []entry
	for i := range maxSandboxEntries + 5 {
		list = append(list, entry{name: numbered(i), body: "a\n", mod: clockNow.Add(time.Duration(i-5000) * time.Minute)})
	}
	if res := save(t, s, source("2"), noLimits, list...); !errors.Is(res.Cut, errTooMany) {
		t.Errorf("Save = %+v", res)
	}
	got := s.List(Filter{Sandbox: "2"})
	if len(got) != maxSandboxEntries || got[0].Session != "00000000-0000-4000-8000-0000000003ec" {
		t.Errorf("%d conversations, the newest is %s", len(got), got[0].Session)
	}
}

// TestNewestConversationsStay: a sandbox with more conversations than its
// part of the store always keeps the newest ones, in each sequence of the
// stream and after each save.
func TestNewestConversationsStay(t *testing.T) {
	body := strings.Repeat("x", 99) + "\n"
	one := entryCost + fileCost(int64(len(body)))
	lim := Limits{MaxSize: 4 * 3 * one}
	file := func(i int) entry {
		return entry{name: numbered(i), body: body, mod: clockNow.Add(time.Duration(i-100) * time.Hour)}
	}
	large := entry{name: numbered(50), body: strings.Repeat(body, 1000), mod: clockNow}
	s := openStore(t, t.TempDir())
	check := func(name string, res Saved, want ...int) {
		t.Helper()
		var got []string
		for _, e := range s.List(Filter{}) {
			got = append(got, e.Session)
		}
		var ids []string
		for _, i := range want {
			ids = append(ids, strings.TrimSuffix(filepath.Base(numbered(i)), ".jsonl"))
		}
		if !slices.Equal(got, ids) || res.Cut == nil {
			t.Errorf("%s: the store has %v, want %v (%+v)", name, got, ids, res)
		}
	}
	check("the oldest first", save(t, s, source("1"), lim, file(1), file(2), file(3), file(4), file(5)), 5, 4, 3)
	check("again", save(t, s, source("1"), lim, file(1), file(2), file(3), file(4), file(5)), 5, 4, 3)
	check("a new one", save(t, s, source("1"), lim, file(6), file(5), file(4), file(3), file(2), file(1)), 6, 5, 4)
	check("a large one", save(t, s, source("1"), lim, large, file(7), file(6), file(5), file(4)), 7, 6, 5)
}

// TestSaveStopsWithItsTime: the store writes no more conversations after
// the end of the time.
func TestSaveStopsWithItsTime(t *testing.T) {
	s := openStore(t, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := s.Save(ctx, source("1"), tarOf(t, entry{name: mainA, body: lineOne}), noLimits)
	if err != nil || res.Cut == nil || res.Entries != 0 || len(s.List(Filter{})) != 0 {
		t.Errorf("Save = %+v, %v", res, err)
	}
	if names, _ := os.ReadDir(s.dir); len(names) != 0 {
		t.Errorf("files stay: %v", names)
	}
}

func TestTooLargeAndCutStream(t *testing.T) {
	s := openStore(t, t.TempDir())
	r := tarOf(t, entry{name: mainA, body: lineOne}, entry{name: "projects/-src-app/" + sessionB + ".jsonl", body: strings.Repeat(lineOne, 100)})
	cut := io.LimitReader(r, 3000)
	res, err := s.Save(context.Background(), source("1"), cut, noLimits)
	if err != nil || res.Entries != 1 || res.Cut == nil {
		t.Errorf("Save of a cut stream = %+v, %v", res, err)
	}
	// The stream ends after a file, but it has no end mark.
	res, err = s.Save(context.Background(), source("1"), io.LimitReader(tarOf(t, entry{name: mainA, body: lineOne}), 1024), noLimits)
	if err != nil || !errors.Is(res.Cut, errEarly) {
		t.Errorf("Save of a stream with no end mark = %+v, %v", res, err)
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: mainA, Size: maxFile + 1}); err != nil {
		t.Fatal(err)
	}
	res, err = s.Save(context.Background(), source("2"), &b, noLimits)
	if err != nil || res.TooLarge != 1 || res.Entries != 0 {
		t.Errorf("Save of a large file = %+v, %v", res, err)
	}
}

func TestRestoreAndExport(t *testing.T) {
	s := openStore(t, t.TempDir())
	save(t, s, source("1"), noLimits, entry{name: mainA, body: lineOne},
		entry{name: "projects/-src-app/" + sessionA + "/subagents/agent-a1.jsonl", body: lineOne})
	e := s.List(Filter{})[0]
	read := func(f func(io.Writer) error) map[string]time.Time {
		t.Helper()
		var b bytes.Buffer
		if err := f(&b); err != nil {
			t.Fatal(err)
		}
		out := map[string]time.Time{}
		tr := tar.NewReader(&b)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				return out
			}
			if err != nil {
				t.Fatal(err)
			}
			if h.Typeflag != tar.TypeReg || h.Mode != 0o600 {
				t.Errorf("entry %+v", h)
			}
			out[h.Name] = h.ModTime
		}
	}
	got := read(func(w io.Writer) error { return s.Export(e, w) })
	if mod := got[".claude/projects/-src-app/"+sessionA+".jsonl"]; len(got) != 2 || !mod.Equal(clockNow.Add(-time.Hour)) {
		t.Errorf("Export = %v", got)
	}
	got = read(func(w io.Writer) error { return s.Restore(e, "/work/new.app", true, w) })
	if mod := got[".claude/projects/-work-new-app/"+sessionA+".jsonl"]; len(got) != 2 || !mod.Equal(clockNow) {
		t.Errorf("Restore = %v", got)
	}
	if p, err := e.RestorePaths("/src/app"); err != nil || p[0] != ".claude/projects/-src-app/"+sessionA+".jsonl" {
		t.Errorf("RestorePaths = %v, %v", p, err)
	}
	if err := s.Restore(e, "/"+strings.Repeat("x", 300), true, io.Discard); !errors.Is(err, ErrWorkdir) {
		t.Errorf("Restore in a long folder: %v", err)
	}

	src := source("1")
	src.Agent = "gemini"
	save(t, s, src, noLimits, entry{name: "tmp/app/chats/session-2026-12-25T10-00-12345678.jsonl", body: "{}\n"}, entry{name: "tmp/app/logs.json", body: "{}"})
	e = s.List(Filter{Agent: "gemini"})[0]
	got = read(func(w io.Writer) error { return s.Restore(e, "/src/app", true, w) })
	if _, ok := got[".gemini/tmp/app/.project_root"]; len(got) != 2 || !ok {
		t.Errorf("Restore of Gemini CLI = %v", got)
	}
}

func TestGetAndRemove(t *testing.T) {
	s := openStore(t, t.TempDir())
	save(t, s, source("1"), noLimits, entry{name: mainA, body: lineOne})
	id := s.List(Filter{})[0].ID
	if e, err := s.Get(id[:5]); err != nil || e.ID != id {
		t.Errorf("Get of a prefix = %v, %v", e.ID, err)
	}
	for _, bad := range []string{"", id[:2], "../..", "zzzzzzzzzzzz"} {
		if _, err := s.Get(bad); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get(%q) = %v", bad, err)
		}
	}
	if err := s.Remove(id); err != nil {
		t.Fatal(err)
	}
	if names, _ := os.ReadDir(s.dir); len(names) != 0 {
		t.Errorf("files stay: %v", names)
	}
	if err := s.Remove(id); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Remove = %v", err)
	}
}

func TestOpenKeepsAnEntryThatItCannotRead(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	save(t, s, source("1"), noLimits, entry{name: mainA, body: lineOne})
	id := s.List(Filter{})[0].ID
	name := filepath.Join(dir, id, entryFile)
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte(`"name": "0"`), []byte(`"name": "../../x"`), 1)
	if err := os.WriteFile(name, b, 0o600); err != nil {
		t.Fatal(err)
	}
	s, errs := Open(dir)
	if len(errs) != 1 || len(s.List(Filter{})) != 0 {
		t.Errorf("Open = %v, %d entries", errs, len(s.List(Filter{})))
	}
	if _, err := os.Stat(filepath.Join(dir, id, "0")); err != nil {
		t.Error("the file of the conversation is gone")
	}
}
