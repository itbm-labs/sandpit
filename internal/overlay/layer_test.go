//go:build linux

package overlay

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/templates/unpack"
)

// writeLayer runs WriteLayer and checks that the stats match the stream.
func writeLayer(t *testing.T, upper string, o LayerOptions) ([]tarEntry, LayerStats, error) {
	t.Helper()
	var buf bytes.Buffer
	st, err := WriteLayer(context.Background(), upper, o, &buf)
	if err != nil {
		return nil, st, err
	}
	if st.Bytes != int64(buf.Len()) {
		t.Errorf("Bytes = %d, the stream has %d bytes", st.Bytes, buf.Len())
	}
	if buf.Len()%tarBlock != 0 {
		t.Errorf("the stream has %d bytes, not whole blocks", buf.Len())
	}
	list := readTar(t, buf.Bytes())
	if st.Entries != int64(len(list)) {
		t.Errorf("Entries = %d, the stream has %d entries", st.Entries, len(list))
	}
	return list, st, nil
}

// layerSummary gives one line for each tar entry: the type, the name, the
// mode and the link target.
func layerSummary(list []tarEntry) []string {
	var out []string
	for _, e := range list {
		h := e.hdr
		line := string(h.Typeflag) + " " + h.Name + " " + modeString(h.Mode)
		if h.Linkname != "" {
			line += " -> " + h.Linkname
		}
		out = append(out, line)
	}
	return out
}

func modeString(m int64) string { return fmt.Sprintf("%04o", m) }

// makeSocket makes a Unix socket file at p.
func makeSocket(t *testing.T, p string) {
	t.Helper()
	if len(p) >= 100 {
		t.Skipf("the socket path %s is too long", p)
	}
	s, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(s)
	if err := unix.Bind(s, &unix.SockaddrUnix{Name: p}); err != nil {
		t.Fatal(err)
	}
}

