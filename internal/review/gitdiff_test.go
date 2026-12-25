package review

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestParseGitDiff(t *testing.T) {
	id := strings.Repeat("a", 40)
	rec := func(old, new, status, path string) string {
		return fmt.Sprintf(":%s %s %s %s %s\x00%s\x00", old, new, id, id, status, path)
	}
	in := rec("100644", "100755", "M", "z.sh") + rec("000000", "100644", "A", "a b\n.txt") + rec("100644", "000000", "D", "gone") +
		rec("100644", "120000", "T", "link") + rec("000000", "000000", "U", "both") + rec("100644", "100644", "M", "both") +
		rec("000000", "160000", "A", "sub") + rec("000000", "100644", "A", "bad\xff") + rec("000000", "100644", "A", "../up") +
		"1\t2\tz.sh\x00" + "3\t0\ta b\n.txt\x00" + "-\t-\tgone\x00" + "1\t1\tbad\xff\x00"
	d, err := ParseGitDiff(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range d.Changes {
		got = append(got, fmt.Sprintf("%q %s +%d -%d %v %v", c.Path, c.Kind, c.LinesAdded, c.LinesDeleted, c.Binary, c.Notes))
	}
	want := []string{
		`"a b\n.txt" added +3 -0 false []`,
		`"both" modified +0 -0 false []`,
		`"gone" deleted +0 -0 true []`,
		`"link" type_changed +0 -0 false []`,
		`"sub" added +0 -0 false []`,
		`"z.sh" modified +1 -2 false [mode executable]`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("changes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if d.Changes[1].Old == nil || d.Changes[3].New.Type != TypeSymlink || d.Changes[4].New.Type != TypeOther || d.Changes[0].Old != nil {
		t.Errorf("sides %+v", d.Changes)
	}
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "does not have 2 paths") {
		t.Errorf("warnings %q", d.Warnings)
	}
	for _, bad := range []string{
		"x", "\x00", ":\x00p\x00", ":100644 100644 a b M\x00", ":100644 100644 a b M\x00p", ":100644 100644 a b X\x00p\x00",
		":9 100644 a b M\x00p\x00", ":040000 100644 a b M\x00p\x00", "1\t2\x00", "a\t2\tp\x00", "-1\t2\tp\x00", "1\t-\tp\x00",
		strings.Repeat("a", maxGitRecord+10) + "\x00",
	} {
		if _, err := ParseGitDiff(strings.NewReader(bad)); err == nil {
			t.Errorf("%.40q: no error", bad)
		}
	}
	if d, err := ParseGitDiff(strings.NewReader("")); err != nil || len(d.Changes) != 0 {
		t.Errorf("no output: %+v %v", d, err)
	}
}

func TestParseGitDiffTruncated(t *testing.T) {
	var b strings.Builder
	for i := range guestproto.MaxReviewEntries + 5 {
		fmt.Fprintf(&b, ":000000 100644 0 0 A\x00f%d\x00", i)
	}
	d, err := ParseGitDiff(strings.NewReader(b.String()))
	if err != nil || !d.Truncated || len(d.Changes) != guestproto.MaxReviewEntries {
		t.Errorf("%d changes, truncated %v, %v", len(d.Changes), d.Truncated, err)
	}
}

// The output of the real git.
func TestParseGitDiffReal(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %q: %v", args, err)
		}
		return string(out)
	}
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("a", "1\n2\n")
	write("b", "x\n")
	write("bin", "\x00\x01")
	git("add", ".")
	git("commit", "-q", "-m", "one")
	write("a", "1\n3\n4\n")
	write("bin", "\x00\x02")
	write("new", "n")
	if err := os.Remove(filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	git("add", "-N", "new")
	d, err := ParseGitDiff(strings.NewReader(git("diff", "--raw", "--numstat", "--no-renames", "-z", "HEAD")))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range d.Changes {
		got = append(got, fmt.Sprintf("%s %s +%d -%d %v", c.Path, c.Kind, c.LinesAdded, c.LinesDeleted, c.Binary))
	}
	if want := []string{"a modified +2 -1 false", "b deleted +0 -1 false", "bin modified +0 -0 true", "new added +1 -0 false"}; !slices.Equal(got, want) {
		t.Errorf("changes %q, want %q", got, want)
	}
}

func FuzzParseGitDiff(f *testing.F) {
	f.Add([]byte(":100644 100755 a b M\x00z.sh\x001\t2\tz.sh\x00"))
	f.Add([]byte(":000000 000000 0 0 U\x00p\x00:100644 100644 0 0 M\x00p\x00-\t-\tp\x00"))
	f.Add([]byte("\t\t\x00"))
	f.Fuzz(func(t *testing.T, b []byte) {
		d, err := ParseGitDiff(strings.NewReader(string(b)))
		if err != nil {
			if d != nil {
				t.Error("a list with an error")
			}
			return
		}
		last := ""
		for i, c := range d.Changes {
			if _, err := guestproto.CleanReviewPath(c.Path); err != nil {
				t.Errorf("path %q: %v", c.Path, err)
			}
			if i > 0 && c.Path <= last {
				t.Errorf("path %q after %q", c.Path, last)
			}
			last = c.Path
			if c.LinesAdded < 0 || c.LinesDeleted < 0 || c.Kind == "" {
				t.Errorf("change %+v", c)
			}
		}
		d.Totals()
	})
}
