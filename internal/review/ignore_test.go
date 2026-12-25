package review

import (
	"bytes"
	"context"
	"encoding/binary"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// changedPaths gives the paths of the changes of d.
func changedPaths(d *Diff) []string {
	var out []string
	for _, c := range d.Changes {
		out = append(out, c.Path)
	}
	return out
}

func wantPaths(t *testing.T, d *Diff, want ...string) {
	t.Helper()
	if got := changedPaths(d); !slices.Equal(got, want) {
		t.Errorf("changes %q, want %q", got, want)
	}
}

// TestCompareGitPrivate checks that the changes in the .git folders are out
// of the list, and that apply then has nothing to refuse.
func TestCompareGitPrivate(t *testing.T) {
	needUnix(t)
	h := newHost(t).file(".git/HEAD", "ref: refs/heads/main\n", 0o644).file(".git/index", "x", 0o644).file("a", "a\n", 0o644)
	u := newUpper().dir(".git", 0o755).file(".git/index", "yy", 0o644).dir(".git/objects", 0o755).
		file("a", "A\n", 0o644).dir("sub", 0o755).dir("sub/.git", 0o755).file("sub/.git/config", "c", 0o644).
		file("sub/x", "x\n", 0o644).file("git~1", "x", 0o644)
	st := &State{}
	d := compare(t, h, u, CompareOptions{State: st})
	wantPaths(t, d, "a", "git~1", "sub", "sub/x")
	if d.Git.Changes != 4 || d.Ignored.Changes != 0 {
		t.Errorf("Git %+v, Ignored %+v", d.Git, d.Ignored)
	}
	if tot := d.Totals(); tot.Files != 4 || tot.Refused != 1 {
		t.Errorf("totals %+v", tot)
	}
	st.Observe(d, time.Unix(1, 0))
	if st.Pending != 4 {
		t.Errorf("Pending = %d", st.Pending)
	}

	// With Git, the list has them, but Pending does not count them.
	all := compare(t, h, u, CompareOptions{State: st, Git: true})
	wantPaths(t, all, ".git/index", ".git/objects", "a", "git~1", "sub", "sub/.git", "sub/.git/config", "sub/x")
	if all.Git.Changes != 0 || byPath(all)[".git/index"].Refused != refusedGit {
		t.Errorf("Git %+v, change %+v", all.Git, byPath(all)[".git/index"])
	}
	st.Observe(all, time.Unix(2, 0))
	if st.Pending != 4 {
		t.Errorf("Pending = %d", st.Pending)
	}

	// A path in a .git folder selects its changes, and another path does not.
	wantPaths(t, compare(t, h, u, CompareOptions{Paths: []string{"sub/.git"}}), "sub/.git", "sub/.git/config")
	d = compare(t, h, u, CompareOptions{Paths: []string{"sub"}})
	wantPaths(t, d, "sub", "sub/x")
	if d.Git.Changes != 2 {
		t.Errorf("Git %+v", d.Git)
	}

	// The apply does not see them.
	d = compare(t, h, u, CompareOptions{State: st, Paths: []string{"a", "sub"}})
	res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{Paths: []string{"a", "sub"}}, applyOpts(st))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"a": "write applied", "sub": "mkdir applied", "sub/x": "write applied"})
	if h.exists("sub/.git") || h.read(".git/index") != "x" || st.Pending != 1 {
		t.Errorf("the apply wrote Git data, or Pending is %d", st.Pending)
	}
}