func TestWriteLayer(t *testing.T) {
	for _, userXattr := range prefixes() {
		t.Run(modeName(userXattr), func(t *testing.T) {
			prefix := xattrPrefix(userXattr)
			base := t.TempDir()
			outside := newTree(t, filepath.Join(base, "outside"))
			outside.file("secret", "secret data", 0o644)
			outside.dir("d", 0o755)
			outside.file("d/inner", "inner", 0o644)
			tr := newTree(t, filepath.Join(base, "upper"))
			tr.file("big", strings.Repeat("0123456789", 100000), 0o644)
			tr.dir("d", 0o750)
			tr.xattr("d", prefix+"opaque", "y")
			tr.file("d/f", "hello", 0o4755)
			tr.fifo("fifo")
			tr.whiteout("gone")
			tr.file("h1", "linked", 0o640)
			must(t, os.Link(tr.path("h1"), tr.path("h2")))
			must(t, os.Link(tr.path("h1"), tr.path("d/h3")))
			tr.link("l", filepath.Join(outside.root, "secret"))
			tr.link("ld", outside.path("d"))
			makeSocket(t, tr.path("sock"))
			tr.file(".wh.bad", "", 0o644)
			tr.dir(".wh.dir", 0o755)
			tr.file(".wh.dir/inner", "x", 0o644)
			tr.dir("x", 0o755)
			tr.xattr("x", prefix+"opaque", "x")
			tr.file("x/wh", "", 0o644)
			tr.xattr("x/wh", prefix+"whiteout", "")
			tr.file("x/keep", "k", 0o600)
			// The attributes of the other prefix mean nothing.
			if os.Geteuid() == 0 {
				other := xattrPrefix(!userXattr)
				tr.dir("y", 0o755)
				tr.xattr("y", other+"opaque", "y")
				tr.xattr("y", other+"redirect", "/r")
				tr.file("y/m", "m", 0o644)
				tr.xattr("y/m", other+"metacopy", "")
			}

			list, st, err := writeLayer(t, tr.root, LayerOptions{UserXattr: userXattr})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{
				"0 big 0644",
				"5 d/ 0750",
				"0 d/.wh..wh..opq 0000",
				"0 d/f 4755",
				"0 d/h3 0640",
				"6 fifo 0644",
				"0 .wh.gone 0000",
				"1 h1 0640 -> d/h3",
				"1 h2 0640 -> d/h3",
				"2 l 0777 -> " + outside.path("secret"),
				"2 ld 0777 -> " + outside.path("d"),
				"5 x/ 0755",
				"0 x/keep 0600",
				"0 x/.wh.wh 0000",
			}
			if os.Geteuid() == 0 {
				want = append(want, "5 y/ 0755", "0 y/m 0644")
			}
			if got := layerSummary(list); !reflect.DeepEqual(got, want) {
				t.Errorf("entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			data := map[string]string{}
			for _, e := range list {
				data[e.hdr.Name] = e.data
				if e.hdr.Uname != "" || e.hdr.Gname != "" {
					t.Errorf("%s has owner names %q:%q", e.hdr.Name, e.hdr.Uname, e.hdr.Gname)
				}
				if e.hdr.Uid != os.Geteuid() && !strings.Contains(e.hdr.Name, ".wh.") {
					t.Errorf("%s has the owner %d", e.hdr.Name, e.hdr.Uid)
				}
			}
			if data["d/f"] != "hello" || data["d/h3"] != "linked" || len(data["big"]) != 1000000 {
				t.Error("the file data is wrong")
			}
			for _, e := range list {
				if strings.Contains(e.data, "secret data") || strings.Contains(e.data, "inner") {
					t.Errorf("%s has data from outside the upper layer", e.hdr.Name)
				}
			}
			if want := []string{".wh.bad", ".wh.dir", "sock"}; !reflect.DeepEqual(st.Skipped, want) {
				t.Errorf("Skipped = %q, want %q", st.Skipped, want)
			}

			// The exclusions: a path and all entries under it, with or
			// without a leading "/".
			list, _, err = writeLayer(t, tr.root, LayerOptions{UserXattr: userXattr, Exclude: []string{"/d", "x/keep", "big"}})
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range list {
				if strings.HasPrefix(e.hdr.Name, "d/") || e.hdr.Name == "x/keep" || e.hdr.Name == "big" {
					t.Errorf("the excluded entry %s is in the layer", e.hdr.Name)
				}
			}
			// h1 is now the first path of the inode.
			if s := layerSummary(list); !strings.Contains(strings.Join(s, "\n"), "0 h1 0640\n1 h2 0640 -> h1") {
				t.Errorf("hard links after the exclusion:\n%s", strings.Join(s, "\n"))
			}
			if _, err := WriteLayer(context.Background(), tr.root, LayerOptions{Exclude: []string{"/"}}, io.Discard); err == nil {
				t.Error("an exclusion of the whole layer worked")
			}
		})
	}
}

func TestWriteLayerLimits(t *testing.T) {
	tr := newTree(t, t.TempDir())
	tr.dir("a", 0o755)
	tr.file("a/one", strings.Repeat("1", 3000), 0o644)
	tr.file("a/two", "2", 0o644)
	tr.file("b", strings.Repeat("b", 10000), 0o644)
	_, st, err := writeLayer(t, tr.root, LayerOptions{UserXattr: true})
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries != 4 {
		t.Fatalf("Entries = %d, want 4", st.Entries)
	}
	if _, _, err := writeLayer(t, tr.root, LayerOptions{UserXattr: true, MaxEntries: st.Entries, MaxBytes: st.Bytes}); err != nil {
		t.Errorf("a layer at the limits: %v", err)
	}
	for _, o := range []LayerOptions{
		{MaxEntries: st.Entries - 1},
		{MaxEntries: 1},
		{MaxBytes: st.Bytes - 1},
		{MaxBytes: 4096},
		{MaxBytes: 100},
	} {
		o.UserXattr = true
		var buf bytes.Buffer
		got, err := WriteLayer(context.Background(), tr.root, o, &buf)
		if !errors.Is(err, ErrLimit) {
			t.Errorf("%+v: %v, want ErrLimit", o, err)
		}
		if o.MaxBytes > 0 && int64(buf.Len()) > o.MaxBytes || got.Bytes != int64(buf.Len()) {
			t.Errorf("%+v: wrote %d bytes, stats %d", o, buf.Len(), got.Bytes)
		}
		if o.MaxEntries > 0 && got.Entries > o.MaxEntries {
			t.Errorf("%+v: wrote %d entries", o, got.Entries)
		}
	}
	// An opaque folder needs two entries.
	tr.xattr("a", "user.overlay.opaque", "y")
	if _, err := WriteLayer(context.Background(), tr.root, LayerOptions{UserXattr: true, MaxEntries: 4}, io.Discard); !errors.Is(err, ErrLimit) {
		t.Errorf("five tar entries with a limit of 4: %v", err)
	}
	// A cancelled context stops the layer.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := WriteLayer(ctx, tr.root, LayerOptions{UserXattr: true}, io.Discard); !errors.Is(err, context.Canceled) {
		t.Errorf("WriteLayer with a cancelled context: %v", err)
	}
}

func TestWriteLayerRedirect(t *testing.T) {
	for _, userXattr := range prefixes() {
		t.Run(modeName(userXattr), func(t *testing.T) {
			prefix := xattrPrefix(userXattr)
			tr := newTree(t, t.TempDir())
			tr.dir("moved", 0o755)
			tr.xattr("moved", prefix+"redirect", "/old")
			_, err := WriteLayer(context.Background(), tr.root, LayerOptions{UserXattr: userXattr}, io.Discard)
			if !errors.Is(err, ErrRedirect) || !strings.Contains(err.Error(), `"moved"`) ||
				!strings.Contains(err.Error(), "this kernel renamed a template folder; Sandpit cannot save it") {
				t.Errorf("a redirect: %v", err)
			}
			// An excluded redirect does not matter.
			if _, err := WriteLayer(context.Background(), tr.root, LayerOptions{UserXattr: userXattr, Exclude: []string{"moved"}}, io.Discard); err != nil {
				t.Errorf("an excluded redirect: %v", err)
			}

			tr = newTree(t, t.TempDir())
			tr.file("meta\x1b[31m", "", 0o644)
			tr.xattr("meta\x1b[31m", prefix+"metacopy", "")
			_, err = WriteLayer(context.Background(), tr.root, LayerOptions{UserXattr: userXattr}, io.Discard)
			if !errors.Is(err, ErrRedirect) || strings.ContainsRune(err.Error(), 0x1b) || !strings.Contains(err.Error(), `meta\x1b`) {
				t.Errorf("a metacopy file: %v", err)
			}
		})
	}
}

func TestWriteLayerOwners(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("this test needs root to set the owners")
	}
	tr := newTree(t, t.TempDir())
	tr.dir("d", 0o755)
	tr.file("d/f", "f", 0o644)
	tr.link("d/l", "f")
	tr.fifo("p")
	tr.whiteout("w")
	must(t, os.Lchown(tr.path("d"), 1000, 1001))
	must(t, os.Lchown(tr.path("d/f"), 0, 0))
	must(t, os.Lchown(tr.path("d/l"), 1002, 1003))
	must(t, os.Lchown(tr.path("p"), 7, 8))
	// MapOwner adds 100 to the user and 200 to the group.
	shift := func(uid, gid int) (int, int, bool) { return uid + 100, gid + 200, uid != 99 }
	list, _, err := writeLayer(t, tr.root, LayerOptions{MapOwner: shift})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]int{}
	for _, e := range list {
		got[e.hdr.Name] = [2]int{e.hdr.Uid, e.hdr.Gid}
	}
	want := map[string][2]int{"d/": {1100, 1201}, "d/f": {100, 200}, "d/l": {1102, 1203}, "p": {107, 208}, ".wh.w": {0, 0}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("owners = %v, want %v", got, want)
	}
	// An owner with no guest ID stops the layer.
	must(t, os.Lchown(tr.path("d/f"), 99, 0))
	_, err = WriteLayer(context.Background(), tr.root, LayerOptions{MapOwner: shift}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "99:0") {
		t.Errorf("an owner with no guest ID: %v", err)
	}

	// A capability stays in the layer.
	cap2 := make([]byte, capSize2)
	binary.LittleEndian.PutUint32(cap2, capRevision2|1) // effective
	binary.LittleEndian.PutUint32(cap2[4:], 1<<13)      // CAP_NET_RAW, permitted
	must(t, os.Lchown(tr.path("d/f"), 0, 0))
	if err := unix.Setxattr(tr.path("d/f"), capXattr, cap2, 0); err != nil {
		t.Skipf("set a file capability: %v", err)
	}
	list, _, err = writeLayer(t, tr.root, LayerOptions{MapOwner: shift})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		v, ok := e.hdr.PAXRecords[paxCapability]
		if (e.hdr.Name == "d/f") != ok || ok && v != string(cap2) {
			t.Errorf("%s: capability %q, %v", e.hdr.Name, v, ok)
		}
		for k := range e.hdr.PAXRecords {
			if strings.HasPrefix(k, "SCHILY.xattr.") && k != paxCapability {
				t.Errorf("%s has the attribute %s", e.hdr.Name, k)
			}
		}
	}
}

