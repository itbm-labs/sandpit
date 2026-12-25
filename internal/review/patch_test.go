package review

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"flag"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
			name: "binary content",
			host: func(h *host) {
				h.file("img.bin", "\x89PNG\x00\x01", 0o644).file("big.txt", strings.Repeat("a\n", 40), 0o644).
					file("tool.bin", "\x00same", 0o644).file("gone.bin", "\x00"+strings.Repeat("gone", 20), 0o644).
					file("z.bin", "\x00z", 0o644).link("l", "img.bin").file("p.bin", "\x00p", 0o755)
			},
			upper: func(u *upper) {
				u.file("img.bin", "\x89PNG\x00\x02"+strings.Repeat("\xff\xfe", 30), 0o644).file("new.bin", "a\x00b", 0o755).
					file("big.txt", strings.Repeat("b\n", 40), 0o644).file("tool.bin", "\x00same", 0o755).
					whiteout("gone.bin").file("z.bin", "", 0o644).link("l", "new.bin").link("p.bin", "l").
					file("empty", "", 0o644)
			},
			opts: PatchOptions{Context: 3, MaxFileBytes: 64, Binary: true},
			after: after{
				"img.bin": "file:\x89PNG\x00\x02" + strings.Repeat("\xff\xfe", 30), "new.bin": "exec:a\x00b",
				"big.txt": "file:" + strings.Repeat("b\n", 40), "tool.bin": "exec:\x00same", "gone.bin": "absent",
				"z.bin": "file:", "l": "link:new.bin", "p.bin": "link:l", "empty": "file:",
			},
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
	if err := WritePatch(context.Background(), &buf, d, h.root, &fetcher{u: u}, PatchOptions{MaxBytes: 400}); err != nil {
		t.Fatalf("WritePatch: %v", err)
	}
	if !strings.Contains(buf.String(), "Binary files a/a and b/a differ\n") || !strings.Contains(buf.String(), "+b\n") {
		t.Errorf("patch:\n%s", buf.String())
	}
	if buf.Len() > 400 {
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
	if !errors.Is(err, ErrChanged) {
		t.Errorf("changed file: error %v, want ErrChanged", err)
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

// gitRepo makes a Git repository from the host h, with the object format
// format, and gives a function that runs git in it.
func gitRepo(t *testing.T, h *host, format string) (dir string, run func(args ...string) (string, error)) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("this test needs git")
	}
	dir = filepath.Join(t.TempDir(), "repo")
	copyTree(t, h.dir, dir)
	home := t.TempDir()
	run = func(args ...string) (string, error) {
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir), "GIT_CONFIG_NOSYSTEM=1", "HOME="+home,
			// The maintenance after a commit runs in the background, while
			// the test reads the folder.
			"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false", "GIT_CONFIG_KEY_1=gc.auto", "GIT_CONFIG_VALUE_1=0",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, args := range [][]string{{"init", "-q", "--object-format=" + format}, {"add", "-A"}, {"commit", "-q", "-m", "base"}} {
		if out, err := run(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir, run
}

// TestPatchGitRepo applies one patch with binary, empty, symlink, mode and
// rename changes with the real git in a repository. The result must be the
// tree of the sandbox, and "git apply -R" must give the host tree again.
func TestPatchGitRepo(t *testing.T) {
	needUnix(t)
	big := strings.Repeat("\x00\x01binary\xfe\xff", 20000)
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			h := newHost(t).file("a.txt", "a\n", 0o644).file("b.bin", big, 0o644).link("link", "a.txt").
				file("mode.sh", "echo\n", 0o644).file("old name.txt", lines20(nil), 0o644).file("old.bin", "\x00old", 0o644).
				mkdir("d", 0o755).file("d/e.bin", "\x00\x01", 0o644).file("full", "x\n", 0o644)
			u := newUpper().file("a.txt", "A\n", 0o644).file("b.bin", big+"\x00more", 0o644).link("link", "b.bin").
				file("mode.sh", "echo\n", 0o755).whiteout("old name.txt").file("new name.txt", lines20(nil), 0o644).
				whiteout("old.bin").file("new.bin", "\x00old", 0o644).whiteout("d").file("d2", "\x00\x01", 0o644).
				file("empty", "", 0o644).file("full", "", 0o644).file("z.txt", "z\n", 0o644)
			d := compare(t, h, u, CompareOptions{})
			patch := func(binary bool) string {
				t.Helper()
				var buf bytes.Buffer
				o := PatchOptions{Context: 3, Binary: binary, SHA256: format == "sha256"}
				if err := WritePatch(context.Background(), &buf, d, h.root, &fetcher{u: u}, o); err != nil {
					t.Fatalf("WritePatch: %v", err)
				}
				p := filepath.Join(t.TempDir(), "p")
				if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				return p
			}
			dir, run := gitRepo(t, h, format)

			// With no content of the binary files, git refuses the patch
			// with the name of the file. It must not leave out the files
			// and tell nothing.
			p := patch(false)
			out, err := run("apply", p)
			if err == nil || !strings.Contains(out, "b.bin") {
				t.Errorf("git apply of a patch with no binary content: %v\n%s", err, out)
			}
			if out, err := run("apply", "--check", "--exclude=*.bin", "--exclude=d2", p); err != nil {
				t.Errorf("git apply --exclude: %v\n%s", err, out)
			}

			p = patch(true)
			if out, err := run("apply", "--index", p); err != nil {
				t.Fatalf("git apply: %v\n%s", err, out)
			}
			want := map[string]string{
				"a.txt": "A\n", "b.bin": big + "\x00more", "mode.sh": "echo\n", "new name.txt": lines20(nil),
				"new.bin": "\x00old", "d2": "\x00\x01", "empty": "", "full": "", "z.txt": "z\n",
			}
			for f, w := range want {
				if b, err := os.ReadFile(filepath.Join(dir, f)); err != nil || string(b) != w {
					t.Errorf("%s has %d bytes, %v; want %d", f, len(b), err, len(w))
				}
			}
			if l, err := os.Readlink(filepath.Join(dir, "link")); err != nil || l != "b.bin" {
				t.Errorf("link = %q, %v", l, err)
			}
			if fi, err := os.Stat(filepath.Join(dir, "mode.sh")); err != nil || fi.Mode()&0o100 == 0 {
				t.Errorf("mode.sh: %v, %v", fi, err)
			}
			// Git finds the renames of the patch, and no other file.
			out, err = run("diff", "--cached", "--name-status", "-M")
			if err != nil {
				t.Fatal(err)
			}
			wantStatus := "M\ta.txt\nM\tb.bin\nR100\td/e.bin\td2\nA\tempty\nM\tfull\nM\tlink\nM\tmode.sh\nR100\told name.txt\tnew name.txt\nR100\told.bin\tnew.bin\nA\tz.txt\n"
			if out != wantStatus {
				t.Errorf("git diff --name-status:\n%s\nwant:\n%s", out, wantStatus)
			}
			if out, err := run("apply", "--index", "-R", p); err != nil {
				t.Fatalf("git apply -R: %v\n%s", err, out)
			}
			if out, err := run("status", "--porcelain"); err != nil || out != "" {
				t.Errorf("git status after git apply -R: %v\n%s", err, out)
			}
		})
	}
}

