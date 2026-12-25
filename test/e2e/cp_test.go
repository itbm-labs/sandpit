//go:build e2e

package e2e

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// hostTree returns the files of a host folder as "path" for a folder,
// "path=contents" for a file and "path->target" for a link, sorted.
func hostTree(t testing.TB, root string) []string {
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
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			out = append(out, rel+"->"+target)
		case d.IsDir():
			out = append(out, rel+"/")
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out = append(out, rel+"="+strings.TrimSpace(string(b)))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// guestTree returns the files of a guest folder in the same form as
// hostTree.
func guestTree(t testing.TB, d *Daemon, name, root string) []string {
	t.Helper()
	out := d.Sh(t, name, `cd `+root+` && find . -mindepth 1 | sort | while read -r p; do
		p=${p#./}
		if [ -L "$p" ]; then echo "$p->$(readlink "$p")"
		elif [ -d "$p" ]; then echo "$p/"
		else echo "$p=$(cat "$p")"; fi
	done`)
	list := strings.Split(strings.TrimSpace(out), "\n")
	if len(list) == 1 && list[0] == "" {
		return nil
	}
	sort.Strings(list)
	return list
}

func sameTree(t testing.TB, what string, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s:\ngot  %q\nwant %q", what, got, want)
	}
}

// makeSource makes the host folder src with a.txt and sub/b.txt.
func makeSource(t testing.TB, dir string) string {
	t.Helper()
	src := filepath.Join(dir, "src")
	writeFile(t, filepath.Join(src, "a.txt"), "a")
	writeFile(t, filepath.Join(src, "sub", "b.txt"), "b")
	return src
}

