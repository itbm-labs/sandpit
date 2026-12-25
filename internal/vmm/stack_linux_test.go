package vmm

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/templates/unpack"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

const (
	stackChildEnv = "SANDPIT_STACK_CHILD"
	// The modes of the stack tests: the plan of a root daemon, and the
	// plan of a daemon with no root in a user namespace.
	stackRoot     = "root"
	stackRootless = "rootless"
)

// inStackChild runs the calling test again in a child process with its own
// mount namespace, and a user namespace in the rootless mode, and calls run
// there.
func inStackChild(t *testing.T, run func(t *testing.T, plan userns.Plan)) {
	t.Helper()
	switch mode := os.Getenv(stackChildEnv); mode {
	case "":
	case stackRoot, stackRootless:
		must(t, makeMountsPrivate())
		plan := userns.Plan{}
		if mode == stackRootless {
			plan = userns.Plan{Rootless: true, HostUID: 0, HostGID: 0,
				SubUID: userns.Range{Start: 200000, Count: 65536}, SubGID: userns.Range{Start: 300000, Count: 65536}}
		}
		unix.Umask(0o022)
		run(t, plan)
		return
	default:
		t.Fatalf("mode %q", mode)
	}
	if os.Geteuid() != 0 {
		t.Skip("this test needs root: it mounts overlayfs")
	}
	name, _, _ := strings.Cut(t.Name(), "/")
	for _, mode := range []string{stackRoot, stackRootless} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command("/proc/self/exe", "-test.run", "^"+name+"$", "-test.v")
			cmd.Env = append(os.Environ(), stackChildEnv+"="+mode)
			cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: unix.CLONE_NEWNS}
			if mode == stackRootless {
				cmd.SysProcAttr.Cloneflags |= unix.CLONE_NEWUSER
				cmd.SysProcAttr.UidMappings = []syscall.SysProcIDMap{{HostID: 0, Size: 1}, {ContainerID: 1, HostID: 200000, Size: 65536}}
				cmd.SysProcAttr.GidMappings = []syscall.SysProcIDMap{{HostID: 0, Size: 1}, {ContainerID: 1, HostID: 300000, Size: 65536}}
				cmd.SysProcAttr.GidMappingsEnableSetgroups = true
			}
			out, err := cmd.CombinedOutput()
			switch {
			case bytes.Contains(out, []byte("--- SKIP")):
				t.Skipf("the child skipped:\n%s", out)
			case err != nil:
				t.Fatalf("the child failed: %v\n%s", err, out)
			case !bytes.Contains(out, []byte("--- PASS: "+name)):
				t.Fatalf("the child ran no test:\n%s", out)
			}
		})
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// tarEnt is one entry of a made-up layer.
type tarEnt struct {
	name     string
	typ      byte
	body     string
	link     string
	mode     int64
	uid, gid int
	xattrs   map[string]string
}

var layerTime = time.Unix(1_700_000_000, 0)