func TestMapCapability(t *testing.T) {
	v := func(rev uint32, size int, root uint32) []byte {
		b := make([]byte, size)
		binary.LittleEndian.PutUint32(b, rev|1)
		binary.LittleEndian.PutUint32(b[4:], 0x2000)
		if size == capSize3 {
			binary.LittleEndian.PutUint32(b[capSize2:], root)
		}
		return b
	}
	plus := &layerWriter{o: LayerOptions{MapOwner: func(uid, gid int) (int, int, bool) { return uid + 1000, gid, uid < 5000 }}}
	toRoot := &layerWriter{o: LayerOptions{MapOwner: func(uid, gid int) (int, int, bool) { return uid - 100000, gid, uid >= 100000 }}}
	none := &layerWriter{}
	for _, tc := range []struct {
		name string
		lw   *layerWriter
		in   []byte
		want []byte
	}{
		{"v1", plus, v(capRevision1, capSize1, 0), v(capRevision1, capSize1, 0)},
		{"v2", plus, v(capRevision2, capSize2, 0), v(capRevision2, capSize2, 0)},
		{"v3 mapped", plus, v(capRevision3, capSize3, 7), v(capRevision3, capSize3, 1007)},
		{"v3 no guest ID", plus, v(capRevision3, capSize3, 6000), nil},
		{"v3 to root", toRoot, v(capRevision3, capSize3, 100000), v(capRevision2, capSize2, 0)},
		{"v3 kept", none, v(capRevision3, capSize3, 5), v(capRevision3, capSize3, 5)},
		{"v3 root kept as v2", none, v(capRevision3, capSize3, 0), v(capRevision2, capSize2, 0)},
		{"v1 bad size", plus, v(capRevision1, capSize2, 0), nil},
		{"v2 bad size", plus, v(capRevision2, capSize1, 0), nil},
		{"v3 bad size", plus, v(capRevision3, capSize2, 0), nil},
		{"bad revision", plus, v(0x04000000, capSize2, 0), nil},
		{"short", plus, []byte{1, 2}, nil},
		{"empty", plus, nil, nil},
	} {
		if got := tc.lw.mapCapability(tc.in); !bytes.Equal(got, tc.want) {
			t.Errorf("%s: %x, want %x", tc.name, got, tc.want)
		}
	}
}

