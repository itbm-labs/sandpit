//go:build linux

package agent

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
)

// The limits of the layer export are the same in guestproto, in the
// overlay package and in the daemon.
func TestLayerExportLimits(t *testing.T) {
	if guestproto.MaxLayerPath != overlay.MaxPath {
		t.Errorf("guestproto.MaxLayerPath = %d, overlay.MaxPath = %d", guestproto.MaxLayerPath, overlay.MaxPath)
	}
	if guestproto.MaxLayerSkipped != overlay.MaxSkipped {
		t.Errorf("guestproto.MaxLayerSkipped = %d, overlay.MaxSkipped = %d", guestproto.MaxLayerSkipped, overlay.MaxSkipped)
	}
	if exportMaxEntries != savelayer.DefaultMaxEntries {
		t.Errorf("exportMaxEntries = %d, savelayer.DefaultMaxEntries = %d", exportMaxEntries, savelayer.DefaultMaxEntries)
	}
}

// exportGuest starts a guest agent as an export VM. The disk is the folder
// dir, with no file system mount.
func exportGuest(t *testing.T, dir string) *testGuest {
	t.Helper()
	return startGuest(t, guestproto.Config{}, func(o *options) {
		o.export = &exportTarget{dir: dir}
		o.configPath = filepath.Join(dir, "no-config.json")
	})
}

// layerEntry is one tar entry of an exported layer.
type layerEntry struct {
	typ  byte
	mode int64
	uid  int
	gid  int
	body string
	link string
}

// exportLayer runs guestproto.OpLayerExport and returns the entries of the
// tar stream by name, the end frame and the error of CopyLayerStream.
func exportLayer(t *testing.T, g *testGuest, exclude ...string) (map[string]layerEntry, []string, guestproto.LayerEnd, error) {
	t.Helper()
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpLayerExport, Exclude: exclude})
	if err != nil {
		t.Fatalf("layer.export: %v", err)
	}
	defer st.Close()
	_ = st.SetReadDeadline(time.Now().Add(30 * time.Second))
	var buf bytes.Buffer
	end, err := guestproto.CopyLayerStream(st, &buf, 64<<20)
	if err != nil {
		return nil, nil, end, err
	}
	if end.Bytes != int64(buf.Len()) || buf.Len()%512 != 0 {
		t.Errorf("the layer has %d bytes, the end frame tells %d", buf.Len(), end.Bytes)
	}
	entries := map[string]layerEntry{}
	var names []string
	tr := tar.NewReader(&buf)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("the layer is not a tar stream: %v", err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
		entries[hdr.Name] = layerEntry{typ: hdr.Typeflag, mode: hdr.Mode, uid: hdr.Uid, gid: hdr.Gid, body: string(body), link: hdr.Linkname}
	}
	if int64(len(names)) != end.Entries {
		t.Errorf("the layer has %d entries, the end frame tells %d", len(names), end.Entries)
	}
	return entries, names, end, nil
}

