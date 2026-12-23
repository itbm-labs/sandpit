package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// volumeCap returns a volume@1 request with the config v.
func volumeCap(t *testing.T, v spec.Volume) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(kitCap(t, "volume@1", false), v)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// hostMountCap returns a host-mount@1 request with the config h.
func hostMountCap(t *testing.T, h spec.HostMount) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(kitCap(t, "host-mount@1", false), h)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// volumeKit writes a kit with the requests caps, grants it, and returns
// its reference.
func volumeKit(te *testEnv, caps ...spec.Capability) string {
	te.t.Helper()
	ref := writeRuntimeKitLayout(te.t, nil, caps...)
	if _, err := te.m.PutKitGrant(bg, KitGrantRequest{Kits: []kits.RefArgs{{Ref: ref}}}); err != nil {
		te.t.Fatal(err)
	}
	return ref
}

// startVolumeBox makes and starts a sandbox with the kit ref and a fake
// guest that serves the kit operations.
func startVolumeBox(te *testEnv, name, ref string) *Sandbox {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}})
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, name))
	return te.get(name)
}

// kitMounts returns the source of each kit mount in the start spec of the
// sandbox id, by guest path, and checks that each parent comes before its
// children.
func kitMounts(te *testEnv, id string, dests ...string) map[string]string {
	te.t.Helper()
	mounts := te.drv.spec(id).Mounts
	out := map[string]string{}
	at := map[string]int{}
	for i, mt := range mounts {
		if slices.Contains(dests, mt.Destination) {
			out[mt.Destination] = mt.Source
			at[mt.Destination] = i
		}
	}
	for _, d := range dests {
		if _, ok := out[d]; !ok {
			te.t.Fatalf("the start spec has no mount at %s: %+v", d, mounts)
		}
		for _, p := range dests {
			if p != d && guestWithin(d, p) && at[p] > at[d] {
				te.t.Errorf("the mount at %s comes before its parent %s", d, p)
			}
		}
	}
	return out
}

// wantPerm checks the permissions of the folder dir.
func wantPerm(t *testing.T, dir string, want fs.FileMode) {
	t.Helper()
	fi, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode() & (fs.ModePerm | fs.ModeSticky | fs.ModeSetgid | fs.ModeSetuid); !fi.IsDir() || got != want {
		t.Errorf("mode of %s = %v, want a folder with %v", dir, fi.Mode(), want)
	}
}

func writeFile(t *testing.T, p, data string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantFile(t *testing.T, p, want string) {
	t.Helper()
	got, err := os.ReadFile(p)
	if err != nil || string(got) != want {
		t.Errorf("%s = %q, %v; want %q", p, got, err, want)
	}
}

func wantGone(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s is still there (%v)", p, err)
	}
}

// volumeByPath returns the volume at the guest path p of list.
func volumeByPath(t *testing.T, list []Volume, p string) Volume {
	t.Helper()
	for _, v := range list {
		if v.Path == p {
			return v
		}
	}
	t.Fatalf("no volume at %s in %+v", p, list)
	return Volume{}
}

