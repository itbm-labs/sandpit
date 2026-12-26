package templates

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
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

	"github.com/itbm-labs/sandpit/internal/hosttest"
	"github.com/itbm-labs/sandpit/internal/templates/unpack"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// testUnpacker unpacks with package unpack and counts the unpacked layers.
type testUnpacker struct {
	calls atomic.Int64
	// hold, when it is not nil, makes UnpackLayers wait until it closes or
	// until its context ends.
	hold chan struct{}
	// maxBytes is the size limit of one call; zero is the default.
	maxBytes int64
}

func (u *testUnpacker) UnpackLayers(ctx context.Context, layers []string, dst string) error {
	u.calls.Add(int64(len(layers)))
	if u.hold != nil {
		select {
		case <-u.hold:
		case <-ctx.Done():
		}
	}
	return unpack.Layers(ctx, layers, dst, unpack.Options{SkipDevices: true, MaxBytes: u.maxBytes})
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
	tmp := hosttest.Path("/tmp")
	dig := "sha256:" + strings.Repeat("a", 64)
	tests := []struct{ in, want string }{
		{"ubuntu", "docker.io/library/ubuntu:latest"},
		{"ubuntu:24.04", "docker.io/library/ubuntu:24.04"},
		{"docker.io/ubuntu", "docker.io/library/ubuntu:latest"},
		{"index.docker.io/library/ubuntu:latest", "docker.io/library/ubuntu:latest"},
		{"docker.io/library/ubuntu:latest", "docker.io/library/ubuntu:latest"},
		{"ghcr.io/itbm-labs/sandpit/base:1", "ghcr.io/itbm-labs/sandpit/base:1"},
		{"sandpit.invalid/claude-code:0123456789ab", "sandpit.invalid/claude-code:0123456789ab"},
		{"localhost:5000/x", "localhost:5000/x:latest"},
		{"ubuntu@" + dig, "docker.io/library/ubuntu@" + dig},
		{"ubuntu:22.04@" + dig, "docker.io/library/ubuntu@" + dig},
		{"oci-layout:" + tmp + "/x", "oci-layout:" + hosttest.Path("/tmp/x")},
		{"oci-layout:" + tmp + "/x/../y:v1", "oci-layout:" + hosttest.Path("/tmp/y") + ":v1"},
		{"docker-archive:" + tmp + "/a.tar", "docker-archive:" + hosttest.Path("/tmp/a.tar")},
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
	for _, want := range []string{"pulling oci-layout:", "copying the image (", "unpacking 2 layers", "pulled "} {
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

// rewriteHost sends each request to the host of a test registry, as a proxy
// does. It keeps the hosts of the requests.
type rewriteHost struct {
	to string

	mu    sync.Mutex
	hosts map[string]int
}

func (h *rewriteHost) RoundTrip(r *http.Request) (*http.Response, error) {
	h.mu.Lock()
	h.hosts[r.URL.Host]++
	h.mu.Unlock()
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "http", h.to
	return http.DefaultTransport.RoundTrip(r)
}

// TestTransport checks that each registry call of a pull uses the transport
// of the store.
func TestTransport(t *testing.T) {
	s, _, _ := openStore(t)
	host := testRegistry(t)
	push(t, host+"/test/img:1", testImage(t, runtime.GOARCH, nil, nil))
	tr := &rewriteHost{to: host, hosts: map[string]int{}}
	s.SetTransport(tr)
	if _, err := s.Pull(context.Background(), "registry.example.com/test/img:1", nil); err != nil {
		t.Fatal(err)
	}
	if n := tr.hosts["registry.example.com"]; n < 3 || len(tr.hosts) != 1 {
		t.Errorf("requests: %v", tr.hosts)
	}
	// The image is no kit, so only the requests matter here.
	tr.hosts = map[string]int{}
	_, _ = s.PullKit(context.Background(), "registry.example.com/test/img:1", nil)
	if n := tr.hosts["registry.example.com"]; n < 2 || len(tr.hosts) != 1 {
		t.Errorf("requests of a kit: %v", tr.hosts)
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

// TestPullIndexDigest pulls a reference with the digest of an image index,
// the digest that "docker pull" and the registries show for an image with
// more than one platform.
func TestPullIndexDigest(t *testing.T) {
	s, _, _ := openStore(t)
	host := testRegistry(t)
	mine := testImage(t, runtime.GOARCH, nil, map[string]string{"mine": "1"})
	other := testImage(t, "s390x", nil, map[string]string{"other": "1"})
	idx := mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{Add: other, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "s390x"}}},
		mutate.IndexAddendum{Add: mine, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: runtime.GOARCH}}},
	)
	pushIndex(t, host+"/test/multi:1", idx)
	h, err := idx.Digest()
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{host + "/test/multi@" + h.String(), host + "/test/multi:1@" + h.String()} {
		got, err := s.Pull(context.Background(), ref, nil)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		if got.Digest != digestOf(t, mine) {
			t.Errorf("%s: digest %s, want the image for %s", ref, got.Digest, runtime.GOARCH)
		}
		if again, err := s.Get(ref); err != nil || again.ID != got.ID {
			t.Errorf("Get(%s) = %v, %v", ref, again, err)
		}
	}
	// The digest of another manifest does not pull.
	if _, err := s.Pull(context.Background(), host+"/test/multi@sha256:"+strings.Repeat("a", 64), nil); err == nil {
		t.Error("an unknown digest pulls")
	}
}

