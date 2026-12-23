package client

import (
	"archive/tar"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCheckWindowsName(t *testing.T) {
	for _, c := range []struct {
		name string
		ok   bool
	}{
		{"a/b.txt", true},
		{"a/b/c", true},
		{"./a//b/", true},
		{"../x", true},
		{".bashrc", true},
		{"con2", true},
		{"console", true},
		{"nul_", true},
		{"COM10", true},
		{"a.b.c", true},
		{"émoji-\U0001F600", true},
		{strings.Repeat("a", 255), true},
		{strings.Repeat("\U0001F600", 127), true},

		{"a/b.", false},
		{"a/b ", false},
		{"a./b", false},
		{"a/x:y", false},
		{"file.txt:Zone.Identifier", false},
		{"a/b\\c", false},
		{"a<b", false},
		{"a>b", false},
		{"a\"b", false},
		{"a|b", false},
		{"a?b", false},
		{"a*b", false},
		{"a\x01b", false},
		{"a\x7fb", false},
		{"a\xffb", false},
		{"CON", false},
		{"con", false},
		{"a/Nul.txt", false},
		{"aux.tar.gz", false},
		{"prn", false},
		{"COM1", false},
		{"com9.log", false},
		{"LPT0", false},
		{"lpt\u00b9", false},
		{"COM\u00b3.x", false},
		{"CONIN$", false},
		{"conout$.txt", false},
		{"nul .txt", false},
		{strings.Repeat("a", 256), false},
		{strings.Repeat("\U0001F600", 128), false},
	} {
		err := checkWindowsName(c.name)
		if (err == nil) != c.ok {
			t.Errorf("checkWindowsName(%q) = %v, want ok %v", c.name, err, c.ok)
		}
	}
}

func TestFoldName(t *testing.T) {
	for _, c := range [][2]string{
		{"ReadMe.md", "README.MD"},
		{"straße", "STRAßE"},
		{"\u017f", "s"},      // long s
		{"\u212a", "k"},      // Kelvin sign
		{"\u03a3", "\u03c2"}, // sigma and final sigma
	} {
		if foldName(c[0]) != foldName(c[1]) {
			t.Errorf("foldName(%q) != foldName(%q)", c[0], c[1])
		}
	}
	if foldName("a") == foldName("b") {
		t.Error("foldName(a) == foldName(b)")
	}
}

// extractWindows extracts entries with the rules of Windows names, and
// returns the refused entry names.
func extractWindows(t *testing.T, dst string, setup func(*extractor), entries ...entry) []string {
	t.Helper()
	root, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var refused []string
	opts := ExtractOptions{OnRefused: func(e *UnsafeEntryError) error {
		refused = append(refused, e.Name)
		return nil
	}}
	if err := extractTarRoot(bytes.NewReader(makeTar(t, entries...)), root, opts, setup); err != nil {
		t.Fatal(err)
	}
	return refused
}

func windowsNames(x *extractor) { x.winNames = true }

// hasExactName tells if the slash path p is in dst with exactly these
// names. Windows finds a file also by a name in another case, and it finds
// a device by its name in each folder, so os.Lstat does not tell this.
func hasExactName(t *testing.T, dst, p string) bool {
	t.Helper()
	dir := dst
	for _, el := range strings.Split(p, "/") {
		ents, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(ents, func(e fs.DirEntry) bool { return e.Name() == el }) {
			return false
		}
		dir = filepath.Join(dir, el)
	}
	return true
}

func TestExtractWindowsNames(t *testing.T) {
	dst, outside := sandboxDirs(t)
	refused := extractWindows(t, dst, windowsNames,
		entry{name: "a/", typ: tar.TypeDir},
		entry{name: "a/ok.txt", typ: tar.TypeReg, body: "ok"},
		entry{name: "a/nul.txt", typ: tar.TypeReg, body: "x"},
		entry{name: "a/con", typ: tar.TypeDir},
		entry{name: "a/dot.", typ: tar.TypeReg, body: "x"},
		entry{name: "a/space ", typ: tar.TypeReg, body: "x"},
		entry{name: "a/x:stream", typ: tar.TypeReg, body: "x"},
		entry{name: "a/README", typ: tar.TypeReg, body: "1"},
		entry{name: "a/readme", typ: tar.TypeReg, body: "2"},
		entry{name: "a/README", typ: tar.TypeReg, body: "3"},
		entry{name: "A/z", typ: tar.TypeReg, body: "x"},
		entry{name: "a/l", typ: tar.TypeSymlink, link: "nul"},
		entry{name: "a/m", typ: tar.TypeSymlink, link: "ok.txt"},
		entry{name: "a/h", typ: tar.TypeLink, link: "a/ok.txt"},
	)
	want := []string{"a/nul.txt", "a/con", "a/dot.", "a/space ", "a/x:stream", "a/readme", "A/z", "a/l"}
	if !slices.Equal(refused, want) {
		t.Errorf("refused %q, want %q", refused, want)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "a", "README")); err != nil || string(b) != "3" {
		t.Errorf("a/README = %q, %v; want the last entry", b, err)
	}
	for _, p := range []string{"a/ok.txt", "a/m", "a/h"} {
		if !hasExactName(t, dst, p) {
			t.Errorf("%s is not there", p)
		}
	}
	for _, p := range []string{"a/nul.txt", "a/con", "a/readme", "A", "a/l"} {
		if hasExactName(t, dst, p) {
			t.Errorf("%s exists", p)
		}
	}
	checkOutsideUnchanged(t, outside)

	if runtime.GOOS == "windows" {
		return // ExtractTar always uses the Windows rules here.
	}
	// Without the Windows rules, the same names are fine.
	dst2, _ := sandboxDirs(t)
	if refused := extractWindows(t, dst2, func(*extractor) {},
		entry{name: "a/readme", typ: tar.TypeReg, body: "1"},
		entry{name: "a/README", typ: tar.TypeReg, body: "2"},
		entry{name: "a/nul.txt", typ: tar.TypeReg, body: "x"},
	); len(refused) != 0 {
		t.Errorf("refused without the Windows rules: %q", refused)
	}
}