func TestVolumeNaming(t *testing.T) {
	sum := sha256.Sum256([]byte("/data"))
	if got := volumeName("/data"); got != hex.EncodeToString(sum[:])[:16] || !validVolumeName(got) {
		t.Errorf("volumeName(/data) = %q", got)
	}
	if volumeName("/data") == volumeName("/data/x") {
		t.Error("two paths have the same volume name")
	}
	for _, s := range []string{"", "0123456789abcde", "0123456789abcdef0", "0123456789ABCDEF", "0123456789abcdeg", "../../../../etc", "0123456789abcde/"} {
		if validVolumeName(s) {
			t.Errorf("validVolumeName(%q) = true", s)
		}
	}
	if !validVolumeName("0123456789abcdef") {
		t.Error("validVolumeName refuses a valid name")
	}

	for name, want := range map[string]string{
		"box": "box", "Box": "_box", "my.Box-2": "my._box-2", "nul": "-nul", "NUL": "-_n_u_l",
		"com1.x": "-com1.x", "Lpt9": "-_lpt9", "con1": "con1", "console": "console", "aux-1": "aux-1",
	} {
		if got := volumeSandboxDir(name); got != want {
			t.Errorf("volumeSandboxDir(%q) = %q, want %q", name, got, want)
		}
	}
	// Names that differ only in case get two folders, also on a file system
	// that ignores case.
	seen := map[string]string{}
	for _, n := range []string{"ab", "Ab", "aB", "AB", "nul", "Nul", "nul.x", "a.b", "A.b"} {
		if err := validateName(n); err != nil {
			t.Fatalf("test name %q: %v", n, err)
		}
		d := strings.ToLower(volumeSandboxDir(n))
		if o, ok := seen[d]; ok {
			t.Errorf("%q and %q get the same folder %q", o, n, d)
		}
		seen[d] = n
	}

	id := hostMountID("docker.io/acme/kit", "/cache")
	kitDir, name, ok := parseHostMountID(id)
	if !ok || kitDir != shortHash("docker.io/acme/kit") || name != volumeName("/cache") || len(id) != hostMountIDLen {
		t.Errorf("parseHostMountID(%q) = %q, %q, %v", id, kitDir, name, ok)
	}
	for _, bad := range []string{"", id[:32], strings.ToUpper(id), id[:16] + "_" + id[17:], "../" + id[3:], id + "0"} {
		if _, _, ok := parseHostMountID(bad); ok {
			t.Errorf("parseHostMountID(%q) is ok", bad)
		}
	}
}

func TestStorageDirAccess(t *testing.T) {
	for _, c := range []struct {
		goos  string
		uid   int
		chown bool
		perm  fs.FileMode
	}{
		{"linux", 0, true, 0o755},
		{"linux", 1000, false, 0o777},
		{"darwin", 0, false, 0o777},
		{"darwin", 501, false, 0o777},
		{"windows", 1000, false, 0o777},
	} {
		chown, perm := storageDirAccess(c.goos, c.uid)
		if chown != c.chown || perm != c.perm {
			t.Errorf("storageDirAccess(%s, %d) = %v, %v; want %v, %v", c.goos, c.uid, chown, perm, c.chown, c.perm)
		}
	}
	for mode, want := range map[uint32]fs.FileMode{
		0o750: 0o750, 0o1777: 0o777 | fs.ModeSticky, 0o2770: 0o770 | fs.ModeSetgid, 0o4700: 0o700 | fs.ModeSetuid,
	} {
		if got := fileModeOf(mode); got != want {
			t.Errorf("fileModeOf(%o) = %v, want %v", mode, got, want)
		}
	}
}