// TestCompareIgnored checks which changes .gitignore takes out of the list.
func TestCompareIgnored(t *testing.T) {
	needUnix(t)
	h := newHost(t).file(".gitignore", "node_modules/\n*.log\n/dist\n", 0o644).file("node_modules/a/i.js", "1", 0o644).
		file("node_modules/b", "b", 0o644).file("src/x", "x", 0o644).file("src/old.log", "l", 0o644).
		file("out/keep", "k", 0o644).file("out/x.log", "l", 0o644).file("same.log", "same", 0o644)
	u := newUpper().dir("node_modules", 0o755).dir("node_modules/a", 0o755).file("node_modules/a/i.js", "2", 0o644).
		file("node_modules/new", "n", 0o644).whiteout("node_modules/b").
		dir("src", 0o755).file("src/x", "X", 0o644).file("src/y.log", "y", 0o644).whiteout("src/old.log").
		dir("dist", 0o755).file("dist/m.js", "m", 0o644).file("dist/n.js", "m", 0o644).
		dir("pkg", 0o755).dir("pkg/dist", 0o755).file("pkg/dist/f", "f", 0o644).
		file("same.log", "same", 0o644).whiteout("out")
	st := &State{}
	d := compare(t, h, u, CompareOptions{State: st})
	// "out" is not ignored, so apply needs the removal of each entry in it.
	wantPaths(t, d, "out", "out/keep", "out/x.log", "pkg", "pkg/dist", "pkg/dist/f", "src/x")
	want := IgnoredChanges{Changes: 8, Paths: []IgnoredPath{{"dist", 3}, {"node_modules", 3}, {"src/old.log", 1}, {"src/y.log", 1}}}
	if !reflect.DeepEqual(d.Ignored, want) {
		t.Errorf("Ignored %+v, want %+v", d.Ignored, want)
	}
	if d.Hidden == 0 {
		t.Error("same.log is not a change")
	}
	st.Observe(d, time.Unix(1, 0))
	if st.Pending != 7 {
		t.Errorf("Pending = %d", st.Pending)
	}

	all := compare(t, h, u, CompareOptions{Ignored: true})
	if len(all.Changes) != 15 || all.Ignored.Changes != 0 {
		t.Errorf("changes %q, Ignored %+v", changedPaths(all), all.Ignored)
	}
	// A path that is ignored selects its changes.
	wantPaths(t, compare(t, h, u, CompareOptions{Paths: []string{"node_modules"}}), "node_modules/a/i.js", "node_modules/b", "node_modules/new")
	wantPaths(t, compare(t, h, u, CompareOptions{Paths: []string{"node_modules/a/i.js"}}), "node_modules/a/i.js")
	wantPaths(t, compare(t, h, u, CompareOptions{Paths: []string{"src/y.log", "src/x"}}), "src/x", "src/y.log")
	d = compare(t, h, u, CompareOptions{Paths: []string{"src"}})
	wantPaths(t, d, "src/x")
	if d.Ignored.Changes != 2 {
		t.Errorf("Ignored %+v", d.Ignored)
	}

	// The apply of all changes leaves out the ignored ones.
	d = compare(t, h, u, CompareOptions{State: st})
	if _, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{}, applyOpts(st)); err != nil {
		t.Fatal(err)
	}
	if h.exists("out") || h.read("src/x") != "X" || h.exists("dist") || !h.exists("node_modules/b") || st.Pending != 0 {
		t.Errorf("wrong host, or Pending is %d", st.Pending)
	}
	// An apply of an ignored path does not change Pending.
	st.Pending = 3
	d = compare(t, h, u, CompareOptions{State: st, Paths: []string{"dist"}})
	res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{Paths: []string{"dist"}}, applyOpts(st))
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 3 || h.read("dist/m.js") != "m" || st.Pending != 3 {
		t.Errorf("result %+v, Pending %d", res, st.Pending)
	}
}

// TestCompareIgnoreSandboxFiles checks the .gitignore files that the sandbox
// changed, removed or hid.
func TestCompareIgnoreSandboxFiles(t *testing.T) {
	needUnix(t)
	h := newHost(t).file(".gitignore", "*.old\n", 0o644).file("a/.gitignore", "*.a\n", 0o644).file("b/.gitignore", "*.b\n", 0o644).
		file("c/.gitignore", "*.c\n", 0o644).file("c/host.c", "h", 0o644)
	u := newUpper().file(".gitignore", "*.new\nskip/\n", 0o644).file("x.old", "1", 0o644).file("x.new", "1", 0o644).
		dir("a", 0o755).whiteout("a/.gitignore").file("a/x.a", "1", 0o644).
		dir("b", 0o755).file("b/x.b", "1", 0o644).file("b/x.new", "1", 0o644).
		opaque("c", 0o755).file("c/x.c", "1", 0o644).
		dir("d", 0o755).file("d/.gitignore", "!*.new\n", 0o644).file("d/x.new", "1", 0o644).
		dir("skip", 0o755).file("skip/.gitignore", "!*\n", 0o644).file("skip/f", "1", 0o644)
	f := &fetcher{u: u}
	d := compare(t, h, u, CompareOptions{Fetch: f})
	wantPaths(t, d, ".gitignore", "a/.gitignore", "a/x.a", "c/.gitignore", "c/host.c", "c/x.c", "d", "d/.gitignore", "d/x.new", "x.old")
	// The file in the ignored folder has no effect, so Compare does not read
	// it.
	if want := [][]string{{".gitignore"}, {"d/.gitignore"}}; !reflect.DeepEqual(f.calls, want) {
		t.Errorf("fetched %q, want %q", f.calls, want)
	}
	if len(d.Warnings) != 0 {
		t.Errorf("warnings %q", d.Warnings)
	}

	// When the sandbox changes the file during the diff, the diff shows more
	// changes and has a warning.
	f.change = func(p, data string) string { return strings.ToUpper(data) }
	d = compare(t, h, u, CompareOptions{Fetch: f})
	if _, ok := byPath(d)["x.new"]; !ok || len(d.Warnings) == 0 || !strings.Contains(d.Warnings[0], ".gitignore") {
		t.Errorf("changes %q, warnings %q", changedPaths(d), d.Warnings)
	}
}