func TestCopyToSandbox(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, "")
	n := sb.Name
	host := NewWorkspace(t)
	src := makeSource(t, host)
	d.Sh(t, n, "mkdir -p /tmp/into /tmp/existing")
	srcTree := []string{"a.txt=a", "sub/", "sub/b.txt=b"}

	// A folder into a folder that exists: DST/src.
	d.MustRun(t, "cp", src, n+":/tmp/into")
	sameTree(t, "cp src NAME:/tmp/into", guestTree(t, d, n, "/tmp/into"), "src/", "src/a.txt=a", "src/sub/", "src/sub/b.txt=b")
	// A folder to a path that does not exist: DST gets the contents.
	d.MustRun(t, "cp", src, n+":/tmp/newdir")
	sameTree(t, "cp src NAME:/tmp/newdir", guestTree(t, d, n, "/tmp/newdir"), srcTree...)
	// SRC/. copies the contents into a folder that exists.
	d.MustRun(t, "cp", src+"/.", n+":/tmp/existing")
	sameTree(t, "cp src/. NAME:/tmp/existing", guestTree(t, d, n, "/tmp/existing"), srcTree...)
	// A file to a folder, and to a new name.
	d.MustRun(t, "cp", filepath.Join(src, "a.txt"), n+":/tmp/into/")
	d.MustRun(t, "cp", filepath.Join(src, "a.txt"), n+":/tmp/renamed.txt")
	if out := d.Sh(t, n, "cat /tmp/into/a.txt /tmp/renamed.txt"); out != "aa" {
		t.Errorf("file copies: %q", out)
	}
	// A relative sandbox path starts at the workdir.
	d.MustRun(t, "cp", filepath.Join(src, "a.txt"), n+":rel.txt")
	if out := d.Sh(t, n, "cat /home/agent/workspace/rel.txt"); out != "a" {
		t.Errorf("relative copy: %q", out)
	}
	// A destination folder that does not exist, with a trailing slash.
	if r := d.Run(t, "cp", src, n+":/tmp/no/such/"); r.Code == 0 {
		t.Errorf("a copy to a folder that does not exist worked: %s", r)
	}
	// The mode bits pass through.
	tool := filepath.Join(host, "tool.sh")
	writeFile(t, tool, "#!/bin/sh\necho tool\n")
	if err := os.Chmod(tool, 0o750); err != nil {
		t.Fatal(err)
	}
	d.MustRun(t, "cp", tool, n+":/tmp/tool.sh")
	if out := d.Sh(t, n, "stat -c %a /tmp/tool.sh && /tmp/tool.sh"); out != "750\ntool\n" {
		t.Errorf("mode and run of a copied script: %q", out)
	}

	// A link is copied as a link, and -L copies its target.
	if err := os.Symlink("a.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	d.MustRun(t, "cp", filepath.Join(src, "link"), n+":/tmp/link-copy")
	if out := d.Sh(t, n, "readlink /tmp/link-copy"); out != "a.txt\n" {
		t.Errorf("cp of a link: %q", out)
	}
	d.MustRun(t, "cp", "-L", filepath.Join(src, "link"), n+":/tmp/link-followed")
	if out := d.Sh(t, n, "[ ! -L /tmp/link-followed ] && cat /tmp/link-followed"); out != "a" {
		t.Errorf("cp -L of a link: %q", out)
	}
	// Links that point out of SRC stay links, as in a Python venv.
	venv := filepath.Join(host, "venv")
	writeFile(t, filepath.Join(venv, "bin", "activate"), "# activate")
	if err := os.Symlink("/usr/bin/python3", filepath.Join(venv, "bin", "python")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../shared", filepath.Join(venv, "bin", "shared")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(venv, "pyvenv.cfg"), "home = /usr/bin")
	d.MustRun(t, "cp", venv, n+":/tmp/venv")
	if out := d.Sh(t, n, "readlink /tmp/venv/bin/python && readlink /tmp/venv/bin/shared && cat /tmp/venv/pyvenv.cfg"); out != "/usr/bin/python3\n../../shared\nhome = /usr/bin" {
		t.Errorf("cp of links out of SRC: %q", out)
	}

	// Errors.
	if r := d.Run(t, "cp", src, "no-such-sandbox:/tmp/"); r.Code != 125 || !strings.Contains(r.Stderr, "no sandbox") {
		t.Errorf("cp to an unknown sandbox: %s", r)
	}
	if r := d.Run(t, "cp", n+":/tmp/into", n+":/tmp/x"); r.Code != 125 {
		t.Errorf("cp between two sandboxes: %s", r)
	}
	if r := d.Run(t, "cp", filepath.Join(host, "missing"), n+":/tmp/"); r.Code != 125 {
		t.Errorf("cp of a missing host file: %s", r)
	}
}

func TestCopyFromSandbox(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, "")
	n := sb.Name
	d.Sh(t, n, "mkdir -p /tmp/src/sub && printf a > /tmp/src/a.txt && printf b > /tmp/src/sub/b.txt && "+
		"printf '#!/bin/sh\\n' > /tmp/src/run.sh && chmod 0750 /tmp/src/run.sh")
	srcTree := []string{"a.txt=a", "run.sh=#!/bin/sh", "sub/", "sub/b.txt=b"}
	host := NewWorkspace(t)

	// A folder to a host folder that exists: DST/src.
	into := filepath.Join(host, "into")
	mkdir(t, into)
	d.MustRun(t, "cp", n+":/tmp/src", into)
	sameTree(t, "cp NAME:/tmp/src into", hostTree(t, into), "src/", "src/a.txt=a", "src/run.sh=#!/bin/sh", "src/sub/", "src/sub/b.txt=b")
	if fi, err := os.Stat(filepath.Join(into, "src", "run.sh")); err != nil || fi.Mode().Perm() != 0o750 {
		t.Errorf("mode of run.sh on the host: %v %v", fi.Mode(), err)
	}
	// A folder to a host path that does not exist: DST gets the contents.
	newdir := filepath.Join(host, "newdir")
	d.MustRun(t, "cp", n+":/tmp/src", newdir)
	sameTree(t, "cp NAME:/tmp/src newdir", hostTree(t, newdir), srcTree...)
	// SRC/. to a folder that exists.
	existing := filepath.Join(host, "existing")
	mkdir(t, existing)
	d.MustRun(t, "cp", n+":/tmp/src/.", existing)
	sameTree(t, "cp NAME:/tmp/src/. existing", hostTree(t, existing), srcTree...)
	// A file to a new name, and into a folder.
	d.MustRun(t, "cp", n+":/tmp/src/a.txt", filepath.Join(host, "copy.txt"))
	d.MustRun(t, "cp", n+":/tmp/src/sub/b.txt", into)
	if got := readFile(t, filepath.Join(host, "copy.txt")) + readFile(t, filepath.Join(into, "b.txt")); got != "ab" {
		t.Errorf("file copies: %q", got)
	}
	// A host file belongs to the host user.
	if uid, _ := fileOwner(t, filepath.Join(host, "copy.txt")); uid != suite.uid {
		t.Errorf("a copied file belongs to UID %d, want %d", uid, suite.uid)
	}
	// Errors.
	if r := d.Run(t, "cp", n+":/no/such/path", host); r.Code != 125 {
		t.Errorf("cp of a missing guest path: %s", r)
	}
	if r := d.Run(t, "cp", n+":/tmp/src", filepath.Join(host, "no", "such")); r.Code != 125 || !strings.Contains(r.Stderr, "does not exist") {
		t.Errorf("cp to a host folder that does not exist: %s", r)
	}
}

