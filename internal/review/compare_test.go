package review

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// want is an expected change.
type want struct {
	path     string
	kind     Kind
	refused  string
	conflict string
	notes    []string
}

// checkChanges compares the changes of d with w, in order.
func checkChanges(t *testing.T, d *Diff, w []want) {
	t.Helper()
	var got []want
	for _, c := range d.Changes {
		got = append(got, want{path: c.Path, kind: c.Kind, refused: c.Refused, conflict: c.Conflict, notes: c.Notes})
	}
	if len(got) == 0 && len(w) == 0 {
		return
	}
	if !reflect.DeepEqual(got, w) {
		t.Errorf("changes:\n got %+v\nwant %+v", got, w)
	}
}

func TestCompareKinds(t *testing.T) {
	needUnix(t)
	tests := []struct {
		name   string
		host   func(h *host)
		upper  func(u *upper)
		opts   CompareOptions
		want   []want
		hidden int
	}{
		{
			name:  "added file",
			host:  func(h *host) {},
			upper: func(u *upper) { u.file("a.txt", "new\n", 0o644) },
			want:  []want{{path: "a.txt", kind: KindAdded}},
		},
		{
			name:  "added folder with a file",
			host:  func(h *host) {},
			upper: func(u *upper) { u.dir("d", 0o755).file("d/x", "x\n", 0o644) },
			want:  []want{{path: "d", kind: KindAdded}, {path: "d/x", kind: KindAdded}},
		},
		{
			name:  "modified size",
			host:  func(h *host) { h.file("a.txt", "old\n", 0o644) },
			upper: func(u *upper) { u.file("a.txt", "longer\n", 0o644) },
			want:  []want{{path: "a.txt", kind: KindModified}},
		},
		{
			name:  "modified same size",
			host:  func(h *host) { h.file("a.txt", "abc\n", 0o644) },
			upper: func(u *upper) { u.file("a.txt", "xyz\n", 0o644) },
			want:  []want{{path: "a.txt", kind: KindModified}},
		},
		{
			name:   "copy-up with no change is hidden",
			host:   func(h *host) { h.mkdir("d", 0o755).file("d/a", "same\n", 0o644) },
			upper:  func(u *upper) { u.dir("d", 0o755).file("d/a", "same\n", 0o644) },
			hidden: 2,
		},
		{
			name: "file with no SHA-256 is a change",
			host: func(h *host) { h.file("a", "same\n", 0o644) },
			upper: func(u *upper) {
				u.add(guestproto.ReviewEntry{Path: "a", Type: guestproto.ReviewFile, Mode: 0o644, Size: 5, Since: future})
			},
			want: []want{{path: "a", kind: KindModified}},
		},
		{
			name:  "mode only",
			host:  func(h *host) { h.file("a", "same\n", 0o644) },
			upper: func(u *upper) { u.file("a", "same\n", 0o600) },
			want:  []want{{path: "a", kind: KindModified, notes: []string{NoteMode}}},
		},
		{
			name:  "chmod +x",
			host:  func(h *host) { h.file("run.sh", "echo\n", 0o644) },
			upper: func(u *upper) { u.file("run.sh", "echo\n", 0o755) },
			want:  []want{{path: "run.sh", kind: KindModified, notes: []string{NoteMode, NoteExecutable}}},
		},
		{
			name:  "new executable file",
			host:  func(h *host) {},
			upper: func(u *upper) { u.file("run.sh", "echo\n", 0o700) },
			want:  []want{{path: "run.sh", kind: KindAdded, notes: []string{NoteExecutable}}},
		},
		{
			name:  "setuid",
			host:  func(h *host) {},
			upper: func(u *upper) { u.file("su", "x", 0o4755) },
			want:  []want{{path: "su", kind: KindAdded, notes: []string{NoteExecutable, NoteSetuidDropped}}},
		},
		{
			name:  "folder mode",
			host:  func(h *host) { h.mkdir("d", 0o755) },
			upper: func(u *upper) { u.dir("d", 0o700) },
			want:  []want{{path: "d", kind: KindModified, notes: []string{NoteMode}}},
		},
		{
			name:  "whiteout of a file",
			host:  func(h *host) { h.file("gone", "x\n", 0o644) },
			upper: func(u *upper) { u.whiteout("gone") },
			want:  []want{{path: "gone", kind: KindDeleted}},
		},
		{
			name:   "whiteout of nothing",
			host:   func(h *host) {},
			upper:  func(u *upper) { u.whiteout("gone") },
			hidden: 1,
		},
		{
			name: "whiteout of a folder",
			host: func(h *host) {
				h.mkdir("d/e", 0o755).file("d/a", "a", 0o644).file("d/e/b", "b", 0o644).link("d/l", "a")
			},
			upper: func(u *upper) { u.whiteout("d") },
			want: []want{
				{path: "d", kind: KindDeleted},
				{path: "d/a", kind: KindDeleted},
				{path: "d/e", kind: KindDeleted},
				{path: "d/e/b", kind: KindDeleted},
				{path: "d/l", kind: KindDeleted},
			},
		},
		{
			name: "opaque folder",
			host: func(h *host) {
				h.mkdir("d/sub", 0o755).file("d/keep", "k\n", 0o644).file("d/gone", "g\n", 0o644).file("d/sub/x", "x\n", 0o644)
			},
			upper: func(u *upper) {
				u.opaque("d", 0o755).file("d/keep", "k\n", 0o644).dir("d/sub", 0o755).file("d/new", "n\n", 0o644)
			},
			want: []want{
				{path: "d/gone", kind: KindDeleted},
				{path: "d/new", kind: KindAdded},
				{path: "d/sub/x", kind: KindDeleted},
			},
			hidden: 3,
		},
		{
			name: "folder that is not opaque keeps the host entries",
			host: func(h *host) {
				h.mkdir("d", 0o755).file("d/host", "h\n", 0o644)
			},
			upper:  func(u *upper) { u.dir("d", 0o755).file("d/new", "n\n", 0o644) },
			want:   []want{{path: "d/new", kind: KindAdded}},
			hidden: 1,
		},
		{
			name:  "file became a folder",
			host:  func(h *host) { h.file("p", "file\n", 0o644) },
			upper: func(u *upper) { u.opaque("p", 0o755).file("p/x", "x\n", 0o644) },
			want:  []want{{path: "p", kind: KindTypeChanged}, {path: "p/x", kind: KindAdded}},
		},
		{
			name:  "folder became a file",
			host:  func(h *host) { h.mkdir("p", 0o755).file("p/x", "x\n", 0o644) },
			upper: func(u *upper) { u.file("p", "file\n", 0o644) },
			want:  []want{{path: "p", kind: KindTypeChanged}, {path: "p/x", kind: KindDeleted}},
		},
		{
			name:  "file became a link",
			host:  func(h *host) { h.file("p", "file\n", 0o644) },
			upper: func(u *upper) { u.link("p", "other") },
			want:  []want{{path: "p", kind: KindTypeChanged}},
		},
		{
			name:   "same link",
			host:   func(h *host) { h.link("l", "target") },
			upper:  func(u *upper) { u.link("l", "target") },
			hidden: 1,
		},
		{
			name:  "changed link",
			host:  func(h *host) { h.link("l", "target") },
			upper: func(u *upper) { u.link("l", "other") },
			want:  []want{{path: "l", kind: KindModified}},
		},
		{
			name: "host link in a parent is not followed",
			host: func(h *host) {
				h.mkdir("real", 0o755).file("real/f", "host\n", 0o644).link("lnk", "real")
			},
			upper: func(u *upper) { u.opaque("lnk", 0o755).file("lnk/f", "host\n", 0o644) },
			want:  []want{{path: "lnk", kind: KindTypeChanged}, {path: "lnk/f", kind: KindAdded}},
		},
		{
			name: "skip paths",
			host: func(h *host) {
				h.mkdir("d/node_modules", 0o755).file("d/node_modules/m", "m", 0o644).file("d/a", "a", 0o644)
			},
			upper: func(u *upper) {
				u.whiteout("d").dir("cache", 0o755).file("cache/x", "x", 0o644)
			},
			opts: CompareOptions{Skip: []string{"/d/node_modules/", "cache"}},
			want: []want{{path: "d", kind: KindDeleted}, {path: "d/a", kind: KindDeleted}},
		},
		{
			name: "path filter",
			host: func(h *host) {
				h.mkdir("src", 0o755).file("src/same", "s", 0o644).mkdir("old", 0o755).file("old/x", "x", 0o644)
			},
			upper: func(u *upper) {
				u.dir("src", 0o755).file("src/same", "s", 0o644).file("src/a", "a", 0o644).file("top", "t", 0o644).whiteout("old")
			},
			opts:   CompareOptions{Paths: []string{"src/", "old/x"}},
			want:   []want{{path: "old/x", kind: KindDeleted}, {path: "src/a", kind: KindAdded}},
			hidden: 2,
		},
		{
			name:  "path filter dot",
			host:  func(h *host) {},
			upper: func(u *upper) { u.file("a", "a", 0o644) },
			opts:  CompareOptions{Paths: []string{"."}},
			want:  []want{{path: "a", kind: KindAdded}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHost(t)
			tt.host(h)
			u := newUpper()
			tt.upper(u)
			d := compare(t, h, u, tt.opts)
			checkChanges(t, d, tt.want)
			if d.Hidden != tt.hidden {
				t.Errorf("Hidden = %d, want %d", d.Hidden, tt.hidden)
			}
			if d.Truncated || len(d.Warnings) > 0 {
				t.Errorf("Truncated = %v, Warnings = %q", d.Truncated, d.Warnings)
			}
		})
	}
}

