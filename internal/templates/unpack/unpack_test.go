//go:build unix

package unpack

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/sys/unix"
)

type ent struct {
	name string
	typ  byte
	body string
	link string
	mode int64
	uid  int
	gid  int
	xatt map[string]string
}

var testTime = time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)

func mkTar(t testing.TB, ents ...ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range ents {
		h := &tar.Header{
			Name:     e.name,
			Typeflag: e.typ,
			Linkname: e.link,
			Mode:     e.mode,
			Uid:      e.uid,
			Gid:      e.gid,
			ModTime:  testTime,
			Format:   tar.FormatPAX,
		}
		if h.Mode == 0 {
			h.Mode = 0o644
			if e.typ == tar.TypeDir {
				h.Mode = 0o755
			}
		}
		if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		for k, v := range e.xatt {
			if h.PAXRecords == nil {
				h.PAXRecords = map[string]string{}
			}
			h.PAXRecords["SCHILY.xattr."+k] = v
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatalf("write header %q: %v", e.name, err)
		}
		if e.typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func dir(name string) ent             { return ent{name: name, typ: tar.TypeDir} }
func file(name, body string) ent      { return ent{name: name, typ: tar.TypeReg, body: body} }
func symlink(name, target string) ent { return ent{name: name, typ: tar.TypeSymlink, link: target} }
func hardlink(name, target string) ent {
	return ent{name: name, typ: tar.TypeLink, link: target}
}

// writeLayers writes each tar as a blob file and returns the paths.
func writeLayers(t *testing.T, tars ...[]byte) []string {
	t.Helper()
	d := t.TempDir()
	var out []string
	for i, b := range tars {
		p := filepath.Join(d, "layer"+string(rune('a'+i)))
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// tree lists the files under root as "path type[:content or target]".
func tree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			out = append(out, rel+" -> "+l)
		case d.IsDir():
			out = append(out, rel+"/")
		case d.Type().IsRegular():
			b, _ := os.ReadFile(p)
			out = append(out, rel+"="+string(b))
		default:
			out = append(out, rel+" "+d.Type().String())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func wantTree(t *testing.T, root string, want ...string) {
	t.Helper()
	got := tree(t, root)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("tree mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestBasicEntries(t *testing.T) {
	dst := t.TempDir()
	tb := mkTar(t,
		dir("etc/"),
		file("etc/hosts", "localhost"),
		ent{name: "bin/su", typ: tar.TypeReg, body: "su", mode: 0o4755},
		ent{name: "tmp/", typ: tar.TypeDir, mode: 0o1777},
		symlink("etc/link", "/etc/hosts"),
		symlink("rel", "etc/hosts"),
		hardlink("etc/hosts2", "etc/hosts"),
		file("/abs/file", "x"),
		file("./dot/file", "y"),
	)
	if err := Tar(context.Background(), bytes.NewReader(tb), dst, Options{}); err != nil {
		t.Fatal(err)
	}
	wantTree(t, dst,
		"abs/", "abs/file=x", "bin/", "bin/su=su", "dot/", "dot/file=y",
		"etc/", "etc/hosts=localhost", "etc/hosts2=localhost", "etc/link -> /etc/hosts",
		"rel -> etc/hosts", "tmp/")

	fi, err := os.Stat(filepath.Join(dst, "bin/su"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&fs.ModeSetuid == 0 || fi.Mode().Perm() != 0o755 {
		t.Errorf("bin/su mode = %v, want setuid 0755", fi.Mode())
	}
	if !fi.ModTime().Equal(testTime) {
		t.Errorf("bin/su mtime = %v, want %v", fi.ModTime(), testTime)
	}
	fi, _ = os.Stat(filepath.Join(dst, "tmp"))
	if fi.Mode()&fs.ModeSticky == 0 || fi.Mode().Perm() != 0o777 {
		t.Errorf("tmp mode = %v, want sticky 0777", fi.Mode())
	}
	if !fi.ModTime().Equal(testTime) {
		t.Errorf("tmp mtime = %v, want %v", fi.ModTime(), testTime)
	}
	fi, _ = os.Lstat(filepath.Join(dst, "rel"))
	if !fi.ModTime().Equal(testTime) {
		t.Errorf("symlink mtime = %v, want %v", fi.ModTime(), testTime)
	}
	a, _ := os.Stat(filepath.Join(dst, "etc/hosts"))
	b, _ := os.Stat(filepath.Join(dst, "etc/hosts2"))
	if !os.SameFile(a, b) {
		t.Error("etc/hosts2 is not a hard link of etc/hosts")
	}
}

func TestWhiteouts(t *testing.T) {
	dst := t.TempDir()
	l1 := mkTar(t,
		dir("a/"), file("a/b", "1"), file("a/c", "2"), dir("a/d/"), file("a/d/e", "3"),
		file("keep", "k"), file("gone", "g"),
	)
	l2 := mkTar(t,
		file("a/.wh.b", ""),
		file("a/.wh.d", ""),
		file(".wh.gone", ""),
		file(".wh.missing", ""),
		file("x/.wh.y", ""),                   // folder x does not exist: nothing to do
		file("a/.wh..wh.plnk", ""),            // AUFS metadata: ignored
		file("new", "n"), file(".wh.new", ""), // same layer: the whiteout does not apply
	)
	if err := Layers(context.Background(), writeLayers(t, l1, l2), dst, Options{}); err != nil {
		t.Fatal(err)
	}
	wantTree(t, dst, "a/", "a/c=2", "keep=k", "new=n")
}

func TestOpaque(t *testing.T) {
	dst := t.TempDir()
	l1 := mkTar(t,
		dir("d/"), file("d/x", "1"), dir("d/sub/"), file("d/sub/y", "2"), file("other", "o"),
	)
	// The opaque marker comes after an entry of the same layer.
	l2 := mkTar(t,
		file("d/sub/z", "3"),
		file("d/.wh..wh..opq", ""),
		file("d/new", "4"),
	)
	if err := Layers(context.Background(), writeLayers(t, l1, l2), dst, Options{}); err != nil {
		t.Fatal(err)
	}
	wantTree(t, dst, "d/", "d/new=4", "d/sub/", "d/sub/z=3", "other=o")

	// Opaque root-level folder before the entries.
	dst2 := t.TempDir()
	l3 := mkTar(t, dir("e/"), file("e/.wh..wh..opq", ""), file("e/f", "5"))
	if err := Layers(context.Background(), writeLayers(t, l1, l3), dst2, Options{}); err != nil {
		t.Fatal(err)
	}
	wantTree(t, dst2, "d/", "d/sub/", "d/sub/y=2", "d/x=1", "e/", "e/f=5", "other=o")
}

func TestReplaceTypes(t *testing.T) {
	dst := t.TempDir()
	l1 := mkTar(t,
		dir("x/"), file("x/child", "c"),
		file("y", "file"),
		symlink("z", "y"),
		dir("w/"),
	)
	l2 := mkTar(t,
		file("x", "now a file"),
		dir("y/"),
		file("z", "not a link"),
		symlink("w", "x"),
	)
	if err := Layers(context.Background(), writeLayers(t, l1, l2), dst, Options{}); err != nil {
		t.Fatal(err)
	}
	wantTree(t, dst, "w -> x", "x=now a file", "y/", "z=not a link")
}

func TestHardLinks(t *testing.T) {
	ctx := context.Background()
	// A hard link to a file of an earlier layer.
	dst := t.TempDir()
	l1 := mkTar(t, file("a", "data"))
	l2 := mkTar(t, hardlink("b", "a"), hardlink("/c", "/a"))
	if err := Layers(ctx, writeLayers(t, l1, l2), dst, Options{}); err != nil {
		t.Fatal(err)
	}
	wantTree(t, dst, "a=data", "b=data", "c=data")

	bad := []struct {
		name string
		tar  []byte
	}{
		{"missing target", mkTar(t, hardlink("b", "nope"))},
		{"escape", mkTar(t, hardlink("b", "../outside/secret"))},
		{"folder target", mkTar(t, dir("d/"), hardlink("b", "d"))},
		{"self", mkTar(t, file("a", "x"), hardlink("a", "a"))},
		{"through symlink", mkTar(t, dir("real/"), file("real/f", "x"), symlink("l", "real"), hardlink("b", "l/f"))},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			outside := filepath.Join(base, "outside")
			os.MkdirAll(outside, 0o755)
			os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o644)
			dst := filepath.Join(base, "dst")
			if err := Tar(ctx, bytes.NewReader(tc.tar), dst, Options{}); err == nil {
				t.Fatal("no error")
			}
			if _, err := os.Lstat(filepath.Join(dst, "b")); err == nil {
				t.Error("link was made")
			}
		})
	}
}

func TestSymlinkEscape(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "passwd")
	os.WriteFile(secret, []byte("original"), 0o644)

	cases := []struct {
		name string
		ents []ent
	}{
		{"absolute link parent", []ent{symlink("a", outside), file("a/passwd", "pwned")}},
		{"etc link parent", []ent{symlink("a", "/etc"), file("a/passwd", "pwned")}},
		{"relative link parent", []ent{symlink("a", "../outside"), file("a/passwd", "pwned")}},
		{"in-root link parent", []ent{dir("real/"), symlink("a", "real"), file("a/passwd", "x")}},
		{"deep link parent", []ent{symlink("a", outside), file("a/b/c", "pwned")}},
		{"dir through link", []ent{symlink("a", outside), dir("a/sub/")}},
		{"link through link", []ent{symlink("a", outside), symlink("a/passwd", "x")}},
		{"hardlink through link", []ent{file("f", "x"), symlink("a", outside), hardlink("a/passwd", "f")}},
		{"opaque through link", []ent{symlink("a", outside), file("a/.wh..wh..opq", "")}},
		{"whiteout through link", []ent{symlink("a", outside), file("a/.wh.passwd", "")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "dst")
			err := Tar(ctx, bytes.NewReader(mkTar(t, tc.ents...)), dst, Options{})
			if err == nil {
				t.Fatal("no error")
			}
			if !strings.Contains(err.Error(), "symbolic link") {
				t.Errorf("error = %v, want a symbolic link error", err)
			}
			b, _ := os.ReadFile(secret)
			if string(b) != "original" {
				t.Fatalf("outside file changed: %q", b)
			}
			entries, _ := os.ReadDir(outside)
			if len(entries) != 1 {
				t.Fatalf("outside folder has %d entries", len(entries))
			}
		})
	}

	// A regular file over a symbolic link replaces the link. It does not
	// write through it.
	dst := filepath.Join(t.TempDir(), "dst")
	l1 := mkTar(t, symlink("l", secret))
	l2 := mkTar(t, file("l", "new"))
	if err := Layers(ctx, writeLayers(t, l1, l2), dst, Options{}); err != nil {
		t.Fatal(err)
	}
	wantTree(t, dst, "l=new")
	if b, _ := os.ReadFile(secret); string(b) != "original" {
		t.Fatalf("outside file changed: %q", b)
	}
}

func TestTraversal(t *testing.T) {
	for _, name := range []string{"../x", "a/../../x", "a/..", "..", "/../x", "a/../b"} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			dst := filepath.Join(base, "dst")
			err := Tar(context.Background(), bytes.NewReader(mkTar(t, file(name, "x"))), dst, Options{})
			if err == nil {
				t.Fatal("no error")
			}
			if _, err := os.Stat(filepath.Join(base, "x")); err == nil {
				t.Fatal("file escaped")
			}
		})
	}
}