func tarOf(t testing.TB, ents []tarEnt) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for i, e := range ents {
		h := &tar.Header{
			Name: e.name, Typeflag: e.typ, Linkname: e.link, Size: int64(len(e.body)), Mode: e.mode,
			Uid: e.uid, Gid: e.gid, ModTime: layerTime.Add(time.Duration(i) * time.Second), Format: tar.FormatPAX,
		}
		if e.typ == tar.TypeDir {
			h.Name += "/"
		}
		if h.Mode == 0 {
			h.Mode = 0o644
			if e.typ == tar.TypeDir {
				h.Mode = 0o755
			}
		}
		for k, v := range e.xattrs {
			if h.PAXRecords == nil {
				h.PAXRecords = map[string]string{}
			}
			h.PAXRecords["SCHILY.xattr."+k] = v
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// viewEnt is what a guest sees of one file.
type viewEnt struct {
	Mode     uint32
	UID, GID uint32
	Rdev     uint64
	Data     string
	MTime    int64
	Xattrs   map[string]string
}

// treeOf reads a folder tree, and the paths of each file with more than one
// name.
func treeOf(t *testing.T, root string) (map[string]viewEnt, map[string]string) {
	t.Helper()
	out := map[string]viewEnt{}
	first := map[[2]uint64]string{}
	links := map[string]string{}
	must(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); errors.Is(err, unix.ENOENT) {
			// A device 0/0 of the image is a whiteout for overlayfs. A
			// folder of only one layer can still list its name.
			return nil
		} else if err != nil {
			return err
		}
		e := viewEnt{Mode: st.Mode, UID: st.Uid, GID: st.Gid, Xattrs: map[string]string{}}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFREG:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			e.Data = string(b)
		case unix.S_IFLNK:
			if e.Data, err = os.Readlink(p); err != nil {
				return err
			}
		case unix.S_IFCHR, unix.S_IFBLK:
			e.Rdev = uint64(st.Rdev)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			// The time of a folder changes when a later layer adds a file.
			e.MTime = st.Mtim.Sec
			key := [2]uint64{uint64(st.Dev), st.Ino}
			if first[key] == "" {
				first[key] = rel
			}
			links[rel] = first[key]
		}
		buf := make([]byte, 4096)
		if n, err := unix.Llistxattr(p, buf); err == nil {
			for _, name := range strings.Split(strings.Trim(string(buf[:n]), "\x00"), "\x00") {
				if !strings.HasPrefix(name, "user.") {
					continue
				}
				v := make([]byte, 4096)
				m, err := unix.Lgetxattr(p, name, v)
				if err != nil {
					return err
				}
				e.Xattrs[name] = string(v[:m])
			}
		}
		out[rel] = e
		return nil
	}))
	return out, links
}

