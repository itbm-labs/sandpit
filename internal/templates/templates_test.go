package templates

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/itbm/sandpit/internal/templates/unpack"
)

// testUnpacker unpacks with package unpack and counts the calls.
type testUnpacker struct {
	calls atomic.Int64
	delay time.Duration
}

func (u *testUnpacker) UnpackLayers(ctx context.Context, layers []string, dst string) error {
	u.calls.Add(int64(len(layers)))
	if u.delay > 0 {
		time.Sleep(u.delay)
	}
	return unpack.Layers(ctx, layers, dst, unpack.Options{SkipDevices: true})
}

func tarLayer(t *testing.T, files map[string]string) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, n := range sortedKeys(files) {
		body := files[n]
		if strings.HasSuffix(n, "/") {
			tw.WriteHeader(&tar.Header{Name: n, Typeflag: tar.TypeDir, Mode: 0o755})
			continue
		}
		tw.WriteHeader(&tar.Header{Name: n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))})
		tw.Write([]byte(body))
	}
	tw.Close()
	b := buf.Bytes()
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(b)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func sortedKeys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// testImage makes an image with one layer for each map.
func testImage(t *testing.T, arch string, labels map[string]string, layers ...map[string]string) v1.Image {
	t.Helper()
	img := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS = "linux"
	cfg.Architecture = arch
	cfg.Config.User = "agent"
	cfg.Config.WorkingDir = "/home/agent/workspace"
	cfg.Config.Env = []string{"PATH=/usr/bin:/bin"}
	cfg.Config.Cmd = []string{"bash"}
	cfg.Config.Labels = labels
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, files := range layers {
		img, err = mutate.AppendLayers(img, tarLayer(t, files))
		if err != nil {
			t.Fatal(err)
		}
	}
	return img
}

func writeLayout(t *testing.T, dir string, imgs map[string]v1.Image) {
	t.Helper()
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	for tag, img := range imgs {
		if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{annotationRefName: tag})); err != nil {
			t.Fatal(err)
		}
	}
}

func openStore(t *testing.T) (*Store, *testUnpacker, string) {
	t.Helper()
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	dir := filepath.Join(t.TempDir(), "templates")
	u := &testUnpacker{}
	s, err := Open(dir, u)
	if err != nil {
		t.Fatal(err)
	}
	return s, u, dir
}

