package cli

import (
	"archive/tar"
	"bytes"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
)

// ent is one entry of a test tar stream.
type ent struct {
	name, body, link string
	typ              byte
	mode             int64
}

func tarOf(t *testing.T, ents ...ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range ents {
		hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Linkname: e.link, Mode: e.mode}
		if hdr.Typeflag == 0 {
			hdr.Typeflag = tar.TypeReg
		}
		if hdr.Mode == 0 {
			hdr.Mode = 0o644
			if hdr.Typeflag == tar.TypeDir {
				hdr.Mode = 0o755
			}
		}
		if hdr.Typeflag == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := io.WriteString(tw, e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// tarNames lists the entries of a tar stream as "name" for files and
// folders, and "name -> link" for links.
func tarNames(t *testing.T, data []byte) []string {
	t.Helper()
	var out []string
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("read tar: %v", err)
		}
		n := hdr.Name
		if hdr.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			n += "=" + string(b)
		}
		if hdr.Linkname != "" {
			n += " -> " + hdr.Linkname
		}
		out = append(out, n)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func cpBox(h *harness) {
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workspace: ptr("/home/agent/workspace"), Workdir: ptr("/home/agent/workspace")})
}

func TestCpOut(t *testing.T) {
	h := newHarness(t)
	cpBox(h)
	out := tarOf(t,
		ent{name: "out/", typ: tar.TypeDir},
		ent{name: "out/a.txt", body: "A"},
		ent{name: "out/sub/", typ: tar.TypeDir},
		ent{name: "out/sub/b.txt", body: "B"},
		ent{name: "out/link", typ: tar.TypeSymlink, link: "sub/b.txt"},
	)
	h.srv.Lock()
	h.srv.Files["box:/home/agent/workspace/out"] = out
	h.srv.Unlock()
	dest := h.workspace("dest")

	// A relative path starts at the workdir. DST is a folder: cp copies
	// SRC into it.
	h.mustRun(0, "cp", "box:out", "dest")
	if readFile(t, filepath.Join(dest, "out", "a.txt")) != "A" || readFile(t, filepath.Join(dest, "out", "link")) != "B" {
		t.Fatal("cp into a folder did not copy the files")
	}
	reqs := h.srv.RequestsTo("GET", "/v1/sandboxes/box/files")
	q, _ := url.ParseQuery(reqs[len(reqs)-1].Query)
	if q.Get("path") != "/home/agent/workspace/out" || q.Get("follow_links") == "true" {
		t.Errorf("query = %v", q)
	}

	// DST does not exist: cp makes it with the contents of SRC.
	h.mustRun(0, "cp", "-L", "box:/home/agent/workspace/out", filepath.Join(h.wd, "new"))
	if readFile(t, filepath.Join(h.wd, "new", "sub", "b.txt")) != "B" {
		t.Fatal("cp to a new name did not copy the files")
	}
	reqs = h.srv.RequestsTo("GET", "/v1/sandboxes/box/files")
	if q, _ := url.ParseQuery(reqs[len(reqs)-1].Query); q.Get("follow_links") != "true" {
		t.Errorf("-L query = %v", q)
	}

	// SRC/. copies the contents.
	d2 := h.workspace("d2")
	h.mustRun(0, "cp", "box:out/.", "d2")
	if readFile(t, filepath.Join(d2, "a.txt")) != "A" {
		t.Fatal("cp of the contents did not copy the files")
	}
	if _, err := os.Stat(filepath.Join(d2, "out")); err == nil {
		t.Error("cp of the contents made the folder out")
	}

	// "-" writes the raw tar stream.
	h.mustRun(0, "cp", "box:out", "-")
	if h.out() != string(out) {
		t.Errorf("cp to - wrote %d bytes, want %d", len(h.out()), len(out))
	}

	if code := h.run("cp", "box:out", "missing/x"); code != 1 || !strings.Contains(h.errs(), "does not exist") {
		t.Errorf("missing parent: exit %d, %q", code, h.errs())
	}
	if code := h.run("cp", "box:out", "missing/"); code != 1 {
		t.Errorf("missing folder: exit %d, %q", code, h.errs())
	}
	if code := h.run("cp", "box:nope", "dest"); code != 125 || !strings.Contains(h.errs(), "no such file") {
		t.Errorf("missing guest path: exit %d, %q", code, h.errs())
	}
	if code := h.run("cp", "a", "b"); code != 125 {
		t.Errorf("two host paths: exit %d", code)
	}
	if code := h.run("cp", "box:a", "box:b"); code != 125 {
		t.Errorf("two sandboxes: exit %d", code)
	}
}

