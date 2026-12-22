package review

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write the golden files of the patch tests")

// lines20 is a text of 20 lines.
func lines20(edit map[int]string) string {
	var b strings.Builder
	for i := 1; i <= 20; i++ {
		if s, ok := edit[i]; ok {
			b.WriteString(s)
			continue
		}
		b.WriteString("line ")
		b.WriteString(itoa2(i))
		b.WriteString("\n")
	}
	return b.String()
}

// itoa2 formats a small number.
func itoa2(i int) string {
	return string([]byte{byte('0' + i/10), byte('0' + i%10)})
}

// after is the expected state of a path after "git apply": "file:DATA",
// "exec:DATA" (a file with the execute bit), "link:TARGET" or "absent".
type after map[string]string

// patchCase is one golden test of WritePatch.
type patchCase struct {
	name  string
	host  func(h *host)
	upper func(u *upper)
	opts  PatchOptions
	// after holds the paths that "git apply" changes. With no entries, the
	// test does not run "git apply".
	after after
}

func patchCases() []patchCase {
	return []patchCase{
		{
			name: "text",
			host: func(h *host) { h.file("a.go", lines20(nil), 0o644) },
			upper: func(u *upper) {
				u.file("a.go", lines20(map[int]string{3: "line three\n", 18: "", 19: "line 19\nline 19b\n"}), 0o644)
			},
			opts:  PatchOptions{Context: 3},
			after: after{"a.go": "file:" + lines20(map[int]string{3: "line three\n", 18: "", 19: "line 19\nline 19b\n"})},
		},
		{
			name:  "context0",
			host:  func(h *host) { h.file("a.go", lines20(nil), 0o644) },
			upper: func(u *upper) { u.file("a.go", lines20(map[int]string{3: "line three\n", 18: ""}), 0o644) },
			opts:  PatchOptions{Context: 0},
		},
		{
			name: "added",
			upper: func(u *upper) {
				u.file("new.txt", "one\ntwo\n", 0o644).file("empty", "", 0o644).dir("dir", 0o755).file("dir/x", "x\n", 0o644)
			},
			opts:  PatchOptions{Context: 3},
			after: after{"new.txt": "file:one\ntwo\n", "empty": "file:", "dir/x": "file:x\n"},
		},
		{
			name: "deleted",
			host: func(h *host) {
				h.file("old.txt", "bye\n", 0o644).mkdir("gone", 0o755).file("gone/a", "a\n", 0o644).file("gone/empty", "", 0o644)
			},
			upper: func(u *upper) { u.whiteout("old.txt").whiteout("gone") },
			opts:  PatchOptions{Context: 3},
			after: after{"old.txt": "absent", "gone/a": "absent", "gone/empty": "absent"},
		},
		{
			name: "binary",
			host: func(h *host) {
				h.file("img.bin", "\x89PNG\x00\x01", 0o644).file("big.txt", strings.Repeat("a\n", 40), 0o644)
			},
			upper: func(u *upper) {
				u.file("img.bin", "\x89PNG\x00\x02", 0o644).file("new.bin", "a\x00b", 0o644).file("big.txt", strings.Repeat("b\n", 40), 0o644)
			},
			opts: PatchOptions{Context: 3, MaxFileBytes: 64},
		},
		{
			name: "nonewline",
			host: func(h *host) { h.file("n.txt", "a\nb", 0o644).file("m.txt", "x\ny", 0o644) },
			upper: func(u *upper) {
				u.file("n.txt", "a\nc", 0o644).file("m.txt", "x\ny\n", 0o644)
			},
			opts:  PatchOptions{Context: 3},
			after: after{"n.txt": "file:a\nc", "m.txt": "file:x\ny\n"},
		},
		{
			name: "mode",
			host: func(h *host) {
				h.file("run.sh", "echo\n", 0o644).file("tool", "v1\n", 0o644).file("group", "g\n", 0o644).file("strip", "s\n", 0o755)
			},
			upper: func(u *upper) {
				u.file("run.sh", "echo\n", 0o755).file("tool", "v2\n", 0o755).file("group", "g\n", 0o664).file("strip", "s\n", 0o644)
			},
			opts:  PatchOptions{Context: 3},
			after: after{"run.sh": "exec:echo\n", "tool": "exec:v2\n", "group": "file:g\n", "strip": "file:s\n"},
		},
		{
			name: "link",
			host: func(h *host) {
				h.link("l2", "old").file("p", "file\n", 0o644).link("q", "target")
			},
			upper: func(u *upper) {
				u.link("l1", "target").link("l2", "new").link("p", "elsewhere").file("q", "now a file\n", 0o644)
			},
			opts:  PatchOptions{Context: 3},
			after: after{"l1": "link:target", "l2": "link:new", "p": "link:elsewhere", "q": "file:now a file\n"},
		},
		{
			name: "quoted",
			upper: func(u *upper) {
				u.file("sp ace.txt", "s\n", 0o644).file("tab\there", "t\n", 0o644).file(`quote"d`, "q\n", 0o644).
					file("ünï", "u\n", 0o644).file("new\nline", "n\n", 0o644).file("esc\x1b[31m", "e\n", 0o644)
			},
			opts:  PatchOptions{Context: 3},
			after: after{"sp ace.txt": "file:s\n", "tab\there": "file:t\n", `quote"d`: "file:q\n", "ünï": "file:u\n", "new\nline": "file:n\n", "esc\x1b[31m": "file:e\n"},
		},
		{
			name: "refused",
			host: func(h *host) { h.mkdir(".git", 0o755) },
			upper: func(u *upper) {
				u.dir(".git", 0o755).file(".git/config", "evil\n", 0o644).link("out", "../../etc").file("ok", "ok\n", 0o644)
			},
			opts:  PatchOptions{Context: 3},
			after: after{"ok": "file:ok\n", ".git/config": "absent", "out": "absent"},
		},
		{
			name:  "folder became a file",
			host:  func(h *host) { h.mkdir("d", 0o755).file("d/a", "a\n", 0o644) },
			upper: func(u *upper) { u.file("d", "file\n", 0o644) },
			opts:  PatchOptions{Context: 3},
			after: after{"d": "file:file\n"},
		},
	}
}