func TestCompareRefusals(t *testing.T) {
	needUnix(t)
	outside := t.TempDir()
	tests := []struct {
		name  string
		host  func(h *host)
		upper func(u *upper)
		want  []want
	}{
		{
			name:  "absolute link",
			upper: func(u *upper) { u.link("l", "/etc/passwd") },
			want:  []want{{path: "l", kind: KindAdded, refused: refusedLinkAbs}},
		},
		{
			name:  "link out of the workspace",
			upper: func(u *upper) { u.dir("d", 0o755).link("d/l", "../../x") },
			want:  []want{{path: "d", kind: KindAdded}, {path: "d/l", kind: KindAdded, refused: refusedLinkOut}},
		},
		{
			name:  "link up to the workspace is good",
			upper: func(u *upper) { u.dir("d", 0o755).link("d/l", "../x").link("top", ".") },
			want:  []want{{path: "d", kind: KindAdded}, {path: "d/l", kind: KindAdded}, {path: "top", kind: KindAdded}},
		},
		{
			name:  "link with dots after a name",
			upper: func(u *upper) { u.link("l", "a/../b") },
			want:  []want{{path: "l", kind: KindAdded, refused: refusedLinkDots}},
		},
		{
			name:  "link with a backslash",
			upper: func(u *upper) { u.link("l", `a\b`) },
			want:  []want{{path: "l", kind: KindAdded, refused: refusedLinkAbs}},
		},
		{
			name:  "link through a host link out of the workspace",
			host:  func(h *host) { h.link("hostlink", outside) },
			upper: func(u *upper) { u.link("l", "hostlink/secret") },
			want:  []want{{path: "l", kind: KindAdded, refused: refusedLinkVia}},
		},
		{
			name:  "link through a host link that goes up",
			host:  func(h *host) { h.mkdir("a", 0o755).link("a/up", "../..") },
			upper: func(u *upper) { u.link("l", "a/up/x") },
			want:  []want{{path: "l", kind: KindAdded, refused: refusedLinkOut}},
		},
		{
			name:  "link through a host link in the workspace",
			host:  func(h *host) { h.mkdir("real", 0o755).link("alias", "real") },
			upper: func(u *upper) { u.link("l", "alias/x") },
			want:  []want{{path: "l", kind: KindAdded}},
		},
		{
			name:  "link through a sandbox link out of the workspace",
			upper: func(u *upper) { u.link("a", "/").link("l", "a/etc") },
			want:  []want{{path: "a", kind: KindAdded, refused: refusedLinkAbs}, {path: "l", kind: KindAdded, refused: refusedLinkVia}},
		},
		{
			name:  "link loop",
			upper: func(u *upper) { u.link("a", "b/x").link("b", "a/y") },
			want:  []want{{path: "a", kind: KindAdded, refused: refusedLinkHops}, {path: "b", kind: KindAdded, refused: refusedLinkHops}},
		},
		{
			name: "link chain in the workspace",
			upper: func(u *upper) {
				u.dir("lib", 0o755).file("lib/f.so.1.2", "x", 0o644).link("lib/f.so.1", "f.so.1.2").link("lib/f.so", "f.so.1")
			},
			want: []want{
				{path: "lib", kind: KindAdded},
				{path: "lib/f.so", kind: KindAdded},
				{path: "lib/f.so.1", kind: KindAdded},
				{path: "lib/f.so.1.2", kind: KindAdded},
			},
		},
		{
			name:  "link through an opaque folder ignores the hidden host link",
			host:  func(h *host) { h.mkdir("d", 0o755).link("d/out", outside) },
			upper: func(u *upper) { u.opaque("d", 0o755).link("l", "d/out/x") },
			want:  []want{{path: "d/out", kind: KindDeleted}, {path: "l", kind: KindAdded}},
		},
		{
			name: "other entry",
			upper: func(u *upper) {
				u.add(guestproto.ReviewEntry{Path: "fifo", Type: guestproto.ReviewOther, Mode: 0o644, Since: future})
			},
			want: []want{{path: "fifo", kind: KindAdded, refused: refusedOther}},
		},
		{
			name: "redirect",
			upper: func(u *upper) {
				u.add(guestproto.ReviewEntry{Path: "d", Type: guestproto.ReviewDirectory, Mode: 0o755, Redirect: true, Since: future})
				u.file("d/x", "x", 0o644)
				u.add(guestproto.ReviewEntry{Path: "m", Type: guestproto.ReviewFile, Mode: 0o644, Size: 3, Redirect: true, Since: future})
			},
			want: []want{
				{path: "d", kind: KindAdded, refused: refusedRedirect},
				{path: "d/x", kind: KindAdded, refused: refusedInRedir},
				{path: "m", kind: KindAdded, refused: refusedRedirect},
			},
		},
		{
			name: "raw name",
			host: func(h *host) { h.file("caf?", "host", 0o644) },
			upper: func(u *upper) {
				u.add(guestproto.ReviewEntry{Path: "caf?", Type: guestproto.ReviewWhiteout, RawName: true, Since: future})
				u.add(guestproto.ReviewEntry{Path: "d?", Type: guestproto.ReviewDirectory, Mode: 0o755, RawName: true, Since: future})
				u.file("d?/x", "x", 0o644)
			},
			want: []want{
				{path: "caf?", kind: KindDeleted, refused: refusedRawName},
				{path: "d?", kind: KindAdded, refused: refusedRawName},
				{path: "d?/x", kind: KindAdded, refused: refusedRawName},
			},
		},
		{
			name: "git paths",
			host: func(h *host) { h.mkdir(".git", 0o755).file(".git/HEAD", "ref\n", 0o644) },
			upper: func(u *upper) {
				u.dir(".git", 0o755).dir(".git/hooks", 0o755).file(".git/hooks/pre-commit", "evil", 0o755)
				u.dir("sub", 0o755).dir("sub/.GIT", 0o755).file("sub/.GIT/config", "x", 0o644)
				u.file("git~1", "x", 0o644).file(".git.", "x", 0o644).file(".git::$INDEX_ALLOCATION", "x", 0o644)
				u.file(".g\u200cit", "x", 0o644).file(".gitignore", "x", 0o644).file("GIT~12", "x", 0o644)
			},
			want: []want{
				{path: ".git/hooks", kind: KindAdded, refused: refusedGit},
				{path: ".git/hooks/pre-commit", kind: KindAdded, refused: refusedGit, notes: []string{NoteExecutable}},
				{path: ".git.", kind: KindAdded, refused: refusedGit},
				{path: ".git::$INDEX_ALLOCATION", kind: KindAdded, refused: refusedGit},
				{path: ".gitignore", kind: KindAdded},
				{path: ".g\u200cit", kind: KindAdded, refused: refusedGit},
				{path: "GIT~12", kind: KindAdded, refused: refusedGit},
				{path: "git~1", kind: KindAdded, refused: refusedGit},
				{path: "sub", kind: KindAdded},
				{path: "sub/.GIT", kind: KindAdded, refused: refusedGit},
				{path: "sub/.GIT/config", kind: KindAdded, refused: refusedGit},
			},
		},
		{
			name:  "removal of .git",
			host:  func(h *host) { h.mkdir(".git", 0o755).file(".git/HEAD", "ref\n", 0o644) },
			upper: func(u *upper) { u.whiteout(".git") },
			want:  []want{{path: ".git", kind: KindDeleted, refused: refusedGit}, {path: ".git/HEAD", kind: KindDeleted, refused: refusedGit}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHost(t)
			if tt.host != nil {
				tt.host(h)
			}
			u := newUpper()
			tt.upper(u)
			d := compare(t, h, u, CompareOptions{Git: true})
			checkChanges(t, d, tt.want)
		})
	}
}