// TestKitVolumeLifecycle checks a block volume and a tmpfs volume through
// starts, stops and the removal of the sandbox: the block volume keeps its
// data and its permissions and outlives the sandbox, and the tmpfs volume
// is empty after each stop.
func TestKitVolumeLifecycle(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := volumeKit(te,
		volumeCap(t, spec.Volume{Path: "/data", Size: "1g", Mode: "0750"}),
		volumeCap(t, spec.Volume{Path: "/data/cache"}),
		volumeCap(t, spec.Volume{Path: "/scratch", Tmpfs: true, Size: "64m", Mode: "1777"}))
	identity, err := kits.KitIdentity(ref)
	if err != nil {
		t.Fatal(err)
	}
	_, defPerm := storageDirAccess(hostOS, os.Getuid())

	sb := startVolumeBox(te, "vol", ref)
	src := kitMounts(te, sb.ID, "/data", "/data/cache", "/scratch")
	dataDir := filepath.Join(te.paths.VolumesDir(), volumeOwnerScope, "vol", volumeName("/data"))
	scratchDir := filepath.Join(te.paths.RuntimeDir, kitTmpfsDir, sb.ID, volumeName("/scratch"))
	if src["/data"] != dataDir || src["/scratch"] != scratchDir {
		t.Fatalf("mount sources %v, want %s and %s", src, dataDir, scratchDir)
	}
	wantPerm(t, dataDir, 0o750)
	wantPerm(t, src["/data/cache"], defPerm)
	wantPerm(t, scratchDir, 0o777|fs.ModeSticky)
	writeFile(t, filepath.Join(dataDir, "keep.txt"), "kept")
	writeFile(t, filepath.Join(scratchDir, "tmp.txt"), "temporary")

	list, err := te.m.Volumes(bg, VolumeFilter{})
	if err != nil || len(list) != 3 {
		t.Fatalf("Volumes = %+v, %v", list, err)
	}
	data := volumeByPath(t, list, "/data")
	if data.Name != volumeName("/data") || data.Sandbox != "vol" || !data.InUse || data.Tmpfs || data.Owner != identity ||
		data.Size != "1g" || data.SizeBytes != 1<<30 || data.UsedBytes != 4 || data.CreatedAt.IsZero() {
		t.Errorf("block volume %+v", data)
	}
	scratch := volumeByPath(t, list, "/scratch")
	if !scratch.Tmpfs || !scratch.InUse || scratch.SizeBytes != 64<<20 || scratch.UsedBytes != int64(len("temporary")) {
		t.Errorf("tmpfs volume %+v", scratch)
	}
	if l, err := te.m.Volumes(bg, VolumeFilter{Name: scratch.Name}); err != nil || len(l) != 1 || l[0].Path != "/scratch" {
		t.Errorf("Volumes by name = %+v, %v", l, err)
	}
	if l, err := te.m.Volumes(bg, VolumeFilter{Sandbox: "other"}); err != nil || len(l) != 0 {
		t.Errorf("Volumes of another sandbox = %+v, %v", l, err)
	}
	_, err = te.m.Volumes(bg, VolumeFilter{Name: "../data"})
	wantCode(t, err, CodeInvalid)
	_, err = te.m.Volumes(bg, VolumeFilter{Sandbox: "-bad"})
	wantCode(t, err, CodeInvalid)

	// The volumes of a running sandbox stay.
	e := wantCode(t, te.m.RemoveVolume(bg, data.Name, ""), CodeConflict)
	if !strings.Contains(e.Hint, "sandpit stop vol") {
		t.Errorf("hint of a volume in use: %q", e.Hint)
	}
	wantCode(t, te.m.RemoveVolume(bg, scratch.Name, ""), CodeConflict)
	wantFile(t, filepath.Join(dataDir, "keep.txt"), "kept")

	// A stop deletes the tmpfs volume, and the block volume is not in use.
	te.mustOp(te.m.Stop(bg, "vol", time.Second))
	wantGone(t, filepath.Join(te.paths.RuntimeDir, kitTmpfsDir, sb.ID))
	list, err = te.m.Volumes(bg, VolumeFilter{Sandbox: "vol"})
	if err != nil || len(list) != 2 || list[0].InUse || list[1].InUse {
		t.Fatalf("Volumes after a stop = %+v, %v", list, err)
	}

	// A start reattaches the block volume with its data and its
	// permissions, and gives an empty tmpfs volume. It also deletes a tmpfs
	// volume that a stop with no daemon left.
	if err := os.Chmod(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(te.paths.RuntimeDir, kitTmpfsDir, sb.ID, volumeName("/old"))
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(stale, "old.txt"), "old")
	te.mustOp(te.m.Start(bg, "vol"))
	wantGone(t, stale)
	src = kitMounts(te, sb.ID, "/data", "/data/cache", "/scratch")
	wantFile(t, filepath.Join(src["/data"], "keep.txt"), "kept")
	wantPerm(t, dataDir, 0o700)
	if ents, err := os.ReadDir(src["/scratch"]); err != nil || len(ents) != 0 {
		t.Errorf("the tmpfs volume after a restart: %v, %v", ents, err)
	}
	wantPerm(t, src["/scratch"], 0o777|fs.ModeSticky)

	// The block volumes outlive the sandbox, and the removal names them.
	op := te.mustOp(te.m.Remove(bg, "vol", true))
	if op.Sandbox == nil || !slices.ContainsFunc(op.Sandbox.Warnings, func(w string) bool {
		return strings.Contains(w, "The kit volumes of sandbox vol stay on the host") && strings.Contains(w, data.Name) &&
			strings.Contains(w, "sandpit kit volumes rm")
	}) {
		t.Errorf("remove warnings %+v", op.Sandbox)
	}
	wantFile(t, filepath.Join(dataDir, "keep.txt"), "kept")
	wantGone(t, filepath.Join(te.paths.RuntimeDir, kitTmpfsDir, sb.ID))
	list, err = te.m.Volumes(bg, VolumeFilter{})
	if err != nil || len(list) != 2 || list[0].Sandbox != "vol" || list[0].InUse {
		t.Fatalf("Volumes after the removal = %+v, %v", list, err)
	}

	// A new sandbox with the same name gets the volume again.
	sb = startVolumeBox(te, "vol", ref)
	src = kitMounts(te, sb.ID, "/data")
	wantFile(t, filepath.Join(src["/data"], "keep.txt"), "kept")
	te.mustOp(te.m.Stop(bg, "vol", time.Second))

	// RemoveVolume deletes the data and the record. The next start makes a
	// new, empty volume with the mode of the kit.
	if err := te.m.RemoveVolume(bg, data.Name, "vol"); err != nil {
		t.Fatal(err)
	}
	wantGone(t, dataDir)
	wantGone(t, dataDir+recordSuffix)
	wantCode(t, te.m.RemoveVolume(bg, data.Name, "vol"), CodeNotFound)
	wantCode(t, te.m.RemoveVolume(bg, data.Name, ""), CodeNotFound)
	wantCode(t, te.m.RemoveVolume(bg, "nope", ""), CodeInvalid)
	te.mustOp(te.m.Start(bg, "vol"))
	wantGone(t, filepath.Join(dataDir, "keep.txt"))
	wantPerm(t, dataDir, 0o750)
}

