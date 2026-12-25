package vmm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/templates/unpack"
	"github.com/itbm-labs/sandpit/internal/templates/unpack/unpacktest"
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

	got := readTree(t, mountParts(t, plan, base, spec.Folders...))
	want := readTree(t, mountParts(t, plan, base, unpack.Folder{Dir: one}))
	for _, d := range got.Diff(want) {
		t.Errorf("groups %v: %s", groups, d)
	}
	return !t.Failed()
}

func readTree(t *testing.T, dir string) *unpacktest.Tree {
	t.Helper()
	tree, err := unpacktest.Read(dir)
	must(t, err)
	return tree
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

// TestUnpackStack checks each kind of change between the layers of an
// image: several folders give the guest the same files as one folder.
func TestUnpackStack(t *testing.T) {
	inStackChild(t, func(t *testing.T, plan userns.Plan) {
		for _, c := range unpacktest.Images() {
			t.Run(c.Name, func(t *testing.T) {
				layers := c.Tars(t)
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
			layers := unpacktest.Random(r).Tars(t)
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

// TestUnpackStackReuse checks that a second image uses the folders of the
// first one and does not change them, and the errors.
func TestUnpackStackReuse(t *testing.T) {
	inStackChild(t, func(t *testing.T, plan userns.Plan) {
		base := t.TempDir()
		blob := func(name string, ents ...unpacktest.Entry) string {
			p := filepath.Join(base, name)
			must(t, os.WriteFile(p, unpacktest.Tar(t, ents), 0o600))
			return p
		}
		dir := func(name string) string {
			p := filepath.Join(base, name)
			must(t, os.Mkdir(p, 0o755))
			return p
		}
		low, mid := dir("low"), dir("mid")
		first := &vmmconf.UnpackStack{Plan: plan, Work: dir("work1"), Folders: []unpack.Folder{
			{Dir: low, Layers: []string{blob("1.tar", unpacktest.Dir("d"), unpacktest.File("d/a", "a"), unpacktest.File("d/b", "b"))}},
			{Dir: mid, Layers: []string{blob("2.tar", unpacktest.File("d/c", "c"), unpacktest.Gone("d/a"))}},
		}}
		must(t, unpackStack(context.Background(), first))
		before := readTree(t, low)
		beforeMid := readTree(t, mid)

		second := &vmmconf.UnpackStack{Plan: plan, Work: dir("work2"), Folders: []unpack.Folder{
			{Dir: low}, {Dir: mid},
			{Dir: dir("top"), Layers: []string{blob("3.tar", unpacktest.File("d/a", "new"), unpacktest.File("d/b", "changed"), unpacktest.Link("d/c2", "d/c"), unpacktest.Opaque("d"), unpacktest.File("e", "e"))}},
		}}
		must(t, unpackStack(context.Background(), second))
		got := readTree(t, mountParts(t, plan, base, second.Folders...)).Files
		if got["d/a"].Data != "new" || got["d/b"].Data != "changed" || got["d/c2"].Data != "c" || got["e"].Data != "e" {
			t.Errorf("the second image = %+v", got)
		}
		if _, ok := got["d/c"]; ok {
			t.Error("the opaque folder shows a lower file")
		}
		after := readTree(t, low)
		afterMid := readTree(t, mid)
		if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(beforeMid, afterMid) {
			t.Error("the unpack of the second image changed the folders of the first one")
		}

		// A bad layer is not a problem of the host.
		bad := &vmmconf.UnpackStack{Plan: plan, Work: dir("work3"), Folders: []unpack.Folder{
			{Dir: low}, {Dir: dir("bad"), Layers: []string{blob("4.tar", unpacktest.File("../x", "x"))}},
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