// The handler on a temporary upper layer: files, folders, links, hard links
// and exclusions. As root, also whiteouts of both forms, an opaque folder
// and the owners of the files. Only the upper folder of the disk goes into
// the layer.
func TestLayerExport(t *testing.T) {
	disk := t.TempDir()
	upper := filepath.Join(disk, exportUpperName)
	root := os.Geteuid() == 0
	for p, body := range map[string]string{
		"etc/new.conf":              "new\n",
		"home/agent/code/main.go":   "package main\n",
		"home/agent/.cache/big.bin": "cache",
		"home/agent/keep/a":         "a",
	} {
		writeTestFile(t, filepath.Join(upper, p), body, 0o640)
	}
	if err := os.Symlink("../etc/new.conf", filepath.Join(upper, "home/agent/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(upper, "home/agent/keep/a"), filepath.Join(upper, "home/agent/keep/b")); err != nil {
		t.Fatal(err)
	}
	// The other folders of the disk are not in the layer.
	writeTestFile(t, filepath.Join(disk, "review/upper/workspace.txt"), "review", 0o644)
	writeTestFile(t, filepath.Join(disk, "docker/data"), "docker", 0o644)
	writeTestFile(t, filepath.Join(disk, "shadow/0/x"), "shadow", 0o644)
	if root {
		if err := unix.Mknod(filepath.Join(upper, "etc/gone"), unix.S_IFCHR, 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(upper, "opt"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := unix.Setxattr(filepath.Join(upper, "opt"), "trusted.overlay.opaque", []byte("y"), 0); err != nil {
			t.Fatalf("set the opaque attribute: %v", err)
		}
		writeTestFile(t, filepath.Join(upper, "etc/xattr-gone"), "", 0o644)
		if err := unix.Setxattr(filepath.Join(upper, "etc/xattr-gone"), "trusted.overlay.whiteout", nil, 0); err != nil {
			t.Fatalf("set the whiteout attribute: %v", err)
		}
		// The "user.overlay." attributes are not the attributes of a
		// microVM overlay: the folder is not opaque.
		if err := os.Mkdir(filepath.Join(upper, "srv"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := unix.Setxattr(filepath.Join(upper, "srv"), "user.overlay.opaque", []byte("y"), 0); err != nil {
			t.Fatalf("set the user attribute: %v", err)
		}
		if err := os.Lchown(filepath.Join(upper, "home/agent/code/main.go"), 1000, 1001); err != nil {
			t.Fatal(err)
		}
	}

	g := exportGuest(t, disk)
	hello := g.call(guestproto.Request{Op: guestproto.OpHello})
	if !slices.Equal(hello.Features, []string{guestproto.FeatureLayerExport}) {
		t.Errorf("the features of an export VM: %q", hello.Features)
	}
	entries, names, end, err := exportLayer(t, g, "/home/agent/.cache", "/no/such/path")
	if err != nil {
		t.Fatalf("export: %v, %+v", err, end)
	}
	want := map[string]layerEntry{
		"etc/":                    {typ: tar.TypeDir},
		"etc/new.conf":            {typ: tar.TypeReg, mode: 0o640, body: "new\n"},
		"home/":                   {typ: tar.TypeDir},
		"home/agent/":             {typ: tar.TypeDir},
		"home/agent/code/main.go": {typ: tar.TypeReg, mode: 0o640, body: "package main\n"},
		"home/agent/keep/a":       {typ: tar.TypeReg, body: "a"},
		"home/agent/keep/b":       {typ: tar.TypeLink, link: "home/agent/keep/a"},
		"home/agent/link":         {typ: tar.TypeSymlink, link: "../etc/new.conf"},
	}
	if root {
		want["etc/.wh.gone"] = layerEntry{typ: tar.TypeReg}
		want["etc/.wh.xattr-gone"] = layerEntry{typ: tar.TypeReg}
		want["opt/"] = layerEntry{typ: tar.TypeDir}
		want["opt/.wh..wh..opq"] = layerEntry{typ: tar.TypeReg}
		want["srv/"] = layerEntry{typ: tar.TypeDir}
		want["home/agent/code/main.go"] = layerEntry{typ: tar.TypeReg, mode: 0o640, uid: 1000, gid: 1001, body: "package main\n"}
	}
	for name, w := range want {
		e, ok := entries[name]
		switch {
		case !ok:
			t.Errorf("the layer has no %s: %q", name, names)
		case e.typ != w.typ || e.body != w.body || e.link != w.link:
			t.Errorf("%s: %+v, want %+v", name, e, w)
		case w.mode != 0 && e.mode != w.mode:
			t.Errorf("%s has the mode %o, want %o", name, e.mode, w.mode)
		case root && (e.uid != w.uid || e.gid != w.gid):
			t.Errorf("%s has the owner %d:%d, want %d:%d", name, e.uid, e.gid, w.uid, w.gid)
		}
	}
	for _, name := range names {
		if strings.Contains(name, ".cache") || strings.Contains(name, "review") || strings.Contains(name, "docker") || strings.Contains(name, "shadow") {
			t.Errorf("the layer has %s", name)
		}
	}
	if root && strings.Contains(strings.Join(names, ","), "srv/.wh..wh..opq") {
		t.Error("a user attribute made a folder opaque")
	}
	// A second export of the same disk gives the same layer.
	again, _, _, err := exportLayer(t, g, "/home/agent/.cache")
	if err != nil || len(again) != len(entries) {
		t.Errorf("the second export: %d entries, %v", len(again), err)
	}
	// The disk did not change.
	if _, err := os.Stat(filepath.Join(upper, "home/agent/.cache/big.bin")); err != nil {
		t.Errorf("the export changed the disk: %v", err)
	}
}

// A socket is not in the layer, and the end frame names it.
func TestLayerExportSkipped(t *testing.T) {
	disk := t.TempDir()
	upper := filepath.Join(disk, exportUpperName)
	writeTestFile(t, filepath.Join(upper, "run/keep"), "x", 0o644)
	// A short path for the socket, which has a length limit.
	sockDir, err := os.MkdirTemp("", "le")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: filepath.Join(sockDir, "s.sock")}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(sockDir, "s.sock"), filepath.Join(upper, "run/s.sock")); err != nil {
		t.Skipf("cannot move the socket into the upper layer: %v", err)
	}
	g := exportGuest(t, disk)
	entries, _, end, err := exportLayer(t, g)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := entries["run/s.sock"]; ok {
		t.Error("the layer has the socket")
	}
	if _, ok := entries["run/keep"]; !ok {
		t.Error("the layer has no run/keep")
	}
	if !slices.Equal(end.Skipped, []string{"run/s.sock"}) {
		t.Errorf("skipped %q", end.Skipped)
	}
}

// A disk with no upper layer gives an empty layer.
func TestLayerExportNoUpper(t *testing.T) {
	g := exportGuest(t, t.TempDir())
	entries, _, end, err := exportLayer(t, g)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 || end.Entries != 0 || end.Bytes != 1024 {
		t.Errorf("an empty disk gives %d entries, %+v", len(entries), end)
	}
}

// The end frame tells a redirect and the limit of the entries with a code,
// so that the daemon gives the same errors as the gVisor backend.
func TestLayerExportFailures(t *testing.T) {
	disk := t.TempDir()
	upper := filepath.Join(disk, exportUpperName)
	for _, p := range []string{"a/1", "a/2", "b/1"} {
		writeTestFile(t, filepath.Join(upper, p), p, 0o644)
	}
	g := exportGuest(t, disk)

	old := exportMaxEntries
	exportMaxEntries = 3
	t.Cleanup(func() { exportMaxEntries = old })
	_, _, end, err := exportLayer(t, g)
	if !errors.Is(err, guestproto.ErrLayerExport) || end.Code != guestproto.LayerCodeLimit || end.OK {
		t.Fatalf("an export over the entry limit: %+v, %v", end, err)
	}
	if !strings.Contains(end.Error, overlay.ErrLimit.Error()) {
		t.Errorf("the error: %q", end.Error)
	}
	exportMaxEntries = old

	if os.Geteuid() != 0 {
		t.Skip("the redirect attribute needs root")
	}
	if err := unix.Setxattr(filepath.Join(upper, "b"), "trusted.overlay.redirect", []byte("/x"), 0); err != nil {
		t.Fatal(err)
	}
	_, _, end, err = exportLayer(t, g)
	if !errors.Is(err, guestproto.ErrLayerExport) || end.Code != guestproto.LayerCodeRedirect {
		t.Fatalf("an export with a redirect: %+v, %v", end, err)
	}
	if !strings.Contains(end.Error, overlay.ErrRedirect.Error()) || !strings.Contains(end.Error, `"b"`) {
		t.Errorf("the error: %q", end.Error)
	}
}

// The agent refuses bad exclusions, an upper layer that is not a folder,
// and the call in a sandbox, all before the OK answer.
func TestLayerExportRefused(t *testing.T) {
	disk := t.TempDir()
	g := exportGuest(t, disk)
	for _, ex := range [][]string{{"relative"}, {"/"}, {"/a/../b"}, make([]string, guestproto.MaxLayerExclude+1)} {
		if _, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpLayerExport, Exclude: ex}); err == nil {
			t.Errorf("the exclusions %.40q work", ex)
		}
	}
	if err := os.Symlink("/etc", filepath.Join(disk, exportUpperName)); err != nil {
		t.Fatal(err)
	}
	_, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpLayerExport})
	if err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Errorf("an upper layer that is a link: %v", err)
	}

	sb := startGuest(t, guestproto.Config{}, nil)
	_, _, err = sb.client.Stream(guestproto.Request{Op: guestproto.OpLayerExport})
	if err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Errorf("layer.export in a sandbox: %v", err)
	}
	if hello := sb.call(guestproto.Request{Op: guestproto.OpHello}); slices.Contains(hello.Features, guestproto.FeatureLayerExport) {
		t.Errorf("a sandbox lists %q", hello.Features)
	}
}