func TestCpOutRefusesUnsafeArchives(t *testing.T) {
	h := newHarness(t)
	cpBox(h)
	outside := h.workspace("outside")
	tests := map[string][]byte{
		"dotdot": tarOf(t, ent{name: "evil/", typ: tar.TypeDir}, ent{name: "evil/../../outside/x", body: "pwned"}),
		"abs":    tarOf(t, ent{name: "evil/", typ: tar.TypeDir}, ent{name: outside + "/x", body: "pwned"}),
		"link": tarOf(t, ent{name: "evil/", typ: tar.TypeDir},
			ent{name: "evil/l", typ: tar.TypeSymlink, link: outside},
			ent{name: "evil/l/x", body: "pwned"}),
		"hardlink": tarOf(t, ent{name: "evil/", typ: tar.TypeDir}, ent{name: "evil/h", typ: tar.TypeLink, link: filepath.Join(outside, "keep")}),
		"device":   tarOf(t, ent{name: "evil/", typ: tar.TypeDir}, ent{name: "evil/dev", typ: tar.TypeChar}),
		// The extractor keeps the file, but removes the setuid and setgid
		// bits.
		"setuid": tarOf(t, ent{name: "evil/", typ: tar.TypeDir}, ent{name: "evil/suid", body: "#!/bin/sh", mode: 0o6755}),
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			h.srv.Lock()
			h.srv.Files["box:/evil"] = data
			h.srv.Unlock()
			dest := h.workspace("dest-" + name)
			code := h.run("cp", "box:/evil", dest)
			if name == "setuid" {
				fi, err := os.Stat(filepath.Join(dest, "evil", "suid"))
				if code != 0 || err != nil || fi.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
					t.Errorf("exit %d, stderr %q, file %v %v", code, h.errs(), fi, err)
				}
			} else if code != 1 || !strings.Contains(h.errs(), "Error: copy box:/evil") {
				t.Errorf("exit %d, stderr %q", code, h.errs())
			}
			ents, _ := os.ReadDir(outside)
			if len(ents) != 1 || readFile(t, filepath.Join(outside, "keep")) != "keep" {
				t.Errorf("the folder outside changed: %v", ents)
			}
			_ = filepath.Walk(dest, func(p string, fi os.FileInfo, err error) error {
				if err == nil && (fi.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeDevice|os.ModeCharDevice) != 0) {
					t.Errorf("unsafe file %s (%s)", p, fi.Mode())
				}
				return nil
			})
		})
	}
}