func TestCompareNotes(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("Makefile", "all:\n", 0o644)
	u := newUpper().
		file("Makefile", "all: evil\n", 0o644).
		file("sub/package.json", "{}", 0o644).
		file(".envrc", "x", 0o644).
		file(".yarnrc.yml", "x", 0o644).
		file(".vscode/tasks.json", "x", 0o644).
		file("src/.husky/pre-push", "x", 0o644).
		file("large.bin", "", 0o644)
	u.entries = append([]guestproto.ReviewEntry{
		{Path: "sub", Type: guestproto.ReviewDirectory, Mode: 0o755, Since: future},
		{Path: ".vscode", Type: guestproto.ReviewDirectory, Mode: 0o755, Since: future},
		{Path: "src", Type: guestproto.ReviewDirectory, Mode: 0o755, Since: future},
		{Path: "src/.husky", Type: guestproto.ReviewDirectory, Mode: 0o755, Since: future},
	}, u.entries...)
	for i := range u.entries {
		if u.entries[i].Path == "large.bin" {
			u.entries[i].Size = DefaultMaxFileBytes + 1
			u.entries[i].SHA256 = ""
		}
	}
	d := compare(t, h, u, CompareOptions{})
	got := byPath(d)
	hc := []string{NoteHostCode}
	for _, p := range []string{"Makefile", "sub/package.json", ".envrc", ".yarnrc.yml", ".vscode", ".vscode/tasks.json", "src/.husky", "src/.husky/pre-push"} {
		if !reflect.DeepEqual(got[p].Notes, hc) {
			t.Errorf("notes of %s = %q, want %q", p, got[p].Notes, hc)
		}
	}
	for _, p := range []string{"sub", "src"} {
		if got[p].Notes != nil {
			t.Errorf("notes of %s = %q, want none", p, got[p].Notes)
		}
	}
	l := got["large.bin"]
	if !reflect.DeepEqual(l.Notes, []string{NoteLarge}) || !l.Binary {
		t.Errorf("large.bin: notes %q, binary %v", l.Notes, l.Binary)
	}
	if l.NewDigest != "" {
		t.Errorf("large.bin: NewDigest = %q, want empty (no SHA-256)", l.NewDigest)
	}
}

