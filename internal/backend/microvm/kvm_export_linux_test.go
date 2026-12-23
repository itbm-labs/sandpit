package microvm

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// TestKVMExportVM boots a real sandbox and a real export VM with libkrun.
// It needs KVM, the real libraries and the static mke2fs, as
// TestKVMReviewOverlay does. It checks:
//
//   - that the driver refuses the export of a running sandbox,
//   - the entries of the layer: new files, a changed file of the base
//     disk, the whiteout of a removed folder, a symbolic link and an
//     exclusion,
//   - the byte limit and the entry limit of the export,
//   - that the sandbox starts again after the export, with its changes.
func TestKVMExportVM(t *testing.T) {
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
	base, err := os.MkdirTemp("", "kve")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	bin := filepath.Join(base, "bin")
	vmmPath := kvmReviewBuild(t, bin, "sandpit-vmm", "", true, "github.com/itbm-labs/sandpit/cmd/sandpit-vmm")
	initPath := kvmReviewBuild(t, bin, "sandpit-init", "", false, "github.com/itbm-labs/sandpit/cmd/sandpit-init")
	toolSrc := filepath.Join(base, "tool")
	if err := os.MkdirAll(toolSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"go.mod": "module sandpitreviewtool\n\ngo 1.24\n", "main.go": kvmReviewTool} {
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

	data, run, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	spec := &backend.Spec{
		ID:   testID,
		Name: "export-box",
		Image: backend.Image{
			Ref:      "example.com/export:1",
			Digest:   "sha256:" + strings.Repeat("ef", 32),
			BaseDisk: disk,
			Env:      []string{"PATH=/usr/local/bin:/usr/bin:/bin"},
		},
		Resources:  backend.Resources{CPUs: 1, MemoryBytes: 512 << 20, DiskBytes: 1 << 30},
		Guest:      guestproto.Config{AgentUser: "root", AgentHome: "/root", Workdir: "/root"},
		DataDir:    data,
		RuntimeDir: run,
	}
	t.Cleanup(func() { _ = d.Remove(context.Background(), testID) })
	if err := d.Prepare(ctx, spec); err != nil {
		t.Fatal(err)
	}

	// A program in the sandbox changes the root file system.
	g := kvmExportStart(t, d, spec)
	kvmReviewExec(t, g, "change", 0,
		"write", "/root/new.txt", "new\n",
		"write", "/etc/passwd", "root:x:0:0:root:/root:/bin/sh\nagent:x:1000:1000::/home/agent:/bin/sh\n",
		"remove", "/work",
		"mkdir", "/root/dir",
		"write", "/root/dir/a.txt", "in dir\n",
		"symlink", "new.txt", "/root/link",
		"mkdir", "/root/.cache",
		"write", "/root/.cache/big.bin", "cache\n")
	if _, err := d.ExportChanges(ctx, testID, backend.ExportOptions{}, io.Discard); err == nil || !strings.Contains(err.Error(), "is running") {
		t.Errorf("the export of a running sandbox: %v", err)
	}
	g.Close()
	if err := d.Stop(ctx, testID, 30*time.Second); err != nil {
		t.Fatalf("stop: %v", err)
	}

	// The export of the changes.
	var buf bytes.Buffer
	st, err := d.ExportChanges(ctx, testID, backend.ExportOptions{Exclude: []string{"/root/.cache"}}, &buf)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if st.Bytes != int64(buf.Len()) || buf.Len() == 0 || buf.Len()%512 != 0 {
		t.Errorf("the export tells %d bytes, the layer has %d", st.Bytes, buf.Len())
	}
	entries := map[string]*tar.Header{}
	bodies := map[string]string{}
	tr := tar.NewReader(&buf)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("the layer is not a tar stream: %v", err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		entries[hdr.Name], bodies[hdr.Name] = hdr, string(b)
	}
	if st.Entries != int64(len(entries)) {
		t.Errorf("the export tells %d entries, the layer has %d", st.Entries, len(entries))
	}
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	for name, want := range map[string]struct {
		typ  byte
		body string
		link string
	}{
		"root/":          {typ: tar.TypeDir},
		"root/new.txt":   {typ: tar.TypeReg, body: "new\n"},
		"root/dir/":      {typ: tar.TypeDir},
		"root/dir/a.txt": {typ: tar.TypeReg, body: "in dir\n"},
		"root/link":      {typ: tar.TypeSymlink, link: "new.txt"},
		"etc/passwd":     {typ: tar.TypeReg, body: "root:x:0:0:root:/root:/bin/sh\nagent:x:1000:1000::/home/agent:/bin/sh\n"},
		".wh.work":       {typ: tar.TypeReg},
	} {
		hdr, ok := entries[name]
		switch {
		case !ok:
			t.Errorf("the layer has no %s: %q", name, names)
		case hdr.Typeflag != want.typ || bodies[name] != want.body || hdr.Linkname != want.link:
			t.Errorf("%s: type %c, body %q, link %q", name, hdr.Typeflag, bodies[name], hdr.Linkname)
		case hdr.Uid != 0 || hdr.Gid != 0:
			t.Errorf("%s has the owner %d:%d, want 0:0", name, hdr.Uid, hdr.Gid)
		}
	}
	for _, name := range names {
		if strings.Contains(name, ".cache") {
			t.Errorf("the layer has the excluded path %s", name)
		}
	}
	// The unchanged files of the base disk are not in the layer.
	if _, ok := entries[strings.TrimPrefix(kvmReviewToolPath, "/")]; ok {
		t.Errorf("the layer has the unchanged file %s", kvmReviewToolPath)
	}

	// The limits of the export.
	if _, err := d.ExportChanges(ctx, testID, backend.ExportOptions{MaxBytes: 1024}, io.Discard); !errors.Is(err, overlay.ErrLimit) {
		t.Errorf("an export over the byte limit: %v", err)
	}
	if _, err := d.ExportChanges(ctx, testID, backend.ExportOptions{MaxEntries: 1}, io.Discard); !errors.Is(err, overlay.ErrLimit) {
		t.Errorf("an export over the entry limit: %v", err)
	}

	// The sandbox starts again after the export and keeps its changes.
	g = kvmExportStart(t, d, spec)
	kvmReviewExec(t, g, "after", 0, "write", "/root/new.txt", "after\n")
	kvmReviewExec(t, g, "kept", 1, "mkdir", "/root/dir")
	g.Close()
	if err := d.Stop(ctx, testID, 30*time.Second); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

// kvmExportStart starts the sandbox and returns a client of its guest
// agent. The agent of a sandbox does not list the layer-export feature.
// When the test fails, it logs the log of the helper with the guest
// console.
func kvmExportStart(t *testing.T, d *driver, spec *backend.Spec) *guestproto.Client {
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
	for _, f := range hello.Features {
		if f == guestproto.FeatureLayerExport {
			c.Close()
			t.Fatalf("the agent of a sandbox lists the layer-export feature: %q", hello.Features)
		}
	}
	return c
}