func TestIgnoreLimits(t *testing.T) {
	needUnix(t)
	h := newHost(t)
	u := newUpper().file(".gitignore", strings.Repeat("a*b*c*d*e*f\n", 80000), 0o644).file("z", "1", 0o644)
	for i := range 2000 {
		u.file("f"+string(rune('a'+i%26))+itoa2(i/26), "1", 0o644)
	}
	d := compare(t, h, u, CompareOptions{Fetch: &fetcher{u: u}})
	if len(d.Changes) != 2002 || len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "too many patterns") {
		t.Errorf("%d changes, warnings %q", len(d.Changes), d.Warnings)
	}
}

// indexRepo gives the content of an index with the paths, from git.
func indexRepo(t *testing.T, version, format string, paths ...string) []byte {
	t.Helper()
	h := newHost(t)
	for _, p := range paths {
		h.file(p, "x", 0o644)
	}
	dir, run := gitRepo(t, h, format)
	if out, err := run("update-index", "--index-version", version); err != nil {
		t.Fatalf("git update-index: %v\n%s", err, out)
	}
	if version == "3" {
		// An entry with extended flags needs version 3.
		if out, err := run("update-index", "--skip-worktree", paths[0]); err != nil {
			t.Fatalf("git update-index: %v\n%s", err, out)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	if v := binary.BigEndian.Uint32(b[4:]); itoa2(int(v)) != "0"+version {
		t.Fatalf("git wrote index version %d, want %s", v, version)
	}
	return b
}

func TestIndexPaths(t *testing.T) {
	needUnix(t)
	paths := []string{"a", "a.txt", "a/b", "dir/long name with spaces.txt", "dir/longer/name.txt", "dir/ünï", strings.Repeat("n", 200), "z"}
	want := slices.Clone(paths)
	slices.Sort(want)
	paths = slices.DeleteFunc(paths, func(p string) bool { return p == "a" })
	want = slices.DeleteFunc(want, func(p string) bool { return p == "a" })
	for _, format := range []string{"sha1", "sha256"} {
		for _, version := range []string{"2", "3", "4"} {
			t.Run(format+"-v"+version, func(t *testing.T) {
				b := indexRepo(t, version, format, paths...)
				got, err := indexPaths(b, format == "sha256")
				if err != nil || !slices.Equal(got, want) {
					t.Fatalf("paths %q, %v; want %q", got, err, want)
				}
				for _, n := range []int{0, 11, 12, 40, 100, len(b) / 2, len(b) - 100} {
					if _, err := indexPaths(b[:n], format == "sha256"); err == nil {
						t.Errorf("no error for %d of %d bytes", n, len(b))
					}
				}
			})
		}
	}
	split := append([]byte("DIRC\x00\x00\x00\x02\x00\x00\x00\x00link\x00\x00\x00\x14"), make([]byte, 40)...)
	if _, err := indexPaths(split, false); err == nil {
		t.Error("no error for a split index")
	}
}

// TestCompareTracked checks that a path in the host index is not ignored.
func TestCompareTracked(t *testing.T) {
	needUnix(t)
	h := newHost(t).file(".gitignore", "dist/\n*.log\n.git2\n", 0o644).file("dist/keep.js", "k", 0o644).file("dist/other", "o", 0o644).
		file("t.log", "t", 0o644).file("build/x", "x", 0o644)
	index := indexRepo(t, "2", "sha1", "dist/keep.js", "t.log", "build/x")
	reads := 0
	repo := &GitRepo{Exclude: []byte("build\n"), Index: func() ([]byte, error) { reads++; return index, nil }}
	u := newUpper().dir("dist", 0o700).file("dist/keep.js", "K", 0o644).file("dist/new", "n", 0o644).
		file("t.log", "T", 0o644).file("u.log", "u", 0o644).dir("build", 0o755).file("build/x", "X", 0o644).file("build/y", "y", 0o644)
	d := compare(t, h, u, CompareOptions{Repo: repo})
	wantPaths(t, d, "build/x", "dist", "dist/keep.js", "t.log")
	if reads != 1 || d.Ignored.Changes != 3 {
		t.Errorf("%d reads of the index, Ignored %+v", reads, d.Ignored)
	}
	// The removal of a folder with a tracked file is not ignored.
	u = newUpper().whiteout("dist")
	wantPaths(t, compare(t, h, u, CompareOptions{Repo: repo}), "dist", "dist/keep.js", "dist/other")
	// With no ignored change, Compare does not read the index.
	reads = 0
	compare(t, h, newUpper().file("a", "a", 0o644), CompareOptions{Repo: repo})
	if reads != 0 {
		t.Errorf("%d reads of the index", reads)
	}
	// A bad index gives a warning.
	repo.Index = func() ([]byte, error) { return []byte("no index"), nil }
	if d := compare(t, h, newUpper().file("a.log", "a", 0o644), CompareOptions{Repo: repo}); len(d.Warnings) != 1 {
		t.Errorf("warnings %q", d.Warnings)
	}
}

// checkIgnore runs "git check-ignore" for paths with the patterns, and gives
// the paths that Git ignores. A path that ends with "/" is a folder.
func checkIgnore(t *testing.T, files map[string]string, paths []string, fold bool) map[string]bool {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("this test needs git")
	}
	dir := t.TempDir()
	env := append(os.Environ(), "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir), "GIT_CONFIG_NOSYSTEM=1", "HOME="+t.TempDir(), "XDG_CONFIG_HOME="+t.TempDir())
	run := func(stdin string, args ...string) string {
		cmd := exec.Command(git, args...)
		cmd.Dir, cmd.Env, cmd.Stdin = dir, env, strings.NewReader(stdin)
		out, err := cmd.Output()
		if ee, ok := err.(*exec.ExitError); err != nil && (!ok || ee.ExitCode() != 1) {
			t.Fatalf("git %v: %v", args, err)
		}
		return string(out)
	}
	run("", "init", "-q")
	// git init sets core.ignoreCase on a disk that ignores the case, for
	// example on macOS.
	run("", "config", "core.ignoreCase", strconv.FormatBool(fold))
	for p, data := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ignored := map[string]bool{}
	// With -v and -n, Git gives the pattern of each path: "file NUL line NUL
	// pattern NUL path NUL". A pattern with "!" does not ignore the path.
	// Git reads the type of a path from the disk. A path that does not exist
	// is a file, so test the files before the test makes the folders.
	check := func(suffix string) {
		var in strings.Builder
		for _, p := range paths {
			if q, ok := strings.CutSuffix(p, "/"); ok == (suffix != "") {
				if ok {
					if err := os.MkdirAll(filepath.Join(dir, q), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				in.WriteString(q + "\x00")
			}
		}
		out := strings.Split(run(in.String(), "check-ignore", "--no-index", "-z", "-v", "-n", "--stdin"), "\x00")
		for i := 0; i+3 < len(out); i += 4 {
			ignored[out[i+3]+suffix] = out[i+2] != "" && !strings.HasPrefix(out[i+2], "!")
		}
	}
	check("")
	check("/")
	return ignored
}

// ignoredBy tells which of the paths the files ignore, with the code of this
// package.
func ignoredBy(t testing.TB, files map[string]string, paths []string, fold bool) map[string]bool {
	t.Helper()
	h := newHost(t)
	for p, data := range files {
		h.file(p, data, 0o644)
	}
	c := &comparer{ctx: context.Background(), h: newHostFS(context.Background(), h.root), ents: map[string]*guestproto.ReviewEntry{}, info: map[string]entryInfo{}}
	g, err := newIgnorer(c, &GitRepo{IgnoreCase: fold}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ignored := map[string]bool{}
	for _, p := range paths {
		q, dir := strings.CutSuffix(p, "/")
		ignored[p] = g.excluded(q, dir)
	}
	return ignored
}

// compareIgnore compares the result of each pattern file of cases with the
// result of git. Each file is in a folder of its own, so that git runs only
// two times.
func compareIgnore(t *testing.T, cases, paths []string, fold bool) {
	t.Helper()
	files := map[string]string{}
	var all []string
	for i, tc := range cases {
		dir := "c" + strconv.Itoa(i) + "/"
		files[dir+ignoreName] = tc
		for _, p := range paths {
			all = append(all, dir+p)
		}
	}
	want, got := checkIgnore(t, files, all, fold), ignoredBy(t, files, all, fold)
	if len(want) != len(all) {
		t.Fatalf("git gave %d paths, want %d", len(want), len(all))
	}
	for i, tc := range cases {
		for _, p := range paths {
			q := "c" + strconv.Itoa(i) + "/" + p
			if got[q] != want[q] {
				t.Errorf("fold %v, patterns %q, path %q: ignored %v, Git says %v", fold, tc, p, got[q], want[q])
			}
		}
	}
}

func TestIgnoreLikeGit(t *testing.T) {
	needUnix(t)
	paths := []string{
		"a", "a/", "b", "foo", "foo/", "foo/bar", "foo/bar/", "foo/bar/baz", "x/foo", "x/foo/", "x/foo/bar", "x/y/foo/bar", "foobar",
		"foobar/", "a.o", "x/a.o", "x/b.txt", "x/y/z/deep.txt", "FOO", "Foo/bar", "space ", "space", "tab\t", "#hash", "!bang", "!bang/x",
		"a b", "[x]", "x", "-", "]", "a]", "é", "ab", "a-b", "a\\b", "a*b", "logs/1.log", "logs/keep/1.log", "logs/keep/", "**", "x/**",
		"build/", "build/x", "src/build/", "src/build/x", "src/build", "doc/a.html", "doc/x/a.html", "abc/x/y/xyz", "abc/xyz", "abc", "abc/",
	}
	cases := []string{
		"foo", "foo/", "/foo", "/foo/", "foo/bar", "/foo/bar", "foo/*", "foo/**", "**/foo", "**/foo/bar", "x/**/foo", "x/**/bar", "abc/**/xyz",
		"*.o", "*.txt\n!deep.txt", "/*\n!/foo", "*\n!*/\n!*.txt", "foo/*\n!foo/bar", "foo\n!foo/bar", "logs/*\n!logs/keep/", "**", "/**", "**/",
		"*/", "?", "??", "[ab]", "[!ab]", "[^ab]", "[a-c]", "[]x]", "[]-]", "[a", "[[:alpha:]]", "[[:upper:]]*", "[[:bad:]]", "[[:alpha:]",
		"[a\\-c]", "\\a", "\\#hash", "#hash", "\\!bang", "!bang", "space\\ ", "space   ", "tab\t", "a\\", "a\\\\b", "a\\*b", "a[*]b", "a\\ b",
		"a**b", "a/**b", "f**r", "foo\\/bar", "foo[/]bar", "doc/*.html", "doc/**/*.html", "***/foo", "foo/***", "\\", "/", "//foo", "foo//",
		"", " ", "!", "!/", "build/\n!src/build/", "x/", "FOO", "[A-Z]", "[F]oo", "[[:digit:][:space:]]", "é", "?\xc2", "x/y", "/x/y/", "\xef\xbb\xbffoo",
		"foo\r\nx/a.o\r\n", "foo\x00bar", "**/build", "src/**", "src/**/", "src/*/", "foo/b*r", "foo*", "foo*/", "*foo*", "*[a-b]/", "a/", "/a",
	}
	compareIgnore(t, cases, paths, false)
	compareIgnore(t, cases, paths, true)
	// Patterns in more than one folder.
	files := map[string]string{
		".gitignore": "*.log\n/foo/bar\nx\n", "foo/.gitignore": "!keep.log\n/baz\nqux/\n", "foo/a/.gitignore": "keep.log\n!/x\n", "x/.gitignore": "!*\n",
	}
	paths = []string{"a.log", "foo/a.log", "foo/keep.log", "foo/a/keep.log", "foo/a/b/keep.log", "foo/a/x", "foo/a/b/x", "foo/bar", "foo/baz", "foo/a/baz",
		"foo/qux", "foo/qux/", "foo/a/qux/y", "x/y", "x/"}
	want, got := checkIgnore(t, files, paths, false), ignoredBy(t, files, paths, false)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ignored %v, Git says %v", got, want)
	}
}

// midStars finds "**" that comes after a part of a name, before a "/".
var midStars = regexp.MustCompile(`[^/*]\*\*+/`)

// TestIgnoreRandomLikeGit compares random patterns with the real git.
func TestIgnoreRandomLikeGit(t *testing.T) {
	needUnix(t)
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(parts []string, n int) string {
		var b strings.Builder
		for range n {
			b.WriteString(parts[r.IntN(len(parts))])
		}
		return b.String()
	}
	patParts := []string{"a", "b", "ab", "/", "*", "**", "?", "[ab]", "[!a]", "/**/", "**/", "/*", "\\a", "-"}
	pathParts := []string{"a", "b", "ab", "ba", "-", "a-b", "bb"}
	var paths []string
	for range 60 {
		var els []string
		for range 1 + r.IntN(4) {
			els = append(els, pick(pathParts, 1+r.IntN(2)))
		}
		p := strings.Join(els, "/")
		if r.IntN(3) == 0 {
			p += "/"
		}
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	var cases []string
	for range 400 {
		var lines []string
		for range 1 + r.IntN(4) {
			line := pick(patParts, 1+r.IntN(5))
			if midStars.MatchString(line) {
				// Git reads "a**/b" as "a" and "**/b" when "a" has no special
				// character. The manual says that this "**" is a "*".
				continue
			}
			if r.IntN(4) == 0 {
				line = "!" + line
			}
			lines = append(lines, line)
		}
		cases = append(cases, strings.Join(lines, "\n"))
	}
	compareIgnore(t, cases, paths, false)
}

func FuzzIgnore(f *testing.F) {
	f.Add([]byte("*.log\n!a.log\n"), "x/a.log", true)
	f.Add([]byte("a*a*a*a*a*a*a*a*b\n**/a/**/a/**/b\n"), strings.Repeat("a", 200)+"/"+strings.Repeat("a/", 50)+"c", false)
	f.Add([]byte("[[:alpha:]-z]\n[\n\\\n[a-\\]]/\n"), "[/]", true)
	f.Fuzz(func(t *testing.T, data []byte, p string, fold bool) {
		if _, err := guestproto.CleanReviewPath(p); err != nil || len(data) > 1<<16 {
			return
		}
		rules := parseIgnore(data)
		if n := bytes.Count(data, []byte("\n")) + 1; len(rules) > n {
			t.Fatalf("%d patterns in %d lines", len(rules), n)
		}
		names := strings.Split(p, "/")
		for i := range rules {
			if rules[i].match(names, false, fold) && !rules[i].match(names, true, fold) {
				t.Fatalf("%+v matches the file %q, but not the folder", rules[i], p)
			}
		}
	})
}

func FuzzIndexPaths(f *testing.F) {
	f.Add([]byte("DIRC\x00\x00\x00\x02\x00\x00\x00\x00"+strings.Repeat("\x00", 20)), false)
	for _, v := range []byte{2, 3, 4} {
		b := append([]byte("DIRC\x00\x00\x00"), v, 0, 0, 0, 1)
		b = append(b, make([]byte, 24)...)
		b = append(b, 0, 0, 0x81, 0xa4)
		b = append(b, make([]byte, 32)...)
		b = append(b, 0, 1, 'a', 0, 0, 0, 0, 0, 0, 0, 0, 0)
		f.Add(append(b, make([]byte, 20)...), false)
	}
	f.Fuzz(func(t *testing.T, data []byte, sha256Repo bool) {
		paths, err := indexPaths(data, sha256Repo)
		if err != nil {
			return
		}
		if !slices.IsSorted(paths) || slices.Contains(paths, "") {
			t.Fatalf("paths %q", paths)
		}
	})
}