// TestKitVolumeNames checks a volume name that more than one sandbox name
// has.
func TestKitVolumeNames(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := volumeKit(te, volumeCap(t, spec.Volume{Path: "/data"}))
	for _, n := range []string{"one", "two"} {
		startVolumeBox(te, n, ref)
		te.mustOp(te.m.Stop(bg, n, time.Second))
	}
	name := volumeName("/data")
	e := wantCode(t, te.m.RemoveVolume(bg, name, ""), CodeInvalid)
	if !strings.Contains(e.Hint, "--sandbox") {
		t.Errorf("hint of an ambiguous name: %q", e.Hint)
	}
	if err := te.m.RemoveVolume(bg, name, "one"); err != nil {
		t.Fatal(err)
	}
	list, err := te.m.Volumes(bg, VolumeFilter{Name: name})
	if err != nil || len(list) != 1 || list[0].Sandbox != "two" {
		t.Fatalf("Volumes = %+v, %v", list, err)
	}
	if err := te.m.RemoveVolume(bg, name, ""); err != nil {
		t.Fatal(err)
	}
}

// TestKitHostMount checks that the sandboxes of one kit share a host-mount
// folder, that the folder outlives them, and that a folder in use stays.
func TestKitHostMount(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := volumeKit(te, hostMountCap(t, spec.HostMount{Path: "/shared", Mode: "0770"}))
	other := volumeKit(te, hostMountCap(t, spec.HostMount{Path: "/shared"}))
	identity, err := kits.KitIdentity(ref)
	if err != nil {
		t.Fatal(err)
	}
	id := hostMountID(identity, "/shared")
	dir := filepath.Join(te.paths.HostMountsDir(), shortHash(identity), volumeName("/shared"))

	one := startVolumeBox(te, "one", ref)
	two := startVolumeBox(te, "two", ref)
	three := startVolumeBox(te, "three", other)
	if s := kitMounts(te, one.ID, "/shared")["/shared"]; s != dir {
		t.Fatalf("host-mount folder %s, want %s", s, dir)
	}
	if s := kitMounts(te, two.ID, "/shared")["/shared"]; s != dir {
		t.Errorf("the second sandbox of the kit has the folder %s, want %s", s, dir)
	}
	if s := kitMounts(te, three.ID, "/shared")["/shared"]; s == dir {
		t.Error("another kit has the same host-mount folder")
	}
	wantPerm(t, dir, 0o770)
	writeFile(t, filepath.Join(dir, "shared.txt"), "shared")

	list, err := te.m.HostMounts(bg, ref)
	if err != nil || len(list) != 1 {
		t.Fatalf("HostMounts(%s) = %+v, %v", ref, list, err)
	}
	if h := list[0]; h.ID != id || h.Identity != identity || h.Path != "/shared" || h.HostPath != dir || !h.InUse ||
		h.SizeBytes != int64(len("shared")) || h.CreatedAt.IsZero() {
		t.Errorf("host mount %+v", h)
	}
	if all, err := te.m.HostMounts(bg, ""); err != nil || len(all) != 2 {
		t.Errorf("HostMounts = %+v, %v", all, err)
	}
	_, err = te.m.HostMounts(bg, "./kit")
	wantCode(t, err, CodeInvalid)

	// The folder is in use while one sandbox of the kit runs.
	te.mustOp(te.m.Remove(bg, "one", true))
	wantCode(t, te.m.RemoveHostMount(bg, id), CodeConflict)
	te.mustOp(te.m.Stop(bg, "two", time.Second))
	wantFile(t, filepath.Join(dir, "shared.txt"), "shared")

	// A new start keeps the contents and the permissions.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Start(bg, "two"))
	wantFile(t, filepath.Join(dir, "shared.txt"), "shared")
	wantPerm(t, dir, 0o700)
	te.mustOp(te.m.Remove(bg, "two", true))

	if list, err := te.m.HostMounts(bg, ref); err != nil || len(list) != 1 || list[0].InUse {
		t.Fatalf("HostMounts after the removals = %+v, %v", list, err)
	}
	if err := te.m.RemoveHostMount(bg, id); err != nil {
		t.Fatal(err)
	}
	wantGone(t, dir)
	wantCode(t, te.m.RemoveHostMount(bg, id), CodeNotFound)
	wantCode(t, te.m.RemoveHostMount(bg, "hm-1"), CodeInvalid)
	if list, err := te.m.HostMounts(bg, ref); err != nil || len(list) != 0 {
		t.Errorf("HostMounts after RemoveHostMount = %+v, %v", list, err)
	}
}