// stackCase unpacks layers in one pass, and into the folders that groups
// gives (the number of the layers of each folder). It checks that a guest
// sees the same files.
func stackCase(t *testing.T, plan userns.Plan, layers [][]byte, groups []int) (ok bool) {
	t.Helper()
	base := t.TempDir()
	var blobs []string
	for i, l := range layers {
		p := filepath.Join(base, fmt.Sprintf("layer%d.tar", i))
		must(t, os.WriteFile(p, l, 0o600))
		blobs = append(blobs, p)
	}
	one := filepath.Join(base, "one")
	must(t, os.Mkdir(one, 0o755))
	oneErr := UnpackLayers(context.Background(), plan, blobs, one)

	spec := &vmmconf.UnpackStack{Plan: plan, Work: filepath.Join(base, "work")}
	must(t, os.Mkdir(spec.Work, 0o700))
	rest := blobs
	for i, n := range groups {
		dir := filepath.Join(base, fmt.Sprintf("part%d", i))
		must(t, os.Mkdir(dir, 0o755))
		spec.Folders = append(spec.Folders, unpack.Folder{Dir: dir, Layers: rest[:n]})
		rest = rest[n:]
	}
	must(t, spec.Validate())
	err := unpackStack(context.Background(), spec)
	if (err == nil) != (oneErr == nil) {
		t.Errorf("groups %v: one pass gives %v, several folders give %v", groups, oneErr, err)
		return false
	}
	if err != nil {
		return false
	}

	got, gotLinks := treeOf(t, mountParts(t, plan, base, spec.Folders...))
	want, wantLinks := treeOf(t, mountParts(t, plan, base, unpack.Folder{Dir: one}))
	for _, p := range slices.Sorted(maps.Keys(want)) {
		if g, ok := got[p]; !ok {
			t.Errorf("groups %v: %s is missing", groups, p)
		} else if !reflect.DeepEqual(g, want[p]) {
			t.Errorf("groups %v: %s = %+v, want %+v", groups, p, g, want[p])
		}
		// A link to a file of a lower layer copies the file, as a write
		// does. Then the other names of the file in the lower layer keep
		// the old copy. But two files never become one.
		if l, ok := gotLinks[p]; ok && l != p && wantLinks[p] != wantLinks[l] {
			t.Errorf("groups %v: %s and %s are one file", groups, p, l)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[p]; !ok {
			t.Errorf("groups %v: %s must not exist", groups, p)
		}
	}
	return !t.Failed()
}

// mountParts mounts folders as the helper of a sandbox does.
func mountParts(t *testing.T, plan userns.Plan, base string, folders ...unpack.Folder) string {
	t.Helper()
	var lowers []string
	for _, f := range folders {
		lowers = append(lowers, f.Dir)
	}
	dir, err := os.MkdirTemp(base, "mount-")
	must(t, err)
	var st unix.Stat_t
	must(t, unix.Stat(lowers[len(lowers)-1], &st))
	upper, work, merged := filepath.Join(dir, "upper"), filepath.Join(dir, "work"), filepath.Join(dir, "merged")
	must(t, ensureOwnedDir(upper, int(st.Uid), int(st.Gid), os.FileMode(st.Mode&0o7777)))
	must(t, os.Mkdir(work, 0o700))
	must(t, os.Mkdir(merged, 0o700))
	must(t, mountOverlay(lowers, upper, work, merged, plan.Rootless, 0, ""))
	t.Cleanup(func() {
		if err := unix.Unmount(merged, 0); err != nil {
			t.Errorf("unmount: %v", err)
		}
	})
	return merged
}

func layerDir(name string) tarEnt        { return tarEnt{name: name, typ: tar.TypeDir} }
func layerFile(name, body string) tarEnt { return tarEnt{name: name, typ: tar.TypeReg, body: body} }
func layerLink(name, target string) tarEnt {
	return tarEnt{name: name, typ: tar.TypeLink, link: target}
}
func layerGone(name string) tarEnt {
	return tarEnt{name: path.Join(path.Dir(name), ".wh."+path.Base(name)), typ: tar.TypeReg}
}
func layerOpaque(dir string) tarEnt { return tarEnt{name: dir + "/.wh..wh..opq", typ: tar.TypeReg} }

// TestUnpackStack checks each kind of change between the layers of an
// image: several folders give the guest the same files as one folder.
func TestUnpackStack(t *testing.T) {
	inStackChild(t, func(t *testing.T, plan userns.Plan) {
		base := []tarEnt{
			layerDir("etc"), layerFile("etc/passwd", "root"), layerFile("etc/gone", "x"),
			{name: "etc/shadow", typ: tar.TypeReg, body: "secret", mode: 0o640, gid: 42},
			layerDir("usr"), layerDir("usr/lib"), layerFile("usr/lib/a", "a"), layerFile("usr/lib/b", "b"),
			{name: "usr/bin", typ: tar.TypeDir, mode: 0o755},
			{name: "usr/bin/sudo", typ: tar.TypeReg, body: "sudo", mode: 0o4755},
			layerLink("usr/bin/sudoedit", "usr/bin/sudo"),
			{name: "bin", typ: tar.TypeSymlink, link: "usr/bin"},
			{name: "tmp", typ: tar.TypeDir, mode: 0o1777},
			{name: "home/agent", typ: tar.TypeDir, mode: 0o750, uid: 1000, gid: 1000},
			{name: "home/agent/.profile", typ: tar.TypeReg, body: "p", mode: 0o600, uid: 1000, gid: 1000, xattrs: map[string]string{"user.note": "one"}},
			{name: "var/spool", typ: tar.TypeDir, mode: 0o2775, gid: 8},
			layerDir("var/cache"), layerDir("var/cache/deep"), layerFile("var/cache/deep/f", "f"), layerFile("var/cache/g", "g"),
		}
		cases := []struct {
			name   string
			layers [][]tarEnt
		}{
			{"add and replace", [][]tarEnt{base,
				{layerFile("etc/passwd", "root and agent"), layerFile("etc/new", "n"), layerFile("opt/tool/bin/run", "run")},
				{layerFile("etc/passwd", "third"), {name: "opt/tool", typ: tar.TypeDir, mode: 0o700, uid: 1000, gid: 1000}}}},
			{"whiteouts", [][]tarEnt{base,
				{layerGone("etc/gone"), layerGone("usr/lib"), layerGone("not/there"), layerGone("etc/never")},
				{layerDir("usr/lib"), layerFile("usr/lib/c", "c")},
				{layerGone("usr/lib/c"), layerFile("etc/gone", "back")}}},
			{"whiteout and new entry in one layer", [][]tarEnt{base,
				{layerFile("etc/gone", "new"), layerGone("etc/gone"), layerGone("usr/lib"), layerFile("usr/lib/z", "z")}}},
			{"opaque folders", [][]tarEnt{base,
				{layerDir("var/cache"), layerOpaque("var/cache"), layerFile("var/cache/new", "new")},
				{layerFile("usr/lib/late", "late"), layerOpaque("usr/lib")},
				{layerOpaque("not/there"), layerOpaque("etc"), layerFile("var/cache/deep/again", "again")}}},
			{"types", [][]tarEnt{base,
				{layerFile("usr/lib", "a file now"), layerDir("bin"), layerFile("bin/sh", "sh"), layerDir("etc/passwd"), layerFile("etc/passwd/x", "x")},
				{layerDir("usr/lib"), layerFile("usr/lib/q", "q"), {name: "bin", typ: tar.TypeSymlink, link: "usr/bin"}}}},
			{"hard links across the layers", [][]tarEnt{base,
				{layerLink("etc/passwd-", "etc/passwd"), layerLink("usr/bin/visudo", "usr/bin/sudo"), layerLink("lnk", "bin")},
				{layerLink("etc/again", "etc/passwd-"), layerFile("etc/passwd", "new"), layerLink("home/agent/p", "home/agent/.profile")},
				{layerGone("etc/passwd"), layerGone("usr/bin/sudo")}}},
			{"modes and owners and attributes", [][]tarEnt{base,
				{{name: "home/agent", typ: tar.TypeDir, mode: 0o700, uid: 1000, gid: 100, xattrs: map[string]string{"user.dir": "d"}},
					{name: "tmp", typ: tar.TypeDir, mode: 0o755}, layerFile("var/spool/job", "job"), layerDir("var/spool/sub")},
				{layerFile("home/agent/x", "x"), {name: "usr/bin/sudo", typ: tar.TypeReg, body: "sudo2", mode: 0o755, xattrs: map[string]string{"user.overlay.opaque": "y", "user.v": "2"}}},
				{{name: "etc", typ: tar.TypeDir, mode: 0o555}, layerFile("etc/late", "late")}}},
			{"special files", [][]tarEnt{base,
				{{name: "dev/pipe", typ: tar.TypeFifo, mode: 0o600}, {name: "etc/gone", typ: tar.TypeChar, mode: 0o600}},
				{{name: "dev/pipe", typ: tar.TypeFifo, mode: 0o666}, layerFile("etc/gone2", "x")}}},
			{"empty layer", [][]tarEnt{base, nil, {layerFile("a", "a")}}},
			{"root entry", [][]tarEnt{base, {{name: ".", typ: tar.TypeDir, mode: 0o700, uid: 7}, layerFile("a", "a")}}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				var layers [][]byte
				for _, l := range c.layers {
					layers = append(layers, tarOf(t, l))
				}
				ones := slices.Repeat([]int{1}, len(layers))
				if !stackCase(t, plan, layers, ones) {
					t.Fatal("one folder for each layer")
				}
				if len(layers) > 2 {
					stackCase(t, plan, layers, []int{len(layers) - 1, 1})
					stackCase(t, plan, layers, []int{1, len(layers) - 1})
				}
			})
		}
	})
}