// TestPatchLargeBinary checks the limits of the binary content. Git must
// still see each part of a file with no content.
func TestPatchLargeBinary(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("big.bin", strings.Repeat("\x00", 1000), 0o644).file("a.txt", "a\n", 0o644).link("l", "a.txt")
	u := newUpper().file("big.bin", strings.Repeat("\x01\x00", 1000), 0o644).file("c", "", 0o644).link("l", "c").
		file("small.bin", "\x00", 0o644)
	d := compare(t, h, u, CompareOptions{})
	for _, tc := range []struct {
		name string
		opts PatchOptions
	}{
		{"file", PatchOptions{Binary: true, MaxFileBytes: 10, MaxBinaryBytes: 1500}},
		{"patch", PatchOptions{Binary: true, MaxBytes: 1100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := WritePatch(context.Background(), &buf, d, h.root, &fetcher{u: u}, tc.opts); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(buf.String(), "Binary files a/big.bin and b/big.bin differ\n") {
				t.Errorf("the patch has the content of big.bin:\n%s", buf.String())
			}
			if n := tc.opts.MaxBytes; n > 0 && int64(buf.Len()) > n {
				t.Errorf("the patch has %d bytes", buf.Len())
			}
			dir, run := gitRepo(t, h, "sha1")
			p := filepath.Join(t.TempDir(), "p")
			if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := run("apply", p); err == nil || !strings.Contains(out, "big.bin") {
				t.Errorf("git apply: %v\n%s", err, out)
			}
			if out, err := run("apply", "--exclude=*.bin", p); err != nil {
				t.Errorf("git apply --exclude: %v\n%s", err, out)
			}
			if l, _ := os.Readlink(filepath.Join(dir, "l")); l != "c" {
				t.Errorf("l = %q", l)
			}
		})
	}
}