// TestRealLayer mounts real overlays, changes the merged view, and checks
// that the layer of the upper layer, unpacked over the lower layer with
// package unpack, gives the merged view again.
func TestRealLayer(t *testing.T) {
	if mode := os.Getenv(childEnv); mode != "" {
		realLayerCases(t, mode)
		return
	}
	for _, mode := range []string{modeTrusted, modeUserXattr, modeUserNS} {
		t.Run(mode, func(t *testing.T) {
			if mode != modeUserNS && os.Geteuid() != 0 {
				t.Skip("this mode needs root (CAP_SYS_ADMIN)")
			}
			runChild(t, "TestRealLayer", mode)
		})
	}
}

func realLayerCases(t *testing.T, mode string) {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Skipf("make the mounts private: %v", err)
	}
	unix.Umask(0o022)
	userXattr := mode != modeTrusted
	owners := mode != modeUserNS
	prefix := xattrPrefix(userXattr)
	o := newRealOverlay(t, userXattr, "layer")
	l := o.lower
	l.file("keep", "keep", 0o644)
	l.file("gone", "gone", 0o644)
	l.file("edit", "old", 0o644)
	l.file("mode", "mode", 0o644)
	l.file("rename", "rename", 0o600)
	l.dir("tree", 0o755)
	l.file("tree/a", "a", 0o644)
	l.dir("tree/sub", 0o755)
	l.file("tree/sub/b", "b", 0o644)
	l.dir("deep", 0o755)
	l.dir("deep/er", 0o755)
	l.file("deep/er/f", "f", 0o644)
	l.file("deep/er/other", "other", 0o644)
	l.dir("xw", 0o755)
	l.file("xw/gone2", "gone2", 0o644)
	l.file("xw/stay", "stay", 0o644)
	l.link("oldlink", "keep")
	// A whiteout of the second form, made as a kernel of 6.7 or later
	// makes it when it cannot make a device.
	o.upper.dir("xw", 0o755)
	o.upper.xattr("xw", prefix+"opaque", "x")
	o.upper.file("xw/gone2", "", 0o644)
	o.upper.xattr("xw/gone2", prefix+"whiteout", "")
	o.mount()
	m := o.merged
	if m.exists("xw/gone2") {
		t.Skip("this kernel does not read whiteouts of the second form")
	}
	must(t, os.Remove(m.path("gone")))
	must(t, os.WriteFile(m.path("edit"), []byte("new"), 0o644))
	must(t, unix.Chmod(m.path("mode"), 0o4755))
	must(t, os.Rename(m.path("rename"), m.path("renamed")))
	must(t, os.RemoveAll(m.path("tree")))
	must(t, os.Mkdir(m.path("tree"), 0o750))
	must(t, os.WriteFile(m.path("tree/n"), []byte("n"), 0o600))
	must(t, os.WriteFile(m.path("deep/er/f"), []byte("f2"), 0o644))
	must(t, os.Remove(m.path("deep/er/other")))
	must(t, os.MkdirAll(m.path("new/a/b"), 0o755))
	must(t, os.WriteFile(m.path("new/a/b/c"), []byte("c"), 0o644))
	must(t, os.WriteFile(m.path("hl1"), []byte("hard"), 0o644))
	must(t, os.Link(m.path("hl1"), m.path("new/hl2")))
	// The links point to a folder and a file outside the upper layer.
	// WriteLayer must never follow them.
	outside := filepath.Join(filepath.Dir(o.upper.root), "outside")
	must(t, os.Mkdir(outside, 0o755))
	must(t, os.WriteFile(filepath.Join(outside, "secret"), []byte("outside secret"), 0o644))
	must(t, os.Symlink("../outside", m.path("link")))
	must(t, os.Symlink(filepath.Join(outside, "secret"), m.path("secretlink")))
	must(t, os.Remove(m.path("oldlink")))
	must(t, os.Symlink("edit", m.path("oldlink")))
	must(t, unix.Mkfifo(m.path("fifo"), 0o640))
	if owners {
		must(t, os.Lchown(m.path("edit"), 1000, 1000))
		must(t, os.Lchown(m.path("new/a"), 1234, 5678))
		must(t, os.Lchown(m.path("link"), 42, 43))
	}
	want := treeView(t, m.root)
	o.unmount()

	// As root, MapOwner adds 100000 to each owner, and the unpacker takes
	// it off again: each owner of the merged view must come back. The
	// owners of the base layer stay those of the unpacker.
	lo := LayerOptions{UserXattr: userXattr}
	opts := unpack.Options{}
	if owners {
		lo.MapOwner = func(uid, gid int) (int, int, bool) { return uid + 100000, gid + 100000, true }
		opts.Chown = func(uid, gid int) (int, int, bool) { return uid - 100000, gid - 100000, uid >= 100000 && gid >= 100000 }
	}
	var layer bytes.Buffer
	st, err := WriteLayer(context.Background(), o.upper.root, lo, &layer)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Skipped) != 0 {
		t.Errorf("Skipped = %q", st.Skipped)
	}
	names := map[string]bool{}
	for _, e := range readTar(t, layer.Bytes()) {
		names[e.hdr.Name] = true
		if owners && !strings.Contains(e.hdr.Name, ".wh.") && (e.hdr.Uid < 100000 || e.hdr.Gid < 100000) {
			t.Errorf("%s has the owner %d:%d, not from MapOwner", e.hdr.Name, e.hdr.Uid, e.hdr.Gid)
		}
	}
	for _, n := range []string{".wh.gone", ".wh.rename", "renamed", "tree/", "tree/.wh..wh..opq", "xw/.wh.gone2", "deep/er/.wh.other", "new/hl2"} {
		if !names[n] {
			t.Errorf("the layer has no entry %s", n)
		}
	}
	for _, n := range []string{"keep", "tree/a", "xw/stay"} {
		if names[n] {
			t.Errorf("the layer has the lower entry %s", n)
		}
	}
	for _, p := range []string{"renamed", "new/a/b/c", "xw/stay", "tree/n"} {
		if _, ok := want[p]; !ok {
			t.Errorf("the merged view has no %s", p)
		}
	}
	for _, p := range []string{"gone", "rename", "tree/a", "xw/gone2", "deep/er/other"} {
		if _, ok := want[p]; ok {
			t.Errorf("the merged view has %s", p)
		}
	}
	dst := filepath.Join(t.TempDir(), "dst")
	must(t, os.Mkdir(dst, 0o755))
	must(t, unpack.Tar(context.Background(), bytes.NewReader(tarTree(t, l.root)), dst, opts))
	must(t, unpack.Tar(context.Background(), bytes.NewReader(layer.Bytes()), dst, opts))
	got := treeView(t, dst)
	for p, w := range want {
		if g, ok := got[p]; !ok {
			t.Errorf("%s is not in the unpacked layer", p)
		} else if g != w {
			t.Errorf("%s: %+v, want %+v", p, g, w)
		}
	}
	for p := range got {
		if _, ok := want[p]; !ok {
			t.Errorf("%s is in the unpacked layer, not in the merged view", p)
		}
	}
	var a, b unix.Stat_t
	must(t, unix.Lstat(filepath.Join(dst, "hl1"), &a))
	must(t, unix.Lstat(filepath.Join(dst, "new/hl2"), &b))
	if a.Ino != b.Ino {
		t.Error("the hard link is a copy after the unpack")
	}
	if bytes.Contains(layer.Bytes(), []byte("outside secret")) {
		t.Error("the layer has data from outside the upper layer")
	}

	// The exclusions leave out a path and all entries under it, also
	// the whiteouts and the opaque marker under it.
	ex := lo
	ex.Exclude = []string{"/new", "tree", "xw/gone2"}
	var exLayer bytes.Buffer
	if _, err := WriteLayer(context.Background(), o.upper.root, ex, &exLayer); err != nil {
		t.Fatal(err)
	}
	exNames := map[string]bool{}
	for _, e := range readTar(t, exLayer.Bytes()) {
		exNames[e.hdr.Name] = true
		if n := e.hdr.Name; strings.HasPrefix(n, "new/") || strings.HasPrefix(n, "tree/") || n == "xw/.wh.gone2" {
			t.Errorf("the excluded entry %s is in the layer", n)
		}
	}
	if !exNames["hl1"] || !exNames["xw/"] || !exNames[".wh.gone"] {
		t.Errorf("the exclusions removed other entries: %v", exNames)
	}

	// The limits: the layer fits at its own size, and not below it.
	at := lo
	at.MaxEntries, at.MaxBytes = st.Entries, st.Bytes
	if _, err := WriteLayer(context.Background(), o.upper.root, at, io.Discard); err != nil {
		t.Errorf("the layer at its limits: %v", err)
	}
	for _, lim := range []LayerOptions{{MaxEntries: st.Entries - 1}, {MaxBytes: st.Bytes - 1}} {
		lim.UserXattr, lim.MapOwner = lo.UserXattr, lo.MapOwner
		if _, err := WriteLayer(context.Background(), o.upper.root, lim, io.Discard); !errors.Is(err, ErrLimit) {
			t.Errorf("limits %d entries, %d bytes: %v, want ErrLimit", lim.MaxEntries, lim.MaxBytes, err)
		}
	}

	if mode == modeTrusted {
		t.Run("redirect", func(t *testing.T) { realRedirect(t) })
	}
}