// TestUnpackStackRandom compares both ways on random images.
func TestUnpackStackRandom(t *testing.T) {
	inStackChild(t, func(t *testing.T, plan userns.Plan) {
		good := 0
		const images = 60
		for seed := range uint64(images) {
			r := rand.New(rand.NewPCG(seed, 1))
			layers := randomImage(t, r)
			groups := []int{}
			for left := len(layers); left > 0; {
				n := 1 + r.IntN(min(left, 2))
				groups = append(groups, n)
				left -= n
			}
			if stackCase(t, plan, layers, groups) {
				good++
			}
			if t.Failed() {
				t.Fatalf("the image of seed %d", seed)
			}
		}
		if good < images/2 {
			t.Errorf("only %d of %d random images unpack; the test checks too little", good, images)
		}
	})
}

// randomImage makes the layers of an image from a small set of names, so
// that the layers often change the same files.
func randomImage(t testing.TB, r *rand.Rand) [][]byte {
	files := map[string]bool{} // the files that a hard link can name
	drop := func(p string) {
		for f := range files {
			if f == p || strings.HasPrefix(f, p+"/") {
				delete(files, f)
			}
		}
	}
	dir := func() string {
		p := fmt.Sprintf("d%d", r.IntN(3))
		for range r.IntN(3) {
			p += fmt.Sprintf("/d%d", r.IntN(3))
		}
		return p
	}
	var out [][]byte
	for range 2 + r.IntN(4) {
		var ents []tarEnt
		for range 1 + r.IntN(14) {
			d := dir()
			f := path.Join(d, fmt.Sprintf("f%d", r.IntN(4)))
			own := []int{0, 0, 1000, 33}[r.IntN(4)]
			switch n := r.IntN(100); {
			case n < 45:
				drop(f)
				files[f] = true
				ents = append(ents, tarEnt{name: f, typ: tar.TypeReg, body: fmt.Sprint(r.IntN(1000)), uid: own, gid: own,
					mode: []int64{0o644, 0o755, 0o4755, 0o600, 0o400}[r.IntN(5)], xattrs: map[string]string{"user.n": fmt.Sprint(r.IntN(9))}})
			case n < 60:
				ents = append(ents, tarEnt{name: d, typ: tar.TypeDir, uid: own, gid: own, mode: []int64{0o755, 0o700, 0o1777, 0o2755}[r.IntN(4)]})
			case n < 70:
				if names := slices.Sorted(maps.Keys(files)); len(names) > 0 {
					target := names[r.IntN(len(names))]
					if target != f {
						drop(f)
						files[f] = true
						ents = append(ents, layerLink(f, target))
					}
				}
			case n < 80:
				drop(f)
				ents = append(ents, layerGone(f))
			case n < 87:
				drop(d)
				ents = append(ents, layerGone(d))
			case n < 93:
				// A whiteout keeps the files of its own layer. The model
				// does not know them, so it forgets them.
				drop(d)
				ents = append(ents, layerOpaque(d))
			case n < 98:
				drop(f)
				ents = append(ents, tarEnt{name: f, typ: tar.TypeSymlink, link: "../f0", uid: own, gid: own})
			default:
				drop(d)
				ents = append(ents, layerFile(d, "a file in the place of a folder"))
			}
		}
		out = append(out, tarOf(t, ents))
	}
	return out
}