func TestCopyTarStreams(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, "")
	n := sb.Name
	d.Sh(t, n, "mkdir -p /tmp/src/sub && printf a > /tmp/src/a.txt && printf b > /tmp/src/sub/b.txt")

	// "-" as DST writes a tar stream to stdout.
	r := d.MustRun(t, "cp", n+":/tmp/src", "-")
	var names []string
	tr := tar.NewReader(strings.NewReader(r.Stdout))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read the tar stream: %v", err)
		}
		names = append(names, strings.TrimSuffix(hdr.Name, "/"))
	}
	sort.Strings(names)
	if strings.Join(names, " ") != "src src/a.txt src/sub src/sub/b.txt" {
		t.Errorf("tar entries: %q", names)
	}

	// "-" as SRC reads a tar stream from stdin into a folder that exists.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range []struct{ name, body string }{{"in/x.txt", "x"}, {"in/deep/y.txt", "y"}} {
		_ = tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(f.body))
	}
	_ = tw.Close()
	d.Sh(t, n, "mkdir -p /tmp/fromtar")
	if r := d.RunWith(t, RunOptions{Stdin: bytes.NewReader(buf.Bytes())}, "cp", "-", n+":/tmp/fromtar"); r.Code != 0 {
		t.Fatalf("cp - NAME:/tmp/fromtar: %s", r)
	}
	sameTree(t, "tar from stdin", guestTree(t, d, n, "/tmp/fromtar"), "in/", "in/deep/", "in/deep/y.txt=y", "in/x.txt=x")
}

// TestCopyRefusesUnsafeLinks checks that a copy from a sandbox makes no
// links that point out of the target folder: in a folder, cp skips them with
// a warning and copies the rest, and a copy of only such a link fails. -L
// follows the link.
func TestCopyRefusesUnsafeLinks(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, "")
	n := sb.Name
	d.Sh(t, n, "mkdir -p /tmp/abs /tmp/up /tmp/safe && echo ok > /tmp/safe/ok && echo z > /tmp/abs/z && echo z > /tmp/up/z && "+
		"ln -s /etc/passwd /tmp/abs/pw && ln -s ../../../../etc/passwd /tmp/up/pw && ln -s ok /tmp/safe/rel")
	host := NewWorkspace(t)

	for _, src := range []string{"/tmp/abs", "/tmp/up"} {
		dst := filepath.Join(host, "folder-"+filepath.Base(src))
		if r := d.MustRun(t, "cp", n+":"+src, dst); !strings.Contains(r.Stderr, "cp skipped the link") || !strings.Contains(r.Stderr, "etc/passwd") {
			t.Errorf("cp of a folder with a link out of the target: want a warning: %s", r)
		}
		sameTree(t, "cp of a folder with a link out of the target", hostTree(t, dst), "z=z")
	}
	for _, src := range []string{"/tmp/abs/pw", "/tmp/up/pw"} {
		dst := filepath.Join(host, "out-"+strings.ReplaceAll(strings.Trim(src, "/"), "/", "-"))
		r := d.Run(t, "cp", n+":"+src, dst)
		if r.Code != 125 || !strings.Contains(r.Stderr, "refused tar entry") || !strings.Contains(r.Stderr, "-L") {
			t.Errorf("cp of a link out of the target: want exit code 125, a refusal and a hint for -L: %s", r)
		}
	}
	// No link to a host file was made.
	_ = filepath.WalkDir(host, func(p string, de fs.DirEntry, err error) error {
		if err == nil && de.Type()&fs.ModeSymlink != 0 {
			target, _ := os.Readlink(p)
			t.Errorf("the refused copy left the link %s -> %s", p, target)
		}
		return nil
	})

	// A link that stays in the folder is copied as a link.
	safe := filepath.Join(host, "safe")
	d.MustRun(t, "cp", n+":/tmp/safe", safe)
	sameTree(t, "cp of a safe link", hostTree(t, safe), "ok=ok", "rel->ok")

	// -L follows the link at SRC and copies the guest file.
	pw := filepath.Join(host, "passwd")
	d.MustRun(t, "cp", "-L", n+":/tmp/abs/pw", pw)
	if fi, err := os.Lstat(pw); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("cp -L did not write a file: %v %v", fi, err)
	}
	if got := readFile(t, pw); !strings.HasPrefix(got, "root:x:0:0:") {
		t.Errorf("cp -L copied %q, want the guest /etc/passwd", got)
	}
}
