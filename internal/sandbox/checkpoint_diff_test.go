package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// diskLayer makes a layer from short descriptions: "path=text" is a file,
// "path/" a folder, "path->target" a symbolic link, "path=>target" a hard
// link, "-path" a removed path, and "path/!" an opaque folder.
func diskLayer(t testing.TB, entries ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(h *tar.Header, body string) {
		h.Size = int64(len(body))
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range entries {
		if p, ok := strings.CutPrefix(e, "-"); ok {
			add(&tar.Header{Name: path.Join(path.Dir(p), whiteoutPrefix+path.Base(p)), Typeflag: tar.TypeReg}, "")
		} else if p, ok := strings.CutSuffix(e, "/!"); ok {
			add(&tar.Header{Name: p + "/", Typeflag: tar.TypeDir, Mode: 0o755}, "")
			add(&tar.Header{Name: p + "/" + whiteoutOpaque, Typeflag: tar.TypeReg}, "")
		} else if strings.HasSuffix(e, "/") {
			add(&tar.Header{Name: e, Typeflag: tar.TypeDir, Mode: 0o755}, "")
		} else if p, to, ok := strings.Cut(e, "=>"); ok {
			add(&tar.Header{Name: p, Typeflag: tar.TypeLink, Linkname: to, Mode: 0o644}, "")
		} else if p, to, ok := strings.Cut(e, "->"); ok {
			add(&tar.Header{Name: p, Typeflag: tar.TypeSymlink, Linkname: to, Mode: 0o777}, "")
		} else if p, body, ok := strings.Cut(e, "="); ok {
			add(&tar.Header{Name: p, Typeflag: tar.TypeReg, Mode: 0o644}, body)
		} else {
			t.Fatalf("bad entry %q", e)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func manifestOf(t testing.TB, entries ...string) diskManifest {
	t.Helper()
	man, err := readManifest(bytes.NewReader(diskLayer(t, entries...)), 1000)
	if err != nil {
		t.Fatal(err)
	}
	return man
}

func showChanges(c *CheckpointChanges) []string {
	out := []string{}
	for _, x := range c.Changes {
		s := strings.ToUpper(string(x.Status[:1])) + " " + x.Path
		if x.Folder {
			s += "/"
		}
		out = append(out, s)
	}
	return out
}

func TestCompareManifests(t *testing.T) {
	// The files below the layers.
	files := []string{"etc", "etc/passwd", "etc/ssl", "etc/ssl/cert", "usr", "usr/bin", "usr/bin/tool"}
	below := func(p string) (bool, bool) { return slices.Contains(files, p), true }
	for _, tc := range []struct {
		name    string
		a, b    []string
		known   []string // with below
		unknown []string // with no below; nil means as known
	}{
		{"same", []string{"etc/", "etc/passwd=x", "home/a->b"}, []string{"etc/", "etc/passwd=x", "home/a->b"}, []string{}, nil},
		{"new file", nil, []string{"home/", "home/a=1"}, []string{"A home/a"}, nil},
		{"file below changed", nil, []string{"etc/", "etc/passwd=x"}, []string{"M etc/passwd"}, []string{"A etc/passwd"}},
		{"changed again", []string{"etc/", "etc/passwd=x"}, []string{"etc/", "etc/passwd=y"}, []string{"M etc/passwd"}, nil},
		{"file removed", []string{"home/", "home/a=1"}, []string{"home/"}, []string{"D home/a"}, nil},
		{"file below removed", nil, []string{"etc/", "-etc/passwd"}, []string{"D etc/passwd"}, nil},
		{"file below came back", []string{"etc/", "-etc/passwd"}, nil, []string{"A etc/passwd"}, nil},
		{"file below went back", []string{"etc/", "etc/passwd=x"}, nil, []string{"M etc/passwd"}, []string{"D etc/passwd"}},
		{"whiteout of nothing", nil, []string{"-home"}, []string{}, []string{"D home"}},
		{"folder removed", []string{"home/", "home/a/", "home/a/1=1", "home/a/2=2", "home/a.txt=x"}, []string{"home/", "home/a.txt=x"},
			[]string{"D home/a/"}, []string{"D home/a/1", "D home/a/2"}},
		{"folder below removed", []string{"etc/", "etc/ssl/", "etc/ssl/new=1"}, []string{"etc/", "-etc/ssl"}, []string{"D etc/ssl/"}, nil},
		{"folder below replaced", nil, []string{"etc/", "etc/ssl/!", "etc/ssl/x=1"}, []string{"M etc/ssl/", "A etc/ssl/x"}, []string{"A etc/ssl/x"}},
		{"file in a replaced folder", []string{"etc/", "etc/ssl/!"}, []string{"etc/", "etc/ssl/!", "etc/ssl/cert=1"}, []string{"A etc/ssl/cert"}, nil},
		{"file to folder", []string{"a=1"}, []string{"a/", "a/b=1"}, []string{"M a/", "A a/b"}, nil},
		{"folder to link", []string{"a/", "a/b=1"}, []string{"a->b"}, []string{"M a", "D a/b"}, nil},
		{"link target", []string{"a->b"}, []string{"a->c"}, []string{"M a"}, nil},
		{"hard link", []string{"a=1", "b=1"}, []string{"a=1", "b=>a"}, []string{}, nil},
		{"hard link to other text", []string{"a=1", "b=1"}, []string{"a=2", "b=>a"}, []string{"M a", "M b"}, nil},
		{"order", nil, []string{"b/", "b/z=1", "b.txt=1", "a=1"}, []string{"A a", "A b/z", "A b.txt"}, nil},
	} {
		a, b := manifestOf(t, tc.a...), manifestOf(t, tc.b...)
		if got := showChanges(compareManifests(a, b, below, "")); !slices.Equal(got, tc.known) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.known)
		}
		want := tc.unknown
		if want == nil {
			want = tc.known
		}
		if got := showChanges(compareManifests(a, b, nil, "")); !slices.Equal(got, want) {
			t.Errorf("%s with no files below: %q, want %q", tc.name, got, want)
		}
	}
	// The rights count, the times do not.
	a, b := manifestOf(t, "a=1"), manifestOf(t, "a=1")
	b["a"].mode = 0o755
	c := compareManifests(a, b, nil, "/")
	if got := showChanges(c); !slices.Equal(got, []string{"M /a"}) {
		t.Errorf("other mode: %q", got)
	}
	if m := c.Changes[0].Mode; m == nil || *m != (ModeChange{Old: 0o644, New: 0o755}) {
		t.Errorf("other mode: %+v", m)
	}
	b["a"].mode, b["a"].uid = 0o644, 7
	if c := compareManifests(a, b, nil, "/"); len(c.Changes) != 1 || c.Changes[0].Mode != nil {
		t.Errorf("other owner: %+v", c.Changes)
	}
}

func TestCompareManifestsLimit(t *testing.T) {
	b := diskManifest{}
	for i := range maxDiffChanges + 5 {
		b[fmt.Sprintf("f%05d", i)] = &diskEntry{kind: tar.TypeReg}
	}
	c := compareManifests(diskManifest{}, b, nil, "")
	if len(c.Changes) != maxDiffChanges || !c.More {
		t.Errorf("%d changes, more %v", len(c.Changes), c.More)
	}
}

// sparseLayer returns a layer with one sparse file of an exabyte and no
// data. The tar writer of Go makes no such file.
func sparseLayer(t *testing.T) []byte {
	t.Helper()
	var recs string
	for _, r := range []string{"GNU.sparse.size=1152921504606846976", "GNU.sparse.numblocks=1", "GNU.sparse.map=0,0"} {
		n := len(r) + 4 // two digits, a space and a line end
		recs += fmt.Sprintf("%d %s\n", n, r)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "pax", Typeflag: tar.TypeReg, Size: int64(len(recs)), Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(recs)); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "big", Typeflag: tar.TypeReg, Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	// Make the first file the PAX header of the second one.
	h := buf.Bytes()[:512]
	h[156] = tar.TypeXHeader
	copy(h[148:156], "        ")
	sum := 0
	for _, b := range h {
		sum += int(b)
	}
	copy(h[148:156], fmt.Sprintf("%06o\x00 ", sum))
	h2, err := tar.NewReader(bytes.NewReader(buf.Bytes())).Next()
	if err != nil || h2.Size != 1<<60 {
		t.Fatalf("header = %+v, %v", h2, err)
	}
	return buf.Bytes()
}

func TestReadManifestErrors(t *testing.T) {
	raw := func(h *tar.Header) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		_ = tw.Close()
		return buf.Bytes()
	}
	for name, data := range map[string][]byte{
		"parent folder": raw(&tar.Header{Name: "a/../../b", Typeflag: tar.TypeReg}),
		"long path":     raw(&tar.Header{Name: strings.Repeat("a/", 3000) + "b", Typeflag: tar.TypeReg}),
		"long link":     raw(&tar.Header{Name: "a", Typeflag: tar.TypeSymlink, Linkname: strings.Repeat("b", 5000)}),
		"hard link":     raw(&tar.Header{Name: "a", Typeflag: tar.TypeLink, Linkname: "../b"}),
		"sparse file":   sparseLayer(t),
		"not a tar":     bytes.Repeat([]byte("x"), 1024),
		"cut":           diskLayer(t, "a="+strings.Repeat("x", 2000))[:1024],
	} {
		if _, err := readManifest(bytes.NewReader(data), 10); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := readManifest(bytes.NewReader(diskLayer(t, "a=1", "b=1", "c=1")), 2); !errors.Is(err, errManifestLimit) {
		t.Errorf("too many entries: %v", err)
	}
}

func FuzzReadManifest(f *testing.F) {
	f.Add(diskLayer(f, "etc/", "etc/passwd=x", "-etc/shadow", "a->b", "etc/c=>etc/passwd", "etc/ssl/!"))
	f.Add(diskLayer(f, "./a/b/c=1"))
	f.Fuzz(func(t *testing.T, data []byte) {
		man, err := readManifest(bytes.NewReader(data), 100)
		if err != nil {
			return
		}
		for p := range man {
			if p != strings.TrimPrefix(path.Clean("/"+p), "/") {
				t.Errorf("path %q is not clean", p)
			}
		}
		for _, c := range compareManifests(man, diskManifest{}, nil, "/").Changes {
			if strings.ContainsAny(c.Path, "\x1b\n\r\x00") {
				t.Errorf("path %q has control characters", c.Path)
			}
		}
		if c := compareManifests(man, man, nil, "/"); len(c.Changes) != 0 {
			t.Errorf("a layer differs from itself: %+v", c.Changes)
		}
	})
}

func TestCheckpointDiff(t *testing.T) {
	te := newSnapEnv(t)
	evil := "home/agent/evil\x1b[2J"
	if goruntime.GOOS == "windows" {
		// Windows permits only the control characters from U+0080 in a name.
		evil = "home/agent/evil\u009b[2J"
	}
	ws := gitRepo(t, "proj")
	writeText(t, filepath.Join(ws, "code.txt"), "one\n")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws})
	te.snapGuest(sb.ID)
	te.writeDisk(sb.ID, "home/agent/notes", "one")
	te.writeDisk(sb.ID, "tmp/scratch", "one")
	te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Name: "first"})
	te.writeDisk(sb.ID, "home/agent/notes", "two")
	te.writeDisk(sb.ID, evil, "x")
	te.writeDisk(sb.ID, "tmp/scratch", "two")
	writeText(t, filepath.Join(ws, "code.txt"), "one\ntwo\n")
	writeText(t, filepath.Join(ws, "new.txt"), "new\n")
	te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Name: "second"})

	check := func(when string, req CheckpointDiffRequest, disk, files []string) *CheckpointDiff {
		t.Helper()
		req.Sandbox = sb.Name
		d, err := te.m.DiffCheckpoint(bg, req)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if disk == nil != (d.Disk == nil) || disk != nil && !slices.Equal(showChanges(d.Disk), disk) {
			t.Errorf("%s: disk %+v, want %q", when, d.Disk, disk)
		}
		if files == nil != (d.Workspace == nil) || files != nil && !slices.Equal(showChanges(d.Workspace), files) {
			t.Errorf("%s: workspace %+v, want %q", when, d.Workspace, files)
		}
		return d
	}
	disk := []string{"A /home/agent/evil [2J", "M /home/agent/notes"}
	files := []string{"M code.txt", "A new.txt"}
	d := check("two checkpoints", CheckpointDiffRequest{From: "first", To: "second", Patch: true}, disk, files)
	if !strings.Contains(d.Patch, "+two") || d.PatchMore || d.Workspace.Changes[0].Added != 1 || d.Disk.Changes[1].NewSize != 3 {
		t.Errorf("diff = %+v", d)
	}
	check("the other way", CheckpointDiffRequest{From: "second", To: "first"},
		[]string{"D /home/agent/evil [2J", "M /home/agent/notes"}, []string{"M code.txt", "D new.txt"})
	check("now, stopped", CheckpointDiffRequest{From: "first"}, disk, files)
	if te.snap.copies != 2 {
		t.Errorf("%d copies: the comparison of a stopped sandbox needs no copy", te.snap.copies)
	}
	check("no change", CheckpointDiffRequest{From: CheckpointLatest, To: CheckpointCurrent}, []string{}, []string{})
	te.mustOp(te.m.Start(bg, sb.Name))
	check("now, running", CheckpointDiffRequest{From: "first"}, disk, files)
	if te.snap.layers != 1 {
		t.Errorf("%d copies of the layers", te.snap.layers)
	}
	check("only the disk", CheckpointDiffRequest{From: "first", Parts: []CheckpointPart{CheckpointDisk}}, disk, nil)
	check("only the workspace", CheckpointDiffRequest{From: "first", Parts: []CheckpointPart{CheckpointWorkspace}}, nil, files)

	te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Name: "files", Parts: []CheckpointPart{CheckpointWorkspace}})
	d = check("one with no disk", CheckpointDiffRequest{From: "first", To: "files"}, nil, files)
	if len(d.Notes) != 1 || !strings.Contains(d.Notes[0], "Checkpoint files does not have the disk") {
		t.Errorf("notes = %q", d.Notes)
	}
	_, err := te.m.DiffCheckpoint(bg, CheckpointDiffRequest{Sandbox: sb.Name, From: "first", To: "files", Parts: []CheckpointPart{CheckpointDisk}})
	wantCode(t, err, CodeInvalid)
	_, err = te.m.DiffCheckpoint(bg, CheckpointDiffRequest{Sandbox: sb.Name, From: "first", To: "gone"})
	wantCode(t, err, CodeNotFound)

	// The folder of the workspace is gone: the disk still has a comparison.
	if goruntime.GOOS == "windows" {
		// Windows does not rename a folder that the Git guard watches.
		te.mustOp(te.m.Stop(bg, sb.Name, 0))
	}
	if err := os.Rename(ws, ws+".moved"); err != nil {
		t.Fatal(err)
	}
	d = check("no workspace", CheckpointDiffRequest{From: "first"}, disk, nil)
	if len(d.Notes) != 1 || !strings.Contains(d.Notes[0], "no workspace") {
		t.Errorf("notes = %q", d.Notes)
	}
	te.noLeftovers(sb.ID)
}

