package gvisor

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

var _ backend.ChangeExporter = (*driver)(nil)

// layerEntry is one entry of an exported layer.
type layerEntry struct {
	typ      byte
	uid, gid int
	mode     int64
	link     string
	data     string
}

// readLayer reads a tar stream by entry name.
func readLayer(t *testing.T, b []byte) (map[string]layerEntry, []string) {
	t.Helper()
	m := map[string]layerEntry{}
	var order []string
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return m, order
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		m[hdr.Name] = layerEntry{typ: hdr.Typeflag, uid: hdr.Uid, gid: hdr.Gid, mode: hdr.Mode, link: hdr.Linkname, data: string(data)}
		order = append(order, hdr.Name)
	}
}

// exportUpper makes the folders of the sandbox testID and returns its
// upper layer folder.
func exportUpper(t *testing.T, d *driver) string {
	t.Helper()
	data, _, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	upper := filepath.Join(data, vmmconf.UpperDir)
	if err := os.MkdirAll(upper, 0o700); err != nil {
		t.Fatal(err)
	}
	return upper
}

// put makes a file, a folder or a symbolic link in the upper layer, with an
// owner.
func put(t *testing.T, upper, rel, kind, data string, mode uint32, uid, gid int) {
	t.Helper()
	p := filepath.Join(upper, rel)
	var err error
	switch kind {
	case "dir":
		err = os.Mkdir(p, 0o700)
	case "file":
		err = os.WriteFile(p, []byte(data), 0o600)
	case "link":
		err = os.Symlink(data, p)
	case "whiteout":
		err = unix.Mknod(p, unix.S_IFCHR, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	if kind != "link" {
		if err := unix.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	if uid >= 0 {
		if err := os.Lchown(p, uid, gid); err != nil {
			t.Fatal(err)
		}
	}
}

// TestExportChangesRoot exports a temporary upper layer in this process,
// as a daemon with root does.
func TestExportChangesRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("this test needs root")
	}
	d := testDriver(t)
	upper := exportUpper(t, d)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret data"), 0o600); err != nil {
		t.Fatal(err)
	}
	put(t, upper, "etc", "dir", "", 0o755, 0, 0)
	put(t, upper, "etc/conf", "file", "conf", 0o644, 0, 0)
	put(t, upper, "etc/gone", "whiteout", "", 0, 0, 0)
	put(t, upper, "home", "dir", "", 0o755, 0, 0)
	put(t, upper, "home/agent", "dir", "", 0o700, 1000, 1000)
	put(t, upper, "home/agent/.cache", "dir", "", 0o700, 1000, 1000)
	put(t, upper, "home/agent/.cache/big", "file", "cache", 0o600, 1000, 1000)
	put(t, upper, "home/agent/notes", "file", "notes", 0o640, 1000, 1001)
	put(t, upper, "home/agent/out", "link", filepath.Join(outside, "secret"), 0, 1000, 1000)
	put(t, upper, "opt", "dir", "", 0o755, 0, 0)
	if err := unix.Setxattr(filepath.Join(upper, "opt"), "trusted.overlay.opaque", []byte("y"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(upper, "etc/conf"), filepath.Join(upper, "opt/conf")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(upper, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mknod(filepath.Join(upper, "null"), unix.S_IFCHR|0o666, int(unix.Mkdev(1, 3))); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	st, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{Exclude: []string{"/home/agent/.cache"}}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	got, order := readLayer(t, buf.Bytes())
	want := []string{"etc/", "etc/conf", "etc/.wh.gone", "home/", "home/agent/", "home/agent/notes", "home/agent/out",
		"opt/", "opt/.wh..wh..opq", "opt/conf", "pipe"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("entries %q, want %q", order, want)
	}
	if st.Entries != int64(len(want)) || st.Bytes != int64(buf.Len()) || !reflect.DeepEqual(st.Skipped, []string{"/null"}) {
		t.Errorf("stats = %+v", st)
	}
	if e := got["home/agent/notes"]; e.uid != 1000 || e.gid != 1001 || e.mode != 0o640 || e.data != "notes" {
		t.Errorf("notes: %+v", e)
	}
	if e := got["home/agent/out"]; e.typ != tar.TypeSymlink || e.data != "" || e.link != filepath.Join(outside, "secret") {
		t.Errorf("the link: %+v", e)
	}
	if e := got["opt/conf"]; e.typ != tar.TypeLink || e.link != "etc/conf" {
		t.Errorf("the hard link: %+v", e)
	}
	if strings.Contains(buf.String(), "secret data") {
		t.Error("the layer has data from outside the upper layer")
	}

	// A redirect, and the limits.
	if _, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{MaxEntries: 3}, io.Discard); !errors.Is(err, overlay.ErrLimit) {
		t.Errorf("an export over the entry limit: %v", err)
	}
	if _, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{MaxBytes: 2048}, io.Discard); !errors.Is(err, overlay.ErrLimit) {
		t.Errorf("an export over the byte limit: %v", err)
	}
	if err := unix.Setxattr(filepath.Join(upper, "home"), "trusted.overlay.redirect", []byte("/old"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{}, io.Discard); !errors.Is(err, overlay.ErrRedirect) {
		t.Errorf("an export with a redirect: %v", err)
	}
}

// directMappings writes the outer maps of a child as root, with no
// newuidmap: root may map any IDs.
func directMappings(plan userns.Plan, pid int) error {
	maps := map[string]string{
		"uid_map": fmt.Sprintf("0 %d 1\n1 %d %d\n", plan.HostUID, plan.SubUID.Start, plan.SubUID.Count),
		"gid_map": fmt.Sprintf("0 %d 1\n1 %d %d\n", plan.HostGID, plan.SubGID.Start, plan.SubGID.Count),
	}
	for _, name := range []string{"uid_map", "gid_map"} {
		if err := os.WriteFile("/proc/"+strconv.Itoa(pid)+"/"+name, []byte(maps[name]), 0); err != nil {
			return err
		}
	}
	return nil
}

// TestExportChangesRootlessPlan exports a temporary upper layer with a
// rootless plan, through "sandpit-vmm export" in a new user namespace. As
// root, it uses its own subordinate ranges and writes the maps itself. As a
// user with subordinate IDs (sandtest), it uses the real plan of the user.
func TestExportChangesRootlessPlan(t *testing.T) {
	if testing.Short() {
		t.Skip("this test builds sandpit-vmm")
	}
	var plan userns.Plan
	if os.Geteuid() == 0 {
		// The host user must be the user of the test process: only the
		// user of the namespace root gets the capabilities after the
		// command executes itself again.
		plan = userns.Plan{Rootless: true, HostUID: 0, HostGID: 0,
			SubUID: userns.Range{Start: 200000, Count: 65536}, SubGID: userns.Range{Start: 300000, Count: 65536}}
		old := writeMappings
		writeMappings = directMappings
		t.Cleanup(func() { writeMappings = old })
	} else {
		var err error
		if plan, err = userns.NewPlan(); err != nil {
			t.Skipf("no rootless plan for this user: %v", err)
		}
	}
	vmm, _ := testBinaries(t)
	d := testDriver(t)
	d.opts.VMMPath = vmm
	d.newPlan = func() (userns.Plan, error) { return plan, nil }
	upper := exportUpper(t, d)
	// hostOf gives the host owner of the files of a guest ID.
	hostOf := func(guest int) (int, int) {
		u, g, ok := plan.GuestToHost(guest, guest)
		if !ok {
			t.Fatalf("guest ID %d has no mapping", guest)
		}
		if u == 0 {
			u = plan.HostUID
		} else {
			u = plan.SubUID.Start + u - 1
		}
		if g == 0 {
			g = plan.HostGID
		} else {
			g = plan.SubGID.Start + g - 1
		}
		return u, g
	}
	owners := os.Geteuid() == 0
	chown := func(rel string, guest int) {
		if !owners {
			return
		}
		u, g := hostOf(guest)
		if err := os.Lchown(filepath.Join(upper, rel), u, g); err != nil {
			t.Fatal(err)
		}
	}
	put(t, upper, "root", "dir", "", 0o700, -1, -1)
	put(t, upper, "root/.profile", "file", "profile", 0o600, -1, -1)
	put(t, upper, "home", "dir", "", 0o755, -1, -1)
	put(t, upper, "home/agent", "dir", "", 0o700, -1, -1)
	put(t, upper, "home/agent/notes", "file", "notes", 0o600, -1, -1)
	put(t, upper, "home/agent/link", "link", "/etc/shadow", 0, -1, -1)
	put(t, upper, "tmp", "dir", "", 0o1777, -1, -1)
	put(t, upper, "tmp/x", "file", "x", 0o644, -1, -1)
	if err := unix.Setxattr(filepath.Join(upper, "home/agent"), "user.overlay.opaque", []byte("y"), 0); err != nil {
		t.Skipf("set a user attribute: %v", err)
	}
	if err := unix.Mknod(filepath.Join(upper, "gone"), unix.S_IFCHR, 0); err != nil {
		t.Skipf("make a whiteout: %v", err)
	}
	makeSocketFile(t, filepath.Join(upper, "sock"))
	chown("root", 0)
	chown("root/.profile", 0)
	chown("home", 0)
	chown("home/agent", 1000)
	chown("home/agent/notes", 1000)
	chown("home/agent/link", 1000)
	chown("tmp", 0)
	chown("tmp/x", 0)
	// The daemon cannot read the folders of guest root and of the agent:
	// only the namespace can.
	if owners {
		for _, p := range []string{"root", "home/agent"} {
			if err := unix.Chmod(filepath.Join(upper, p), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}

	ctx := context.Background()
	var buf bytes.Buffer
	st, err := d.ExportChanges(ctx, testID, backend.ExportOptions{Exclude: []string{"/tmp"}}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	got, order := readLayer(t, buf.Bytes())
	want := []string{".wh.gone", "home/", "home/agent/", "home/agent/.wh..wh..opq", "home/agent/link", "home/agent/notes", "root/", "root/.profile"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("entries %q, want %q", order, want)
	}
	if st.Entries != int64(len(want)) || st.Bytes != int64(buf.Len()) || !reflect.DeepEqual(st.Skipped, []string{"/sock"}) {
		t.Errorf("stats = %+v, %d bytes", st, buf.Len())
	}
	wantOwner := map[string]int{"home/": 0, "home/agent/": 1000, "home/agent/notes": 1000, "home/agent/link": 1000, "root/": 0, "root/.profile": 0}
	if !owners {
		// The files belong to the user, who is the guest ID HostUID.
		for k := range wantOwner {
			wantOwner[k] = plan.HostUID
		}
	}
	for name, uid := range wantOwner {
		if e := got[name]; e.uid != uid {
			t.Errorf("%s: owner %d:%d, want %d", name, e.uid, e.gid, uid)
		}
	}
	if got["root/.profile"].data != "profile" || got["home/agent/link"].link != "/etc/shadow" {
		t.Error("the data of the layer is wrong")
	}

	// The errors keep their kind through the command.
	_, err = d.ExportChanges(ctx, testID, backend.ExportOptions{MaxEntries: 2}, io.Discard)
	if !errors.Is(err, overlay.ErrLimit) || !strings.Contains(err.Error(), "more than 2 entries") {
		t.Errorf("an export over the entry limit: %v", err)
	}
	_, err = d.ExportChanges(ctx, testID, backend.ExportOptions{MaxBytes: 1024}, io.Discard)
	if !errors.Is(err, overlay.ErrLimit) {
		t.Errorf("an export over the byte limit: %v", err)
	}
	if err := unix.Setxattr(filepath.Join(upper, "root"), "user.overlay.redirect", []byte("/old"), 0); err != nil {
		t.Fatal(err)
	}
	_, err = d.ExportChanges(ctx, testID, backend.ExportOptions{}, io.Discard)
	if !errors.Is(err, overlay.ErrRedirect) || !strings.Contains(err.Error(), `"root"`) || strings.Contains(err.Error(), "sandpit-vmm") {
		t.Errorf("an export with a redirect: %v", err)
	}
	// Another failure keeps the text of the command.
	if err := os.Rename(upper, upper+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(upper+".old", upper); err != nil {
		t.Fatal(err)
	}
	_, err = d.ExportChanges(ctx, testID, backend.ExportOptions{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Errorf("an export of a link: %v", err)
	}
	// A cancelled context stops the command.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := d.exportWithVMM(cctx, plan, upper+".old", overlay.LayerOptions{}, io.Discard); err == nil {
		t.Error("an export with a cancelled context worked")
	}
	// An error of the writer is the error of the export.
	if err := unix.Removexattr(filepath.Join(upper+".old", "root"), "user.overlay.redirect"); err != nil {
		t.Fatal(err)
	}
	stop := errors.New("the reader stopped")
	_, err = d.exportWithVMM(ctx, plan, upper+".old", overlay.LayerOptions{UserXattr: true}, failWriter{stop})
	if !errors.Is(err, stop) {
		t.Errorf("an export to a writer that fails: %v", err)
	}
	var ve *vmmError
	_, err = d.exportWithVMM(ctx, plan, "relative", overlay.LayerOptions{}, io.Discard)
	if !errors.As(err, &ve) || ve.code != 1 || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("an export of a relative path: %v", err)
	}
}

// failWriter fails each write with err.
type failWriter struct{ err error }

func (f failWriter) Write([]byte) (int, error) { return 0, f.err }

// makeSocketFile makes a Unix socket file at p.
func makeSocketFile(t *testing.T, p string) {
	t.Helper()
	s, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(s)
	if err := unix.Bind(s, &unix.SockaddrUnix{Name: p}); err != nil {
		t.Skipf("make a socket at %s: %v", p, err)
	}
}

// TestExportChangesRefusesRunning checks that a running sandbox cannot be
// exported, and that a sandbox with no disk gives an error.
func TestExportChangesRefusesRunning(t *testing.T) {
	d := testDriver(t)
	// A daemon user with no subordinate IDs gets no plan. These errors must
	// tell the problem of the sandbox, not the problem of the plan.
	d.newPlan = func() (userns.Plan, error) { return userns.Plan{}, errors.New("no plan") }
	if _, err := d.ExportChanges(context.Background(), "../bad", backend.ExportOptions{}, io.Discard); err == nil {
		t.Error("an export of a bad ID worked")
	}
	if _, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{}, io.Discard); err == nil || !strings.Contains(err.Error(), "no disk") {
		t.Errorf("an export with no disk: %v", err)
	}
	exportUpper(t, d)
	_, run, _ := d.dirs(testID)
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Args = []string{"sandpit-vmm", "gvisor", "--config", filepath.Join(run, vmmconf.ConfigFile)}
	cmd.Env = append(os.Environ(), "GVISOR_TEST_SLEEP=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	defer func() { _ = cmd.Process.Kill(); <-waited }()
	if err := os.WriteFile(filepath.Join(run, vmmconf.PIDFile), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if st, _ := d.Status(context.Background(), testID); st.State == backend.StateRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Status does not find the fake helper")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var buf bytes.Buffer
	if _, err := d.ExportChanges(context.Background(), testID, backend.ExportOptions{}, &buf); err == nil || !strings.Contains(err.Error(), "running") {
		t.Errorf("an export of a running sandbox: %v", err)
	}
	if buf.Len() != 0 {
		t.Error("the export of a running sandbox wrote data")
	}
}

func TestExportError(t *testing.T) {
	base := errors.New("exit status 3")
	for _, tc := range []struct {
		code int
		msg  string
		kind error
		text string
	}{
		{exitExportRedirect, `sandpit-vmm: "a" in the upper layer has a redirect attribute: ` + overlay.ErrRedirect.Error(), overlay.ErrRedirect,
			`"a" in the upper layer has a redirect attribute: ` + overlay.ErrRedirect.Error()},
		{exitExportLimit, "", overlay.ErrLimit, overlay.ErrLimit.Error()},
		{1, "sandpit-vmm: boom", nil, "sandpit-vmm export: exit status 3: sandpit-vmm: boom"},
	} {
		err := exportError(&vmmError{cmd: "export", code: tc.code, msg: tc.msg, err: base})
		if tc.kind != nil && !errors.Is(err, tc.kind) || err.Error() != tc.text {
			t.Errorf("code %d: %v", tc.code, err)
		}
	}
	plain := errors.New("plain")
	if exportError(plain) != plain {
		t.Error("exportError changed an error with no exit code")
	}
	if got := cleanText("a\x1b[31mb\u202ec\n", 100); got != "a [31mb c" {
		t.Errorf("cleanText = %q", got)
	}
	if got := cleanText(strings.Repeat("x", 20), 10); got != "xxxxxxxxxx..." {
		t.Errorf("cleanText cut = %q", got)
	}
}
