package microvm

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// The test binary is also a fake export VM. With envFakeExport set, it
// acts as "sandpit-vmm krun --config <vmm.json>" for an export VM: it
// serves helper.sock and a fake guest agent that answers
// guestproto.OpLayerExport. An init function starts it, so that
// main_linux_test.go need not know it.
const (
	// envFakeExport selects the fake export VM and its mode.
	envFakeExport = "SANDPIT_MICROVM_TEST_EXPORT"
	// envFakeExportSize is the size of the file big.bin in the layer of
	// the fake export VM.
	envFakeExportSize = "SANDPIT_MICROVM_TEST_EXPORT_SIZE"
)

// Modes of the fake export VM.
const (
	exportModeOK         = "ok"          // writes the test layer
	exportModeRedirect   = "redirect"    // the guest tells a redirect
	exportModeLimit      = "limit"       // the guest tells its entry limit
	exportModeFail       = "fail"        // the guest tells another failure
	exportModeBadEnd     = "bad-end"     // an end frame with a wrong byte count
	exportModeNoEnd      = "no-end"      // the stream ends with no end frame
	exportModeRefuse     = "refuse"      // the guest refuses the request
	exportModeNoFeature  = "no-feature"  // the hello has no layer-export feature
	exportModeHang       = "hang"        // the guest never ends the layer
	exportModeNoPowerOff = "no-poweroff" // the VM does not power off after the export
)

func init() {
	if mode := os.Getenv(envFakeExport); mode != "" {
		os.Exit(fakeExportVM(mode, os.Args[1:]))
	}
}

// setExportMode makes the driver start the fake export VM in mode.
func setExportMode(t *testing.T, mode string, extra ...string) {
	t.Helper()
	old := helperEnv
	helperEnv = append(append(slices.Clone(old), envFakeExport+"="+mode), extra...)
	t.Cleanup(func() { helperEnv = old })
}

// fakeExportVM is the main function of the fake export VM.
func fakeExportVM(mode string, args []string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "fake export VM:", err)
		return 3
	}
	if len(args) != 3 || args[0] != helperCommand || args[1] != "--config" {
		return fail(fmt.Errorf("bad arguments %q", args))
	}
	cfg, err := vmmconf.Load(args[2])
	if err != nil {
		return fail(err)
	}
	data, err := os.ReadFile(filepath.Join(cfg.VM.BootDir, "vm.json"))
	if err != nil {
		return fail(err)
	}
	boot, err := guestproto.ParseBootConfig(data)
	if err != nil {
		return fail(err)
	}
	vm := cfg.VM
	switch {
	case cfg.Kind != vmmconf.KindLibkrun:
		return fail(errors.New("vmm.json is not for a libkrun helper"))
	case vm.CPUs != exportCPUs || vm.MemoryMiB != exportMemoryMiB:
		return fail(fmt.Errorf("the export VM has %d CPUs and %d MiB", vm.CPUs, vm.MemoryMiB))
	case vm.MAC != "" || len(vm.Shares) != 0:
		return fail(errors.New("the export VM has a network card or shares"))
	case len(vm.Disks) != 1 || vm.Disks[0].ReadOnly || filepath.Base(vm.Disks[0].Path) != diskFile:
		return fail(errors.New("the export VM does not have the sandbox disk as its one read-write disk"))
	case boot.Mode != guestproto.BootModeExport || boot.RWSerial != vm.Disks[0].ID || boot.BaseSerial != "":
		return fail(errors.New("vm.json is not for an export VM"))
	}
	if err := vmmconf.WriteFileAtomic(cfg.Path(vmmconf.PIDFile), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		return fail(err)
	}
	hl, err := net.Listen("unix", cfg.Path(vmmconf.SocketFile))
	if err != nil {
		return fail(err)
	}
	go serveFakeHelper(hl, helperproto.Hello{SandboxID: cfg.SandboxID, HelperPID: os.Getpid(), Backend: cfg.Kind,
		Features: []string{helperproto.FeatureVM}})
	gl, err := net.Listen("unix", cfg.AgentSocketPath())
	if err != nil {
		return fail(err)
	}
	size, _ := strconv.Atoi(os.Getenv(envFakeExportSize))
	g := &fakeExportGuest{mode: mode, disk: vm.Disks[0].Path, size: size}
	fmt.Fprintln(os.Stderr, "console: fake export VM ready")
	for {
		conn, err := gl.Accept()
		if err != nil {
			return 4
		}
		go func() { _ = guestproto.Serve(conn, g) }()
	}
}

// fakeExportGuest is the guest agent of the fake export VM.
type fakeExportGuest struct {
	mode string
	disk string
	size int
}