func TestCompareDigests(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("f", "old", 0o644).link("l", "t").mkdir("d", 0o755).file("gone", "g", 0o644)
	u := newUpper().file("f", "new", 0o644).link("l", "u").dir("d", 0o700).whiteout("gone").file("add", "a", 0o644)
	d := compare(t, h, u, CompareOptions{})
	got := byPath(d)
	tests := []struct{ path, old, new string }{
		{"f", "sha256:" + sha("old"), "sha256:" + sha("new")},
		{"l", "sha256:" + sha("t"), "sha256:" + sha("u")},
		{"d", "dir", "dir"},
		{"gone", "sha256:" + sha("g"), DigestAbsent},
		{"add", DigestAbsent, "sha256:" + sha("a")},
	}
	for _, tt := range tests {
		c := got[tt.path]
		if c.OldDigest != tt.old || c.NewDigest != tt.new {
			t.Errorf("%s: digests %q %q, want %q %q", tt.path, c.OldDigest, c.NewDigest, tt.old, tt.new)
		}
	}
	f := got["f"]
	if f.Old == nil || f.Old.SHA256 != sha("old") || f.Old.Size != 3 || f.Old.Mode != 0o644 || f.Old.Type != TypeFile {
		t.Errorf("old side of f = %+v", f.Old)
	}
	if f.New == nil || f.New.SHA256 != sha("new") || f.New.Mode != 0o644 {
		t.Errorf("new side of f = %+v", f.New)
	}
	if l := got["l"]; l.Old.Link != "t" || l.New.Link != "u" || l.Old.Mode != 0 || l.New.Mode != 0 {
		t.Errorf("sides of l = %+v %+v", l.Old, l.New)
	}
	tot := d.Totals()
	if tot.Files != 5 || tot.Added != 1 || tot.Modified != 3 || tot.Deleted != 1 {
		t.Errorf("Totals = %+v", tot)
	}
}