func TestCleanName(t *testing.T) {
	tests := []struct {
		in, want string
		err      bool
	}{
		{"a", "a", false},
		{"./a/b/", "a/b", false},
		{"/etc/passwd", "etc/passwd", false},
		{"//a//b", "a/b", false},
		{"./", ".", false},
		{"/", ".", false},
		{"a/./b", "a/b", false},
		{"", "", true},
		{"..", "", true},
		{"a/../b", "", true},
		{"a\x00b", "", true},
		{strings.Repeat("a", maxNameLen+1), "", true},
	}
	for _, tc := range tests {
		got, err := cleanName(tc.in)
		if (err != nil) != tc.err || got != tc.want {
			t.Errorf("cleanName(%q) = %q, %v; want %q, err %v", tc.in, got, err, tc.want, tc.err)
		}
	}
}

func TestParentIsFile(t *testing.T) {
	dst := t.TempDir()
	err := Tar(context.Background(), bytes.NewReader(mkTar(t, file("a", "x"), file("a/b", "y"))), dst, Options{})
	if err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Fatalf("error = %v, want not a folder", err)
	}
}

func TestRootEntry(t *testing.T) {
	dst := t.TempDir()
	if err := Tar(context.Background(), bytes.NewReader(mkTar(t, dir("./"), file("a", "x"))), dst, Options{}); err != nil {
		t.Fatal(err)
	}
	if err := Tar(context.Background(), bytes.NewReader(mkTar(t, file(".", "x"))), dst, Options{}); err == nil {
		t.Fatal("no error for a file over the root folder")
	}
}