// TestUnpackStackReuse checks that a second image uses the folders of the
// first one and does not change them, and the errors.
func TestUnpackStackReuse(t *testing.T) {
	inStackChild(t, func(t *testing.T, plan userns.Plan) {
		base := t.TempDir()
		blob := func(name string, ents ...tarEnt) string {
			p := filepath.Join(base, name)
			must(t, os.WriteFile(p, tarOf(t, ents), 0o600))
			return p
		}
		dir := func(name string) string {
			p := filepath.Join(base, name)
			must(t, os.Mkdir(p, 0o755))
			return p
		}
		low, mid := dir("low"), dir("mid")
		first := &vmmconf.UnpackStack{Plan: plan, Work: dir("work1"), Folders: []unpack.Folder{
			{Dir: low, Layers: []string{blob("1.tar", layerDir("d"), layerFile("d/a", "a"), layerFile("d/b", "b"))}},
			{Dir: mid, Layers: []string{blob("2.tar", layerFile("d/c", "c"), layerGone("d/a"))}},
		}}
		must(t, unpackStack(context.Background(), first))
		before, _ := treeOf(t, low)
		beforeMid, _ := treeOf(t, mid)

		second := &vmmconf.UnpackStack{Plan: plan, Work: dir("work2"), Folders: []unpack.Folder{
			{Dir: low}, {Dir: mid},
			{Dir: dir("top"), Layers: []string{blob("3.tar", layerFile("d/a", "new"), layerFile("d/b", "changed"), layerLink("d/c2", "d/c"), layerOpaque("d"), layerFile("e", "e"))}},
		}}
		must(t, unpackStack(context.Background(), second))
		got, _ := treeOf(t, mountParts(t, plan, base, second.Folders...))
		if got["d/a"].Data != "new" || got["d/b"].Data != "changed" || got["d/c2"].Data != "c" || got["e"].Data != "e" {
			t.Errorf("the second image = %+v", got)
		}
		if _, ok := got["d/c"]; ok {
			t.Error("the opaque folder shows a lower file")
		}
		after, _ := treeOf(t, low)
		afterMid, _ := treeOf(t, mid)
		if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(beforeMid, afterMid) {
			t.Error("the unpack of the second image changed the folders of the first one")
		}

		// A bad layer is not a problem of the host.
		bad := &vmmconf.UnpackStack{Plan: plan, Work: dir("work3"), Folders: []unpack.Folder{
			{Dir: low}, {Dir: dir("bad"), Layers: []string{blob("4.tar", layerFile("../x", "x"))}},
		}}
		if err := unpackStack(context.Background(), bad); err == nil || errors.Is(err, unpack.ErrNoStack) || !strings.Contains(err.Error(), "layer 1 of 1") {
			t.Errorf("a bad layer gives %v", err)
		}
		// The target must be free again.
		must(t, unix.Rmdir(filepath.Join(bad.Work, "merged")))

		// A work folder that is not empty: overlayfs cannot be tried.
		again := *second
		if err := unpackStack(context.Background(), &again); !errors.Is(err, unpack.ErrNoStack) {
			t.Errorf("an unpack that cannot mount gives %v", err)
		}
	})
}

