package templates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/itbm-labs/sandpit/internal/templates/unpack"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// stackUnpacker is a testUnpacker that also unpacks into several folders.
// It extracts each folder alone, so the test images have no whiteouts.
type stackUnpacker struct {
	testUnpacker
	mu sync.Mutex
	// folders are the folders of each call of UnpackStack.
	folders [][]unpack.Folder
	// err ends each call of UnpackStack after the first folder.
	err error
}

func (u *stackUnpacker) UnpackStack(ctx context.Context, folders []unpack.Folder, work string) error {
	u.mu.Lock()
	u.folders = append(u.folders, slices.Clone(folders))
	u.mu.Unlock()
	if ents, err := os.ReadDir(work); err != nil || len(ents) != 0 {
		return fmt.Errorf("the work folder has %d entries, %v", len(ents), err)
	}
	if err := os.WriteFile(filepath.Join(work, "x"), nil, 0o600); err != nil {
		return err
	}
	for _, f := range folders {
		if len(f.Layers) == 0 {
			if !isDir(f.Dir) || strings.Contains(f.Dir, tmpSuffix) {
				return fmt.Errorf("the lower folder %s is not complete", f.Dir)
			}
			continue
		}
		if ents, err := os.ReadDir(f.Dir); err != nil || len(ents) != 0 {
			return fmt.Errorf("the folder %s has %d entries, %v", f.Dir, len(ents), err)
		}
		if err := u.UnpackLayers(ctx, f.Layers, f.Dir); err != nil {
			return err
		}
		if u.err != nil {
			return u.err
		}
	}
	return nil
}

func openStackStore(t *testing.T) (*Store, *stackUnpacker, string) {
	t.Helper()
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	dir := filepath.Join(t.TempDir(), "templates")
	u := &stackUnpacker{}
	return reopen(t, dir, u), u, dir
}