func TestCompression(t *testing.T) {
	plain := mkTar(t, dir("d/"), file("d/f", strings.Repeat("hello ", 1000)))
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(plain)
	zw.Close()
	var zs bytes.Buffer
	ze, err := zstd.NewWriter(&zs)
	if err != nil {
		t.Fatal(err)
	}
	ze.Write(plain)
	ze.Close()
	for name, blob := range map[string][]byte{"tar": plain, "gzip": gz.Bytes(), "zstd": zs.Bytes()} {
		t.Run(name, func(t *testing.T) {
			dst := t.TempDir()
			if err := Layers(context.Background(), writeLayers(t, blob), dst, Options{}); err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(dst, "d/f"))
			if err != nil || len(b) != 6000 {
				t.Fatalf("d/f: %d bytes, %v", len(b), err)
			}
		})
	}

	// An empty blob is an empty layer.
	if err := Layers(context.Background(), writeLayers(t, nil), t.TempDir(), Options{}); err != nil {
		t.Fatalf("empty blob: %v", err)
	}
	// A corrupt gzip stream fails.
	bad := append([]byte{}, gz.Bytes()...)
	bad[len(bad)-5] ^= 0xff
	if err := Layers(context.Background(), writeLayers(t, bad), t.TempDir(), Options{}); err == nil {
		t.Fatal("no error for a corrupt gzip layer")
	}
}