func (g *fakeExportGuest) Serve(req guestproto.Request, st net.Conn) {
	defer st.Close()
	switch req.Op {
	case guestproto.OpHello, guestproto.OpHealth:
		resp := guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake"}
		if g.mode != exportModeNoFeature {
			resp.Features = []string{guestproto.FeatureLayerExport}
		}
		_ = guestproto.WriteJSON(st, resp)
	case guestproto.OpShutdown:
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		if g.mode == exportModeNoPowerOff {
			return
		}
		go func() {
			time.Sleep(50 * time.Millisecond)
			os.Exit(0)
		}()
	case guestproto.OpLayerExport:
		g.export(req, st)
	default:
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: "an export VM does not serve " + req.Op})
	}
}

// export writes a layer with the files disk.txt (the start of the disk),
// exclude.txt (the exclusions of the request) and big.bin (size bytes).
func (g *fakeExportGuest) export(req guestproto.Request, st net.Conn) {
	if g.mode == exportModeRefuse {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: "refused \x1b[31mbadly\x1b[0m"})
		return
	}
	if err := guestproto.CheckLayerExclude(req.Exclude); err != nil {
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: err.Error()})
		return
	}
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
	if g.mode == exportModeHang {
		_, _ = io.Copy(io.Discard, st)
		return
	}
	disk := make([]byte, 64)
	f, err := os.Open(g.disk)
	if err == nil {
		n, _ := io.ReadFull(f, disk)
		disk = disk[:n]
		f.Close()
	}
	lw := guestproto.NewLayerWriter(st)
	tw := tar.NewWriter(lw)
	for _, e := range []struct{ name, body string }{
		{"disk.txt", string(bytes.TrimRight(disk, "\x00"))},
		{"exclude.txt", strings.Join(req.Exclude, "\n")},
		{"big.bin", strings.Repeat("b", g.size)},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(e.body))}); err != nil {
			return
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			return
		}
	}
	if err := tw.Close(); err != nil {
		return
	}
	switch g.mode {
	case exportModeRedirect:
		_ = lw.End(guestproto.LayerEnd{Error: "\"etc\": this kernel renamed a template folder\x1b[2J\u202e", Code: guestproto.LayerCodeRedirect})
	case exportModeLimit:
		_ = lw.End(guestproto.LayerEnd{Error: "too many entries", Code: guestproto.LayerCodeLimit})
	case exportModeFail:
		_ = lw.End(guestproto.LayerEnd{Error: "read \x07the disk: input/output error"})
	case exportModeBadEnd:
		_ = lw.Flush()
		_ = guestproto.WriteTyped(st, guestproto.FrameLayerEnd, []byte(`{"ok":true,"entries":3,"bytes":1}`))
	case exportModeNoEnd:
		// Close the stream with no end frame.
		_ = lw.Flush()
		return
	default:
		_ = lw.End(guestproto.LayerEnd{OK: true, Entries: 3, Skipped: []string{"run/agent.sock", "evil\x1b[2Jname"}})
	}
	// Wait until the daemon closes the stream.
	_, _ = io.Copy(io.Discard, st)
}

// exportTimeouts makes the timeouts of an export short for a test.
func exportTimeouts(t *testing.T) {
	t.Helper()
	shortTimeouts(t)
	oldExport, oldStop := exportTimeout, exportStopTimeout
	exportStopTimeout = 2 * time.Second
	t.Cleanup(func() { exportTimeout, exportStopTimeout = oldExport, oldStop })
}

// exportDisk writes disk.img of the test sandbox with the text data, and
// returns its path.
func exportDisk(t *testing.T, d *driver, data string) string {
	t.Helper()
	dir, _, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, diskFile)
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// layerFiles returns the files of a tar stream by name.
func layerFiles(t *testing.T, b []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("the layer is not a tar stream: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[hdr.Name] = string(body)
	}
}