func TestConcurrentPull(t *testing.T) {
	s, u, _ := openStore(t)
	u.hold = make(chan struct{})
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
	waittest.Blocked(t, 6, "templates.(*store).pull")
	close(u.hold)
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
	u2.hold = make(chan struct{})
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
	waittest.Blocked(t, 2, "templates.(*store).pull")
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Errorf("the canceled pull got %v", err)
	}
	close(u2.hold)
	if err := <-errc; err != nil {
		t.Errorf("the other pull got %v", err)
	}

	// A pull with a canceled context returns and leaves no partial root
	// file system.
	s3, u3, dir3 := openStore(t)
	u3.hold = make(chan struct{})
	ctx3, cancel3 := context.WithCancel(context.Background())
	go func() {
		_, err := s3.Pull(ctx3, host+"/test/img:2", nil)
		errc <- err
	}()
	waittest.Blocked(t, 1, "templates.(*testUnpacker).UnpackLayers")
	cancel3()
	if err := <-errc; !errors.Is(err, context.Canceled) {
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
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestPruneDangling checks that PruneDangling removes a template that lost
// its last reference while a sandbox used it, once no sandbox uses it, and
// keeps the templates that have a reference.
func TestPruneDangling(t *testing.T) {
	s, _, dir := openStore(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "layout")
	img1 := testImage(t, runtime.GOARCH, nil, map[string]string{"v": "1"})
	img2 := testImage(t, runtime.GOARCH, nil, map[string]string{"v": strings.Repeat("2", 1000)})
	other := testImage(t, runtime.GOARCH, nil, map[string]string{"o": "1"})
	writeLayout(t, src, map[string]v1.Image{"cur": img1, "other": other})
	t1, err := s.Pull(ctx, "oci-layout:"+src+":cur", nil)
	if err != nil {
		t.Fatal(err)
	}
	tOther, err := s.Pull(ctx, "oci-layout:"+src+":other", nil)
	if err != nil {
		t.Fatal(err)
	}
	// A sandbox uses img1 when the tag moves, so img1 stays with no
	// reference.
	var mu sync.Mutex
	used := map[string]bool{t1.Digest: true}
	inUse := func(d string) bool {
		mu.Lock()
		defer mu.Unlock()
		return used[d]
	}
	s.SetInUse(inUse)
	writeLayout(t, src, map[string]v1.Image{"cur": img2, "other": other})
	t2, err := s.Pull(ctx, "oci-layout:"+src+":cur", nil)
	if err != nil || t2.Digest == t1.Digest {
		t.Fatalf("pull of the moved tag = %+v, %v", t2, err)
	}
	if old, err := s.Get(t1.ID); err != nil || len(old.Refs) != 0 {
		t.Fatalf("old template = %+v, %v", old, err)
	}
	if _, err := s.PruneDangling(inUse); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(t1.ID); err != nil {
		t.Fatalf("PruneDangling removed a used template: %v", err)
	}

	// The sandbox goes. tOther stays: it has a reference, although no
	// sandbox uses it.
	mu.Lock()
	delete(used, t1.Digest)
	mu.Unlock()
	freed, err := s.PruneDangling(inUse)
	if err != nil {
		t.Fatal(err)
	}
	if freed <= 0 {
		t.Errorf("freed = %d", freed)
	}
	if _, err := s.Get(t1.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the dangling template stays: %v", err)
	}
	if _, err := os.Stat(t1.RootfsDir); !os.IsNotExist(err) {
		t.Errorf("the root file system of the dangling template stays: %v", err)
	}
	mf, _ := img1.Manifest()
	if _, err := os.Stat(filepath.Join(dir, "layout", "blobs", "sha256", mf.Layers[0].Digest.Hex)); !os.IsNotExist(err) {
		t.Errorf("the layer blob of the dangling template stays: %v", err)
	}
	for _, tp := range []*Template{t2, tOther} {
		if _, err := s.Get(tp.ID); err != nil {
			t.Errorf("template %s: %v", tp.Ref, err)
		}
		if _, err := os.Stat(tp.RootfsDir); err != nil {
			t.Errorf("root file system of %s: %v", tp.Ref, err)
		}
	}
}

// TestAcquire checks that a template that a create holds stays, also when
// inUse does not report it yet, and that Acquire waits for a removal that
// checks the template.
func TestAcquire(t *testing.T) {
	s, _, _ := openStore(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "layout")
	img1 := testImage(t, runtime.GOARCH, nil, map[string]string{"v": "1"})
	img2 := testImage(t, runtime.GOARCH, nil, map[string]string{"v": "2"})
	writeLayout(t, src, map[string]v1.Image{"cur": img1})
	t1, err := s.Pull(ctx, "oci-layout:"+src+":cur", nil)
	if err != nil {
		t.Fatal(err)
	}
	none := func(string) bool { return false }
	s.SetInUse(none)

	held, release, err := s.Acquire(ctx, "oci-layout:"+src+":cur")
	if err != nil || held.Digest != t1.Digest {
		t.Fatalf("Acquire = %+v, %v", held, err)
	}
	if err := s.Remove(t1.ID, none); !errors.Is(err, ErrInUse) {
		t.Fatalf("Remove of a held template: %v", err)
	}
	if _, err := s.GC(none); err != nil {
		t.Fatal(err)
	}
	// The tag moves: the held template has no reference, and stays.
	writeLayout(t, src, map[string]v1.Image{"cur": img2})
	if _, err := s.Pull(ctx, "oci-layout:"+src+":cur", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PruneDangling(none); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(t1.ID); err != nil {
		t.Fatalf("a held template was removed: %v", err)
	}
	if _, err := os.Stat(t1.RootfsDir); err != nil {
		t.Fatalf("the root file system of a held template: %v", err)
	}
	release()
	release()
	if _, err := s.PruneDangling(none); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(t1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after the release: %v", err)
	}

	// A removal claims the template before it asks inUse: an Acquire in
	// that time waits, and then does not find the removed template.
	cur, err := s.Get("oci-layout:" + src + ":cur")
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	checking := func(d string) bool {
		go func() {
			_, rel, err := s.Acquire(ctx, d)
			if rel != nil {
				rel()
			}
			got <- err
		}()
		select {
		case err := <-got:
			t.Errorf("Acquire did not wait for the removal: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
		return false
	}
	if err := s.Remove(cur.ID, checking); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-got:
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("Acquire after the removal: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Acquire still waits")
	}
}

// TestUnpackLimitPerImage checks that the size limit of the unpacker is
// for the whole image: two layers that each fit the limit do not.
func TestUnpackLimitPerImage(t *testing.T) {
	s, u, _ := openStore(t)
	u.maxBytes = 1500
	src := filepath.Join(t.TempDir(), "layout")
	img := testImage(t, runtime.GOARCH, nil,
		map[string]string{"a": strings.Repeat("a", 1000)},
		map[string]string{"b": strings.Repeat("b", 1000)})
	writeLayout(t, src, map[string]v1.Image{"big": img})
	if _, err := s.Pull(context.Background(), "oci-layout:"+src+":big", nil); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("pull of an image above the limit: %v", err)
	}
	if len(s.List()) != 0 {
		t.Errorf("templates after a failed pull: %+v", s.List())
	}
	u.maxBytes = 2500
	if _, err := s.Pull(context.Background(), "oci-layout:"+src+":big", nil); err != nil {
		t.Fatalf("pull of an image below the limit: %v", err)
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

// A removal moves the root file system to the trash before index.json
// loses the record. A crash between the two steps leaves both. The next
// open drops the record and removes the trash.
func TestCrashInRemove(t *testing.T) {
	s, u, dir := openStore(t)
	src := filepath.Join(t.TempDir(), "layout")
	img := testImage(t, runtime.GOARCH, nil, map[string]string{"a": "1"})
	writeLayout(t, src, map[string]v1.Image{"a": img})
	tmpl, err := s.Pull(context.Background(), "oci-layout:"+src+":a", nil)
	if err != nil {
		t.Fatal(err)
	}
	trash := tmpl.RootfsDir + trashSuffix + "0123"
	if err := os.Rename(tmpl.RootfsDir, trash); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(dir, u)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s2.Get(tmpl.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the record of the removed template stays: %+v, %v", got, err)
	}
	if _, err := os.Stat(trash); !os.IsNotExist(err) {
		t.Errorf("the trash stays: %v", err)
	}
	if b := readFile(t, filepath.Join(dir, "index.json")); strings.Contains(b, tmpl.Digest) {
		t.Errorf("index.json keeps the record:\n%s", b)
	}
}

// Remove never reports a template as gone while its root file system is
// still at its path.
func TestRemoveMovesRootfsFirst(t *testing.T) {
	s, _, _ := openStore(t)
	src := filepath.Join(t.TempDir(), "layout")
	img := testImage(t, runtime.GOARCH, nil, map[string]string{"a": "1"})
	writeLayout(t, src, map[string]v1.Image{"a": img})
	for i := range 20 {
		tmpl, err := s.Pull(context.Background(), "oci-layout:"+src+":a", nil)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- s.Remove(tmpl.ID, nil) }()
		removed := false
		var rerr error
		for {
			if _, err := s.Get(tmpl.ID); errors.Is(err, ErrNotFound) {
				if _, err := os.Stat(tmpl.RootfsDir); !os.IsNotExist(err) {
					t.Fatalf("run %d: Get reports no template, but its root file system stays: %v", i, err)
				}
				break
			}
			if removed {
				t.Fatalf("run %d: Remove returned %v, but the template stays", i, rerr)
			}
			select {
			case rerr = <-done:
				removed = true
			default:
			}
		}
		if !removed {
			rerr = <-done
		}
		if rerr != nil {
			t.Fatal(rerr)
		}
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

// TestSplitLayoutTag checks that the drive of a Windows path starts no tag.
func TestSplitLayoutTag(t *testing.T) {
	old := hostOS
	t.Cleanup(func() { hostOS = old })
	for _, tt := range []struct{ goos, in, path, tag string }{
		{"linux", "/x/layout", "/x/layout", ""},
		{"linux", "/x/layout:1", "/x/layout", "1"},
		{"linux", "/x:y/layout", "/x:y/layout", ""},
		{"windows", `C:\none\layout`, `C:\none\layout`, ""},
		{"windows", `C:\none\layout:1`, `C:\none\layout`, "1"},
		{"windows", `C:/none/layout`, `C:/none/layout`, ""},
	} {
		hostOS = tt.goos
		if p, tag := splitLayoutTag(tt.in); p != tt.path || tag != tt.tag {
			t.Errorf("%s %q: %q %q, want %q %q", tt.goos, tt.in, p, tag, tt.path, tt.tag)
		}
	}
}

func TestAgentVersion(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "1.2.3": "1.2.3", "v1.2.3-rc.1+x": "v1.2.3-rc.1+x", "nightly": "nightly",
		"1.2 3": "", "1.2.3\n": "", "\x1b[2J": "", "1.2.3\u202e": "", strings.Repeat("1", 65): "",
	} {
		if got := AgentVersion(map[string]string{LabelAgentVersion: in}); got != want {
			t.Errorf("AgentVersion(%q) = %q, want %q", in, got, want)
		}
	}
	if got := AgentVersion(nil); got != "" {
		t.Errorf("no labels: %q", got)
	}
}

// TestStamp checks that the last record is the newest one, also when the clock
// did not go on, or went back a little.
func TestStamp(t *testing.T) {
	now := time.Now().UTC()
	at := func(d time.Duration) *record { return &record{Template: Template{PulledAt: now.Add(d)}} }
	a, b, future := at(300*time.Millisecond), at(100*time.Millisecond), at(time.Hour)
	s := &store{recs: map[string]*record{"a": a, "b": b, "future": future}}
	r := at(0)
	s.stampLocked(r)
	if !r.PulledAt.After(a.PulledAt) || r.PulledAt.Sub(a.PulledAt) > time.Minute {
		t.Errorf("the new record has the time %v, and the newest one %v", r.PulledAt, a.PulledAt)
	}
	old := a.PulledAt
	s.stampLocked(a)
	if !a.PulledAt.After(old) || a.PulledAt.Sub(old) > time.Minute {
		t.Errorf("the new time of a record is %v, and the old one %v", a.PulledAt, old)
	}
}