// TestKitVolumeMissingData checks that lost data fails a start visibly,
// and that a removal of the volume starts again with empty storage.
func TestKitVolumeMissingData(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := volumeKit(te, volumeCap(t, spec.Volume{Path: "/data"}))
	sb := startVolumeBox(te, "lost", ref)
	dataDir := kitMounts(te, sb.ID, "/data")["/data"]
	te.mustOp(te.m.Stop(bg, "lost", time.Second))
	if err := os.RemoveAll(dataDir); err != nil {
		t.Fatal(err)
	}
	e := te.wantFailed(opOf(te.m.Start(bg, "lost")), CodeConflict, "")
	if !strings.Contains(e.Message, "missing") || !strings.Contains(e.Hint, "sandpit kit volumes rm "+volumeName("/data")+" --sandbox lost") {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	wantGone(t, dataDir)
	if err := te.m.RemoveVolume(bg, volumeName("/data"), "lost"); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Start(bg, "lost"))
	if fi, err := os.Stat(dataDir); err != nil || !fi.IsDir() {
		t.Errorf("no new volume: %v", err)
	}
}

// TestKitStorageBadRecord checks that a record that is not valid fails a
// start, and that the removal that the error names deletes the storage.
func TestKitStorageBadRecord(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := volumeKit(te,
		volumeCap(t, spec.Volume{Path: "/data"}),
		hostMountCap(t, spec.HostMount{Path: "/shared"}))
	identity, err := kits.KitIdentity(ref)
	if err != nil {
		t.Fatal(err)
	}
	sb := startVolumeBox(te, "bad", ref)
	dataDir := kitMounts(te, sb.ID, "/data")["/data"]
	te.mustOp(te.m.Stop(bg, "bad", time.Second))

	writeFile(t, dataDir+recordSuffix, "{")
	if list, err := te.m.Volumes(bg, VolumeFilter{}); err != nil || len(list) != 0 {
		t.Errorf("Volumes with a record that is not valid = %+v, %v", list, err)
	}
	e := te.wantFailed(opOf(te.m.Start(bg, "bad")), CodeConflict, "")
	hint := "sandpit kit volumes rm " + volumeName("/data") + " --sandbox bad"
	if !strings.Contains(e.Message, "not valid") || !strings.Contains(e.Hint, hint) {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	if err := te.m.RemoveVolume(bg, volumeName("/data"), "bad"); err != nil {
		t.Fatalf("remove a volume with a record that is not valid: %v", err)
	}
	wantGone(t, dataDir+recordSuffix)

	// A link in place of a record is not valid.
	id := hostMountID(identity, "/shared")
	dir := filepath.Join(te.paths.HostMountsDir(), shortHash(identity))
	rec := filepath.Join(dir, volumeName("/shared")+recordSuffix)
	if err := os.Rename(rec, rec+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rec+".old", rec); err != nil {
		t.Fatal(err)
	}
	e = te.wantFailed(opOf(te.m.Start(bg, "bad")), CodeConflict, "")
	if !strings.Contains(e.Message, "not valid") || !strings.Contains(e.Hint, "sandpit kit host-mounts rm "+id) {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	if err := te.m.RemoveHostMount(bg, id); err != nil {
		t.Fatalf("remove a host-mount folder with a record that is not valid: %v", err)
	}
	wantGone(t, rec)
	wantGone(t, filepath.Join(dir, volumeName("/shared")))
	if fi, err := os.Lstat(rec + ".old"); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the target of the link changed: %v", err)
	}
	te.mustOp(te.m.Start(bg, "bad"))
}

// TestKitVolumeConfig checks that a kit cannot get a kept volume with
// another size, mode or tmpfs setting, and that the error names the path
// and the setting.
func TestKitVolumeConfig(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := volumeKit(te, volumeCap(t, spec.Volume{Path: "/data", Size: "1g"}))
	startVolumeBox(te, "cfg", ref)
	te.mustOp(te.m.Remove(bg, "cfg", true))

	for field, v := range map[string]spec.Volume{
		"size":  {Path: "/data", Size: "2g"},
		"tmpfs": {Path: "/data", Size: "1g", Tmpfs: true},
		"mode":  {Path: "/data", Size: "1g", Mode: "0700"},
	} {
		r := volumeKit(te, volumeCap(t, v))
		e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "cfg", Kits: []kits.RefArgs{{Ref: r}}})), CodeConflict, ReasonKitInvalid)
		if !strings.Contains(e.Message, "/data") || !strings.Contains(e.Message, `"`+field+`"`) || !strings.Contains(e.Hint, "sandpit kit volumes rm") {
			t.Errorf("%s: error %q, hint %q", field, e.Message, e.Hint)
		}
	}
	// The same size in other words is the same size.
	same := volumeKit(te, volumeCap(t, spec.Volume{Path: "/data", Size: "1024m"}))
	startVolumeBox(te, "cfg", same)
}