// TestExportChanges exports the disk of a stopped sandbox with the fake
// export VM. The VM gets the sandbox disk and the cleaned exclusions, the
// layer goes to the writer unchanged, the skipped paths are cleaned guest
// paths, and the VM and its work folder are gone at the end.
func TestExportChanges(t *testing.T) {
	exportTimeouts(t)
	setExportMode(t, exportModeOK, envFakeExportSize+"="+strconv.Itoa(3*guestproto.MaxLayerData))
	d := testDriver(t)
	exportDisk(t, d, "the sandbox disk\n")
	var buf bytes.Buffer
	st, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{
		Exclude:    []string{"home/agent/.cache/", "/work"},
		MaxBytes:   16 << 20,
		MaxEntries: 3,
	}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	files := layerFiles(t, buf.Bytes())
	if files["disk.txt"] != "the sandbox disk\n" {
		t.Errorf("the export VM read the disk %q", files["disk.txt"])
	}
	if files["exclude.txt"] != "/home/agent/.cache\n/work" {
		t.Errorf("the export VM got the exclusions %q", files["exclude.txt"])
	}
	if len(files["big.bin"]) != 3*guestproto.MaxLayerData {
		t.Errorf("big.bin has %d bytes", len(files["big.bin"]))
	}
	if st.Entries != 3 || st.Bytes != int64(buf.Len()) {
		t.Errorf("stats %+v, the layer has %d bytes", st, buf.Len())
	}
	if want := []string{"/run/agent.sock", "/evil [2Jname"}; !slices.Equal(st.Skipped, want) {
		t.Errorf("skipped %q, want %q", st.Skipped, want)
	}
	checkBuildCleanup(t, d)

	// A second export of the same driver works.
	buf.Reset()
	if _, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{}, &buf); err != nil {
		t.Fatal(err)
	}
	if files := layerFiles(t, buf.Bytes()); files["exclude.txt"] != "" {
		t.Errorf("the exclusions of the second export: %q", files["exclude.txt"])
	}
	checkBuildCleanup(t, d)
}

// The failures that the guest tells give the errors of the overlay
// package, with the cleaned text of the guest and no log tail.
func TestExportChangesGuestFailures(t *testing.T) {
	for _, tc := range []struct {
		mode, want string
		is         error
	}{
		{exportModeRedirect, `the export VM could not export the changes: "etc": this kernel renamed a template folder`, overlay.ErrRedirect},
		{exportModeLimit, "the export VM could not export the changes: too many entries", overlay.ErrLimit},
		{exportModeFail, "the export VM could not export the changes: read  the disk: input/output error", nil},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			exportTimeouts(t)
			setExportMode(t, tc.mode)
			d := testDriver(t)
			exportDisk(t, d, "disk")
			_, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ExportChanges = %v; want %q", err, tc.want)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("the error does not match %v: %v", tc.is, err)
			}
			for _, bad := range []string{"\x1b", "\x07", "\u202e"} {
				if strings.Contains(err.Error(), bad) {
					t.Errorf("the error has the guest character %q: %q", bad, err)
				}
			}
			if tc.is != nil && strings.Contains(err.Error(), "console:") {
				t.Errorf("the error has a log tail: %q", err)
			}
			checkBuildCleanup(t, d)
		})
	}
}

// A bad stream of the VM is an error with the end of the log of the VM.
func TestExportChangesBadStream(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{
		{exportModeBadEnd, "it tells 1 bytes, but the stream had"},
		{exportModeNoEnd, "ended before its end frame"},
		{exportModeRefuse, "the export VM refused the export: refused  [31mbadly [0m"},
		{exportModeNoFeature, "cannot export layers"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			exportTimeouts(t)
			setExportMode(t, tc.mode)
			d := testDriver(t)
			exportDisk(t, d, "disk")
			_, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ExportChanges = %v; want %q", err, tc.want)
			}
			if !strings.Contains(err.Error(), "console: fake export VM ready") {
				t.Errorf("the error has no log tail: %q", err)
			}
			if strings.Contains(err.Error(), "\x1b") {
				t.Errorf("the error has a control character: %q", err)
			}
			checkBuildCleanup(t, d)
		})
	}
}

// The byte limit stops the copy while the layer streams; the entry limit
// applies to the count of the end frame. Both match overlay.ErrLimit.
func TestExportChangesLimits(t *testing.T) {
	exportTimeouts(t)
	setExportMode(t, exportModeOK, envFakeExportSize+"="+strconv.Itoa(4*guestproto.MaxLayerData))
	d := testDriver(t)
	exportDisk(t, d, "disk")
	var buf bytes.Buffer
	_, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{MaxBytes: 2 * guestproto.MaxLayerData}, &buf)
	if !errors.Is(err, overlay.ErrLimit) || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("ExportChanges over the byte limit = %v", err)
	}
	if buf.Len() > 2*guestproto.MaxLayerData {
		t.Errorf("%d bytes went to the writer", buf.Len())
	}
	checkBuildCleanup(t, d)

	_, err = d.ExportChanges(context.Background(), testID, backend.ExportOptions{MaxEntries: 2}, io.Discard)
	if !errors.Is(err, overlay.ErrLimit) || !strings.Contains(err.Error(), "3 entries, more than 2") {
		t.Fatalf("ExportChanges over the entry limit = %v", err)
	}
	checkBuildCleanup(t, d)
}