func TestBlobID(t *testing.T) {
	// The IDs of the empty blob and of "a\n" from git hash-object.
	for _, tc := range []struct {
		data   string
		sha256 bool
		want   string
	}{
		{"", false, "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"},
		{"a\n", false, "78981922613b2afb6025042ff6bd878ac1994e85"},
		{"", true, "473a0f4c3be8a93681a267e3b1e9a7dcda1185436fe141f7749120a303721813"},
	} {
		if got := blobID([]byte(tc.data), tc.sha256); got != tc.want {
			t.Errorf("blobID(%q, %v) = %s, want %s", tc.data, tc.sha256, got, tc.want)
		}
	}
	if got := zeroID(true); len(got) != 64 || strings.Trim(got, "0") != "" {
		t.Errorf("zeroID = %s", got)
	}
}

// readLiteral reads one content of a binary patch back.
func readLiteral(t *testing.T, s string) (data []byte, rest string) {
	t.Helper()
	head, s, _ := strings.Cut(s, "\n")
	var z []byte
	for {
		line, tail, ok := strings.Cut(s, "\n")
		if !ok {
			t.Fatal("the content has no end")
		}
		s = tail
		if line == "" {
			break
		}
		n := int(line[0]-'A') + 1
		if line[0] >= 'a' {
			n = int(line[0]-'a') + 27
		}
		if len(line) != 1+(n+3)/4*5 {
			t.Fatalf("a line for %d bytes has %d characters", n, len(line))
		}
		var b []byte
		for i := 1; i < len(line); i += 5 {
			var v uint64
			for _, c := range []byte(line[i : i+5]) {
				v = v*85 + uint64(strings.IndexByte(gitAlphabet, c))
			}
			if v > 1<<32-1 {
				t.Fatalf("the group %q is too large", line[i:i+5])
			}
			b = append(b, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
		}
		z = append(z, b[:n]...)
	}
	zr, err := zlib.NewReader(bytes.NewReader(z))
	if err != nil {
		t.Fatal(err)
	}
	data, err = io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if want := "literal " + strconv.Itoa(len(data)); head != want {
		t.Fatalf("the header is %q, want %q", head, want)
	}
	return data, s
}

func FuzzBinaryPatch(f *testing.F) {
	f.Add([]byte(""), []byte("\x00"))
	f.Add([]byte("a"), bytes.Repeat([]byte("\x00\xff"), 200))
	f.Fuzz(func(t *testing.T, old, new []byte) {
		var buf bytes.Buffer
		if err := writeBinaryPatch(&buf, old, new); err != nil {
			t.Fatal(err)
		}
		if m := binaryPatchSize(int64(len(old)), int64(len(new))); int64(buf.Len()) > m {
			t.Fatalf("the patch has %d bytes, more than %d", buf.Len(), m)
		}
		s, ok := strings.CutPrefix(buf.String(), "GIT binary patch\n")
		if !ok {
			t.Fatal("no header")
		}
		gotNew, s := readLiteral(t, s)
		gotOld, s := readLiteral(t, s)
		if !bytes.Equal(gotNew, new) || !bytes.Equal(gotOld, old) || s != "" {
			t.Fatalf("old %q, new %q, rest %q", gotOld, gotNew, s)
		}
	})
}