func TestCompareConflicts(t *testing.T) {
	needUnix(t)
	past := time.Now().Add(-time.Hour).UnixNano()
	h := newHost(t).file("old", "host\n", 0o644).file("new", "host\n", 0o644).file("applied", "applied\n", 0o644).
		file("changed", "host edit\n", 0o644).mkdir("d", 0o755).file("d/x", "x\n", 0o644)
	u := newUpper().file("old", "guest\n", 0o644).file("new", "guest\n", 0o644).
		file("applied", "guest again\n", 0o644).file("changed", "guest\n", 0o644).file("reborn", "r\n", 0o644)
	u.whiteout("d")
	for i := range u.entries {
		switch u.entries[i].Path {
		case "old", "d":
			u.entries[i].Since = past
		case "applied", "changed":
			// The ctime check would find a conflict; the records win.
			u.entries[i].Since = past
		}
	}
	st := &State{Applied: map[string]Record{
		"applied": {Type: guestproto.ReviewFile, Host: "sha256:" + sha("applied\n")},
		"changed": {Type: guestproto.ReviewFile, Host: "sha256:" + sha("what apply wrote\n")},
		"reborn":  {Type: guestproto.ReviewFile, Host: DigestAbsent},
	}}
	d := compare(t, h, u, CompareOptions{State: st})
	checkChanges(t, d, []want{
		{path: "applied", kind: KindModified},
		{path: "changed", kind: KindModified, conflict: conflictAfterApply},
		{path: "d", kind: KindDeleted, conflict: conflictHostChanged},
		{path: "d/x", kind: KindDeleted, conflict: conflictHostChanged},
		{path: "new", kind: KindModified},
		{path: "old", kind: KindModified, conflict: conflictHostChanged},
		{path: "reborn", kind: KindAdded},
	})

	// A host file at a path where apply removed the file.
	h.file("reborn", "host\n", 0o644)
	d = compare(t, h, u, CompareOptions{State: st})
	if c := byPath(d)["reborn"]; c.Conflict != conflictHostNew {
		t.Errorf("reborn: conflict %q, want %q", c.Conflict, conflictHostNew)
	}

	// The skew: a host change within the skew of Since is no conflict.
	h2 := newHost(t).file("f", "host\n", 0o644)
	fi, err := os.Lstat(filepath.Join(h2.dir, "f"))
	if err != nil {
		t.Fatal(err)
	}
	u2 := newUpper().file("f", "guest\n", 0o644)
	u2.entries[0].Since = changeTime(fi).Add(-time.Second).UnixNano()
	if c := compare(t, h2, u2, CompareOptions{}).Changes[0]; c.Conflict != "" {
		t.Errorf("within the skew: conflict %q", c.Conflict)
	}
	if c := compare(t, h2, u2, CompareOptions{Skew: time.Nanosecond}).Changes[0]; c.Conflict != conflictHostChanged {
		t.Errorf("after the skew: conflict %q", c.Conflict)
	}
}