// An error of the writer stops the export, and ExportChanges returns it
// unchanged.
func TestExportChangesWriterError(t *testing.T) {
	exportTimeouts(t)
	setExportMode(t, exportModeOK, envFakeExportSize+"="+strconv.Itoa(4*guestproto.MaxLayerData))
	d := testDriver(t)
	exportDisk(t, d, "disk")
	boom := errors.New("the reader found a secret")
	_, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{}, &failWriter{after: guestproto.MaxLayerData, err: boom})
	if err != boom {
		t.Fatalf("ExportChanges = %v", err)
	}
	checkBuildCleanup(t, d)
}

// failWriter takes after bytes, and then fails with err.
type failWriter struct {
	after int
	err   error
}

func (w *failWriter) Write(p []byte) (int, error) {
	if len(p) > w.after {
		n := w.after
		w.after = 0
		return n, w.err
	}
	w.after -= len(p)
	return len(p), nil
}

// The export has a time limit, and a cancel of the context stops it. The
// VM is gone at the end.
func TestExportChangesTimeout(t *testing.T) {
	exportTimeouts(t)
	setExportMode(t, exportModeHang)
	d := testDriver(t)
	exportDisk(t, d, "disk")
	exportTimeout = 2 * time.Second
	start := time.Now()
	_, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{}, io.Discard)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ExportChanges = %v", err)
	}
	if time.Since(start) > 20*time.Second {
		t.Errorf("the export took %v", time.Since(start))
	}
	checkBuildCleanup(t, d)

	exportTimeout = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(2*time.Second, cancel)
	if _, err := d.ExportChanges(ctx, testID, backend.ExportOptions{}, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatalf("ExportChanges after a cancel = %v", err)
	}
	checkBuildCleanup(t, d)
}

// When the VM does not power off after the export, the driver kills it.
// The export still works.
func TestExportChangesNoPowerOff(t *testing.T) {
	exportTimeouts(t)
	setExportMode(t, exportModeNoPowerOff)
	d := testDriver(t)
	exportDisk(t, d, "disk")
	var buf bytes.Buffer
	if _, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{}, &buf); err != nil {
		t.Fatal(err)
	}
	if files := layerFiles(t, buf.Bytes()); files["disk.txt"] != "disk" {
		t.Errorf("the layer: %q", files)
	}
	checkBuildCleanup(t, d)
}

// ExportChanges refuses a bad ID, bad exclusions, a sandbox with no disk,
// a disk that is not a regular file and a running sandbox, all before it
// starts a VM.
func TestExportChangesRefused(t *testing.T) {
	exportTimeouts(t)
	setExportMode(t, exportModeOK)
	d := testDriver(t)
	ctx := context.Background()
	if _, err := d.ExportChanges(ctx, "../bad", backend.ExportOptions{}, io.Discard); err == nil {
		t.Error("a bad ID works")
	}
	for _, ex := range [][]string{{"/"}, {""}, {"/a\x00b"}, make([]string, guestproto.MaxLayerExclude+1)} {
		if _, err := d.ExportChanges(ctx, testID, backend.ExportOptions{Exclude: ex}, io.Discard); err == nil || !strings.Contains(err.Error(), "exclusion") {
			t.Errorf("the exclusions %.40q: %v", ex, err)
		}
	}
	if _, err := d.ExportChanges(ctx, testID, backend.ExportOptions{}, io.Discard); err == nil || !strings.Contains(err.Error(), "has no disk") {
		t.Errorf("no disk: %v", err)
	}
	disk := exportDisk(t, d, "disk")
	if err := os.Remove(disk); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", disk); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExportChanges(ctx, testID, backend.ExportOptions{}, io.Discard); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a disk that is a link: %v", err)
	}
	checkBuildCleanup(t, d)
}

// A running sandbox cannot be exported.
func TestExportChangesRunning(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeSandbox)
	d := testDriver(t)
	killLeftover(t, d)
	spec := testSpec(t, d)
	ctx := context.Background()
	if err := d.Prepare(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Stop(context.Background(), testID, time.Second) })
	if _, err := d.ExportChanges(ctx, testID, backend.ExportOptions{}, io.Discard); err == nil || !strings.Contains(err.Error(), "running; stop it before the export") {
		t.Errorf("ExportChanges of a running sandbox = %v", err)
	}
	if err := d.Stop(ctx, testID, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	checkBuildCleanup(t, d)
}

// ExportChanges holds the lock of the sandbox, so it waits for a Start,
// Stop or Remove that runs.
func TestExportChangesLock(t *testing.T) {
	exportTimeouts(t)
	setExportMode(t, exportModeOK)
	d := testDriver(t)
	exportDisk(t, d, "disk")
	unlock := d.lock(testID)
	done := make(chan error, 1)
	go func() {
		_, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{}, io.Discard)
		done <- err
	}()
	select {
	case err := <-done:
		unlock()
		t.Fatalf("ExportChanges did not wait for the lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("ExportChanges did not end")
	}
	checkBuildCleanup(t, d)
}
