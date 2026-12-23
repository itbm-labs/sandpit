package microvm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// kvmReviewSysProcAttr is the real process attributes of the helper.
// TestMain replaces helperSysProcAttr for the fake helper, but this
// variable gets its value before TestMain runs.
var kvmReviewSysProcAttr = helperSysProcAttr

// The environment of TestKVMReviewOverlay. The kvm-smoke job of
// .github/workflows/guest.yml sets the first three. SANDPIT_TEST_MKE2FS is
// the static mke2fs of the guest tools; the default is the mke2fs next to
// the libkrun library, as in the artefacts of the guest build.
const (
	envKVMReviewSmoke  = "SANDPIT_TEST_KVM_SMOKE"
	envKVMReviewKrun   = "SANDPIT_TEST_LIBKRUN"
	envKVMReviewKrunfw = "SANDPIT_TEST_LIBKRUNFW"
	envKVMReviewMke2fs = "SANDPIT_TEST_MKE2FS"
)

// kvmReviewToolPath is the guest path of the test tool in the base disk.
const kvmReviewToolPath = "/usr/local/bin/sandpit-review-tool"

// kvmReviewTool is the source of a small static program that changes files
// in the guest, as a program of the sandbox does. Its arguments are steps:
// "write PATH TEXT", "remove PATH", "mkdir PATH" and "symlink TARGET PATH".
const kvmReviewTool = `package main

import (
	"fmt"
	"os"
)

func main() {
	args := os.Args[1:]
	for len(args) > 0 {
		var err error
		switch args[0] {
		case "write":
			err = os.WriteFile(args[1], []byte(args[2]), 0o644)
			args = args[3:]
		case "remove":
			err = os.RemoveAll(args[1])
			args = args[2:]
		case "mkdir":
			err = os.Mkdir(args[1], 0o755)
			args = args[2:]
		case "symlink":
			err = os.Symlink(args[1], args[2])
			args = args[3:]
		default:
			err = fmt.Errorf("unknown step %q", args[0])
			args = nil
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}
`

