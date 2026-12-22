package templates

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// randomBase makes a ggcr random image with labels, and the names of the
// file in each layer.
func randomBase(t *testing.T, layers int64) (v1.Image, []string) {
	t.Helper()
	img, err := random.Image(512, layers)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.Config.Labels = map[string]string{LabelAgentName: "my-agent", LabelSaveExclude: `["~/.cache"]`, "keep": "base"}
	cfg.Config.Cmd = []string{"bash"}
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ls, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, l := range ls {
		rc, err := l.Uncompressed()
		if err != nil {
			t.Fatal(err)
		}
		h, err := tar.NewReader(rc).Next()
		if err != nil {
			t.Fatal(err)
		}
		rc.Close()
		files = append(files, h.Name)
	}
	return img, files
}

// layerTar makes an uncompressed layer: a folder, a file and whiteouts.
func layerTar(t *testing.T, file, body string, whiteouts ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "etc/", Mode: 0o755}))
	must(tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: file, Mode: 0o644, Size: int64(len(body))}))
	_, err := tw.Write([]byte(body))
	must(err)
	for _, w := range whiteouts {
		must(tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: w}))
	}
	must(tw.Close())
	return buf.Bytes()
}

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// storeImage reads an image of the store through the OCI layout.
func storeImage(t *testing.T, dir, digest string) v1.Image {
	t.Helper()
	lp, err := layout.FromPath(filepath.Join(dir, "layout"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := v1.NewHash(digest)
	if err != nil {
		t.Fatal(err)
	}
	img, err := lp.Image(h)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// checkImage reads each blob of an image and compares it with its digest,
// its size and its diff ID.
func checkImage(img v1.Image) error {
	raw, err := img.RawManifest()
	if err != nil {
		return err
	}
	mf, err := img.Manifest()
	if err != nil {
		return err
	}
	if d, err := img.Digest(); err != nil || d.String() != sha(raw) {
		return fmt.Errorf("manifest digest %v, %v", d, err)
	}
	rawCfg, err := img.RawConfigFile()
	if err != nil {
		return err
	}
	if sha(rawCfg) != mf.Config.Digest.String() || int64(len(rawCfg)) != mf.Config.Size {
		return fmt.Errorf("config does not agree with %+v", mf.Config)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return err
	}
	ls, err := img.Layers()
	if err != nil {
		return err
	}
	if len(ls) != len(mf.Layers) || len(ls) != len(cfg.RootFS.DiffIDs) {
		return fmt.Errorf("%d layers, %d descriptors, %d diff IDs", len(ls), len(mf.Layers), len(cfg.RootFS.DiffIDs))
	}
	for i, l := range ls {
		for _, compressed := range []bool{true, false} {
			open, want := l.Compressed, mf.Layers[i].Digest
			if !compressed {
				open, want = l.Uncompressed, cfg.RootFS.DiffIDs[i]
			}
			rc, err := open()
			if err != nil {
				return err
			}
			h := sha256.New()
			n, err := io.Copy(h, rc)
			rc.Close()
			if err != nil {
				return fmt.Errorf("layer %d: %w", i, err)
			}
			if got := "sha256:" + hex.EncodeToString(h.Sum(nil)); got != want.String() {
				return fmt.Errorf("layer %d (compressed %v): digest %s, want %s", i, compressed, got, want)
			}
			if compressed && n != mf.Layers[i].Size {
				return fmt.Errorf("layer %d: size %d, want %d", i, n, mf.Layers[i].Size)
			}
		}
	}
	return nil
}

func TestCommit(t *testing.T) {
	s, _, dir := openStore(t)
	ctx := context.Background()
	baseImg, files := randomBase(t, 2)
	base := pullLayout(t, s, map[string]v1.Image{"base": baseImg}, "base")
	if base.Ref == "" {
		t.Fatal("no base reference")
	}
	layer := layerTar(t, "etc/saved.txt", "saved", ".wh."+files[0])
	var lines []string
	tmpl, err := s.Commit(ctx, CommitOptions{
		Base:      base.ID,
		Ref:       "my-template:1",
		Layer:     bytes.NewReader(layer),
		Labels:    map[string]string{"keep": "new", "io.sandpit.test": "1"},
		CreatedBy: "sandpit template save test",
	}, func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if tmpl.Ref != "docker.io/library/my-template:1" || !slices.Equal(tmpl.Refs, []string{tmpl.Ref}) {
		t.Errorf("refs = %q %q", tmpl.Ref, tmpl.Refs)
	}
	if tmpl.Digest == base.Digest || tmpl.ID != strings.TrimPrefix(tmpl.Digest, "sha256:")[:12] {
		t.Errorf("digest = %s, id = %s", tmpl.Digest, tmpl.ID)
	}
	wantLabels := map[string]string{
		LabelAgentName: "my-agent", LabelSaveExclude: `["~/.cache"]`, "keep": "new", "io.sandpit.test": "1",
		LabelBaseDigest: base.Digest, LabelBaseName: base.Ref,
	}
	if !mapsEqual(tmpl.Config.Labels, wantLabels) {
		t.Errorf("labels = %v, want %v", tmpl.Config.Labels, wantLabels)
	}
	if !slices.Equal(tmpl.Config.Cmd, []string{"bash"}) {
		t.Errorf("cmd = %q", tmpl.Config.Cmd)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"saving docker.io/library/my-template:1 from template " + base.ID, "wrote the layer", "unpacking 3 layers", "saved docker.io/library/my-template:1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("progress has no %q:\n%s", want, joined)
		}
	}

	// The root file system has the base files, the new file, and not the
	// file of the whiteout.
	if _, err := os.Lstat(filepath.Join(tmpl.RootfsDir, files[0])); !os.IsNotExist(err) {
		t.Errorf("the file of the whiteout is in the root file system: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(tmpl.RootfsDir, files[1])); err != nil {
		t.Errorf("a base file is not in the root file system: %v", err)
	}
	if got := readFile(t, filepath.Join(tmpl.RootfsDir, "etc", "saved.txt")); got != "saved" {
		t.Errorf("saved.txt = %q", got)
	}

	// The manifest, the config and the layer.
	img := storeImage(t, dir, tmpl.Digest)
	if err := checkImage(img); err != nil {
		t.Fatalf("the image is not valid: %v", err)
	}
	mf, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	bmf, _ := baseImg.Manifest()
	if mf.MediaType != types.OCIManifestSchema1 || mf.Config.MediaType != types.OCIConfigJSON || len(mf.Layers) != 3 {
		t.Fatalf("manifest = %+v", mf)
	}
	for i, l := range mf.Layers[:2] {
		if l.Digest != bmf.Layers[i].Digest || l.Size != bmf.Layers[i].Size || l.MediaType != types.OCILayer {
			t.Errorf("layer %d = %+v, base %+v", i, l, bmf.Layers[i])
		}
	}
	if mf.Layers[2].MediaType != types.OCILayer {
		t.Errorf("new layer media type = %s", mf.Layers[2].MediaType)
	}
	if mf.Annotations[LabelBaseDigest] != base.Digest || mf.Annotations[LabelBaseName] != base.Ref {
		t.Errorf("annotations = %v", mf.Annotations)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	bcfg, _ := baseImg.ConfigFile()
	wantIDs := append(slices.Clone(bcfg.RootFS.DiffIDs), mustHash(t, sha(layer)))
	if !slices.Equal(cfg.RootFS.DiffIDs, wantIDs) {
		t.Errorf("diff IDs = %v, want %v", cfg.RootFS.DiffIDs, wantIDs)
	}
	if len(cfg.History) != len(bcfg.History)+1 || cfg.History[len(cfg.History)-1].CreatedBy != "sandpit template save test" {
		t.Errorf("history = %+v", cfg.History)
	}
	if cfg.Created.IsZero() || !mapsEqual(cfg.Config.Labels, wantLabels) {
		t.Errorf("config = %+v", cfg)
	}

	// The record lists all blobs, and the store opens again with it.
	s2, err := Open(dir, &testUnpacker{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s2.Get("my-template:1")
	if err != nil || got.Digest != tmpl.Digest || got.RootfsDir != tmpl.RootfsDir || !mapsEqual(got.Config.Labels, wantLabels) {
		t.Fatalf("reopened Get = %+v, %v", got, err)
	}
	var idx v1.IndexManifest
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "layout", "index.json"))), &idx); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range idx.Manifests {
		found = found || (d.Digest.String() == tmpl.Digest && d.Annotations[annotationRefName] == tmpl.Ref)
	}
	if !found {
		t.Errorf("the layout index has no entry of the new template: %+v", idx.Manifests)
	}

	// The base goes; the new template keeps its layers. GC keeps the
	// blobs of a template that a sandbox uses.
	if err := s2.Remove(base.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.GC(func(d string) bool { return d == tmpl.Digest }); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Get(base.Digest); !errors.Is(err, ErrNotFound) {
		t.Errorf("the base stays: %v", err)
	}
	if err := checkImage(storeImage(t, dir, tmpl.Digest)); err != nil {
		t.Fatalf("after the base removal, the image is not valid: %v", err)
	}
	b := &fakeBuilder{}
	withDisk, err := s2.EnsureDisk(ctx, tmpl.ID, b, nil)
	if err != nil || withDisk.BaseDisk == "" || len(b.layers) != 1 || len(b.layers[0]) != 3 {
		t.Fatalf("EnsureDisk after the base removal = %+v, %v (layers %v)", withDisk, err, b.layers)
	}
	if err := os.RemoveAll(withDisk.RootfsDir); err != nil {
		t.Fatal(err)
	}
	s3, err := Open(dir, &testUnpacker{})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s3.EnsureRootfs(ctx, tmpl.ID, nil)
	if err != nil || readFile(t, filepath.Join(again.RootfsDir, "etc", "saved.txt")) != "saved" {
		t.Errorf("EnsureRootfs after the base removal = %+v, %v", again, err)
	}
}

func mustHash(t *testing.T, s string) v1.Hash {
	t.Helper()
	h, err := v1.NewHash(s)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// TestCommitDangling checks that a reference moves to the new template, as
// on a pull, and that dropDangling removes the old template when no sandbox
// uses it.
func TestCommitDangling(t *testing.T) {
	s, _, dir := openStore(t)
	ctx := context.Background()
	baseImg, _ := randomBase(t, 1)
	base := pullLayout(t, s, map[string]v1.Image{"base": baseImg}, "base")
	var mu sync.Mutex
	used := map[string]bool{}
	inUse := func(d string) bool {
		mu.Lock()
		defer mu.Unlock()
		return used[d]
	}
	s.SetInUse(inUse)
	commit := func(body string) *Template {
		t.Helper()
		tmpl, err := s.Commit(ctx, CommitOptions{Base: base.Digest, Ref: "docker.io/me/saved", Layer: bytes.NewReader(layerTar(t, "etc/f", body))}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return tmpl
	}
	t1 := commit("one")
	if t1.Ref != "docker.io/me/saved:latest" {
		t.Errorf("ref = %q", t1.Ref)
	}
	// No sandbox uses t1: the second commit removes it.
	t2 := commit("two")
	if _, err := s.Get(t1.Digest); !errors.Is(err, ErrNotFound) {
		t.Errorf("the old template stays: %v", err)
	}
	if _, err := os.Stat(t1.RootfsDir); !os.IsNotExist(err) {
		t.Errorf("the old root file system stays: %v", err)
	}
	// A sandbox uses t2: it stays with no reference.
	mu.Lock()
	used[t2.Digest] = true
	mu.Unlock()
	t3 := commit("three")
	old, err := s.Get(t2.Digest)
	if err != nil || len(old.Refs) != 0 || !strings.Contains(old.Ref, "@sha256:") {
		t.Fatalf("the used template = %+v, %v", old, err)
	}
	mu.Lock()
	used[t2.Digest] = false
	mu.Unlock()
	if _, err := s.PruneDangling(inUse); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(t2.Digest); !errors.Is(err, ErrNotFound) {
		t.Errorf("PruneDangling kept the old template: %v", err)
	}
	for _, tp := range []*Template{base, t3} {
		if _, err := s.Get(tp.Digest); err != nil {
			t.Errorf("template %s: %v", tp.Ref, err)
		}
	}
	if err := checkImage(storeImage(t, dir, t3.Digest)); err != nil {
		t.Errorf("t3 is not valid: %v", err)
	}
	// The base keeps its reference when the commit goes to another one.
	if b, _ := s.Get(base.Digest); len(b.Refs) != 1 {
		t.Errorf("base refs = %q", b.Refs)
	}
}

// TestCommitDisk checks a commit with only a base disk, and that the disk
// comes before the record.
func TestCommitDisk(t *testing.T) {
	s, u, dir := openStore(t)
	ctx := context.Background()
	baseImg, _ := randomBase(t, 2)
	base := pullLayout(t, s, map[string]v1.Image{"base": baseImg}, "base")
	calls := u.calls.Load()
	var during error
	b := &fakeBuilder{after: func(dst string) error {
		name := filepath.Base(dst)
		_, during = s.Get(name[:64])
		return nil
	}}
	tmpl, err := s.Commit(ctx, CommitOptions{
		Base: base.ID, Ref: "disk-only:2", Layer: bytes.NewReader(layerTar(t, "etc/d", "d")),
		Artefacts: PullOptions{NoRootfs: true, Disk: b},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(during, ErrNotFound) {
		t.Errorf("the record was there during the disk build: %v", during)
	}
	if tmpl.RootfsDir != "" || tmpl.BaseDisk != filepath.Join(dir, "disks", hexOf(tmpl.Digest)+".ext4") {
		t.Errorf("artefacts = %q, %q", tmpl.RootfsDir, tmpl.BaseDisk)
	}
	if u.calls.Load() != calls {
		t.Error("a commit with no root file system unpacked layers")
	}
	if len(b.layers) != 1 || len(b.layers[0]) != 3 || b.layers[0][2].MediaType != string(types.OCILayer) {
		t.Errorf("builder layers = %+v", b.layers)
	}
	// Both artefacts: the root file system first, then the disk.
	b2 := &fakeBuilder{}
	both, err := s.Commit(ctx, CommitOptions{
		Base: base.ID, Ref: "both:1", Layer: bytes.NewReader(layerTar(t, "etc/e", "e")),
		Artefacts: PullOptions{Disk: b2},
	}, nil)
	if err != nil || both.RootfsDir == "" || both.BaseDisk == "" || b2.count() != 1 {
		t.Errorf("commit with both artefacts = %+v, %v", both, err)
	}
}

// failUnpacker fails each unpack.
type failUnpacker struct{}

func (failUnpacker) UnpackLayers(context.Context, []string, string) error {
	return errors.New("unpack failed")
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("the exporter failed") }

func TestCommitErrors(t *testing.T) {
	s, u, dir := openStore(t)
	ctx := context.Background()
	baseImg, _ := randomBase(t, 1)
	base := pullLayout(t, s, map[string]v1.Image{"base": baseImg}, "base")
	layer := func() io.Reader { return bytes.NewReader(layerTar(t, "etc/x", "x")) }
	tests := []struct {
		name string
		o    CommitOptions
	}{
		{"oci layout", CommitOptions{Base: base.ID, Ref: "oci-layout:/tmp/x", Layer: layer()}},
		{"docker archive", CommitOptions{Base: base.ID, Ref: "docker-archive:/tmp/x.tar", Layer: layer()}},
		{"digest", CommitOptions{Base: base.ID, Ref: "x@sha256:" + strings.Repeat("a", 64), Layer: layer()}},
		{"bad reference", CommitOptions{Base: base.ID, Ref: "UPPER/case", Layer: layer()}},
		{"empty reference", CommitOptions{Base: base.ID, Layer: layer()}},
		{"no layer", CommitOptions{Base: base.ID, Ref: "x:1"}},
		{"no disk builder", CommitOptions{Base: base.ID, Ref: "x:1", Layer: layer(), Artefacts: PullOptions{NoRootfs: true}}},
		{"empty label key", CommitOptions{Base: base.ID, Ref: "x:1", Layer: layer(), Labels: map[string]string{"": "v"}}},
		{"unknown base", CommitOptions{Base: "nope", Ref: "x:1", Layer: layer()}},
		{"layer error", CommitOptions{Base: base.ID, Ref: "x:1", Layer: errReader{}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.Commit(ctx, tc.o, nil); err == nil {
				t.Error("no error")
			}
		})
	}
	if _, err := s.Commit(ctx, CommitOptions{Base: "nope", Ref: "x:1", Layer: layer()}, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown base: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Commit(cctx, CommitOptions{Base: base.ID, Ref: "x:1", Layer: layer()}, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	if got := s.List(); len(got) != 1 {
		t.Errorf("templates after the errors = %d", len(got))
	}
	if _, err := s.Get("x:1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a failed commit left a record: %v", err)
	}
	// No temporary file stays.
	entries, _ := os.ReadDir(filepath.Join(dir, "layout", "blobs", "sha256"))
	for _, e := range entries {
		if strings.Contains(e.Name(), tmpSuffix) {
			t.Errorf("temporary file %s stays", e.Name())
		}
	}
	// A failed unpack leaves no record and no root file system.
	s.impl.u = failUnpacker{}
	if _, err := s.Commit(ctx, CommitOptions{Base: base.ID, Ref: "x:1", Layer: layer()}, nil); err == nil || !strings.Contains(err.Error(), "unpack failed") {
		t.Errorf("failed unpack: %v", err)
	}
	s.impl.u = u
	if _, err := s.Get("x:1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a failed unpack left a record: %v", err)
	}
	if rootfs, _ := os.ReadDir(filepath.Join(dir, "rootfs")); len(rootfs) != 1 {
		t.Errorf("root file systems = %d, want only the base", len(rootfs))
	}
	// GC removes the blobs of the failed commits.
	if _, err := s.GC(func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if err := checkImage(storeImage(t, dir, base.Digest)); err != nil {
		t.Errorf("the base is not valid after GC: %v", err)
	}
	entries, _ = os.ReadDir(filepath.Join(dir, "layout", "blobs", "sha256"))
	bmf, _ := baseImg.Manifest()
	if len(entries) != 2+len(bmf.Layers) {
		t.Errorf("blobs after GC = %d, want %d", len(entries), 2+len(bmf.Layers))
	}
}

// TestCommitNoBlobLock checks that a removal and a GC do not wait for the
// layer of a commit, and that GC keeps the temporary file of the layer.
func TestCommitNoBlobLock(t *testing.T) {
	s, _, dir := openStore(t)
	baseImg, _ := randomBase(t, 1)
	base := pullLayout(t, s, map[string]v1.Image{"base": baseImg}, "base")
	otherImg, _ := randomBase(t, 1)
	other := pullLayout(t, s, map[string]v1.Image{"other": otherImg}, "other")

	layer := layerTar(t, "etc/saved.txt", "saved")
	pr, pw := io.Pipe()
	defer pw.Close()
	type result struct {
		t   *Template
		err error
	}
	done := make(chan result, 1)
	writing := make(chan struct{})
	var once sync.Once
	go func() {
		tmpl, err := s.Commit(context.Background(), CommitOptions{Base: base.ID, Ref: "my-template:1", Layer: pr}, func(l string) {
			if l == "writing the layer" {
				once.Do(func() { close(writing) })
			}
		})
		done <- result{tmpl, err}
	}()
	<-writing
	// The first half of the layer: the temporary file exists.
	if _, err := pw.Write(layer[:len(layer)/2]); err != nil {
		t.Fatal(err)
	}

	ops := make(chan error, 1)
	go func() {
		if err := s.Remove(other.ID, nil); err != nil {
			ops <- err
			return
		}
		_, err := s.GC(func(string) bool { return true })
		ops <- err
	}()
	select {
	case err := <-ops:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		pw.CloseWithError(errors.New("the test stopped the layer"))
		t.Fatal("the removal and the GC waited for the layer of the commit")
	}
	tmps := 0
	entries, _ := os.ReadDir(filepath.Join(dir, "layout", "blobs", "sha256"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), layerTmpPrefix) {
			tmps++
		}
	}
	if tmps != 1 {
		t.Errorf("temporary layer files after GC = %d, want 1", tmps)
	}

	if _, err := pw.Write(layer[len(layer)/2:]); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	res := <-done
	if res.err != nil {
		t.Fatal(res.err)
	}
	if err := checkImage(storeImage(t, dir, res.t.Digest)); err != nil {
		t.Errorf("the saved image is not valid: %v", err)
	}
	if _, err := s.Get(other.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the removed template stays: %v", err)
	}
}

// TestCommitBusyDigest checks that a commit does not wait for the digest
// lock while it holds the blob lock.
func TestCommitBusyDigest(t *testing.T) {
	s, _, _ := openStore(t)
	unlock, ok := s.impl.tryLockDigest("sha256:x")
	if !ok {
		t.Fatal("tryLockDigest failed on a free digest")
	}
	if _, ok := s.impl.tryLockDigest("sha256:x"); ok {
		t.Fatal("tryLockDigest got a held lock")
	}
	unlock()
	unlock() // a second call does nothing
	unlock2, ok := s.impl.tryLockDigest("sha256:x")
	if !ok {
		t.Fatal("tryLockDigest failed after the unlock")
	}
	unlock2()
	ctx := context.Background()
	done, err := s.impl.lockDigest(ctx, "sha256:x")
	if err != nil {
		t.Fatal(err)
	}
	done()
}