// TestKitVolumeRecreate checks a recreate: a tmpfs volume of the old kits
// cannot become a block volume, and the new kits get their storage.
func TestKitVolumeRecreate(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	tmp := volumeKit(te, volumeCap(t, spec.Volume{Path: "/scratch", Tmpfs: true}))
	block := volumeKit(te, volumeCap(t, spec.Volume{Path: "/scratch"}))
	data := volumeKit(te, volumeCap(t, spec.Volume{Path: "/data"}))
	sb := startVolumeBox(te, "re", tmp)
	scratch := kitMounts(te, sb.ID, "/scratch")["/scratch"]

	e := te.wantFailed(opOf(te.m.Recreate(bg, "re", RecreateRequest{Kits: []kits.RefArgs{{Ref: block}}})), CodeConflict, ReasonKitInvalid)
	if !strings.Contains(e.Message, `"tmpfs"`) || !strings.Contains(e.Message, "/scratch") {
		t.Errorf("error %q", e.Message)
	}
	if got := te.get("re"); got.State != StateRunning {
		t.Errorf("state after a refused recreate: %s", got.State)
	}

	te.mustOp(te.m.Recreate(bg, "re", RecreateRequest{Kits: []kits.RefArgs{{Ref: data}}}))
	wantGone(t, scratch)
	if got := te.get("re"); got.State != StateRunning {
		t.Fatalf("state after the recreate: %s", got.State)
	}
	kitMounts(te, sb.ID, "/data")
	if slices.ContainsFunc(te.drv.spec(sb.ID).Mounts, func(m backend.Mount) bool { return m.Destination == "/scratch" }) {
		t.Error("the recreate kept the mount of the old kits")
	}
}