// TestKVMReviewOverlay boots a real microVM in review mode with libkrun.
// It needs KVM, the real libraries and the static mke2fs; the kvm-smoke
// job of .github/workflows/guest.yml runs it. It checks:
//
//   - that the guest agent lists the review feature,
//   - that a program in the guest changes the merged view, and that the
//     workspace on the host does not change,
//   - that the guest cannot write to the lower layer (the share is
//     read-only on the host side),
//   - the entries of OpReviewList and the tar stream of OpReviewGet,
//   - that the next boot keeps the upper layer and removes the entries of
//     the prune list that did not change.
func TestKVMReviewOverlay(t *testing.T) {
	if os.Getenv(envKVMReviewSmoke) != "1" {
		t.Skipf("set %s=1 to boot a microVM (it needs KVM and the real libraries)", envKVMReviewSmoke)
	}
	lib, fw := os.Getenv(envKVMReviewKrun), os.Getenv(envKVMReviewKrunfw)
	if lib == "" || fw == "" {
		t.Skipf("set %s and %s to test with the real libraries", envKVMReviewKrun, envKVMReviewKrunfw)
	}
	if err := checkKVM(kvmDevice); err != nil {
		t.Fatal(err)
	}
	mke2fs := os.Getenv(envKVMReviewMke2fs)
	if mke2fs == "" {
		mke2fs = filepath.Join(filepath.Dir(lib), "mke2fs")
	}
	old := helperSysProcAttr
	helperSysProcAttr = kvmReviewSysProcAttr
	t.Cleanup(func() { helperSysProcAttr = old })

	// Short folders, for the socket paths.
	base, err := os.MkdirTemp("", "kvr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	bin := filepath.Join(base, "bin")
	vmmPath := kvmReviewBuild(t, bin, "sandpit-vmm", "", true, "github.com/itbm-labs/sandpit/cmd/sandpit-vmm")
	initPath := kvmReviewBuild(t, bin, "sandpit-init", "", false, "github.com/itbm-labs/sandpit/cmd/sandpit-init")
	toolSrc := filepath.Join(base, "tool")
	for name, data := range map[string]string{"go.mod": "module sandpitreviewtool\n\ngo 1.24\n", "main.go": kvmReviewTool} {
		if err := os.MkdirAll(toolSrc, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(toolSrc, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	toolPath := kvmReviewBuild(t, bin, "sandpit-review-tool", toolSrc, false, ".")

	d, err := newDriver(Options{
		Paths: paths.Paths{
			ConfigDir:  filepath.Join(base, "config"),
			DataDir:    filepath.Join(base, "data"),
			StateDir:   filepath.Join(base, "state"),
			RuntimeDir: filepath.Join(base, "run"),
		},
		Settings: func() config.Settings {
			s := config.Defaults()
			s.MicroVM.LibkrunPath, s.MicroVM.KernelPath = lib, fw
			return s
		},
		VMMPath:    vmmPath,
		InitPath:   initPath,
		Mke2fsPath: mke2fs,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// The base disk: a small root with the test tool.
	disk := filepath.Join(base, "base.ext4")
	f, err := os.Create(disk)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(512 << 20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := d.BuildDisk(ctx, []templates.Layer{kvmReviewLayer(t, base, toolPath)}, disk); err != nil {
		t.Fatalf("build the base disk: %v", err)
	}
	if err := os.Chmod(disk, 0o444); err != nil {
		t.Fatal(err)
	}

	// The workspace on the host.
	ws := filepath.Join(base, "ws")
	for p, data := range map[string]string{"README": "workspace\n", "gone.txt": "gone\n", "dir/old.txt": "old\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(ws, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, p), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, run, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	spec := &backend.Spec{
		ID:   testID,
		Name: "review-box",
		Image: backend.Image{
			Ref:      "example.com/review:1",
			Digest:   "sha256:" + strings.Repeat("cd", 32),
			BaseDisk: disk,
			Env:      []string{"PATH=/usr/local/bin:/usr/bin:/bin"},
		},
		Mounts:    []backend.Mount{{Source: ws, Destination: "/work", ReadOnly: true, Review: true}},
		Resources: backend.Resources{CPUs: 1, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
		Guest: guestproto.Config{
			AgentUser: "root", AgentHome: "/root", Workdir: "/work",
			Review: &guestproto.ReviewConfig{Path: "/work", Upper: guestproto.ReviewUpperDir},
		},
		DataDir:    data,
		RuntimeDir: run,
	}
	t.Cleanup(func() { _ = d.Remove(context.Background(), testID) })
	if err := d.Prepare(ctx, spec); err != nil {
		t.Fatal(err)
	}

	// First boot: a program changes the workspace.
	g := kvmReviewStart(t, d, spec)
	kvmReviewExec(t, g, "change", 0,
		"write", "/work/README", "changed\n",
		"write", "/work/new.txt", "new\n",
		"remove", "/work/gone.txt",
		"remove", "/work/dir",
		"mkdir", "/work/dir",
		"write", "/work/dir/new.txt", "in dir\n",
		"symlink", "README", "/work/link")
	kvmReviewExec(t, g, "lower", 1, "write", guestproto.ReviewLowerDir+"/x", "x")
	kvmReviewExec(t, g, "upper", 1, "write", guestproto.ReviewUpperDir+"/x", "x")
	entries := kvmReviewList(t, g)
	for p, want := range map[string]guestproto.ReviewEntry{
		"README":      {Type: guestproto.ReviewFile, SHA256: kvmReviewSHA("changed\n")},
		"new.txt":     {Type: guestproto.ReviewFile, SHA256: kvmReviewSHA("new\n")},
		"gone.txt":    {Type: guestproto.ReviewWhiteout},
		"dir":         {Type: guestproto.ReviewDirectory, Opaque: true},
		"dir/new.txt": {Type: guestproto.ReviewFile, SHA256: kvmReviewSHA("in dir\n")},
		"link":        {Type: guestproto.ReviewSymlink, Link: "README"},
	} {
		e, ok := entries[p]
		if !ok || e.Type != want.Type || e.SHA256 != want.SHA256 || e.Link != want.Link || e.Opaque != want.Opaque {
			t.Errorf("%s in the list: %+v, want %+v", p, e, want)
		}
	}
	if _, ok := entries["x"]; ok {
		t.Error("the guest wrote to the view of the upper layer")
	}
	got := kvmReviewGet(t, g, "README", "dir/new.txt", "link")
	if want := []string{"README=changed\n", "dir/new.txt=in dir\n", "link->README"}; !slices.Equal(got, want) {
		t.Errorf("tar stream %q, want %q", got, want)
	}
	// The workspace on the host does not change.
	for p, want := range map[string]string{"README": "workspace\n", "gone.txt": "gone\n", "dir/old.txt": "old\n"} {
		if b, err := os.ReadFile(filepath.Join(ws, p)); err != nil || string(b) != want {
			t.Errorf("%s on the host: %q, %v", p, b, err)
		}
	}
	for _, p := range []string{"new.txt", "link", "x"} {
		if _, err := os.Lstat(filepath.Join(ws, p)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s on the host: %v", p, err)
		}
	}
	g.Close()
	if err := d.Stop(ctx, testID, 30*time.Second); err != nil {
		t.Fatalf("stop: %v", err)
	}

	// Second boot: apply copied new.txt to the host, and README changed
	// after the copy.
	spec.ReviewPrune = []guestproto.ReviewPrune{
		{Path: "new.txt", Type: guestproto.ReviewFile, SHA256: kvmReviewSHA("new\n")},
		{Path: "README", Type: guestproto.ReviewFile, SHA256: kvmReviewSHA("an older version\n")},
	}
	g = kvmReviewStart(t, d, spec)
	entries = kvmReviewList(t, g)
	if _, ok := entries["new.txt"]; ok {
		t.Error("new.txt is still in the upper layer after the prune")
	}
	for _, p := range []string{"README", "gone.txt", "dir/new.txt", "link"} {
		if _, ok := entries[p]; !ok {
			t.Errorf("the second boot lost %s", p)
		}
	}
	g.Close()
	if err := d.Stop(ctx, testID, 30*time.Second); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

// kvmReviewBuild builds a Go program into the folder bin and returns its
// path. A cgo build is for the host; the other builds are static Linux
// programs for the guest. dir is the folder of the build ("" for the
// current folder).
func kvmReviewBuild(t *testing.T, bin, name, dir string, cgo bool, pkg string) string {
	t.Helper()
	out := filepath.Join(bin, name)
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "GOWORK=off")
	if cgo {
		cmd.Env = append(cmd.Env, "CGO_ENABLED=1")
	} else {
		cmd.Env = append(cmd.Env, "CGO_ENABLED=0")
	}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, b)
	}
	return out
}

// kvmReviewLayer writes the gzip layer of the base disk into dir.
func kvmReviewLayer(t *testing.T, dir, toolPath string) templates.Layer {
	t.Helper()
	tool, err := os.ReadFile(toolPath)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	add := func(hdr *tar.Header, body []byte) {
		hdr.Size = int64(len(body))
		hdr.ModTime = time.Unix(1700000000, 0)
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []struct {
		name string
		mode int64
	}{{"etc/", 0o755}, {"root/", 0o700}, {"tmp/", 0o1777}, {"usr/", 0o755}, {"usr/local/", 0o755}, {"usr/local/bin/", 0o755}, {"work/", 0o755}} {
		add(&tar.Header{Name: d.name, Typeflag: tar.TypeDir, Mode: d.mode}, nil)
	}
	add(&tar.Header{Name: "etc/passwd", Typeflag: tar.TypeReg, Mode: 0o644}, []byte("root:x:0:0:root:/root:/bin/sh\n"))
	add(&tar.Header{Name: "etc/group", Typeflag: tar.TypeReg, Mode: 0o644}, []byte("root:x:0:\n"))
	add(&tar.Header{Name: strings.TrimPrefix(kvmReviewToolPath, "/"), Typeflag: tar.TypeReg, Mode: 0o755}, tool)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "layer.tar.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return templates.Layer{
		Path:      p,
		Digest:    "sha256:" + hex.EncodeToString(sum[:]),
		MediaType: "application/vnd.oci.image.layer.v1.tar+gzip",
		Size:      int64(buf.Len()),
	}
}

// kvmReviewStart starts the sandbox and returns a client of its guest
// agent. The hello of the agent must list the review feature. When the
// test fails, it logs the log of the helper with the guest console.
func kvmReviewStart(t *testing.T, d *driver, spec *backend.Spec) *guestproto.Client {
	t.Helper()
	ctx := context.Background()
	logPath := filepath.Join(spec.RuntimeDir, vmmconf.LogFile)
	if err := d.Start(ctx, spec); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			if b, err := os.ReadFile(logPath); err == nil {
				t.Logf("%s:\n%s", logPath, b)
			}
		}
		_ = d.Stop(context.Background(), spec.ID, 30*time.Second)
	})
	conn, err := d.DialGuest(ctx, spec.ID)
	if err != nil {
		t.Fatal(err)
	}
	c, hello, err := guestproto.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(hello.Features, guestproto.FeatureReview) {
		c.Close()
		t.Fatalf("the guest agent does not list the review feature: %q", hello.Features)
	}
	return c
}

// kvmReviewExec runs the test tool in the guest as root and checks its
// exit code.
func kvmReviewExec(t *testing.T, c *guestproto.Client, id string, wantCode int, args ...string) {
	t.Helper()
	resp, err := c.Call(guestproto.Request{
		Op:     guestproto.OpExecStart,
		ExecID: "review-" + id,
		Argv:   append([]string{kvmReviewToolPath}, args...),
		User:   "root",
		Cwd:    "/",
	})
	if err != nil || !resp.OK {
		t.Fatalf("start the tool (%s): %v %+v", id, err, resp)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		st, err := c.Call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: "review-" + id})
		if err != nil {
			t.Fatalf("the status of the tool (%s): %v", id, err)
		}
		if !st.Running && st.ExitCode != nil {
			if *st.ExitCode != wantCode {
				t.Errorf("the tool (%s) exited with code %d, want %d", id, *st.ExitCode, wantCode)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the tool (%s) did not end", id)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// kvmReviewList runs OpReviewList and returns the entries by path.
func kvmReviewList(t *testing.T, c *guestproto.Client) map[string]guestproto.ReviewEntry {
	t.Helper()
	st, _, err := c.Stream(guestproto.Request{Op: guestproto.OpReviewList})
	if err != nil {
		t.Fatalf("review.list: %v", err)
	}
	defer st.Close()
	_ = st.SetReadDeadline(time.Now().Add(60 * time.Second))
	out := map[string]guestproto.ReviewEntry{}
	for {
		b, err := guestproto.ReadReviewBatch(st)
		if err != nil {
			t.Fatalf("review.list: %v", err)
		}
		for _, e := range b.Entries {
			out[e.Path] = e
		}
		if b.Done {
			if b.Truncated {
				t.Error("the list is truncated")
			}
			return out
		}
	}
}

// kvmReviewGet runs OpReviewGet and returns each tar entry as
// "name=content" for a file and "name->target" for a symbolic link.
func kvmReviewGet(t *testing.T, c *guestproto.Client, paths ...string) []string {
	t.Helper()
	st, _, err := c.Stream(guestproto.Request{Op: guestproto.OpReviewGet, Paths: paths})
	if err != nil {
		t.Fatalf("review.get: %v", err)
	}
	defer st.Close()
	_ = st.SetReadDeadline(time.Now().Add(60 * time.Second))
	var out []string
	tr := tar.NewReader(io.LimitReader(st, 16<<20))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("review.get: %v", err)
		}
		switch hdr.Typeflag {
		case tar.TypeSymlink:
			out = append(out, hdr.Name+"->"+hdr.Linkname)
		default:
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprintf("%s=%s", hdr.Name, b))
		}
	}
}

// kvmReviewSHA returns the hex SHA-256 of s.
func kvmReviewSHA(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