func TestWritePatchGolden(t *testing.T) {
	needUnix(t)
	for _, tc := range patchCases() {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			if tc.host != nil {
				tc.host(h)
			}
			u := newUpper()
			tc.upper(u)
			d := compare(t, h, u, CompareOptions{})
			var buf bytes.Buffer
			if err := WritePatch(context.Background(), &buf, d, h.root, &fetcher{u: u}, tc.opts); err != nil {
				t.Fatalf("WritePatch: %v", err)
			}
			golden := filepath.Join("testdata", "patch", strings.ReplaceAll(tc.name, " ", "-")+".patch")
			if *update {
				if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(golden, buf.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("read the golden file (run the test with -update): %v", err)
			}
			if !bytes.Equal(buf.Bytes(), want) {
				t.Errorf("patch:\n%s\nwant:\n%s", buf.Bytes(), want)
			}
			for _, line := range strings.Split(buf.String(), "\n") {
				if strings.HasPrefix(line, "diff --git") && strings.ContainsAny(line, "\x1b\t") {
					t.Errorf("header line with a raw control byte: %q", line)
				}
			}
			if len(tc.after) > 0 {
				gitApply(t, h, buf.Bytes(), tc.after)
			}
		})
	}
}

// gitApply applies the patch with "git apply" to a copy of the host, and
// checks the paths of want.
func gitApply(t *testing.T, h *host, patch []byte, want after) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Log("no git: the test does not run git apply")
		return
	}
	work := filepath.Join(t.TempDir(), "copy")
	copyTree(t, h.dir, work)
	pf := filepath.Join(t.TempDir(), "change.patch")
	if err := os.WriteFile(pf, patch, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(git, "apply", pf)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "GIT_CEILING_DIRECTORIES="+filepath.Dir(work), "GIT_CONFIG_NOSYSTEM=1", "HOME="+t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git apply: %v\n%s", err, out)
	}
	for p, w := range want {
		full := filepath.Join(work, filepath.FromSlash(p))
		fi, err := os.Lstat(full)
		kind, data, _ := strings.Cut(w, ":")
		switch {
		case kind == "absent":
			if err == nil {
				t.Errorf("%s exists after git apply", p)
			}
			continue
		case err != nil:
			t.Errorf("%s after git apply: %v", p, err)
			continue
		case kind == "link":
			got, err := os.Readlink(full)
			if err != nil || got != data {
				t.Errorf("link %s = %q, %v; want %q", p, got, err, data)
			}
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil || string(b) != data {
			t.Errorf("%s = %q, %v; want %q", p, b, err, data)
		}
		if exe := fi.Mode()&0o100 != 0; exe != (kind == "exec") {
			t.Errorf("%s has mode %v after git apply", p, fi.Mode())
		}
	}
}