func TestCompareDiscarded(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a", "host", 0o644).mkdir("d", 0o755).file("d/x", "x", 0o644)
	u := newUpper().file("a", "guest", 0o644).whiteout("d").file("b", "b", 0o644)
	st := &State{Discarded: map[string]Record{
		"a": {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("guest")},
		"d": {Type: guestproto.ReviewWhiteout, Guest: DigestAbsent},
		"b": {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("older")},
	}}
	d := compare(t, h, u, CompareOptions{State: st})
	checkChanges(t, d, []want{{path: "b", kind: KindAdded}})
	if d.Discarded != 3 {
		t.Errorf("Discarded = %d, want 3", d.Discarded)
	}
}

func TestCompareTruncated(t *testing.T) {
	needUnix(t)
	h := newHost(t)
	for _, n := range []string{"a", "b", "c", "e"} {
		h.file("d/"+n, n, 0o644)
	}
	u := newUpper().whiteout("d")
	d := compare(t, h, u, CompareOptions{MaxHostWalk: 2})
	checkChanges(t, d, []want{{path: "d", kind: KindDeleted}, {path: "d/a", kind: KindDeleted}, {path: "d/b", kind: KindDeleted}})
	if !d.Truncated || len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "not complete") {
		t.Errorf("Truncated = %v, Warnings = %q", d.Truncated, d.Warnings)
	}
	d = compare(t, newHost(t), newUpper().file("x", "x", 0o644), CompareOptions{Truncated: true})
	if !d.Truncated || len(d.Warnings) != 1 {
		t.Errorf("list truncated: Truncated = %v, Warnings = %q", d.Truncated, d.Warnings)
	}
}