// TestKitVolumePaths checks that kit storage cannot hide a mount or the
// Docker folder of the sandbox, cannot be in a read-only mount, and can be
// in a read-write mount of a sandbox in direct mode.
func TestKitVolumePaths(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	extra := t.TempDir()
	mounts := []backend.Mount{{Source: extra, Destination: "/mnt/extra", ReadOnly: true}}
	over := volumeKit(te, volumeCap(t, spec.Volume{Path: "/mnt"}))
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "over", Mounts: mounts, Kits: []kits.RefArgs{{Ref: over}}})),
		CodeInvalid, ReasonKitInvalid)
	if !strings.Contains(e.Message, "would hide the mount at /mnt/extra") || !strings.Contains(e.Hint, "--reject-capability") {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	at := volumeKit(te, hostMountCap(t, spec.HostMount{Path: "/mnt/extra"}))
	in := volumeKit(te, volumeCap(t, spec.Volume{Path: "/mnt/extra/cache"}))
	e = te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "ro", Mounts: mounts, Kits: []kits.RefArgs{{Ref: in}}})),
		CodeInvalid, ReasonKitInvalid)
	if !strings.Contains(e.Message, "is in the read-only mount /mnt/extra") {
		t.Errorf("error %q", e.Message)
	}
	if !strings.Contains(e.Hint, "--reject-capability volume@1") {
		t.Errorf("hint %q", e.Hint)
	}
	e = te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "at", Mounts: mounts, Kits: []kits.RefArgs{{Ref: at}}})),
		CodeInvalid, ReasonKitInvalid)
	if !strings.Contains(e.Hint, "--reject-capability host-mount@1") {
		t.Errorf("hint %q", e.Hint)
	}
	// Without dockerd@1, a kit sandbox has no Docker folder, so kit
	// storage can be there. With the Docker Engine (from dockerd@1, or
	// from a daemon of before dockerd@1), the storage is refused. The Kit
	// Specification refuses it in a composition with dockerd@1.
	docker := volumeKit(te, volumeCap(t, spec.Volume{Path: "/var/lib/docker/cache"}))
	te.create(CreateRequest{Agent: "shell", Name: "docker", Kits: []kits.RefArgs{{Ref: docker}}})
	on := true
	tr := &kits.Translation{Volumes: []kits.VolumeRequest{{Path: "/var/lib/docker/cache"}}}
	err := te.m.impl.checkKitMountPaths(&Sandbox{Name: "docker", Docker: &on}, tr, nil)
	if err == nil || !strings.Contains(err.Error(), "overlaps the Docker folder /var/lib/docker") {
		t.Errorf("storage in the Docker folder: %v", err)
	}

	rw := []backend.Mount{{Source: extra, Destination: "/mnt/extra"}}
	sb := te.create(CreateRequest{Agent: "shell", Name: "in", Mounts: rw, Kits: []kits.RefArgs{{Ref: in}}})
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "in"))
	kitMounts(te, sb.ID, "/mnt/extra", "/mnt/extra/cache")
}

// TestKitVolumeRecovered checks that a new daemon records the storage of a
// running sandbox as in use.
func TestKitVolumeRecovered(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := volumeKit(te,
		volumeCap(t, spec.Volume{Path: "/data"}),
		volumeCap(t, spec.Volume{Path: "/scratch", Tmpfs: true}),
		hostMountCap(t, spec.HostMount{Path: "/shared"}))
	sb := startVolumeBox(te, "rec", ref)
	scratch := kitMounts(te, sb.ID, "/scratch")["/scratch"]
	te.reopen()
	eventually(t, "the recovered sandbox runs", func() bool { return te.get("rec").State == StateRunning })

	list, err := te.m.Volumes(bg, VolumeFilter{Sandbox: "rec"})
	if err != nil || len(list) != 2 || !list[0].InUse || !list[1].InUse || !volumeByPath(t, list, "/scratch").Tmpfs {
		t.Fatalf("Volumes after a reopen = %+v, %v", list, err)
	}
	wantCode(t, te.m.RemoveVolume(bg, volumeName("/data"), "rec"), CodeConflict)
	hm, err := te.m.HostMounts(bg, "")
	if err != nil || len(hm) != 1 || !hm[0].InUse {
		t.Fatalf("HostMounts after a reopen = %+v, %v", hm, err)
	}
	wantCode(t, te.m.RemoveHostMount(bg, hm[0].ID), CodeConflict)

	te.mustOp(te.m.Stop(bg, "rec", time.Second))
	wantGone(t, scratch)
	if err := te.m.RemoveVolume(bg, volumeName("/data"), "rec"); err != nil {
		t.Fatal(err)
	}
	if err := te.m.RemoveHostMount(bg, hm[0].ID); err != nil {
		t.Fatal(err)
	}
}

