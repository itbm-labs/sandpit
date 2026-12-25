package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/templates/unpack"
	"github.com/itbm-labs/sandpit/internal/templates/unpack/unpacktest"
)

// stage0TreeLine starts the line with the files of the root file system in
// the output of a "tree" child.
const stage0TreeLine = "STAGE0-TREE:"

// TestStage0Layers builds the base disk and the layers disk of made-up
// images as two builder VMs do, and one disk with all the layers. Then it
// boots a sandbox from each of them. The sandboxes must see the same files.
// Like TestStage0Loop, it uses loop devices and child processes.
func TestStage0Layers(t *testing.T) {
	lab := newStage0Lab(t)
	images := unpacktest.Images()
	r := rand.New(rand.NewPCG(7, 7))
	for len(images) < 60 {
		if img := unpacktest.Random(r); unpacks(t, img) {
			images = append(images, img)
		}
	}
	// One image with the files of all of them, so that the test needs only
	// a few disks.
	img := unpacktest.Merge(images)
	var blobs []string
	for i, l := range img.Tars(t) {
		p := filepath.Join(lab.dir, fmt.Sprintf("layer%d.tar.gz", i))
		if err := os.WriteFile(p, gzipBytes(t, l), 0o644); err != nil {
			t.Fatal(err)
		}
		blobs = append(blobs, p)
	}
	n := 0
	name := func(what string) string { n++; return fmt.Sprintf("%s%d", what, n) }
	// build makes a disk image with layers, above the disk image base when
	// it is not empty.
	build := func(base string, layers []string) string {
		disk := lab.image(name("disk"))
		dev := lab.attach(disk, false)
		defer lab.detach(dev)
		bc := guestproto.BootConfig{Mode: guestproto.BootModeBuild, RWSerial: guestproto.DiskSerialRW}
		serials := map[string]string{dev: guestproto.DiskSerialRW}
		if base != "" {
			baseDev := lab.attach(base, true)
			defer lab.detach(baseDev)
			bc.BaseSerial, serials[baseDev] = guestproto.DiskSerialBase, guestproto.DiskSerialBase
		}
		lab.runChild(stage0Child{Mode: "build", Boot: lab.makeBoot(name("boot"), bc), SysBlock: lab.sysBlock(name("sys"), serials), Layers: layers})
		return disk
	}
	// boot starts a sandbox from the disks, and returns its files.
	boot := func(base, layers string) *unpacktest.Tree {
		bc := guestproto.BootConfig{Mode: guestproto.BootModeSandbox, BaseSerial: guestproto.DiskSerialBase, RWSerial: guestproto.DiskSerialRW}
		baseDev, rwDev := lab.attach(base, true), lab.attach(lab.image(name("rw")), false)
		defer lab.detach(baseDev)
		defer lab.detach(rwDev)
		serials := map[string]string{baseDev: guestproto.DiskSerialBase, rwDev: guestproto.DiskSerialRW}
		if layers != "" {
			dev := lab.attach(layers, true)
			defer lab.detach(dev)
			bc.LayersSerial, serials[dev] = guestproto.DiskSerialLayers, guestproto.DiskSerialLayers
		}
		dir := lab.makeBoot(name("boot"), bc)
		writeTestFile(t, filepath.Join(dir, bootConfigFile), "{}", 0o644)
		out := lab.runChild(stage0Child{Mode: "tree", Boot: dir, SysBlock: lab.sysBlock(name("sys"), serials)})
		_, line, _ := strings.Cut(out, stage0TreeLine)
		line, _, _ = strings.Cut(line, "\n")
		tree := &unpacktest.Tree{}
		if err := json.Unmarshal([]byte(line), tree); err != nil {
			t.Fatalf("the files of the sandbox: %v\n%s", err, out)
		}
		return tree
	}

	want := boot(build("", blobs), "")
	if len(want.Files) < 500 {
		t.Fatalf("the image has only %d files", len(want.Files))
	}
	for _, split := range []int{1, 2} {
		base := build("", blobs[:split])
		before, err := os.ReadFile(base)
		if err != nil {
			t.Fatal(err)
		}
		layers := build(base, blobs[split:])
		got := boot(base, layers)
		for _, d := range got.Diff(want) {
			t.Errorf("%d layers on the base disk: %s", split, d)
		}
		if after, err := os.ReadFile(base); err != nil || !bytes.Equal(before, after) {
			t.Errorf("%d layers on the base disk: the base disk changed (%v)", split, err)
		}
	}
}

// unpacks tells if the layers of img go into one folder with no error.
func unpacks(t *testing.T, img unpacktest.Image) bool {
	t.Helper()
	dir := t.TempDir()
	for _, l := range img.Tars(t) {
		if unpack.Tar(t.Context(), bytes.NewReader(l), dir, unpack.Options{}) != nil {
			return false
		}
	}
	return true
}

// printStage0Tree writes the files of the root file system to the output of
// a child process, but not the files that stage 0 makes.
func printStage0Tree(fail func(string, ...any)) {
	tree, err := unpacktest.Read("/", "dev", "proc", "sys", "run", ".sandpit", "etc")
	if err != nil {
		fail("read the root file system: %v", err)
	}
	data, err := json.Marshal(tree)
	if err != nil {
		fail("%v", err)
	}
	fmt.Println("\n" + stage0TreeLine + string(data))
}