func digestOf(t *testing.T, img v1.Image) string {
	t.Helper()
	h, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return h.String()
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseSource(t *testing.T) {
	dig := "sha256:" + strings.Repeat("a", 64)
	tests := []struct{ in, want string }{
		{"ubuntu", "docker.io/library/ubuntu:latest"},
		{"ubuntu:24.04", "docker.io/library/ubuntu:24.04"},
		{"docker.io/ubuntu", "docker.io/library/ubuntu:latest"},
		{"index.docker.io/library/ubuntu:latest", "docker.io/library/ubuntu:latest"},
		{"docker.io/library/ubuntu:latest", "docker.io/library/ubuntu:latest"},
		{"ghcr.io/sandpit/claude-code:1", "ghcr.io/sandpit/claude-code:1"},
		{"localhost:5000/x", "localhost:5000/x:latest"},
		{"ubuntu@" + dig, "docker.io/library/ubuntu@" + dig},
		{"ubuntu:22.04@" + dig, "docker.io/library/ubuntu@" + dig},
		{"oci-layout:/tmp/x", "oci-layout:/tmp/x"},
		{"oci-layout:/tmp/x/../y:v1", "oci-layout:/tmp/y:v1"},
		{"docker-archive:/tmp/a.tar", "docker-archive:/tmp/a.tar"},
	}
	for _, tc := range tests {
		got, err := NormaliseRef(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("NormaliseRef(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "UPPER/case", "oci-layout:relative/path", "docker-archive:", "a b"} {
		if _, err := NormaliseRef(bad); err == nil {
			t.Errorf("NormaliseRef(%q): no error", bad)
		}
	}
}

func TestPullLayout(t *testing.T) {
	s, u, dir := openStore(t)
	img := testImage(t, runtime.GOARCH, map[string]string{LabelAgentName: "claude"},
		map[string]string{"etc/": "", "etc/os-release": "test", "gone": "x"},
		map[string]string{".wh.gone": "", "bin/": "", "bin/tool": "t"},
	)
	other := testImage(t, runtime.GOARCH, nil, map[string]string{"other": "o"})
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, map[string]v1.Image{"v1": img, "docker.io/library/other:v2": other})

	var lines []string
	tmpl, err := s.Pull(context.Background(), "oci-layout:"+src+":v1", func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	d := digestOf(t, img)
	if tmpl.Digest != d || tmpl.ID != strings.TrimPrefix(d, "sha256:")[:12] {
		t.Errorf("digest %s id %s, want %s", tmpl.Digest, tmpl.ID, d)
	}
	if tmpl.Ref != "oci-layout:"+src+":v1" || len(tmpl.Refs) != 1 {
		t.Errorf("ref %q refs %q", tmpl.Ref, tmpl.Refs)
	}
	if tmpl.Config.User != "agent" || tmpl.Config.Workdir != "/home/agent/workspace" || tmpl.Config.Labels[LabelAgentName] != "claude" {
		t.Errorf("config = %+v", tmpl.Config)
	}
	if tmpl.RootfsDir != filepath.Join(dir, "rootfs", strings.TrimPrefix(d, "sha256:")) {
		t.Errorf("rootfs dir = %s", tmpl.RootfsDir)
	}
	if got := readFile(t, filepath.Join(tmpl.RootfsDir, "etc/os-release")); got != "test" {
		t.Errorf("os-release = %q", got)
	}
	if _, err := os.Stat(filepath.Join(tmpl.RootfsDir, "gone")); err == nil {
		t.Error("whiteout not applied")
	}
	if tmpl.SizeBytes <= 0 || s.Usage() <= tmpl.SizeBytes {
		t.Errorf("size %d usage %d", tmpl.SizeBytes, s.Usage())
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"pulling oci-layout:", "copying layer 1/2", "unpacking layer 1/2", "unpacking layer 2/2", "pulled "} {
		if !strings.Contains(joined, want) {
			t.Errorf("progress has no %q:\n%s", want, joined)
		}
	}
	if u.calls.Load() != 2 {
		t.Errorf("unpack calls = %d", u.calls.Load())
	}
	// The blobs are in the layout of the store.
	mf, _ := img.Manifest()
	for _, l := range mf.Layers {
		if _, err := os.Stat(filepath.Join(dir, "layout", "blobs", "sha256", l.Digest.Hex)); err != nil {
			t.Errorf("layer blob: %v", err)
		}
	}
	if _, err := layout.ImageIndexFromPath(filepath.Join(dir, "layout")); err != nil {
		t.Errorf("store layout: %v", err)
	}

	// Get by ID, digest, hex, and reference.
	for _, key := range []string{tmpl.ID, d, strings.TrimPrefix(d, "sha256:"), "oci-layout:" + src + ":v1"} {
		got, err := s.Get(key)
		if err != nil || got.Digest != d {
			t.Errorf("Get(%q) = %v, %v", key, got, err)
		}
	}
	if _, err := s.Get("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get(nope) error = %v", err)
	}

	// Pull of the same digest with another reference adds the reference
	// and does not unpack again.
	tag2 := filepath.Join(t.TempDir(), "layout2")
	writeLayout(t, tag2, map[string]v1.Image{"x": img})
	t2, err := s.Pull(context.Background(), "oci-layout:"+tag2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if t2.Digest != d || len(t2.Refs) != 2 || u.calls.Load() != 2 {
		t.Errorf("second pull: refs %q calls %d", t2.Refs, u.calls.Load())
	}

	// A tag with a full reference name matches by its tag.
	t3, err := s.Pull(context.Background(), "oci-layout:"+src+":v2", nil)
	if err != nil {
		t.Fatal(err)
	}
	if t3.Digest != digestOf(t, other) {
		t.Errorf("v2 digest %s", t3.Digest)
	}
	if got := s.List(); len(got) != 2 || got[0].Digest != t3.Digest {
		t.Errorf("List = %d templates", len(got))
	}

	// Errors: no tag with several images, unknown tag.
	if _, err := s.Pull(context.Background(), "oci-layout:"+src, nil); err == nil || !strings.Contains(err.Error(), "add a tag") {
		t.Errorf("pull without tag: %v", err)
	}
	if _, err := s.Pull(context.Background(), "oci-layout:"+src+":nope", nil); err == nil {
		t.Error("pull of unknown tag: no error")
	}

	// The store opens again with the same templates.
	s2, err := Open(dir, u)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s2.Get("oci-layout:" + tag2); err != nil || got.Digest != d || len(got.Refs) != 2 {
		t.Errorf("reopened Get = %v, %v", got, err)
	}
}

func TestPullLayoutIndex(t *testing.T) {
	s, _, _ := openStore(t)
	mine := testImage(t, runtime.GOARCH, nil, map[string]string{"mine": "1"})
	foreign := testImage(t, "s390x", nil, map[string]string{"foreign": "1"})
	if runtime.GOARCH == "s390x" {
		foreign = testImage(t, "amd64", nil, map[string]string{"foreign": "1"})
	}
	idx := mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{Add: foreign, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "s390x"}}},
		mutate.IndexAddendum{Add: mine, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: runtime.GOARCH}}},
	)
	src := filepath.Join(t.TempDir(), "layout")
	lp, err := layout.Write(src, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendIndex(idx, layout.WithAnnotations(map[string]string{annotationRefName: "multi"})); err != nil {
		t.Fatal(err)
	}
	tmpl, err := s.Pull(context.Background(), "oci-layout:"+src+":multi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if tmpl.Digest != digestOf(t, mine) {
		t.Errorf("picked %s, want the image for %s", tmpl.Digest, runtime.GOARCH)
	}

	// A single image for another architecture fails.
	src2 := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src2, map[string]v1.Image{"x": foreign})
	if _, err := s.Pull(context.Background(), "oci-layout:"+src2, nil); err == nil || !strings.Contains(err.Error(), "this host needs") {
		t.Errorf("foreign pull error = %v", err)
	}
}

