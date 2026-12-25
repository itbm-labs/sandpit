package review

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMergeText(t *testing.T) {
	const base = "1\n2\n3\n4\n5\n6\n7\n8\n9\n"
	for _, tc := range []struct {
		name, base, host, guest string
		want                    string
		conflicts               int
		marked                  string
	}{
		{name: "no change", base: base, host: base, guest: base, want: base},
		{name: "host only", base: base, host: "1\nh\n3\n4\n5\n6\n7\n8\n9\n", guest: base, want: "1\nh\n3\n4\n5\n6\n7\n8\n9\n"},
		{name: "sandbox only", base: base, host: base, guest: "0\n1\n2\n3\n4\n5\n6\n7\n8\n", want: "0\n1\n2\n3\n4\n5\n6\n7\n8\n"},
		{name: "both", base: base, host: "h\n2\n3\n4\n5\n6\n7\n8\n9\n", guest: "1\n2\n3\n5\n6\n7\n8\n9\ng\n", want: "h\n2\n3\n5\n6\n7\n8\n9\ng\n"},
		{name: "one equal line between", base: base, host: "1\nh\n3\n4\n5\n6\n7\n8\n9\n", guest: "1\n2\n3\ng\n5\n6\n7\n8\n9\n", want: "1\nh\n3\ng\n5\n6\n7\n8\n9\n"},
		{name: "the same change", base: base, host: "1\nx\n3\n4\n5\n6\n7\n8\nh\n", guest: "1\nx\n3\n4\n5\n6\n7\n8\n9\n", want: "1\nx\n3\n4\n5\n6\n7\n8\nh\n"},
		{name: "touching changes", base: base, host: "1\nh\n3\n4\n5\n6\n7\n8\n9\n", guest: "1\n2\ng\n4\n5\n6\n7\n8\n9\n", conflicts: 1,
			marked: "1\n<<<<<<< host\nh\n3\n=======\n2\ng\n>>>>>>> sandbox\n4\n5\n6\n7\n8\n9\n"},
		{name: "one line", base: base, host: "1\n2\n3\n4\nh\n6\n7\n8\n9\n", guest: "1\n2\n3\n4\ng\n6\n7\n8\n9\nend\n", conflicts: 1,
			marked: "1\n2\n3\n4\n<<<<<<< host\nh\n=======\ng\n>>>>>>> sandbox\n6\n7\n8\n9\nend\n"},
		{name: "delete and change", base: base, host: "1\n2\n3\n4\n6\n7\n8\n9\n", guest: "1\n2\n3\n4\ng\n6\n7\n8\n9\n", conflicts: 1,
			marked: "1\n2\n3\n4\n<<<<<<< host\n=======\ng\n>>>>>>> sandbox\n6\n7\n8\n9\n"},
		{name: "two conflicts far apart in one region", base: "a\n", host: "h\n1\n2\n3\n4\nh\n", guest: "g\n1\n2\n3\n4\ng\n", conflicts: 2,
			marked: "<<<<<<< host\nh\n=======\ng\n>>>>>>> sandbox\n1\n2\n3\n4\n<<<<<<< host\nh\n=======\ng\n>>>>>>> sandbox\n"},
		{name: "two conflicts near in one region", base: "a\n", host: "h\n1\n2\n3\nh\n", guest: "g\n1\n2\n3\ng\n", conflicts: 1,
			marked: "<<<<<<< host\nh\n1\n2\n3\nh\n=======\ng\n1\n2\n3\ng\n>>>>>>> sandbox\n"},
		{name: "no new line at the end", base: "a\nb", host: "a\nh", guest: "a\ng", conflicts: 1,
			marked: "a\n<<<<<<< host\nh\n=======\ng\n>>>>>>> sandbox\n"},
		{name: "a new line at the end", base: "a\nb\nc\nd", host: "a\nb\nc\nd\n", guest: "g\nb\nc\nd", want: "g\nb\nc\nd\n"},
		{name: "CRLF", base: "a\r\nb\r\n", host: "a\r\nh\r\n", guest: "a\r\ng\r\n", conflicts: 1,
			marked: "a\r\n<<<<<<< host\r\nh\r\n=======\r\ng\r\n>>>>>>> sandbox\r\n"},
		{name: "empty", base: "a\n", host: "", guest: "", want: ""},
	} {
		got, n := mergeText([]byte(tc.base), []byte(tc.host), []byte(tc.guest), true, false)
		if n != tc.conflicts || string(got) != tc.want {
			t.Errorf("%s: %q, %d conflicts; want %q, %d", tc.name, got, n, tc.want, tc.conflicts)
		}
		want := tc.marked
		if tc.conflicts == 0 {
			want = tc.want
		}
		if got, n := mergeText([]byte(tc.base), []byte(tc.host), []byte(tc.guest), true, true); n != tc.conflicts || string(got) != want {
			t.Errorf("%s with markers: %q, %d conflicts; want %q", tc.name, got, n, want)
		}
	}
	// With no known base, each difference is a conflict.
	got, n := mergeText([]byte("x"), []byte("a\nb\nc\nd\ne\nf\n"), []byte("a\nb\nc\nd\ne\nf\ng\n"), false, true)
	if want := "a\nb\nc\nd\ne\nf\n<<<<<<< host\n=======\ng\n>>>>>>> sandbox\n"; n != 1 || string(got) != want {
		t.Errorf("no base: %q, %d", got, n)
	}
	if got, n := mergeText(nil, []byte("a\n"), []byte("a\n"), false, false); n != 0 || string(got) != "a\n" {
		t.Errorf("no base, the same content: %q, %d", got, n)
	}
}