// realRedirect mounts an overlay with redirect_dir=on and metacopy=on, as a
// kernel with other defaults can do, and checks that WriteLayer refuses its
// upper layer. The kernel allows these options only with trusted
// attributes.
func realRedirect(t *testing.T) {
	for _, tc := range []struct {
		name, opts string
		change     func(m *tree)
	}{
		{"renamed folder", "redirect_dir=on", func(m *tree) {
			must(t, os.Rename(m.path("dir"), m.path("moved")))
		}},
		{"metacopy file", "metacopy=on", func(m *tree) {
			must(t, unix.Chmod(m.path("file"), 0o600))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newRealOverlay(t, false, "redirect")
			o.lower.dir("dir", 0o755)
			o.lower.file("dir/f", "f", 0o644)
			o.lower.file("file", "data", 0o644)
			opts := "lowerdir=" + o.lower.root + ",upperdir=" + o.upper.root + ",workdir=" + o.work.root + ",index=off," + tc.opts
			if err := unix.Mount("overlay", o.merged.root, "overlay", 0, opts); err != nil {
				t.Skipf("mount overlayfs with %q: %v", opts, err)
			}
			tc.change(o.merged)
			o.unmount()
			_, err := WriteLayer(context.Background(), o.upper.root, LayerOptions{}, io.Discard)
			if !errors.Is(err, ErrRedirect) {
				t.Errorf("WriteLayer: %v, want ErrRedirect", err)
			}
		})
	}
}