func TestCpIn(t *testing.T) {
	h := newHarness(t)
	cpBox(h)
	src := h.workspace("src")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{"a.txt": "A", "sub/b.txt": "B"} {
		if err := os.WriteFile(filepath.Join(src, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h.srv.Lock()
	h.srv.Files["box:/tmp"] = tarOf(t, ent{name: "tmp/", typ: tar.TypeDir})
	h.srv.Files["box:/tmp/file"] = tarOf(t, ent{name: "file", body: "old"})
	h.srv.Unlock()

	puts := func() []string {
		h.srv.Lock()
		defer h.srv.Unlock()
		var out []string
		for _, p := range h.srv.Puts {
			out = append(out, p.Sandbox+":"+p.Path+" "+strings.Join(tarNames(t, p.Tar), ","))
		}
		h.srv.Puts = nil
		return out
	}

	// A folder into a folder that exists.
	h.mustRun(0, "cp", "./src", "box:/tmp")
	if got := puts(); len(got) != 1 || got[0] != "box:/tmp src/,src/a.txt=A,src/sub/,src/sub/b.txt=B" {
		t.Errorf("folder into a folder: %q", got)
	}
	// The contents of a folder.
	h.mustRun(0, "cp", "src/.", "box:/tmp/")
	if got := puts(); len(got) != 1 || got[0] != "box:/tmp a.txt=A,sub/,sub/b.txt=B" {
		t.Errorf("contents: %q", got)
	}
	// A file to a new name.
	h.mustRun(0, "cp", "src/a.txt", "box:/tmp/renamed.txt")
	if got := puts(); len(got) != 1 || got[0] != "box:/tmp renamed.txt=A" {
		t.Errorf("file to a new name: %q", got)
	}
	// A folder to a new name, with a relative guest path.
	h.mustRun(0, "cp", "src", "box:copy")
	if got := puts(); len(got) != 1 || got[0] != "box:/home/agent/workspace copy/,copy/a.txt=A,copy/sub/,copy/sub/b.txt=B" {
		t.Errorf("folder to a new name: %q", got)
	}
	// A file onto a file.
	h.mustRun(0, "cp", "src/a.txt", "box:/tmp/file")
	if got := puts(); len(got) != 1 || got[0] != "box:/tmp file=A" {
		t.Errorf("file onto a file: %q", got)
	}
	// "-" sends stdin as it is.
	stream := tarOf(t, ent{name: "x.txt", body: "X"})
	h.stdin = bytes.NewReader(stream)
	h.mustRun(0, "cp", "-", "box:/tmp")
	h.srv.Lock()
	if len(h.srv.Puts) != 1 || !bytes.Equal(h.srv.Puts[0].Tar, stream) || h.srv.Puts[0].Path != "/tmp" {
		t.Errorf("cp - : %+v", h.srv.Puts)
	}
	h.srv.Puts = nil
	h.srv.Unlock()

	if code := h.run("cp", "src", "box:/tmp/file"); code != 1 || !strings.Contains(h.errs(), "onto the file") {
		t.Errorf("folder onto a file: exit %d, %q", code, h.errs())
	}
	if code := h.run("cp", "src", "box:/nope/"); code != 1 || !strings.Contains(h.errs(), "does not exist") {
		t.Errorf("missing guest folder: exit %d, %q", code, h.errs())
	}
	if code := h.run("cp", "src/a.txt/.", "box:/tmp"); code != 1 {
		t.Errorf("contents of a file: exit %d, %q", code, h.errs())
	}
	if code := h.run("cp", "nothere", "box:/tmp"); code != 1 {
		t.Errorf("missing host path: exit %d, %q", code, h.errs())
	}
	// A missing sandbox is a Sandpit error, not a missing folder.
	if code := h.run("cp", "src", "nobox:/tmp/"); code != 125 || !strings.Contains(h.errs(), `sandbox "nobox" not found`) {
		t.Errorf("missing sandbox: exit %d, %q", code, h.errs())
	}
	if got := puts(); len(got) != 0 {
		t.Errorf("failed copies sent %q", got)
	}
}

// TestCpInLink checks that a link at SRC is copied as a link, and that -L
// copies the file that it points to, with the name of the link.
func TestCpInLink(t *testing.T) {
	h := newHarness(t)
	cpBox(h)
	src := h.workspace("src")
	if err := os.MkdirAll(filepath.Join(src, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "dir", "a.txt"), []byte("A"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"link": "dir/a.txt", "dirlink": "dir"} {
		if err := os.Symlink(target, filepath.Join(src, name)); err != nil {
			t.Fatal(err)
		}
	}
	// A folder link in the parent path is resolved.
	if err := os.Symlink(src, filepath.Join(h.wd, "srclink")); err != nil {
		t.Fatal(err)
	}
	h.srv.Lock()
	h.srv.Files["box:/tmp"] = tarOf(t, ent{name: "tmp/", typ: tar.TypeDir})
	h.srv.Unlock()
	puts := func() []string {
		h.srv.Lock()
		defer h.srv.Unlock()
		var out []string
		for _, p := range h.srv.Puts {
			out = append(out, p.Sandbox+":"+p.Path+" "+strings.Join(tarNames(t, p.Tar), ","))
		}
		h.srv.Puts = nil
		return out
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"cp", "src/link", "box:/tmp"}, "box:/tmp link -> dir/a.txt"},
		{[]string{"cp", "srclink/link", "box:/tmp"}, "box:/tmp link -> dir/a.txt"},
		{[]string{"cp", "-L", "src/link", "box:/tmp"}, "box:/tmp link=A"},
		{[]string{"cp", "src/dirlink", "box:/tmp"}, "box:/tmp dirlink -> dir"},
		{[]string{"cp", "src/dirlink/.", "box:/tmp"}, "box:/tmp a.txt=A"},
	} {
		h.mustRun(0, tc.args...)
		if got := puts(); len(got) != 1 || got[0] != tc.want {
			t.Errorf("%q: sent %q, want %q", tc.args, got, tc.want)
		}
	}
}