// The refusal of a link target with a bad name does not give the target.
func TestExtractWindowsLinkTargetReason(t *testing.T) {
	dst, _ := sandboxDirs(t)
	root, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var reasons []string
	opts := ExtractOptions{OnRefused: func(e *UnsafeEntryError) error {
		reasons = append(reasons, e.Reason)
		return nil
	}}
	tarball := makeTar(t, entry{name: "l", typ: tar.TypeSymlink, link: "d/aux.private-name"})
	if err := extractTarRoot(bytes.NewReader(tarball), root, opts, windowsNames); err != nil {
		t.Fatal(err)
	}
	if len(reasons) != 1 || strings.Contains(reasons[0], "private-name") {
		t.Errorf("reasons %q, want one reason with no link target", reasons)
	}
}

// The Windows rules apply to the names that the stream writes: with
// Rename set, the top name of the stream is replaced, and the new name is
// checked.
func TestExtractWindowsRename(t *testing.T) {
	extractErr := func(rename string, entries ...entry) ([]string, error) {
		t.Helper()
		dst, _ := sandboxDirs(t)
		root, err := os.OpenRoot(dst)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		var refused []string
		opts := ExtractOptions{Rename: rename, OnRefused: func(e *UnsafeEntryError) error {
			refused = append(refused, e.Name)
			return nil
		}}
		err = extractTarRoot(bytes.NewReader(makeTar(t, entries...)), root, opts, windowsNames)
		return refused, err
	}
	extract := func(rename string, entries ...entry) []string {
		t.Helper()
		refused, err := extractErr(rename, entries...)
		if err != nil {
			t.Fatal(err)
		}
		return refused
	}
	top := []entry{
		{name: "build./", typ: tar.TypeDir},
		{name: "build./ok.txt", typ: tar.TypeReg, body: "x"},
		{name: "build./nul", typ: tar.TypeReg, body: "x"},
	}
	if got := extract("out", top...); !slices.Equal(got, []string{"build./nul"}) {
		t.Errorf("rename out: refused %q, want only build./nul", got)
	}
	if got := extract(".", top...); !slices.Equal(got, []string{"build./nul"}) {
		t.Errorf("rename .: refused %q, want only build./nul", got)
	}
	got, err := extractErr("con", top...)
	if runtime.GOOS == "windows" {
		// checkRename refuses a device name before the first entry.
		if err == nil || !strings.Contains(err.Error(), "bad rename") {
			t.Errorf("rename con: refused %q, %v; want a bad rename", got, err)
		}
	} else if err != nil || len(got) != len(top) {
		t.Errorf("rename con: refused %q, %v; want all entries", got, err)
	}
}