// TestReadUnpackStack checks the input of the command.
func TestReadUnpackStack(t *testing.T) {
	ok := vmmconf.UnpackStack{Work: "/s/work", Folders: []unpack.Folder{{Dir: "/s/a"}, {Dir: "/s/b", Layers: []string{"/s/blob"}}}}
	for _, c := range []struct {
		name   string
		change func(s *vmmconf.UnpackStack)
		want   string
	}{
		{"good", func(*vmmconf.UnpackStack) {}, ""},
		{"no folder", func(s *vmmconf.UnpackStack) { s.Folders = nil }, "0 folders"},
		{"many folders", func(s *vmmconf.UnpackStack) { s.Folders = make([]unpack.Folder, vmmconf.MaxLowerDirs+1) }, "limit"},
		{"no layers", func(s *vmmconf.UnpackStack) { s.Folders[1].Layers = nil }, "no layers"},
		{"many layers", func(s *vmmconf.UnpackStack) { s.Folders[1].Layers = slices.Repeat([]string{"/b"}, 1001) }, "1001 layers"},
		{"relative folder", func(s *vmmconf.UnpackStack) { s.Folders[0].Dir = "a" }, "absolute"},
		{"unclean blob", func(s *vmmconf.UnpackStack) { s.Folders[1].Layers[0] = "/a/../b" }, "absolute"},
		{"option character", func(s *vmmconf.UnpackStack) { s.Folders[0].Dir = "/a,b" }, "comma"},
		{"work", func(s *vmmconf.UnpackStack) { s.Work = "/a:b" }, "comma"},
		{"same folder", func(s *vmmconf.UnpackStack) { s.Folders[0].Dir = "/s/b" }, "two times"},
	} {
		s := ok
		s.Folders = slices.Clone(ok.Folders)
		s.Folders[1].Layers = slices.Clone(ok.Folders[1].Layers)
		c.change(&s)
		b, err := json.Marshal(s)
		must(t, err)
		got, err := vmmconf.ReadUnpackStack(bytes.NewReader(b))
		if c.want == "" {
			if err != nil || !reflect.DeepEqual(*got, s) {
				t.Errorf("%s: %+v, %v", c.name, got, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := vmmconf.ReadUnpackStack(bytes.NewReader(make([]byte, 5<<20))); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("a large input: %v", err)
	}
}