// A change of only the mode of a file of the workspace tells the two modes.
func TestCheckpointDiffMode(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("Windows has no executable bit")
	}
	te := newSnapEnv(t)
	ws := gitRepo(t, "proj")
	script := filepath.Join(ws, "run.sh")
	writeText(t, script, "#!/bin/sh\n")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws})
	te.snapGuest(sb.ID)
	te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Name: "first"})
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(ws, "new.sh"), "x\n")
	d, err := te.m.DiffCheckpoint(bg, CheckpointDiffRequest{Sandbox: sb.Name, From: "first", Parts: []CheckpointPart{CheckpointWorkspace}})
	if err != nil {
		t.Fatal(err)
	}
	c := d.Workspace.Changes
	if !slices.Equal(showChanges(d.Workspace), []string{"A new.sh", "M run.sh"}) || c[0].Mode != nil || c[1].Mode == nil || *c[1].Mode != (ModeChange{Old: 0o644, New: 0o755}) {
		t.Errorf("changes = %+v", c)
	}
}

func TestCheckpointDiffReview(t *testing.T) {
	te := newSnapEnv(t)
	sb, _, _ := reviewBox(te, "proj", guestproto.FeaturePortForward, guestproto.FeatureDiskFreeze, guestproto.FeatureReview)
	te.writeDisk(sb.ID, "review/a.txt", "one")
	te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Name: "first"})
	te.writeDisk(sb.ID, "review/a.txt", "two")
	d, err := te.m.DiffCheckpoint(bg, CheckpointDiffRequest{Sandbox: sb.Name, From: "first"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Review == nil || !slices.Equal(showChanges(d.Review), []string{"M a.txt"}) || len(d.Disk.Changes) != 0 || len(d.Notes) != 0 {
		t.Errorf("diff = %+v", d)
	}
	te.snap.set(func() { te.snap.noReview = true })
	d, err = te.m.DiffCheckpoint(bg, CheckpointDiffRequest{Sandbox: sb.Name, From: "first"})
	if err != nil || d.Review != nil || d.Disk == nil || len(d.Notes) != 1 {
		t.Errorf("diff with no review layer = %+v, %v", d, err)
	}
}

// TestCheckpointDiffRemove checks that a remove of the sandbox does not wait
// for a comparison.
func TestCheckpointDiffRemove(t *testing.T) {
	te := newSnapEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
	te.snapGuest(sb.ID)
	te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Name: "first"})
	te.mustOp(te.m.Start(bg, sb.Name))
	started := make(chan struct{})
	te.snap.set(func() {
		te.snap.copyHook = func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := te.m.DiffCheckpoint(bg, CheckpointDiffRequest{Sandbox: sb.Name, From: "first"})
		done <- err
	}()
	<-started
	te.mustOp(te.m.Remove(bg, sb.Name, true))
	if e := wantCode(t, <-done, CodeConflict); !strings.Contains(e.Message, "being removed") {
		t.Errorf("message = %q", e.Message)
	}
}