// A link that the process cannot make is refused, so that OnRefused can
// skip it, and fixLinks runs after the last entry.
func TestExtractLinkRefusal(t *testing.T) {
	dst, _ := sandboxDirs(t)
	fixed := 0
	entries, name, refusal := impossibleLink(t)
	setup := func(x *extractor) {
		x.linkRefusal = refusal
		x.fixLinks = func() error { fixed++; return nil }
	}
	entries = append(entries, entry{name: "ok", typ: tar.TypeSymlink, link: "x"})
	refused := extractWindows(t, dst, setup, entries...)
	if !slices.Equal(refused, []string{name}) {
		t.Errorf("refused %q, want only %s", refused, name)
	}
	if !hasExactName(t, dst, "ok") {
		t.Error("the link after the refused link is not there")
	}
	if fixed != 1 {
		t.Errorf("fixLinks ran %d times", fixed)
	}
}

// windowsDevice is a second form of the device rule, for the fuzz test.
var windowsDevice = regexp.MustCompile(`^(?i:CON|PRN|AUX|NUL|CONIN\$|CONOUT\$|COM[0-9\x{b9}\x{b2}\x{b3}]|LPT[0-9\x{b9}\x{b2}\x{b3}])$`)

// FuzzCheckWindowsName checks the Windows name rules with a second form of
// each rule, the case rule against strings.EqualFold, and that ExtractTar
// with the Windows rules makes only names that Windows can keep.
func FuzzCheckWindowsName(f *testing.F) {
	f.Add("a/b.txt", "A/B.TXT")
	f.Add("nul.txt", "con ")
	f.Add("x:y", "\u212a")
	f.Add("COM\u00b9", "dir/./sub/")
	f.Fuzz(func(t *testing.T, a, b string) {
		if checkWindowsName(a) == nil {
			for _, el := range strings.Split(a, "/") {
				if el == "" || el == "." || el == ".." {
					continue
				}
				base, _, _ := strings.Cut(el, ".")
				switch {
				case !utf8.ValidString(el):
					t.Fatalf("%q: element %q is not valid UTF-8", a, el)
				case strings.ContainsAny(el, ":\\<>\"|?*\x00\x1f\x7f"):
					t.Fatalf("%q: element %q has a character that Windows does not allow", a, el)
				case strings.HasSuffix(el, ".") || strings.HasSuffix(el, " "):
					t.Fatalf("%q: element %q ends with a dot or a space", a, el)
				case windowsDevice.MatchString(strings.TrimRight(base, " ")):
					t.Fatalf("%q: element %q is a device name", a, el)
				}
			}
		}
		if (foldName(a) == foldName(b)) != strings.EqualFold(a, b) {
			t.Fatalf("foldName and EqualFold differ for %q and %q", a, b)
		}

		// Extract both names, as files, with the Windows rules.
		if len(a) > 200 || len(b) > 200 {
			return
		}
		dst := t.TempDir()
		root, err := os.OpenRoot(dst)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, n := range []string{a, b} {
			if tw.WriteHeader(&tar.Header{Name: n, Typeflag: tar.TypeReg, Mode: 0o644}) != nil {
				return
			}
		}
		if tw.Close() != nil {
			return
		}
		skip := ExtractOptions{OnRefused: func(*UnsafeEntryError) error { return nil }}
		_ = extractTarRoot(bytes.NewReader(buf.Bytes()), root, skip, windowsNames)
		seen := map[string]string{}
		_ = filepath.WalkDir(dst, func(p string, d fs.DirEntry, err error) error {
			if err != nil || p == dst {
				return nil
			}
			rel, _ := filepath.Rel(dst, p)
			rel = filepath.ToSlash(rel)
			if err := checkWindowsName(rel); err != nil {
				t.Fatalf("extract made %q: %v", rel, err)
			}
			k := foldName(rel)
			if prev, ok := seen[k]; ok {
				t.Fatalf("extract made %q and %q", prev, rel)
			}
			seen[k] = rel
			return nil
		})
	})
}