func TestSizeLimit(t *testing.T) {
	tb := mkTar(t, file("a", strings.Repeat("x", 1000)), file("b", strings.Repeat("y", 1000)))
	err := Tar(context.Background(), bytes.NewReader(tb), t.TempDir(), Options{MaxBytes: 1500})
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("error = %v, want errTooLarge", err)
	}
	// A zstd bomb: a small blob that expands to much more than the limit.
	var zs bytes.Buffer
	ze, _ := zstd.NewWriter(&zs)
	ze.Write(mkTar(t, file("big", strings.Repeat("z", 1<<20))))
	ze.Close()
	err = Layers(context.Background(), writeLayers(t, zs.Bytes()), t.TempDir(), Options{MaxBytes: 1 << 16})
	if !errors.Is(err, errTooLarge) {
		t.Fatalf("bomb error = %v, want errTooLarge", err)
	}
}

func TestChownAndDevices(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dst := t.TempDir()
	tb := mkTar(t,
		ent{name: "d/", typ: tar.TypeDir, uid: 5, gid: 6, mode: 0o755},
		ent{name: "d/f", typ: tar.TypeReg, body: "x", uid: 7, gid: 8, mode: 0o2755},
		ent{name: "d/l", typ: tar.TypeSymlink, link: "f", uid: 9, gid: 10},
		ent{name: "fifo", typ: tar.TypeFifo, mode: 0o600, uid: 1, gid: 1},
		ent{name: "null", typ: tar.TypeChar, mode: 0o666},
	)
	var calls int
	chown := func(uid, gid int) (int, int, bool) {
		calls++
		return uid + 1000, gid + 2000, true
	}
	if err := Tar(context.Background(), bytes.NewReader(tb), dst, Options{Chown: chown}); err != nil {
		t.Fatal(err)
	}
	check := func(name string, uid, gid uint32) {
		t.Helper()
		fi, err := os.Lstat(filepath.Join(dst, name))
		if err != nil {
			t.Fatal(err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		if st.Uid != uid || st.Gid != gid {
			t.Errorf("%s owner = %d:%d, want %d:%d", name, st.Uid, st.Gid, uid, gid)
		}
	}
	check("d", 1005, 2006)
	check("d/f", 1007, 2008)
	check("d/l", 1009, 2010)
	check("fifo", 1001, 2001)
	fi, _ := os.Stat(filepath.Join(dst, "d/f"))
	if fi.Mode()&fs.ModeSetgid == 0 {
		t.Errorf("d/f mode = %v, want setgid after chown", fi.Mode())
	}
	fi, _ = os.Lstat(filepath.Join(dst, "fifo"))
	if fi.Mode()&fs.ModeNamedPipe == 0 {
		t.Errorf("fifo mode = %v", fi.Mode())
	}
	if calls < 5 {
		t.Errorf("chown calls = %d", calls)
	}

	// SkipDevices skips FIFOs and device nodes.
	dst2 := t.TempDir()
	if err := Tar(context.Background(), bytes.NewReader(tb), dst2, Options{SkipDevices: true}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"fifo", "null"} {
		if _, err := os.Lstat(filepath.Join(dst2, n)); err == nil {
			t.Errorf("%s exists with SkipDevices", n)
		}
	}
}

func TestXattrs(t *testing.T) {
	dst := t.TempDir()
	tb := mkTar(t, ent{name: "f", typ: tar.TypeReg, body: "x", xatt: map[string]string{
		"user.test":           "1",
		"user.overlay.opaque": "y",
		"security.capability": "z",
		"trusted.overlay.x":   "w",
	}})
	if err := Tar(context.Background(), bytes.NewReader(tb), dst, Options{}); err != nil {
		t.Fatal(err)
	}
	// The attributes are optional, so only check what must not be there.
	buf := make([]byte, 64)
	if n, err := unix.Getxattr(filepath.Join(dst, "f"), "user.overlay.opaque", buf); err == nil {
		t.Errorf("user.overlay.opaque was set to %q", buf[:n])
	}
	if n, err := unix.Getxattr(filepath.Join(dst, "f"), "security.capability", buf); err == nil {
		t.Errorf("security.capability was set to %q", buf[:n])
	}
}

func TestContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := Tar(ctx, bytes.NewReader(mkTar(t, file("a", "x"))), t.TempDir(), Options{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestUnsupportedType(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "x", Typeflag: 'Z', Mode: 0o644})
	tw.Close()
	if err := Tar(context.Background(), &buf, t.TempDir(), Options{}); err == nil {
		t.Fatal("no error for an unknown entry type")
	}
}

// TestBusyboxFixture extracts a real root file system, when the fixture
// exists.
func TestBusyboxFixture(t *testing.T) {
	const fixture = "/tmp/claude-0/fixtures/busybox-rootfs.tar"
	if _, err := os.Stat(fixture); err != nil {
		t.Skip("no busybox fixture")
	}
	dst := t.TempDir()
	if err := Layers(context.Background(), []string{fixture}, dst, Options{SkipDevices: true}); err != nil {
		t.Fatal(err)
	}
	a, err := os.Stat(filepath.Join(dst, "bin", "["))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(filepath.Join(dst, "bin", "sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(a, b) {
		t.Error("bin/sh is not a hard link of bin/[")
	}
	if a.Mode().Perm() != 0o755 {
		t.Errorf("bin/[ mode = %v", a.Mode())
	}
}

// TestFolders checks that Folders calls the target of each folder with
// layers one time, in order, and that the limits apply to all the folders
// together.
func TestFolders(t *testing.T) {
	blobs := writeLayers(t, mkTar(t, file("a", "1")), mkTar(t, file("b", "22")), mkTar(t, file("c", "333")))
	base := t.TempDir()
	folders := []Folder{
		{Dir: base + "/0"},
		{Dir: base + "/1", Layers: blobs[:2]},
		{Dir: base + "/2", Layers: blobs[2:]},
	}
	var calls []string
	target := func(i int) (string, func() error, error) {
		calls = append(calls, fmt.Sprint("open ", i))
		return folders[i].Dir, func() error { calls = append(calls, fmt.Sprint("done ", i)); return nil }, nil
	}
	if err := Folders(t.Context(), folders, Options{SkipDevices: true}, target); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(calls, ", "); got != "open 1, done 1, open 2, done 2" {
		t.Errorf("calls = %s", got)
	}
	wantTree(t, base+"/1", "a=1", "b=22")
	wantTree(t, base+"/2", "c=333")

	err := Folders(t.Context(), folders, Options{SkipDevices: true, MaxBytes: 5}, target)
	if !errors.Is(err, errTooLarge) || !strings.Contains(err.Error(), "layer 3 of 3") {
		t.Errorf("the limit of all the folders: %v", err)
	}

	errDone := errors.New("cannot unmount")
	err = Folders(t.Context(), folders, Options{SkipDevices: true}, func(i int) (string, func() error, error) {
		return folders[i].Dir, func() error { return errDone }, nil
	})
	if !errors.Is(err, errDone) {
		t.Errorf("the error of done: %v", err)
	}
}