// copyTree copies the folder src to dst with files, folders, links and
// modes.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		to := filepath.Join(dst, rel)
		fi, err := de.Info()
		if err != nil {
			return err
		}
		switch {
		case de.IsDir():
			return os.MkdirAll(to, fi.Mode().Perm()|0o700)
		case fi.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(target, to)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(to, b, fi.Mode().Perm()); err != nil {
			return err
		}
		return os.Chmod(to, fi.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWritePatchLimit(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a", strings.Repeat("old\n", 100), 0o644)
	u := newUpper().file("a", strings.Repeat("new\n", 100), 0o644).file("b", "b\n", 0o644)
	d := compare(t, h, u, CompareOptions{})

	// The text of a does not fit: the patch shows it as binary.
	var buf bytes.Buffer
	if err := WritePatch(context.Background(), &buf, d, h.root, &fetcher{u: u}, PatchOptions{MaxBytes: 300}); err != nil {
		t.Fatalf("WritePatch: %v", err)
	}
	if !strings.Contains(buf.String(), "Binary files a/a and b/a differ\n") || !strings.Contains(buf.String(), "+b\n") {
		t.Errorf("patch:\n%s", buf.String())
	}
	if buf.Len() > 300 {
		t.Errorf("the patch has %d bytes", buf.Len())
	}

	// Even the header does not fit.
	buf.Reset()
	err := WritePatch(context.Background(), &buf, d, h.root, &fetcher{u: u}, PatchOptions{MaxBytes: 60})
	if !errors.Is(err, ErrPatchLimit) {
		t.Errorf("error %v, want ErrPatchLimit", err)
	}
	if buf.Len() > 60 {
		t.Errorf("the patch has %d bytes", buf.Len())
	}
}

func TestWritePatchErrors(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a", "old\n", 0o644)
	u := newUpper().file("a", "new\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	var buf bytes.Buffer
	for _, n := range []int{-1, MaxContext + 1} {
		if err := WritePatch(context.Background(), &buf, d, h.root, &fetcher{u: u}, PatchOptions{Context: n}); err == nil {
			t.Errorf("context %d: no error", n)
		}
	}
	if err := WritePatch(context.Background(), &buf, d, nil, &fetcher{u: u}, PatchOptions{}); err == nil {
		t.Error("no root: no error")
	}
	if err := WritePatch(context.Background(), &buf, d, h.root, nil, PatchOptions{}); err == nil {
		t.Error("no fetcher: no error")
	}
	if err := WritePatch(context.Background(), &buf, nil, h.root, nil, PatchOptions{}); err != nil || buf.Len() != 0 {
		t.Errorf("nil diff: %v, %q", err, buf.String())
	}

	// The sandbox changed the file after the list.
	f := &fetcher{u: u, change: func(p, data string) string { return "NEW\n" }}
	err := WritePatch(context.Background(), &buf, d, h.root, f, PatchOptions{})
	if !errors.Is(err, errChanged) {
		t.Errorf("changed file: error %v, want errChanged", err)
	}
}

func TestStat(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a", "1\n2\n3\n", 0o644).file("bin", "x\x00", 0o644).file("p", "one\ntwo\n", 0o644).file("gone", "g1\ng2\n", 0o644).
		file("mode", "m\n", 0o644)
	u := newUpper().file("a", "1\nTWO\n3\n4\n", 0o644).file("bin", "y\x00", 0o644).link("p", "t").whiteout("gone").
		file("new", "n\n", 0o644).file("mode", "m\n", 0o755).link("out", "/etc")
	d := compare(t, h, u, CompareOptions{})
	if err := Stat(context.Background(), d, h.root, &fetcher{u: u}, PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	type counts struct {
		add, del int
		bin      bool
	}
	want := map[string]counts{
		"a":    {2, 1, false},
		"bin":  {0, 0, true},
		"p":    {1, 2, false},
		"gone": {0, 2, false},
		"new":  {1, 0, false},
		"mode": {0, 0, false},
		"out":  {0, 0, false},
	}
	for _, c := range d.Changes {
		w, ok := want[c.Path]
		if !ok {
			t.Errorf("unexpected change %s", c.Path)
			continue
		}
		if c.LinesAdded != w.add || c.LinesDeleted != w.del || c.Binary != w.bin {
			t.Errorf("%s: +%d -%d binary %v, want %+v", c.Path, c.LinesAdded, c.LinesDeleted, c.Binary, w)
		}
	}
	tot := d.Totals()
	if tot.LinesAdded != 4 || tot.LinesDeleted != 5 || tot.Refused != 1 {
		t.Errorf("Totals = %+v", tot)
	}
}

func TestWritePatchUnreadableHostFile(t *testing.T) {
	needUnix(t)
	if os.Geteuid() == 0 {
		t.Skip("root can read each file")
	}
	h := newHost(t).file("secret", "host\n", 0o644)
	u := newUpper().file("secret", "guest\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	if err := os.Chmod(filepath.Join(h.dir, "secret"), 0o000); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := WritePatch(context.Background(), &buf, d, h.root, &fetcher{u: u}, PatchOptions{Context: 3}); err != nil {
		t.Fatalf("WritePatch: %v", err)
	}
	if !strings.Contains(buf.String(), "Binary files a/secret and b/secret differ") {
		t.Errorf("patch:\n%s", buf.String())
	}
}