// TestVolumeRecords checks that the daemon skips a record that is not
// valid, and that a data folder with no record is replaced.
func TestVolumeRecords(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	base := filepath.Join(te.paths.VolumesDir(), volumeOwnerScope, "box")
	name := volumeName("/data")
	if err := os.MkdirAll(filepath.Join(base, name), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(base, name, "old.txt"), "old")
	// A record for another path, a record that is too large and a record
	// that is a link are not valid.
	writeFile(t, filepath.Join(base, volumeName("/x")+recordSuffix), `{"version":1,"sandbox":"box","path":"/y","created_at":"2026-01-02T03:04:05Z"}`)
	writeFile(t, filepath.Join(base, volumeName("/z")+recordSuffix), `{"version":1,"sandbox":"box","path":"/z","owner":"`+strings.Repeat("a", maxStorageRecord)+`"}`)
	if err := os.Symlink(filepath.Join(base, volumeName("/x")+recordSuffix), filepath.Join(base, volumeName("/w")+recordSuffix)); err != nil {
		t.Fatal(err)
	}
	list, err := te.m.Volumes(bg, VolumeFilter{})
	if err != nil || len(list) != 0 {
		t.Fatalf("Volumes with records that are not valid = %+v, %v", list, err)
	}

	// The data folder has no record, so the first start replaces it.
	ref := volumeKit(te, volumeCap(t, spec.Volume{Path: "/data"}))
	startVolumeBox(te, "box", ref)
	wantGone(t, filepath.Join(base, name, "old.txt"))
	ents, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), storageTrashPrefix) {
			t.Errorf("the old data folder is left as %s", e.Name())
		}
	}
	var rec volumeRecord
	if err := readRecord(filepath.Join(base, name+recordSuffix), &rec); err != nil || rec.check("box", name) != nil || rec.Path != "/data" {
		t.Errorf("record %+v, %v", rec, err)
	}
	list, err = te.m.Volumes(bg, VolumeFilter{})
	if err != nil || len(list) != 1 || list[0].Path != "/data" {
		t.Errorf("Volumes = %+v, %v", list, err)
	}
}

// FuzzVolumeName checks the names and IDs of the volume storage: each
// volume name and host-mount ID that the daemon accepts is a plain file
// name, and the sandbox folders of two sandbox names differ, also when
// case does not count.
func FuzzVolumeName(f *testing.F) {
	for _, s := range []string{"/data", "box", "Box", "nul", "COM1.x", "0123456789abcdef", "0123456789abcdef-0123456789abcdef", "", "/", "..", "a/b"} {
		f.Add(s, strings.ToUpper(s))
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		if n := volumeName(a); !validVolumeName(n) {
			t.Fatalf("volumeName(%q) = %q is not valid", a, n)
		}
		if validVolumeName(a) && (len(a) != volumeNameLen || filepath.Base(a) != a || strings.ContainsAny(a, `/\.:`)) {
			t.Fatalf("validVolumeName accepts %q", a)
		}
		if kitDir, name, ok := parseHostMountID(a); ok {
			if kitDir+"-"+name != a || !validVolumeName(kitDir) || !validVolumeName(name) {
				t.Fatalf("parseHostMountID(%q) = %q, %q", a, kitDir, name)
			}
		}
		if validateName(a) != nil {
			return
		}
		da := volumeSandboxDir(a)
		if da == "" || da == "." || da == ".." || strings.HasPrefix(da, ".") || filepath.Base(da) != da || strings.ContainsAny(da, `/\:`) {
			t.Fatalf("volumeSandboxDir(%q) = %q", a, da)
		}
		if first, _, _ := strings.Cut(da, "."); windowsDeviceName(first) {
			t.Fatalf("volumeSandboxDir(%q) = %q starts with a device name", a, da)
		}
		if validateName(b) == nil && a != b && strings.EqualFold(da, volumeSandboxDir(b)) {
			t.Fatalf("%q and %q get the folder %q", a, b, da)
		}
	})
}