// An export VM writes one layer at a time.
func TestExportTargetBusy(t *testing.T) {
	var tg exportTarget
	if !tg.begin() {
		t.Fatal("the first begin fails")
	}
	if tg.begin() {
		t.Fatal("a second begin works while the first export runs")
	}
	tg.end()
	if !tg.begin() {
		t.Fatal("begin fails after the end")
	}
}

// When the daemon closes the stream, the export stops.
func TestLayerExportStreamClosed(t *testing.T) {
	disk := t.TempDir()
	upper := filepath.Join(disk, exportUpperName)
	// More data than the stream window, so that the guest waits for the
	// daemon.
	big := strings.Repeat("x", 1<<20)
	for _, p := range []string{"a", "b", "c", "d"} {
		writeTestFile(t, filepath.Join(upper, p), big, 0o644)
	}
	g := exportGuest(t, disk)
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpLayerExport})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(g.log.String(), "layer.export: the stream closed") && !strings.Contains(g.log.String(), "layer.export: write") {
		if time.Now().After(deadline) {
			t.Fatalf("the export did not stop:\n%s", g.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The agent can export again when the first export has ended.
	tg := g.agent.opts.export
	for {
		tg.mu.Lock()
		busy := tg.busy
		tg.mu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the export target stays busy")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, _, _, err := exportLayer(t, g); err != nil {
		t.Errorf("an export after a closed stream: %v", err)
	}
}

// The agent frees the export VM before it sends the end frame, so that the
// daemon can start the next export as soon as it has the end of a layer.
func TestLayerExportBackToBack(t *testing.T) {
	g := exportGuest(t, t.TempDir())
	for i := range 200 {
		if _, _, end, err := exportLayer(t, g); err != nil || !end.OK {
			t.Fatalf("export %d right after the end frame of the last one: %+v, %v", i+1, end, err)
		}
	}
}