// viewEntry is the state of one entry of a tree.
type viewEntry struct {
	mode     fs.FileMode
	uid, gid uint32
	data     string
	link     string
	mtime    int64
}

// treeView gives the entries of the tree at root by relative path. It
// never follows a symbolic link.
func treeView(t *testing.T, root string) map[string]viewEntry {
	t.Helper()
	view := map[string]viewEntry{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." {
			return err
		}
		fi, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			// The kernel lists a whiteout of the second form in a
			// folder, but a lookup of it fails, as for a whiteout.
			return nil
		}
		if err != nil {
			return err
		}
		st := fi.Sys().(*syscall.Stat_t)
		e := viewEntry{mode: fi.Mode(), uid: st.Uid, gid: st.Gid}
		switch {
		case fi.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			e.data = string(b)
			// A tar header without a format rounds the time to seconds.
			e.mtime = fi.ModTime().Round(time.Second).Unix()
		case fi.Mode()&fs.ModeSymlink != 0:
			if e.link, err = os.Readlink(p); err != nil {
				return err
			}
		}
		view[rel] = e
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return view
}

// tarTree writes the tree at root as a tar stream, as a base layer.
func tarTree(t *testing.T, root string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		link := ""
		if fi.Mode()&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		}
		hdr, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			return err
		}
		hdr.Name, hdr.Uname, hdr.Gname = rel, "", ""
		if fi.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			_, err = tw.Write(b)
			return err
		}
		return nil
	})
	if err == nil {
		err = tw.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// FuzzWriteLayer builds synthetic upper layers and checks that WriteLayer
// gives a valid layer that has no data from outside the upper layer, or
// fails with ErrRedirect.
func FuzzWriteLayer(f *testing.F) {
	f.Add([]byte{0, 0, 2, 1, 5, 'x', 1, 0, 2, 3, 2, 0, 3, 1, 4, 2}, false)
	f.Add([]byte{0, 4, 6, 0, 0, 0, 0, 1, 2, 2, 1, 1, 3, 0, 0, 3, 3, 1}, true)
	f.Add([]byte{0, 0, 0, 1, 0, 2, 7, 0, 9, 1, 8, 0, 1, 1, 10, 0, 0x4f, 0xff}, false)
	f.Add([]byte{0, 5, 2, 0, 9, 'q', 11, 1, 1, 0, 0, 6, 6, 0, 1, 4, 3}, true)
	f.Add([]byte{2, 0, 3, 'a', 11, 1, 11, 2, 0, 0, 11, 3, 4, 4, 7, 5}, true)
	f.Fuzz(func(t *testing.T, script []byte, userXattr bool) {
		if os.Geteuid() != 0 {
			userXattr = true
		}
		base := t.TempDir()
		upper, outside := filepath.Join(base, "upper"), filepath.Join(base, "outside")
		for _, d := range []string{upper, outside} {
			if err := os.Mkdir(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(outside, "sentinel"), 0o755); err != nil {
			t.Fatal(err)
		}
		buildFuzzTree(t, upper, outside, script, userXattr)
		all, _ := walkAll(t, upper, WalkOptions{UserXattr: userXattr})
		redirect := false
		for _, e := range all {
			if e.Redirect || e.Metacopy {
				redirect = true
			}
		}

		var buf bytes.Buffer
		st, err := WriteLayer(context.Background(), upper, LayerOptions{UserXattr: userXattr}, &buf)
		if redirect {
			// A redirect under a name that WriteLayer skips does not
			// matter.
			if err != nil && !errors.Is(err, ErrRedirect) {
				t.Fatalf("WriteLayer with a redirect: %v", err)
			}
			if err != nil {
				return
			}
		} else if err != nil {
			t.Fatal(err)
		}
		if st.Bytes != int64(buf.Len()) {
			t.Fatalf("Bytes = %d, the stream has %d", st.Bytes, buf.Len())
		}
		tr := tar.NewReader(bytes.NewReader(buf.Bytes()))
		seen := map[string]bool{}
		var n int64
		for {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			n++
			name := strings.TrimSuffix(hdr.Name, "/")
			if name == "" || strings.HasPrefix(name, "/") || strings.Contains("/"+name+"/", "/../") || strings.Contains("/"+name+"/", "/./") {
				t.Fatalf("bad name %q", hdr.Name)
			}
			if seen[name] {
				t.Fatalf("the name %q comes twice", name)
			}
			seen[name] = true
			if dir, _ := splitPath(name); dir != "" && !seen[dir] {
				t.Fatalf("%q comes before its folder", name)
			}
			switch hdr.Typeflag {
			case tar.TypeReg, tar.TypeDir, tar.TypeSymlink, tar.TypeFifo:
			case tar.TypeLink:
				if !seen[hdr.Linkname] {
					t.Fatalf("the hard link %q points to %q, not an earlier entry", name, hdr.Linkname)
				}
			default:
				t.Fatalf("%q has the type %q", name, hdr.Typeflag)
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(data, []byte("secret")) {
				t.Fatalf("%q has data from outside the upper layer", name)
			}
		}
		if n != st.Entries {
			t.Fatalf("Entries = %d, the stream has %d", st.Entries, n)
		}

		// The layer unpacks.
		dst := filepath.Join(base, "dst")
		if err := os.Mkdir(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := unpack.Tar(context.Background(), bytes.NewReader(buf.Bytes()), dst, unpack.Options{SkipDevices: true}); err != nil {
			t.Fatalf("unpack the layer: %v", err)
		}
	})
}