// edited gives text with random changes. New lines have the prefix p.
func edited(rnd *rand.Rand, text []string, p string, edits int) []string {
	out := append([]string(nil), text...)
	for i := range edits {
		at := rnd.Intn(len(out) + 1)
		switch rnd.Intn(3) {
		case 0:
			out = append(out[:at], append([]string{fmt.Sprintf("%s%d", p, i)}, out[at:]...)...)
		case 1:
			if at < len(out) {
				out = append(out[:at], out[at+1:]...)
			}
		case 2:
			if at < len(out) {
				out[at] = fmt.Sprintf("%s%d", p, i)
			}
		}
	}
	return out
}

func joinLines(l []string, end bool) string {
	s := strings.Join(l, "\n")
	if end && len(l) > 0 {
		s += "\n"
	}
	return s
}

// TestMergeLikeGit compares the merge with "git merge-file" on random texts
// whose lines are different, so that each diff has only one smallest result.
func TestMergeLikeGit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	rnd := rand.New(rand.NewSource(1))
	names := []string{"host", "base", "sandbox"}
	for i := range 150 {
		var base []string
		for j := range rnd.Intn(30) {
			base = append(base, fmt.Sprintf("line %d", j))
		}
		host := edited(rnd, base, "h", rnd.Intn(5))
		guest := edited(rnd, base, "g", rnd.Intn(5))
		if rnd.Intn(3) == 0 {
			// Some equal changes.
			both := edited(rnd, base, "b", 2)
			host, guest = edited(rnd, both, "h", 1), edited(rnd, both, "g", 1)
		}
		texts := []string{joinLines(host, rnd.Intn(6) != 0), joinLines(base, true), joinLines(guest, rnd.Intn(6) != 0)}
		for k, n := range names {
			if err := os.WriteFile(filepath.Join(dir, n), []byte(texts[k]), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(git, "merge-file", "-p", "-L", "host", "-L", "base", "-L", "sandbox", "host", "base", "sandbox")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		want, err := cmd.Output()
		conflicts := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			conflicts = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		got, n := mergeText([]byte(texts[1]), []byte(texts[0]), []byte(texts[2]), true, true)
		if n != conflicts || !bytes.Equal(got, want) {
			t.Fatalf("case %d: base %q\nhost %q\nsandbox %q\ngot  %d %q\nwant %d %q", i, texts[1], texts[0], texts[2], n, got, conflicts, want)
		}
	}
}

// checkMerge checks the rules of each merge of the texts.
func checkMerge(t *testing.T, base, host, guest []byte) {
	t.Helper()
	for _, tc := range []struct {
		name              string
		base, host, guest []byte
		want              []byte
	}{
		{"only the host changed", base, host, base, host},
		{"only the sandbox changed", base, base, guest, guest},
		{"both have the same content", base, host, host, host},
	} {
		if got, n := mergeText(tc.base, tc.host, tc.guest, true, false); n != 0 || !bytes.Equal(got, tc.want) {
			t.Fatalf("%s: %q, %d conflicts, want %q\nbase %q\nhost %q\nsandbox %q", tc.name, got, n, tc.want, base, host, guest)
		}
	}
	clean, n := mergeText(base, host, guest, true, false)
	marked, m := mergeText(base, host, guest, true, true)
	if n != m || n == 0 && !bytes.Equal(clean, marked) || n > 0 && clean != nil {
		t.Fatalf("with markers %d conflicts and %q, without %d and %q", m, marked, n, clean)
	}
	// Each added line of a side is in the result, and the result has only
	// lines of the sides and markers.
	lines := func(b []byte) map[string]int {
		out := map[string]int{}
		for l := range bytes.Lines(b) {
			out[strings.TrimRight(string(l), "\r\n")]++
		}
		return out
	}
	b, h, g, r := lines(base), lines(host), lines(guest), lines(marked)
	for _, side := range []map[string]int{h, g} {
		for l, c := range side {
			if b[l] == 0 && r[l] < c {
				t.Fatalf("the result has the new line %q %d times, want %d\nbase %q\nhost %q\nsandbox %q\nresult %q", l, r[l], c, base, host, guest, marked)
			}
		}
	}
	for l := range r {
		if h[l] == 0 && g[l] == 0 && l != markHost && l != markMiddle && l != markSandbox && !(l == "" && m > 0) {
			t.Fatalf("the result has the line %q of no side\nbase %q\nhost %q\nsandbox %q\nresult %q", l, base, host, guest, marked)
		}
	}
	// The diff gives the new text again.
	in := interner{}
	x, y := in.split(base), in.split(guest)
	d := differ{places: make([]place, len(in.text))}
	d.reset()
	var out []int
	pos, end := 0, 0
	for i, c := range d.lineDiff(x, y) {
		if i > 0 && c.a0 <= end {
			t.Fatalf("two changes touch at the line %d", c.a0)
		}
		out = append(append(out, x[pos:c.a0]...), y[c.b0:c.b1]...)
		pos, end = c.a1, c.a1
	}
	if out = append(out, x[pos:]...); fmt.Sprint(out) != fmt.Sprint(y) {
		t.Fatalf("the diff of %q and %q gives %v, want %v", base, guest, out, y)
	}
}

func TestMergeRules(t *testing.T) {
	rnd := rand.New(rand.NewSource(2))
	text := func(n int) []byte {
		var b bytes.Buffer
		for range rnd.Intn(n) {
			fmt.Fprintf(&b, "%d\n", rnd.Intn(4))
		}
		return b.Bytes()
	}
	for range 2000 {
		checkMerge(t, text(12), text(12), text(12))
	}
	for range 20 {
		checkMerge(t, text(3000), text(3000), text(3000))
	}
}

// The diff of texts with less than maxDiffEdits edits is the smallest one, also
// when most lines have another order or are in the text many times.
func TestLineDiffSmallest(t *testing.T) {
	rnd := rand.New(rand.NewSource(3))
	for i := range 300 {
		// Few numbers give many equal lines, and many numbers give few.
		numbers := 1 + rnd.Intn(1+i*3)
		a, b := make([]int, rnd.Intn(250)), make([]int, rnd.Intn(250))
		for i := range a {
			a[i] = rnd.Intn(numbers)
		}
		for i := range b {
			b[i] = rnd.Intn(numbers)
		}
		if i%3 == 0 {
			// The same lines in another order.
			a = rnd.Perm(200)
			b = slices.Clone(a)
			for range rnd.Intn(100) {
				x, y := rnd.Intn(200), rnd.Intn(200)
				b[x], b[y] = b[y], b[x]
			}
		}
		// keep[y] is the length of the longest common list of the lines of a
		// before x, and of the lines of b before y.
		keep := make([]int, len(b)+1)
		for _, l := range a {
			before := 0
			for y, m := range b {
				old := keep[y+1]
				if l == m {
					keep[y+1] = before + 1
				} else {
					keep[y+1] = max(old, keep[y])
				}
				before = old
			}
		}
		d := differ{places: make([]place, 1000)}
		d.reset()
		edits := 0
		for _, c := range d.lineDiff(a, b) {
			edits += c.a1 - c.a0 + c.b1 - c.b0
		}
		if want := len(a) + len(b) - 2*keep[len(b)]; edits != want {
			t.Fatalf("%d edits, want %d\na %v\nb %v", edits, want, a, b)
		}
	}
}

func TestMergeLimits(t *testing.T) {
	// Texts with nothing in common, texts of many equal lines, and texts
	// whose lines have an order that is hard for the diff.
	var many, other, fwd, back, mixed bytes.Buffer
	for i := range 200_000 {
		fmt.Fprintf(&many, "%d\n", i%3)
		fmt.Fprintf(&other, "%d\n", i%5)
	}
	for i := range 60_000 {
		fmt.Fprintf(&fwd, "%d\n", i)
		fmt.Fprintf(&back, "%d\n", 60_000-i)
		fmt.Fprintf(&mixed, "%d\n", (i*7919)%60_000)
	}
	for _, tc := range [][3][]byte{
		{many.Bytes(), other.Bytes(), fwd.Bytes()},
		{fwd.Bytes(), back.Bytes(), mixed.Bytes()},
	} {
		start := time.Now()
		if _, n := mergeText(tc[0], tc[1], tc[2], true, true); n == 0 {
			t.Error("no conflict")
		}
		if d := time.Since(start); d > 30*time.Second {
			t.Errorf("the merge took %s", d)
		}
	}
}

// FuzzMergeText checks the rules of the merge for each content.
func FuzzMergeText(f *testing.F) {
	f.Add([]byte("a\nb\nc\n"), []byte("a\nh\nc\n"), []byte("a\nb\ng"))
	f.Add([]byte(""), []byte("\r\n"), []byte("\n\n"))
	f.Add([]byte("=======\n"), []byte("<<<<<<< host\n"), []byte("\x00\xff"))
	f.Fuzz(func(t *testing.T, base, host, guest []byte) {
		if len(base)+len(host)+len(guest) > 1<<14 {
			return
		}
		checkMerge(t, base, host, guest)
	})
}