func TestCompareBadHostNames(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the test needs names that only Linux allows")
	}
	h := newHost(t).file(`d/back\slash`, "x", 0o644).file("d/good", "g", 0o644)
	if err := os.WriteFile(filepath.Join(h.dir, "d", "bad\xff"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	d := compare(t, h, newUpper().whiteout("d"), CompareOptions{})
	checkChanges(t, d, []want{{path: "d", kind: KindDeleted}, {path: "d/good", kind: KindDeleted}})
	if len(d.Warnings) != 2 {
		t.Fatalf("Warnings = %q, want 2", d.Warnings)
	}
	for _, w := range d.Warnings {
		if (strings.Contains(w, "\xff") || strings.Contains(w, `\`)) && !strings.Contains(w, `\\`) && !strings.Contains(w, `\377`) {
			t.Errorf("warning %q has a raw name", w)
		}
	}
}

func TestCompareErrors(t *testing.T) {
	h := newHost(t)
	file := guestproto.ReviewEntry{Path: "a", Type: guestproto.ReviewFile}
	tests := []struct {
		name    string
		entries []guestproto.ReviewEntry
		opts    CompareOptions
		want    string
	}{
		{"no root", nil, CompareOptions{Root: nil}, "host workspace"},
		{"bad entry", []guestproto.ReviewEntry{{Path: "../x", Type: guestproto.ReviewFile}}, CompareOptions{Root: h.root}, "sandbox entry 0"},
		{"bad type", []guestproto.ReviewEntry{{Path: "x", Type: "pipe"}}, CompareOptions{Root: h.root}, "sandbox entry 0"},
		{"two times", []guestproto.ReviewEntry{file, file}, CompareOptions{Root: h.root}, "two times"},
		{"no parent", []guestproto.ReviewEntry{{Path: "d/x", Type: guestproto.ReviewFile}}, CompareOptions{Root: h.root}, "parent folder"},
		{"parent is a file", []guestproto.ReviewEntry{file, {Path: "a/x", Type: guestproto.ReviewFile}}, CompareOptions{Root: h.root}, "parent folder"},
		{"parent is a whiteout", []guestproto.ReviewEntry{{Path: "a", Type: guestproto.ReviewWhiteout}, {Path: "a/x", Type: guestproto.ReviewFile}}, CompareOptions{Root: h.root}, "parent folder"},
		{"bad path filter", nil, CompareOptions{Root: h.root, Paths: []string{"/abs"}}, "path: 0"},
		{"bad skip path", nil, CompareOptions{Root: h.root, Skip: []string{"a/../b"}}, "skip path: 0"},
		{"too many", make([]guestproto.ReviewEntry, guestproto.MaxReviewEntries+1), CompareOptions{Root: h.root}, "more than"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Compare(context.Background(), tt.entries, tt.opts)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %v, want %q", err, tt.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Compare(ctx, []guestproto.ReviewEntry{file}, CompareOptions{Root: h.root}); err == nil {
		t.Error("Compare with an ended context: no error")
	}
}

func TestCompareDoesNotChangeInput(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a", "x", 0o644)
	u := newUpper().file("b", "b", 0o644).file("a", "y", 0o644)
	before := append([]guestproto.ReviewEntry(nil), u.entries...)
	st := &State{Applied: map[string]Record{"zzz": {Type: guestproto.ReviewFile}}}
	compare(t, h, u, CompareOptions{State: st})
	if !reflect.DeepEqual(before, u.entries) {
		t.Error("Compare changed the entries")
	}
	if len(st.Applied) != 1 {
		t.Error("Compare changed the state")
	}
}

func TestModeConversion(t *testing.T) {
	for _, perm := range []uint32{0, 0o644, 0o755, 0o4755, 0o2755, 0o1777, 0o7777} {
		m := ModeFromUnix(perm)
		if got := UnixMode(m); got != perm {
			t.Errorf("UnixMode(ModeFromUnix(%o)) = %o", perm, got)
		}
	}
	if m := ModeFromUnix(0o4755); m&fs.ModeSetuid == 0 || m.Perm() != 0o755 {
		t.Errorf("ModeFromUnix(04755) = %v", m)
	}
	if UnixMode(fs.ModeDir|0o755) != 0o755 {
		t.Error("UnixMode keeps the type bits")
	}
}

func TestGitName(t *testing.T) {
	for _, n := range []string{".git", ".GIT", ".Git", "git~1", "GIT~1", "git~9", ".git.", ".git ", ".git. .", ".git:stream", ".git::$INDEX_ALLOCATION", ".g\u200cit", "\ufeff.git", "gi7eba~1", "GI7EBA~2", "gi7eba~1."} {
		if !gitName(n) {
			t.Errorf("gitName(%q) = false", n)
		}
	}
	for _, n := range []string{".gitignore", ".github", "git", "git~", "git~a", "x.git", ".gi", "", "git~1x", "gi7eba", "gi7eba~", "gi7eba~x"} {
		if gitName(n) {
			t.Errorf("gitName(%q) = true", n)
		}
	}
}

func TestQuoteHelper(t *testing.T) {
	if got := quote("a\nb"); got != `"a\nb"` {
		t.Errorf("quote = %s", got)
	}
	long := strings.Repeat("x", maxQuoted+10)
	if got := quote(long); !strings.HasSuffix(got, `"...`) || len(got) != maxQuoted+5 {
		t.Errorf("quote of a long path = %s", got)
	}
	if got := cleanText("a\x1b[31m\u202eb", 100); strings.ContainsAny(got, "\x1b\u202e") {
		t.Errorf("cleanText = %q", got)
	}
}

func TestCompareNoHostModes(t *testing.T) {
	needUnix(t)
	hostModes = false
	t.Cleanup(func() { hostModes = true })
	h := newHost(t).file("same", "s\n", 0o644).file("run.sh", "v1\n", 0o644).mkdir("d", 0o755)
	u := newUpper().file("same", "s\n", 0o600).file("run.sh", "v2\n", 0o755).dir("d", 0o700).file("new.sh", "n\n", 0o755)
	d := compare(t, h, u, CompareOptions{})
	checkChanges(t, d, []want{
		{path: "new.sh", kind: KindAdded, notes: []string{NoteExecutable}},
		{path: "run.sh", kind: KindModified},
	})
	if d.Hidden != 2 {
		t.Errorf("Hidden = %d, want 2", d.Hidden)
	}
	var buf strings.Builder
	if err := WritePatch(context.Background(), &buf, d, h.root, &fetcher{u: u}, PatchOptions{Context: 3}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "old mode") {
		t.Errorf("the patch has a mode change:\n%s", buf.String())
	}
}

func TestCompareUnreadableHostFile(t *testing.T) {
	needUnix(t)
	if os.Geteuid() == 0 {
		t.Skip("root can read each file")
	}
	h := newHost(t).file("secret", "s\n", 0o000)
	d := compare(t, h, newUpper().file("secret", "s\n", 0o000), CompareOptions{})
	checkChanges(t, d, []want{{path: "secret", kind: KindModified}})
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], `"secret"`) {
		t.Errorf("Warnings = %q", d.Warnings)
	}
}

func TestFetchErrorIsClean(t *testing.T) {
	needUnix(t)
	h := newHost(t)
	u := newUpper().file("a", "a\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	cause := errors.New("guest says \x1b[2J\u202ehello")
	f := FetchFunc(func(context.Context, []string) (io.ReadCloser, error) { return nil, cause })
	err := WritePatch(context.Background(), io.Discard, d, h.root, f, PatchOptions{})
	if !errors.Is(err, cause) {
		t.Fatalf("error %v does not wrap the cause", err)
	}
	if strings.ContainsAny(err.Error(), "\x1b\u202e") {
		t.Errorf("error %q has control characters", err)
	}
}

func TestBadWindowsName(t *testing.T) {
	for _, n := range []string{"a:b", "what?", "a*b", "a<b", "a>b", "a|b", `a"b`, "tab\tname", "dot.", "space ", "CON", "con", "nul.txt", "NUL .txt", "Aux", "PRN.go", "COM1", "lpt9.log", "COM\u00b9", "CONIN$", "conout$", ""} {
		if !badWindowsName(n) {
			t.Errorf("badWindowsName(%q) = false", n)
		}
	}
	for _, n := range []string{"a.txt", "CONSOLE", "COM", "COM10", "LPTX", "nul_file", ".gitignore", "ünï", "a b"} {
		if badWindowsName(n) {
			t.Errorf("badWindowsName(%q) = true", n)
		}
	}
	if !badWindowsPath("ok/a:b/c") || badWindowsPath("ok/fine/c") {
		t.Error("badWindowsPath checks each name")
	}
}

func TestCompareWindowsNames(t *testing.T) {
	needUnix(t)
	windowsNames = true
	t.Cleanup(func() { windowsNames = runtime.GOOS == "windows" })
	h := newHost(t).file("a", "a\n", 0o644).file("ok.txt", "host\n", 0o644)
	u := newUpper().file("what?.txt", "w\n", 0o644).file("a:b", "s\n", 0o644).dir("NUL", 0o755).file("NUL/x", "x\n", 0o644).
		whiteout("c*d").file("ok.txt", "guest\n", 0o644).link("l", "bad:dir/x")
	d := compare(t, h, u, CompareOptions{})
	checkChanges(t, d, []want{
		{path: "NUL", kind: KindAdded, refused: refusedHostName},
		{path: "NUL/x", kind: KindAdded, refused: refusedHostName},
		{path: "a:b", kind: KindAdded, refused: refusedHostName},
		{path: "l", kind: KindAdded},
		{path: "ok.txt", kind: KindModified},
		{path: "what?.txt", kind: KindAdded, refused: refusedHostName},
	})
	if d.Hidden != 1 {
		t.Errorf("Hidden = %d, want 1 (the whiteout of a name that the host cannot have)", d.Hidden)
	}
}

func TestCompareReadDirLimit(t *testing.T) {
	needUnix(t)
	maxReadDir = 3
	t.Cleanup(func() { maxReadDir = guestproto.MaxReviewEntries })
	h := newHost(t)
	for _, n := range []string{"a", "b", "c", "e", "f"} {
		h.file("d/"+n, n, 0o644)
	}
	d := compare(t, h, newUpper().whiteout("d"), CompareOptions{})
	if len(d.Changes) != 4 {
		t.Errorf("%d changes, want the folder and 3 entries", len(d.Changes))
	}
	if !d.Truncated || len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "not complete") {
		t.Errorf("Truncated = %v, Warnings = %q", d.Truncated, d.Warnings)
	}
}

func TestCompareUnreadableHostFolder(t *testing.T) {
	needUnix(t)
	if os.Geteuid() == 0 {
		t.Skip("root can read each folder")
	}
	h := newHost(t).file("d/x", "x\n", 0o644).file("d/locked/secret", "s\n", 0o644).file("o/locked/y", "y\n", 0o644)
	for _, p := range []string{"d/locked", "o/locked"} {
		full := filepath.Join(h.dir, filepath.FromSlash(p))
		if err := os.Chmod(full, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(full, 0o755) })
	}
	u := newUpper().whiteout("d").opaque("o", 0o755).opaque("o/locked", 0o000)
	d := compare(t, h, u, CompareOptions{})
	checkChanges(t, d, []want{
		{path: "d", kind: KindDeleted},
		{path: "d/locked", kind: KindDeleted},
		{path: "d/x", kind: KindDeleted},
	})
	if len(d.Warnings) != 2 {
		t.Fatalf("Warnings = %q, want 2", d.Warnings)
	}
	for i, q := range []string{`"d/locked"`, `"o/locked"`} {
		if !strings.Contains(d.Warnings[i], q) || !strings.Contains(d.Warnings[i], "cannot read the host folder") {
			t.Errorf("warning %d = %q", i, d.Warnings[i])
		}
	}
}