func TestPullDockerArchive(t *testing.T) {
	s, _, _ := openStore(t)
	img := testImage(t, runtime.GOARCH, nil, map[string]string{"hello": "world"})
	p := filepath.Join(t.TempDir(), "img.tar")
	if err := tarball.WriteToFile(p, name.MustParseReference("example.com/test:1"), img); err != nil {
		t.Fatal(err)
	}
	tmpl, err := s.Pull(context.Background(), "docker-archive:"+p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(tmpl.RootfsDir, "hello")); got != "world" {
		t.Errorf("hello = %q", got)
	}
	// The store records the RepoTags of the archive, not its path, so that
	// "sandpit template build -t TAG" can use a temporary archive.
	if tmpl.Ref != "example.com/test:1" {
		t.Errorf("ref = %q, want the archive tag", tmpl.Ref)
	}
	got, err := s.Get("example.com/test:1")
	if err != nil || got.Digest != tmpl.Digest {
		t.Errorf("Get by tag = %v, %v", got, err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("example.com/test:1"); err != nil {
		t.Errorf("Get after the archive is gone: %v", err)
	}
}

// testRegistry starts an in-memory registry and returns its host.
func testRegistry(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func push(t *testing.T, ref string, img v1.Image) {
	t.Helper()
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
}

func TestPullRegistryAndMove(t *testing.T) {
	s, _, _ := openStore(t)
	host := testRegistry(t)
	ref := host + "/test/img:1"
	img1 := testImage(t, runtime.GOARCH, nil, map[string]string{"v": "1"})
	img2 := testImage(t, runtime.GOARCH, nil, map[string]string{"v": "2"})
	img3 := testImage(t, runtime.GOARCH, nil, map[string]string{"v": "3"})
	push(t, ref, img1)
	push(t, host+"/test/img:keep", img1)

	t1, err := s.Pull(context.Background(), host+"/test/img:1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if t1.Ref != ref {
		t.Errorf("ref = %q", t1.Ref)
	}
	if _, err := s.Pull(context.Background(), host+"/test/img:keep", nil); err != nil {
		t.Fatal(err)
	}

	// The tag moves to img2. img1 keeps its other reference.
	push(t, ref, img2)
	t2, err := s.Pull(context.Background(), ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ref); got == nil || got.Digest != t2.Digest {
		t.Errorf("Get(ref) = %v", got)
	}
	old, err := s.Get(t1.ID)
	if err != nil || len(old.Refs) != 1 || old.Ref != host+"/test/img:keep" {
		t.Fatalf("old template = %+v, %v", old, err)
	}

	// With no in-use function, a template with no reference stays until GC.
	push(t, ref, img3)
	t3, err := s.Pull(context.Background(), ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	dangling, err := s.Get(t2.ID)
	if err != nil || len(dangling.Refs) != 0 || !strings.HasSuffix(dangling.Ref, "@"+t2.Digest) {
		t.Fatalf("dangling template = %+v, %v", dangling, err)
	}

	// With an in-use function, an unused old template goes at once, and a
	// used one stays.
	s.SetInUse(func(d string) bool { return d == t3.Digest })
	push(t, ref, img1)
	if _, err := s.Pull(context.Background(), ref, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(t3.ID); err != nil || len(got.Refs) != 0 {
		t.Errorf("used template = %+v, %v", got, err)
	}
	push(t, ref, img2)
	if _, err := s.Pull(context.Background(), ref, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(t1.ID); err != nil || len(got.Refs) != 1 {
		t.Errorf("img1 = %+v, %v", got, err)
	}

	// Pull by digest.
	byDigest := host + "/test/img@" + t1.Digest
	if got, err := s.Pull(context.Background(), byDigest, nil); err != nil || got.Digest != t1.Digest {
		t.Errorf("pull by digest = %v, %v", got, err)
	}
	if got, err := s.Get(host + "/test/other@" + t1.Digest); err != nil || got.Digest != t1.Digest {
		t.Errorf("Get by digest reference = %v, %v", got, err)
	}

	// An unknown tag fails.
	if _, err := s.Pull(context.Background(), host+"/test/img:nope", nil); err == nil {
		t.Error("pull of unknown tag: no error")
	}
}

func TestConcurrentPull(t *testing.T) {
	s, u, _ := openStore(t)
	u.delay = 200 * time.Millisecond
	host := testRegistry(t)
	ref := host + "/test/img:1"
	push(t, ref, testImage(t, runtime.GOARCH, nil, map[string]string{"a": "1"}, map[string]string{"b": "2"}))

	var wg sync.WaitGroup
	var ids sync.Map
	var mu sync.Mutex
	var lines []string
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tmpl, err := s.Pull(context.Background(), ref, func(l string) {
				mu.Lock()
				lines = append(lines, l)
				mu.Unlock()
			})
			if err != nil {
				t.Error(err)
				return
			}
			ids.Store(i, tmpl.ID)
		}()
	}
	wg.Wait()
	if n := u.calls.Load(); n != 2 {
		t.Errorf("unpack calls = %d, want 2 (one pull)", n)
	}
	var first string
	ids.Range(func(_, v any) bool {
		if first == "" {
			first = v.(string)
		}
		if v.(string) != first {
			t.Errorf("different IDs %s and %s", first, v)
		}
		return true
	})

	// A canceled waiter does not cancel the pull of the others.
	s2, u2, _ := openStore(t)
	u2.delay = 300 * time.Millisecond
	push(t, host+"/test/img:2", testImage(t, runtime.GOARCH, nil, map[string]string{"c": "3"}))
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 2)
	go func() {
		_, err := s2.Pull(ctx, host+"/test/img:2", nil)
		errc <- err
	}()
	go func() {
		_, err := s2.Pull(context.Background(), host+"/test/img:2", nil)
		errc <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	var got []error
	got = append(got, <-errc, <-errc)
	nils := 0
	for _, err := range got {
		if err == nil {
			nils++
		} else if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v", err)
		}
	}
	if nils != 1 {
		t.Errorf("results = %v, want one success", got)
	}

	// A pull with a canceled context returns and leaves no partial root
	// file system.
	s3, u3, dir3 := openStore(t)
	u3.delay = 300 * time.Millisecond
	ctx3, cancel3 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel3()
	if _, err := s3.Pull(ctx3, host+"/test/img:2", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v", err)
	}
	waitFor(t, func() bool {
		entries, _ := os.ReadDir(filepath.Join(dir3, "rootfs"))
		return len(entries) == 0
	})
	if len(s3.List()) != 0 {
		t.Error("canceled pull left a template")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRemoveAndGC(t *testing.T) {
	s, _, dir := openStore(t)
	src := filepath.Join(t.TempDir(), "layout")
	a := testImage(t, runtime.GOARCH, nil, map[string]string{"shared/": "", "a": "1"})
	b := testImage(t, runtime.GOARCH, nil, map[string]string{"b": strings.Repeat("b", 10000)})
	writeLayout(t, src, map[string]v1.Image{"a": a, "b": b, "a2": a})
	ta, err := s.Pull(context.Background(), "oci-layout:"+src+":a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pull(context.Background(), "oci-layout:"+src+":a2", nil); err != nil {
		t.Fatal(err)
	}
	tb, err := s.Pull(context.Background(), "oci-layout:"+src+":b", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Remove by one of two references only removes that reference.
	if err := s.Remove("oci-layout:"+src+":a2", func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ta.ID); err != nil || len(got.Refs) != 1 {
		t.Fatalf("after untag: %+v, %v", got, err)
	}
	// A used template is not removed.
	inUseA := func(d string) bool { return d == ta.Digest }
	if err := s.Remove(ta.ID, inUseA); !errors.Is(err, ErrInUse) {
		t.Fatalf("Remove used = %v", err)
	}
	if err := s.Remove("missing", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Remove missing = %v", err)
	}
	if err := s.Remove(tb.Digest, inUseA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tb.RootfsDir); !os.IsNotExist(err) {
		t.Errorf("rootfs of b still exists: %v", err)
	}
	mf, _ := b.Manifest()
	if _, err := os.Stat(filepath.Join(dir, "layout", "blobs", "sha256", mf.Layers[0].Digest.Hex)); !os.IsNotExist(err) {
		t.Errorf("layer blob of b still exists: %v", err)
	}

	// Stale files from a crash.
	os.MkdirAll(filepath.Join(dir, "rootfs", strings.Repeat("c", 64)+".tmp", "x"), 0o755)
	os.WriteFile(filepath.Join(dir, "layout", "blobs", "sha256", "orphan"), []byte("123"), 0o600)

	freed, err := s.GC(inUseA)
	if err != nil {
		t.Fatal(err)
	}
	if freed < 3 {
		t.Errorf("freed = %d", freed)
	}
	if _, err := os.Stat(filepath.Join(dir, "rootfs", strings.Repeat("c", 64)+".tmp")); !os.IsNotExist(err) {
		t.Error("stale tmp folder stays")
	}
	if _, err := s.Get(ta.ID); err != nil {
		t.Errorf("used template removed: %v", err)
	}
	freed, err = s.GC(func(string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	if freed <= 0 || len(s.List()) != 0 {
		t.Errorf("freed %d, %d templates", freed, len(s.List()))
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "layout", "blobs", "sha256"))
	if len(entries) != 0 {
		t.Errorf("%d blobs stay", len(entries))
	}
	entries, _ = os.ReadDir(filepath.Join(dir, "rootfs"))
	if len(entries) != 0 {
		t.Errorf("%d root file systems stay", len(entries))
	}
}

func TestCrashLeftovers(t *testing.T) {
	_, u, dir := openStore(t)
	// A record whose root file system is missing is dropped at open.
	h := strings.Repeat("d", 64)
	idx := fmt.Sprintf(`{"version":1,"templates":[{"id":"dddddddddddd","ref":"x","refs":["docker.io/library/x:latest"],"digest":"sha256:%s","blobs":[]}]}`, h)
	os.WriteFile(filepath.Join(dir, "index.json"), []byte(idx), 0o600)
	os.MkdirAll(filepath.Join(dir, "rootfs", h+".tmp"), 0o755)
	s, err := Open(dir, u)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.List()) != 0 {
		t.Error("record without rootfs stays")
	}
	if _, err := os.Stat(filepath.Join(dir, "rootfs", h+".tmp")); !os.IsNotExist(err) {
		t.Error("tmp folder stays")
	}
	// A corrupt index fails.
	os.WriteFile(filepath.Join(dir, "index.json"), []byte("{"), 0o600)
	if _, err := Open(dir, u); err == nil {
		t.Error("corrupt index: no error")
	}
}

func TestBadBlob(t *testing.T) {
	s, _, dir := openStore(t)
	img := testImage(t, runtime.GOARCH, nil, map[string]string{"a": "1"})
	src := filepath.Join(t.TempDir(), "layout")
	writeLayout(t, src, map[string]v1.Image{"x": img})
	mf, _ := img.Manifest()
	// Corrupt the layer blob in the source layout.
	p := filepath.Join(src, "blobs", "sha256", mf.Layers[0].Digest.Hex)
	b, _ := os.ReadFile(p)
	b[len(b)-1] ^= 0xff
	os.WriteFile(p, b, 0o644)
	if _, err := s.Pull(context.Background(), "oci-layout:"+src, nil); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("error = %v, want a digest error", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "layout", "blobs", "sha256", mf.Layers[0].Digest.Hex)); !os.IsNotExist(err) {
		t.Error("bad blob was kept")
	}
}

func TestNetworkPull(t *testing.T) {
	if testing.Short() || os.Getenv("SANDPIT_TEST_NETWORK") != "1" {
		t.Skip("set SANDPIT_TEST_NETWORK=1 to pull from docker.io")
	}
	s, _, _ := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tmpl, err := s.Pull(ctx, "docker.io/library/busybox:1.37", func(l string) { t.Log(l) })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(tmpl.RootfsDir, "bin", "sh")); err != nil {
		t.Errorf("bin/sh: %v", err)
	}
	if got, err := s.Get("busybox:1.37"); err != nil || got.Digest != tmpl.Digest {
		t.Errorf("Get = %v, %v", got, err)
	}
}