func reopen(t *testing.T, dir string, u Unpacker) *Store {
	t.Helper()
	s, err := Open(dir, u)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// layerImages returns the images base (3 layers), alpha and beta (the base
// and one layer) and gamma (alpha and one layer).
func layerImages(t *testing.T) map[string]v1.Image {
	t.Helper()
	base := []map[string]string{
		{"etc/os-release": "test", "usr/lib/": ""}, {"usr/lib/a": strings.Repeat("a", 9000)}, {"usr/lib/b": "b"},
	}
	with := func(l ...map[string]string) []map[string]string { return append(slices.Clone(base), l...) }
	alpha := map[string]string{"opt/alpha": "alpha", "etc/agent": "alpha"}
	return map[string]v1.Image{
		"base":  testImage(t, "", nil, base...),
		"alpha": testImage(t, "", nil, with(alpha)...),
		"beta":  testImage(t, "", nil, with(map[string]string{"opt/beta": "beta", "etc/agent": "beta"})...),
		"gamma": testImage(t, "", nil, with(alpha, map[string]string{"etc/agent": "gamma"})...),
	}
}

// readMerged reads a file of the root file system of tmpl, from the topmost
// folder that has it.
func readMerged(t *testing.T, tmpl *Template, name string) string {
	t.Helper()
	for _, dir := range slices.Backward(tmpl.Rootfs()) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			return string(b)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	t.Errorf("template %s has no file %s", tmpl.ID, name)
	return ""
}

// layoutBytes returns the bytes of the downloaded layers.
func layoutBytes(t *testing.T, dir string) int64 {
	t.Helper()
	var n int64
	err := filepath.WalkDir(filepath.Join(dir, "layout"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := d.Info()
		n += fi.Size()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// names returns the entries of a folder of the store.
func names(t *testing.T, dir ...string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(dir...))
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func remove(t *testing.T, s *Store, key string) {
	t.Helper()
	if err := s.Remove(key, nil); err != nil {
		t.Fatal(err)
	}
}

// TestSharedLayers checks that the templates on one base image share its
// folders, and that a removal keeps the folders that another template has.
func TestSharedLayers(t *testing.T) {
	s, u, dir := openStackStore(t)
	imgs := layerImages(t)

	base := pullLayout(t, s, imgs, "base")
	if len(base.Rootfs()) != 3 || base.RootfsDir != "" || u.calls.Load() != 3 {
		t.Fatalf("the base has the folders %v after %d layers", base.Rootfs(), u.calls.Load())
	}
	for _, d := range base.Rootfs() {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o755 || filepath.Dir(d) != filepath.Join(dir, "layers") {
			t.Errorf("folder %s: %v, %v", d, fi, err)
		}
	}
	alpha := pullLayout(t, s, imgs, "alpha")
	beta := pullLayout(t, s, imgs, "beta")
	if u.calls.Load() != 5 {
		t.Errorf("%d layers unpacked, want 5: the base one time and the layer of each agent", u.calls.Load())
	}
	for _, tm := range []*Template{alpha, beta} {
		if r := tm.Rootfs(); len(r) != 4 || !slices.Equal(r[:3], base.Rootfs()) {
			t.Errorf("template %s does not share the folders of the base: %v", tm.ID, r)
		}
		if tm.SizeBytes <= base.SizeBytes {
			t.Errorf("the size of template %s is %d, the base has %d", tm.ID, tm.SizeBytes, base.SizeBytes)
		}
	}
	if readMerged(t, alpha, "etc/agent") != "alpha" || readMerged(t, beta, "etc/agent") != "beta" || readMerged(t, beta, "etc/os-release") != "test" {
		t.Error("a template has the wrong files")
	}
	if got := names(t, dir, "layers"); len(got) != 5 {
		t.Errorf("folders %v, want 5", got)
	}
	// Each folder counts one time.
	want := layoutBytes(t, dir)
	for _, n := range names(t, dir, "layers") {
		want += diskUsage(filepath.Join(dir, "layers", n))
	}
	if got := s.Usage(); got != want {
		t.Errorf("the store uses %d bytes, want %d", got, want)
	}

	// The same after a restart.
	s = reopen(t, dir, u)
	if got, err := s.Get(alpha.ID); err != nil || !slices.Equal(got.Rootfs(), alpha.Rootfs()) || got.SizeBytes != alpha.SizeBytes {
		t.Fatalf("after a restart: %+v, %v", got, err)
	}
	// A pull of the same image makes nothing.
	pullLayout(t, s, imgs, "alpha")
	if u.calls.Load() != 5 {
		t.Error("the second pull unpacked layers again")
	}

	remove(t, s, base.ID)
	for _, tm := range []*Template{alpha, beta} {
		for _, d := range tm.Rootfs() {
			if !isDir(d) {
				t.Fatalf("the removal of the base removed the folder %s of template %s", d, tm.ID)
			}
		}
	}
	if _, err := s.GC(func(d string) bool { return d == alpha.Digest }); err != nil {
		t.Fatal(err)
	}
	if got := names(t, dir, "layers"); len(got) != 4 || readMerged(t, alpha, "usr/lib/b") != "b" {
		t.Errorf("after GC with alpha in use: %v", got)
	}
	// The base comes back with no unpack.
	base = pullLayout(t, s, imgs, "base")
	if u.calls.Load() != 5 || len(base.Rootfs()) != 3 {
		t.Errorf("the base again: %d layers unpacked, folders %v", u.calls.Load(), base.Rootfs())
	}
	remove(t, s, alpha.ID)
	if got := names(t, dir, "layers"); len(got) != 3 {
		t.Errorf("after the removal of alpha: %v", got)
	}
	remove(t, s, base.ID)
	if got := names(t, dir, "layers"); len(got) != 0 {
		t.Errorf("after the removal of all the templates: %v", got)
	}
	checkIdle(t, s)
}

// TestSharedLayersSameImage checks two images with the same layers and
// different configurations.
func TestSharedLayersSameImage(t *testing.T) {
	s, u, dir := openStackStore(t)
	files := []map[string]string{{"a": "1"}, {"b": "2"}}
	one := pullLayout(t, s, map[string]v1.Image{"x": testImage(t, "", map[string]string{"n": "1"}, files...)}, "x")
	two := pullLayout(t, s, map[string]v1.Image{"y": testImage(t, "", map[string]string{"n": "2"}, files...)}, "y")
	if one.Digest == two.Digest || !slices.Equal(one.Rootfs(), two.Rootfs()) || u.calls.Load() != 2 {
		t.Errorf("folders %v and %v after %d layers", one.Rootfs(), two.Rootfs(), u.calls.Load())
	}
	remove(t, s, one.ID)
	if readMerged(t, two, "b") != "2" || len(names(t, dir, "layers")) != 2 {
		t.Error("the removal of the first image removed the layers of the second one")
	}
}

// asOldIndex rewrites index.json as a version with no shared layers wrote
// it.
func asOldIndex(t *testing.T, dir string) {
	t.Helper()
	p := filepath.Join(dir, indexName)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, r := range doc["templates"].([]any) {
		m := r.(map[string]any)
		for _, k := range []string{"layers", "parts", "rootfs_bytes", "rootfs_dirs", "disks"} {
			delete(m, k)
		}
	}
	if b, err = json.Marshal(doc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestSharedLayersOldFolder checks a data folder of a version with no shared
// layers: its templates work with no change, and a new template uses the
// root file system of the base with no new unpack of it.
func TestSharedLayersOldFolder(t *testing.T) {
	s, _, dir := openStore(t)
	imgs := layerImages(t)
	base := pullLayout(t, s, imgs, "base")
	oldAlpha := pullLayout(t, s, imgs, "alpha")
	if err := os.RemoveAll(filepath.Join(dir, "layers")); err != nil {
		t.Fatal(err)
	}
	asOldIndex(t, dir)

	u := &stackUnpacker{}
	s = reopen(t, dir, u)
	got, err := s.Get(base.ID)
	if err != nil || !slices.Equal(got.Rootfs(), []string{base.RootfsDir}) || got.SizeBytes != base.SizeBytes {
		t.Fatalf("the base after the update: %+v, %v", got, err)
	}
	// A start of a sandbox and a pull make nothing.
	if got, err = s.EnsureRootfs(t.Context(), oldAlpha.ID, nil); err != nil || got.RootfsDir != oldAlpha.RootfsDir {
		t.Fatalf("the agent after the update: %+v, %v", got, err)
	}
	pullLayout(t, s, imgs, "base")
	if u.calls.Load() != 0 {
		t.Errorf("%d layers unpacked after the update", u.calls.Load())
	}

	beta := pullLayout(t, s, imgs, "beta")
	if r := beta.Rootfs(); len(r) != 2 || r[0] != base.RootfsDir || u.calls.Load() != 1 {
		t.Fatalf("the new template has the folders %v after %d layers", r, u.calls.Load())
	}
	// gamma uses the folder of alpha, which has more of its layers.
	gamma := pullLayout(t, s, imgs, "gamma")
	if r := gamma.Rootfs(); len(r) != 2 || r[0] != oldAlpha.RootfsDir || u.calls.Load() != 2 {
		t.Errorf("gamma has the folders %v after %d layers", r, u.calls.Load())
	}
	remove(t, s, gamma.ID)

	// The folder of the base stays for the new template.
	remove(t, s, base.ID)
	s = reopen(t, dir, u)
	if _, err := s.GC(func(d string) bool { return d == beta.Digest }); err != nil {
		t.Fatal(err)
	}
	if beta, err = s.Get(beta.ID); err != nil || readMerged(t, beta, "usr/lib/b") != "b" {
		t.Fatalf("beta after the removal of the base: %v", err)
	}
	// The base comes back in its old folder.
	base = pullLayout(t, s, imgs, "base")
	if base.RootfsDir != beta.Rootfs()[0] || u.calls.Load() != 2 {
		t.Errorf("the base again: %s after %d layers", base.RootfsDir, u.calls.Load())
	}
	remove(t, s, beta.ID)
	if !isDir(base.RootfsDir) {
		t.Error("the removal of the new template removed the base")
	}
	remove(t, s, base.ID)
	if got := append(names(t, dir, "layers"), names(t, dir, "rootfs")...); len(got) != 0 {
		t.Errorf("folders %v stay", got)
	}
}

// TestSharedLayersCrash checks what a crash leaves.
func TestSharedLayersCrash(t *testing.T) {
	s, u, dir := openStackStore(t)
	imgs := layerImages(t)
	alpha := pullLayout(t, s, imgs, "alpha")
	beta := pullLayout(t, s, imgs, "beta")
	layers := filepath.Join(dir, "layers")
	id := strings.Repeat("ab", 32)
	for _, n := range []string{id, id + tmpSuffix, id + workSuffix, strings.Repeat("cd", 32) + trashSuffix + "0123", "notes", id + ".keep"} {
		if err := os.MkdirAll(filepath.Join(layers, n, "d"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A crash in the removal of beta: its folder is in the trash, but the
	// index still has the record.
	top := beta.Rootfs()[3]
	if err := os.Rename(top, top+trashSuffix+"77"); err != nil {
		t.Fatal(err)
	}
	s = reopen(t, dir, u)
	want := []string{"notes", id + ".keep"}
	for _, d := range alpha.Rootfs() {
		want = append(want, filepath.Base(d))
	}
	slices.Sort(want)
	if got := names(t, dir, "layers"); !slices.Equal(got, want) {
		t.Errorf("after the crash: %v, want %v", got, want)
	}
	if _, err := s.Get(beta.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the half removed template: %v", err)
	}
	if got, err := s.Get(alpha.ID); err != nil || readMerged(t, got, "usr/lib/b") != "b" {
		t.Errorf("the other template: %v", err)
	}
	// The template comes back with only its own layer.
	n := u.calls.Load()
	if beta = pullLayout(t, s, imgs, "beta"); readMerged(t, beta, "opt/beta") != "beta" || u.calls.Load() != n+1 {
		t.Errorf("beta again: %d layers unpacked", u.calls.Load()-n)
	}
	// An index that names a folder outside the store does not use it.
	outside := t.TempDir()
	st := s.impl
	for _, p := range []string{"layers/../../x", "../" + id, "layout/" + id, outside, "layers/notes"} {
		r := &record{Parts: []rootPart{{Path: p, Layers: []string{"x"}}}}
		if st.checkParts(r); len(r.Parts) != 0 || len(r.RootfsDirs) != 0 {
			t.Errorf("the path %q gives the folders %v", p, r.RootfsDirs)
		}
	}
}

// TestSharedLayersFallback checks a host that cannot unpack into several
// folders, and a layer that cannot be unpacked.
func TestSharedLayersFallback(t *testing.T) {
	s, u, dir := openStackStore(t)
	imgs := layerImages(t)
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, imgs)

	u.err = errors.New("the layer is bad")
	if _, err := s.Pull(t.Context(), "oci-layout:"+src+":base", nil); err == nil || !strings.Contains(err.Error(), "unpack: the layer is bad") {
		t.Errorf("a bad layer gives %v", err)
	}
	if got := append(names(t, dir, "layers"), names(t, dir, "rootfs")...); len(got) != 0 {
		t.Errorf("the failed pull left %v", got)
	}

	u.err = fmt.Errorf("%w: no overlayfs", unpack.ErrNoStack)
	var lines []string
	base, err := s.Pull(t.Context(), "oci-layout:"+src+":base", func(l string) { lines = append(lines, l) })
	if err != nil || base.RootfsDir == "" || len(base.RootfsDirs) != 0 || readFile(t, filepath.Join(base.RootfsDir, "usr/lib/b")) != "b" {
		t.Fatalf("the fallback gives %+v, %v", base, err)
	}
	if text := strings.Join(lines, "\n"); !strings.Contains(text, "does not share its layers") || !strings.Contains(text, "no overlayfs") {
		t.Errorf("the progress does not tell the reason:\n%s", text)
	}
	if got := names(t, dir, "layers"); len(got) != 0 {
		t.Errorf("the fallback left %v", got)
	}
	checkIdle(t, s)
}

// TestOneFolder checks the root file system for a backend that needs one
// folder.
func TestOneFolder(t *testing.T) {
	s, u, dir := openStackStore(t)
	imgs := layerImages(t)
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, imgs)
	base, err := s.PullWith(t.Context(), "oci-layout:"+src+":base", PullOptions{OneFolder: true}, nil)
	if err != nil || base.RootfsDir == "" || len(base.RootfsDirs) != 0 {
		t.Fatalf("one folder: %+v, %v", base, err)
	}
	// A template with several folders gets one more folder, and keeps the
	// others: a sandbox can use them.
	alpha := pullLayout(t, s, imgs, "alpha")
	if len(alpha.Rootfs()) != 2 {
		t.Fatalf("alpha has the folders %v", alpha.Rootfs())
	}
	n := u.calls.Load()
	both, err := s.EnsureRootfsDir(t.Context(), alpha.ID, nil)
	if err != nil || readFile(t, filepath.Join(both.RootfsDir, "opt/alpha")) != "alpha" || u.calls.Load() != n+4 {
		t.Fatalf("EnsureRootfsDir: %+v, %v", both, err)
	}
	if !slices.Equal(both.RootfsDirs, alpha.RootfsDirs) || both.SizeBytes <= alpha.SizeBytes || !slices.Equal(both.Rootfs(), []string{both.RootfsDir}) {
		t.Errorf("both kinds: %+v", both)
	}
	if again, err := s.PullWith(t.Context(), "oci-layout:"+src+":alpha", PullOptions{OneFolder: true}, nil); err != nil || again.RootfsDir != both.RootfsDir || u.calls.Load() != n+4 {
		t.Errorf("a pull with one folder: %+v, %v", again, err)
	}
	s = reopen(t, dir, u)
	if got, err := s.Get(alpha.ID); err != nil || got.RootfsDir != both.RootfsDir || !slices.Equal(got.RootfsDirs, both.RootfsDirs) || got.SizeBytes != both.SizeBytes {
		t.Errorf("after a restart: %+v, want %+v, %v", got, both, err)
	}
	remove(t, s, alpha.ID)
	if got := append(names(t, dir, "layers"), names(t, dir, "rootfs")...); !slices.Equal(got, []string{hexOf(base.Digest)}) {
		t.Errorf("after the removal: %v", got)
	}
}

// TestSharedLayersUmask checks that the umask of the daemon does not change
// the mode of the root folder.
func TestSharedLayersUmask(t *testing.T) {
	for name, one := range map[string]bool{"shared": false, "one folder": true} {
		s, _, _ := openStackStore(t)
		src := filepath.Join(t.TempDir(), "layout")
		writeLayout(t, src, layerImages(t))
		old := syscall.Umask(0o077)
		tm, err := s.PullWith(t.Context(), "oci-layout:"+src+":base", PullOptions{OneFolder: one}, nil)
		syscall.Umask(old)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range tm.Rootfs() {
			if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o755 {
				t.Errorf("%s: %s has the mode %v, %v", name, d, fi.Mode(), err)
			}
		}
	}
}

// TestLayerGroups checks the folders of images with many layers.
func TestLayerGroups(t *testing.T) {
	split := func(from, n int) []int {
		var ends []int
		for i := from; i < n; i = ends[len(ends)-1] {
			end := groupEnd(i, n)
			if end <= i || end > n {
				t.Fatalf("groupEnd(%d, %d) = %d", i, n, end)
			}
			ends = append(ends, end)
		}
		return ends
	}
	if n := len(split(0, maxLayers)); n != 54 || n+1 > vmmconf.MaxLowerDirs {
		t.Errorf("%d layers have %d folders", maxLayers, n)
	}
	all := split(0, maxLayers)
	for n := range maxLayers {
		got := split(0, n)
		// Only the last folder can be different from the folders of a
		// larger image.
		if len(got) > 0 && !slices.Equal(got[:len(got)-1], all[:len(got)-1]) {
			t.Fatalf("%d layers have the folders %v", n, got)
		}
		// Above a base in one folder, the next groups are the same.
		if rest := split(n, maxLayers); len(rest) > 0 && !slices.Contains(all, rest[0]) {
			t.Fatalf("above %d layers, the first group ends at %d", n, rest[0])
		}
	}
	a, b := []string{"sha256:1", "sha256:2"}, []string{"sha256:3"}
	ids := map[string]bool{layersID(nil, a): true, layersID(a, b): true, layersID(a[:1], append(a[1:2:2], b...)): true, layersID(nil, append(a, b...)): true, layersID(append(a, b...), nil): true}
	if len(ids) != 5 {
		t.Error("two different folders have one name")
	}
}

// TestSharedLayersConcurrent checks that pulls at the same time unpack each
// layer one time.
func TestSharedLayersConcurrent(t *testing.T) {
	s, u, _ := openStackStore(t)
	u.delay = 20 * time.Millisecond
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, layerImages(t))
	var wg sync.WaitGroup
	for _, tag := range []string{"alpha", "beta", "base", "gamma"} {
		wg.Go(func() {
			if _, err := s.Pull(t.Context(), "oci-layout:"+src+":"+tag, nil); err != nil {
				t.Errorf("%s: %v", tag, err)
			}
		})
	}
	wg.Wait()
	if u.calls.Load() != 6 {
		t.Errorf("%d layers unpacked, want 6", u.calls.Load())
	}
	checkIdle(t, s)
}

// TestSharedLayersRace pulls, removes and collects at the same time. No
// template can lose a folder.
func TestSharedLayersRace(t *testing.T) {
	s, u, dir := openStackStore(t)
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, layerImages(t))
	tags := []string{"alpha", "beta", "base", "gamma"}
	want := map[string]string{"alpha": "alpha", "beta": "beta", "gamma": "gamma"}
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(i), 9))
			for range 40 {
				tag := tags[r.IntN(len(tags))]
				ref := "oci-layout:" + src + ":" + tag
				switch r.IntN(6) {
				case 0:
					if err := s.Remove(ref, nil); err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrInUse) {
						t.Errorf("remove %s: %v", tag, err)
					}
				case 1:
					if _, err := s.GC(func(string) bool { return r.IntN(2) == 0 }); err != nil {
						t.Errorf("GC: %v", err)
					}
				case 2:
					if _, err := s.EnsureRootfsDir(t.Context(), ref, nil); err != nil && !errors.Is(err, ErrNotFound) {
						t.Errorf("one folder for %s: %v", tag, err)
					}
				default:
					if _, err := s.Pull(t.Context(), ref, nil); err != nil {
						t.Errorf("pull %s: %v", tag, err)
						continue
					}
					tm, release, err := s.Acquire(t.Context(), ref)
					if errors.Is(err, ErrNotFound) {
						continue
					}
					if err != nil {
						t.Errorf("acquire %s: %v", tag, err)
						continue
					}
					if !tm.hasRootfs(false) || readMerged(t, tm, "etc/os-release") != "test" || want[tag] != "" && readMerged(t, tm, "etc/agent") != want[tag] {
						t.Errorf("template %s is not complete: %v", tag, tm.Rootfs())
					}
					release()
				}
			}
		})
	}
	wg.Wait()
	checkIdle(t, s)
	// Each folder has a record, and each record its folders.
	check := func(s *Store) {
		t.Helper()
		have := map[string]bool{}
		for _, tm := range s.List() {
			for _, d := range append(tm.RootfsDirs, tm.RootfsDir) {
				if d == "" {
					continue
				}
				have[filepath.Base(d)] = true
				if !isDir(d) {
					t.Errorf("template %s has no folder %s", tm.ID, d)
				}
			}
		}
		for _, n := range append(names(t, dir, "layers"), names(t, dir, "rootfs")...) {
			if !have[n] {
				t.Errorf("no template has the folder %s", n)
			}
		}
	}
	check(s)
	check(reopen(t, dir, u))
}

// TestDeriveSharesBase checks that an agent template and a saved template
// only unpack the layer that they add.
func TestDeriveSharesBase(t *testing.T) {
	s, u, _ := openStackStore(t)
	reg := newDeriveRegistry(t)
	base := reg.host + "/lib/base:1"
	push(t, base, layerImages(t)["base"])
	if _, err := s.Pull(t.Context(), base, nil); err != nil {
		t.Fatal(err)
	}
	for i, key := range []string{"one", "two"} {
		o, _ := agentLayer(t, base, "agents.sandpit.invalid/"+key+":1", key)
		var lines []string
		tm, err := s.Derive(t.Context(), o, func(l string) { lines = append(lines, l) })
		if err != nil {
			t.Fatal(err)
		}
		if n := u.calls.Load(); n != int64(4+i) || len(tm.Rootfs()) != 4 || readMerged(t, tm, "etc/agent-"+key) != key {
			t.Errorf("%s: %d layers unpacked, folders %v", key, n, tm.Rootfs())
		}
		if text := strings.Join(lines, "\n"); !strings.Contains(text, "unpacking 1 of 4 layers; the store has the others") {
			t.Errorf("the progress:\n%s", text)
		}
	}
}
