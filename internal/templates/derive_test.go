package templates

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/itbm-labs/sandpit/internal/waittest"
)

// deriveRegistry is a registry that a test can stop. It counts the
// requests.
type deriveRegistry struct {
	host  string
	down  atomic.Bool
	count atomic.Int64
	// hook, when set, runs before each request.
	hook atomic.Pointer[func(r *http.Request)]
}

func newDeriveRegistry(t *testing.T) *deriveRegistry {
	t.Helper()
	d := &deriveRegistry{}
	h := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.count.Add(1)
		if f := d.hook.Load(); f != nil {
			(*f)(r)
		}
		if d.down.Load() {
			http.Error(w, "down", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	d.host = strings.TrimPrefix(srv.URL, "http://")
	return d
}

// agentLayer returns options with a layer that has one file, and a counter
// of the calls of Layer.
func agentLayer(t *testing.T, base, ref, key string) (DeriveOptions, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	b := layerTar(t, "etc/agent-"+key, key)
	return DeriveOptions{
		Base: base, Ref: ref, Key: key, Title: "the " + key + " layer", CreatedBy: "test " + key,
		Layer: func(ctx context.Context, w io.Writer, progress func(string)) error {
			calls.Add(1)
			progress("making " + key)
			_, err := w.Write(b)
			return err
		},
		Config: func(c *v1.Config) {
			c.User = "agent-" + key
			c.Labels["agent"] = key
		},
	}, &calls
}

// checkIdle checks that no operation left a hold, a lease, a count or a
// temporary file.
func checkIdle(t *testing.T, s *Store) {
	t.Helper()
	st := s.impl
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.holds) != 0 || len(st.leases) != 0 || st.layerWrites != 0 || len(st.dlocks) != 0 || len(st.inflight) != 0 {
		t.Errorf("holds %v, leases %v, layer writes %d, locks %d, calls %d", st.holds, st.leases, st.layerWrites, len(st.dlocks), len(st.inflight))
	}
	ents, err := os.ReadDir(filepath.Join(st.layoutPath, "blobs", "sha256"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.Contains(e.Name(), tmpSuffix) {
			t.Errorf("the temporary file %s is still there", e.Name())
		}
	}
}

func TestDerive(t *testing.T) {
	reg := newDeriveRegistry(t)
	baseRef := reg.host + "/test/base:1"
	base := testImage(t, runtime.GOARCH, map[string]string{"keep": "base", "agent": "none"}, map[string]string{"etc/base": "base"}, map[string]string{"etc/two": "two"})
	push(t, baseRef, base)
	s, _, dir := openStore(t)

	o, calls := agentLayer(t, baseRef, "sandpit.invalid/one:abc", "one")
	var mu sync.Mutex
	var lines []string
	tp, err := s.Derive(t.Context(), o, func(l string) { mu.Lock(); lines = append(lines, l); mu.Unlock() })
	if err != nil {
		t.Fatal(err)
	}
	if tp.Ref != "sandpit.invalid/one:abc" || !slices.Equal(tp.Refs, []string{tp.Ref}) || calls.Load() != 1 {
		t.Errorf("template %+v, %d calls", tp, calls.Load())
	}
	for f, want := range map[string]string{"etc/base": "base", "etc/two": "two", "etc/agent-one": "one"} {
		if got := readFile(t, filepath.Join(tp.RootfsDir, f)); got != want {
			t.Errorf("%s has %q", f, got)
		}
	}
	if tp.Config.User != "agent-one" || tp.Config.Workdir != "/home/agent/workspace" || !mapsEqual(tp.Config.Labels, map[string]string{"keep": "base", "agent": "one"}) {
		t.Errorf("config %+v", tp.Config)
	}
	mu.Lock()
	for _, want := range []string{"looking for the base image " + baseRef, "making one", "made sandpit.invalid/one:abc (" + tp.ID + ")"} {
		// A line can also have the text of the base image (jointProgress).
		if !slices.ContainsFunc(lines, func(l string) bool { return slices.Contains(strings.Split(l, "; "), want) }) {
			t.Errorf("no status line %q in %q", want, lines)
		}
	}
	mu.Unlock()

	// The image is valid, and it has the layers of the base and one more.
	img := storeImage(t, dir, tp.Digest)
	if err := checkImage(img); err != nil {
		t.Fatal(err)
	}
	mf, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	bmf, err := base.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(mf.Layers) != 3 || mf.Layers[0].Digest != bmf.Layers[0].Digest || mf.Layers[1].Digest != bmf.Layers[1].Digest || mf.Layers[2].MediaType != types.OCILayerZStd {
		t.Errorf("layers %+v", mf.Layers)
	}
	if !mapsEqual(mf.Annotations, map[string]string{LabelBaseDigest: digestOf(t, base), LabelBaseName: baseRef}) {
		t.Errorf("annotations %v", mf.Annotations)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	bcfg, err := base.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	if last := cfg.History[len(cfg.History)-1]; !cfg.Created.Equal(bcfg.Created.Time) || last.CreatedBy != "test one" || len(cfg.History) != len(bcfg.History)+1 {
		t.Errorf("created %s, history %+v", cfg.Created, cfg.History)
	}
	checkIdle(t, s)

	// The base is not a template of its own.
	if _, err := s.Get(baseRef); !errors.Is(err, ErrNotFound) {
		t.Errorf("the base image is a template: %v", err)
	}

	// Again: nothing to do, and no connection.
	reg.down.Store(true)
	n := reg.count.Load()
	again, err := s.Derive(t.Context(), o, nil)
	if err != nil || again.Digest != tp.Digest || calls.Load() != 1 || reg.count.Load() != n {
		t.Errorf("again: %+v, %v, %d calls, %d requests", again, err, calls.Load(), reg.count.Load()-n)
	}

	// Another agent uses the base of the store, also after a restart.
	s2, err := Open(dir, &testUnpacker{})
	if err != nil {
		t.Fatal(err)
	}
	o2, calls2 := agentLayer(t, baseRef, "sandpit.invalid/two:abc", "two")
	tp2, err := s2.Derive(t.Context(), o2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(tp2.RootfsDir, "etc/agent-two")) != "two" || calls2.Load() != 1 || reg.count.Load() != n {
		t.Errorf("the second agent: %+v, %d calls, %d requests", tp2, calls2.Load(), reg.count.Load()-n)
	}
	if err := checkImage(storeImage(t, dir, tp2.Digest)); err != nil {
		t.Error(err)
	}

	// The same layer with another name needs no new layer.
	o3, calls3 := agentLayer(t, baseRef, "sandpit.invalid/one:def", "one")
	tp3, err := s2.Derive(t.Context(), o3, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls3.Load() != 0 || tp3.Digest != tp.Digest || !slices.Contains(tp3.Refs, "sandpit.invalid/one:abc") || !slices.Contains(tp3.Refs, "sandpit.invalid/one:def") {
		t.Errorf("the same layer: %+v, %d calls", tp3, calls3.Load())
	}
	checkIdle(t, s2)
}

// Two stores give the same digest, so a layer is reproducible.
func TestDeriveReproducible(t *testing.T) {
	host := testRegistry(t)
	baseRef := host + "/test/base:1"
	push(t, baseRef, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": strings.Repeat("base", 1000)}))
	var digests []string
	for range 2 {
		s, _, _ := openStore(t)
		o, _ := agentLayer(t, baseRef, "sandpit.invalid/one:abc", "one")
		tp, err := s.Derive(t.Context(), o, nil)
		if err != nil {
			t.Fatal(err)
		}
		digests = append(digests, tp.Digest)
		time.Sleep(time.Second)
	}
	if digests[0] != digests[1] {
		t.Errorf("digests %q", digests)
	}
}

// Refresh finds a new base image, keeps the layer, and drops the old
// template.
func TestDeriveRefresh(t *testing.T) {
	reg := newDeriveRegistry(t)
	baseRef := reg.host + "/test/base:1"
	push(t, baseRef, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "old"}))
	s, _, _ := openStore(t)
	s.SetInUse(func(string) bool { return false })
	o, calls := agentLayer(t, baseRef, "sandpit.invalid/one:abc", "one")
	old, err := s.Derive(t.Context(), o, nil)
	if err != nil {
		t.Fatal(err)
	}

	// The same base: the template is up to date.
	// The clock of Windows can stand still for 16 ms.
	waittest.Until(t, "a later time", func() bool { return time.Now().After(old.PulledAt) })
	o.Refresh = true
	same, err := s.Derive(t.Context(), o, nil)
	if err != nil || same.Digest != old.Digest || !same.PulledAt.After(old.PulledAt) {
		t.Fatalf("refresh with the same base: %+v, %v", same, err)
	}

	push(t, baseRef, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "new"}))
	// Without Refresh, the template stays.
	o.Refresh = false
	if same, err = s.Derive(t.Context(), o, nil); err != nil || same.Digest != old.Digest {
		t.Fatalf("no refresh: %+v, %v", same, err)
	}
	o.Refresh = true
	tp, err := s.Derive(t.Context(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tp.Digest == old.Digest || readFile(t, filepath.Join(tp.RootfsDir, "etc/base")) != "new" || readFile(t, filepath.Join(tp.RootfsDir, "etc/agent-one")) != "one" || calls.Load() != 1 {
		t.Errorf("template %+v, %d calls", tp, calls.Load())
	}
	if _, err := s.Get(old.Digest); !errors.Is(err, ErrNotFound) || isDir(old.RootfsDir) {
		t.Errorf("the old template is still there: %v", err)
	}
	checkIdle(t, s)

	// With no registry, an explicit refresh of a template fails, and the
	// template stays. A new template uses the base of the store.
	reg.down.Store(true)
	if _, err := s.Derive(t.Context(), o, nil); err == nil || !strings.Contains(err.Error(), "make sandpit.invalid/one:abc: the base image "+baseRef) {
		t.Errorf("refresh with no registry: %v", err)
	}
	if _, err := s.Get(tp.Digest); err != nil {
		t.Error(err)
	}
	o2, _ := agentLayer(t, baseRef, "sandpit.invalid/two:abc", "two")
	o2.Refresh = true
	var lines []string
	tp2, err := s.Derive(t.Context(), o2, func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(tp2.RootfsDir, "etc/base")) != "new" || !strings.Contains(strings.Join(lines, "\n"), "using the base image of the store") {
		t.Errorf("template %+v, lines %q", tp2, lines)
	}
	checkIdle(t, s)
}

// A template that the user pulled is a base too, and the newest base of the
// store wins.
func TestDeriveStoredBase(t *testing.T) {
	reg := newDeriveRegistry(t)
	baseRef := reg.host + "/test/base:1"
	push(t, baseRef, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "one"}))
	s, _, dir := openStore(t)
	if _, err := s.Pull(t.Context(), baseRef, nil); err != nil {
		t.Fatal(err)
	}
	n := reg.count.Load()
	o, _ := agentLayer(t, baseRef, "sandpit.invalid/one:abc", "one")
	if _, err := s.Derive(t.Context(), o, nil); err != nil || reg.count.Load() != n {
		t.Fatalf("%v, %d requests", err, reg.count.Load()-n)
	}

	push(t, baseRef, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "two"}))
	o.Refresh = true
	if _, err := s.Derive(t.Context(), o, nil); err != nil {
		t.Fatal(err)
	}
	reg.down.Store(true)
	o2, _ := agentLayer(t, baseRef, "sandpit.invalid/two:abc", "two")
	tp2, err := s.Derive(t.Context(), o2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(tp2.RootfsDir, "etc/base")); got != "two" {
		t.Errorf("the base of the second agent is %q", got)
	}

	// A base with a damaged blob is not used. The next one is.
	mf := mustManifest(t, storeImage(t, dir, tp2.Digest))
	if err := os.WriteFile(filepath.Join(dir, "layout", "blobs", "sha256", mf.Layers[0].Digest.Hex), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	o3, _ := agentLayer(t, baseRef, "sandpit.invalid/three:abc", "three")
	tp3, err := s.Derive(t.Context(), o3, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(tp3.RootfsDir, "etc/base")); got != "one" {
		t.Errorf("the base of the third agent is %q", got)
	}
	checkIdle(t, s)
}

func mustManifest(t *testing.T, img v1.Image) *v1.Manifest {
	t.Helper()
	mf, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	return mf
}

// A base image that the user imported can have a name that no registry has.
// A refresh then uses the image that the name has now.
func TestDeriveLocalBase(t *testing.T) {
	reg := newDeriveRegistry(t)
	baseRef := reg.host + "/test/mine:1"
	s, _, _ := openStore(t)
	s.SetInUse(func(string) bool { return false })
	build := func(content string) {
		t.Helper()
		p := filepath.Join(t.TempDir(), "base.tar")
		tag, err := name.NewTag(baseRef)
		if err != nil {
			t.Fatal(err)
		}
		if err := tarball.WriteToFile(p, tag, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": content})); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Import(t.Context(), ImportOptions{Source: "docker-archive:" + p, Refs: []string{baseRef}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	o, _ := agentLayer(t, baseRef, "sandpit.invalid/one:abc", "one")
	check := func(refresh bool, want string) {
		t.Helper()
		o.Refresh = refresh
		tp, err := s.Derive(t.Context(), o, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, filepath.Join(tp.RootfsDir, "etc/base")); got != want {
			t.Errorf("the template has the base %q, want %q", got, want)
		}
	}
	build("one")
	check(false, "one")
	build("two")
	check(false, "one")
	check(true, "two")
	// The store has no newer base image, so the error of the registry stays.
	if _, err := s.Derive(t.Context(), o, nil); !errors.Is(err, ErrNoImage) {
		t.Errorf("refresh with no new base image: %v", err)
	}
	check(false, "two")
	checkIdle(t, s)
}

// The store keeps the manifest and the config of the base with the
// template, and removes them with it.
func TestDeriveGC(t *testing.T) {
	reg := newDeriveRegistry(t)
	baseRef := reg.host + "/test/base:1"
	base := testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "base"})
	push(t, baseRef, base)
	s, _, dir := openStore(t)
	o, _ := agentLayer(t, baseRef, "sandpit.invalid/one:abc", "one")

	// A GC at the worst time: the blobs of the base are complete, and the
	// layer is not.
	inner := o.Layer
	o.Layer = func(ctx context.Context, w io.Writer, progress func(string)) error {
		waitFor(t, func() bool { return blobExists(t, s, digestOf(t, base)) })
		if _, err := s.GC(nil); err != nil {
			t.Error(err)
		}
		if !blobExists(t, s, digestOf(t, base)) {
			t.Error("GC removed the manifest of the base")
		}
		return inner(ctx, w, progress)
	}
	tp, err := s.Derive(t.Context(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkImage(storeImage(t, dir, tp.Digest)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GC(func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if !blobExists(t, s, digestOf(t, base)) {
		t.Error("GC removed the manifest of the base of a template")
	}
	if _, err := s.GC(nil); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(filepath.Join(dir, "layout", "blobs", "sha256"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Errorf("%d blobs after the GC", len(ents))
	}
	checkIdle(t, s)
}

// The first error ends the other work, and the store has no left-overs.
func TestDeriveErrors(t *testing.T) {
	reg := newDeriveRegistry(t)
	baseRef := reg.host + "/test/base:1"
	push(t, baseRef, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "base"}))
	s, _, _ := openStore(t)
	const ref = "sandpit.invalid/one:abc"

	// The layer fails while the base waits.
	errLayer := errors.New("the vendor is not there")
	block := make(chan struct{})
	hook := func(r *http.Request) {
		if strings.Contains(r.URL.Path, "/blobs/") {
			select {
			case <-block:
			case <-r.Context().Done():
			}
		}
	}
	o, _ := agentLayer(t, baseRef, ref, "one")
	o.Layer = func(ctx context.Context, w io.Writer, progress func(string)) error {
		reg.hook.Store(&hook)
		return errLayer
	}
	if _, err := s.Derive(t.Context(), o, nil); !errors.Is(err, errLayer) || !strings.HasPrefix(err.Error(), "make "+ref+": ") {
		t.Errorf("error %v", err)
	}
	close(block)
	reg.hook.Store(nil)
	checkIdle(t, s)

	// The base fails while the layer waits: the context of the layer ends.
	fail := func(r *http.Request) {
		if strings.Contains(r.URL.Path, "/blobs/") {
			reg.down.Store(true)
		}
	}
	o.Layer = func(ctx context.Context, w io.Writer, progress func(string)) error {
		<-ctx.Done()
		return ctx.Err()
	}
	push(t, baseRef, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "other"}))
	reg.hook.Store(&fail)
	if _, err := s.Derive(t.Context(), o, nil); err == nil || errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "403") {
		t.Errorf("error %v", err)
	}
	reg.hook.Store(nil)
	reg.down.Store(false)
	checkIdle(t, s)

	// The caller ends.
	ctx, cancel := context.WithCancel(t.Context())
	o.Layer = func(ctx context.Context, w io.Writer, progress func(string)) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	}
	if _, err := s.Derive(ctx, o, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
	waitFor(t, func() bool {
		s.impl.mu.Lock()
		defer s.impl.mu.Unlock()
		return len(s.impl.inflight) == 0
	})
	checkIdle(t, s)

	if n := len(s.List()); n != 0 {
		t.Errorf("%d templates after the errors", n)
	}

	good, _ := agentLayer(t, baseRef, ref, "one")
	for name, change := range map[string]func(*DeriveOptions){
		"no layer":        func(o *DeriveOptions) { o.Layer = nil },
		"no key":          func(o *DeriveOptions) { o.Key = "" },
		"no disk builder": func(o *DeriveOptions) { o.Artefacts.NoRootfs = true },
		"digest name":     func(o *DeriveOptions) { o.Ref = "a/b@sha256:" + strings.Repeat("a", 64) },
		"layout name":     func(o *DeriveOptions) { o.Ref = "oci-layout:/x" },
		"layout base":     func(o *DeriveOptions) { o.Base = "oci-layout:/x" },
		"bad base":        func(o *DeriveOptions) { o.Base = "UPPER" },
		"no base":         func(o *DeriveOptions) { o.Base = reg.host + "/test/none:1" },
	} {
		o := good
		change(&o)
		if _, err := s.Derive(t.Context(), o, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	other := "arm64"
	if runtime.GOARCH == other {
		other = "amd64"
	}
	push(t, reg.host+"/test/other:1", testImage(t, other, nil, map[string]string{"etc/base": "base"}))
	good.Base = reg.host + "/test/other:1"
	if _, err := s.Derive(t.Context(), good, nil); err == nil || !strings.Contains(err.Error(), other) {
		t.Errorf("a base for %s: %v", other, err)
	}
	checkIdle(t, s)
}

// Concurrent calls share one run.
func TestDeriveShared(t *testing.T) {
	reg := newDeriveRegistry(t)
	baseRef := reg.host + "/test/base:1"
	push(t, baseRef, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "base"}))
	s, u, _ := openStore(t)
	o, calls := agentLayer(t, baseRef, "sandpit.invalid/one:abc", "one")
	inner := o.Layer
	started, release := make(chan struct{}), make(chan struct{})
	o.Layer = func(ctx context.Context, w io.Writer, progress func(string)) error {
		close(started)
		<-release
		return inner(ctx, w, progress)
	}
	var wg sync.WaitGroup
	for i := range 5 {
		if i == 1 {
			<-started
		}
		wg.Go(func() {
			if _, err := s.Derive(t.Context(), o, nil); err != nil {
				t.Error(err)
			}
		})
	}
	waitFor(t, func() bool {
		s.impl.mu.Lock()
		defer s.impl.mu.Unlock()
		for _, c := range s.impl.inflight {
			c.mu.Lock()
			n := len(c.waiters)
			c.mu.Unlock()
			if n == 5 {
				return true
			}
		}
		return false
	})
	close(release)
	wg.Wait()
	if calls.Load() != 1 || u.calls.Load() != 2 {
		t.Errorf("%d layers made, %d layers unpacked", calls.Load(), u.calls.Load())
	}
	checkIdle(t, s)
}

// A microVM backend gets a base disk and no root file system. A later call
// for the other artefact makes only that artefact.
func TestDeriveDisk(t *testing.T) {
	reg := newDeriveRegistry(t)
	baseRef := reg.host + "/test/base:1"
	push(t, baseRef, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "base"}))
	s, u, _ := openStore(t)
	b := &fakeBuilder{}
	o, calls := agentLayer(t, baseRef, "sandpit.invalid/one:abc", "one")
	o.Artefacts = PullOptions{NoRootfs: true, Disk: b}
	tp, err := s.Derive(t.Context(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tp.RootfsDir != "" || !isDiskFile(tp.BaseDisk) || b.count() != 1 || len(b.layers[0]) != 2 || u.calls.Load() != 0 {
		t.Errorf("template %+v, %d disks, %d layers unpacked", tp, b.count(), u.calls.Load())
	}
	o.Artefacts = PullOptions{}
	if tp, err = s.Derive(t.Context(), o, nil); err != nil {
		t.Fatal(err)
	}
	if !isDir(tp.RootfsDir) || !isDiskFile(tp.BaseDisk) || b.count() != 1 || calls.Load() != 1 {
		t.Errorf("template %+v, %d disks, %d calls", tp, b.count(), calls.Load())
	}
	checkIdle(t, s)
}

// The zstd layer unpacks to the same files, and its diff ID is the digest
// of the tar bytes.
func TestStageLayerZstd(t *testing.T) {
	s, _, _ := openStore(t)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "a", Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var sums []string
	for range 2 {
		lb, tmp, err := s.impl.stageLayer(t.Context(), bytes.NewReader(buf.Bytes()), types.OCILayerZStd)
		if err != nil {
			t.Fatal(err)
		}
		if lb.diffID.String() != sha(buf.Bytes()) || lb.raw != int64(buf.Len()) || lb.size >= lb.raw/2 {
			t.Errorf("layer %+v", lb)
		}
		dst := t.TempDir()
		if err := (&testUnpacker{}).UnpackLayers(t.Context(), []string{tmp}, dst); err != nil {
			t.Fatal(err)
		}
		if readFile(t, filepath.Join(dst, "a")) != string(body) {
			t.Error("the file differs")
		}
		sums = append(sums, lb.digest.String())
		os.Remove(tmp)
	}
	if sums[0] != sums[1] {
		t.Errorf("digests %q", sums)
	}
}

// A pinned base is the image with that digest, whatever image the tag
// names.
func TestDeriveBaseDigest(t *testing.T) {
	reg := newDeriveRegistry(t)
	baseRef := reg.host + "/test/base:1"
	one := testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "one"})
	push(t, baseRef, one)
	push(t, baseRef, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "two"}))
	s, _, _ := openStore(t)
	s.SetInUse(func(string) bool { return true })
	derive := func(name, digest string, refresh bool) (*Template, error) {
		t.Helper()
		o, _ := agentLayer(t, baseRef, "sandpit.invalid/"+name+":abc", name)
		o.BaseDigest, o.Refresh = digest, refresh
		return s.Derive(t.Context(), o, nil)
	}
	check := func(name, digest string, refresh bool, want string) {
		t.Helper()
		tp, err := derive(name, digest, refresh)
		if err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, filepath.Join(tp.RootfsDir, "etc/base")); got != want {
			t.Errorf("%s has the base %q, want %q", name, got, want)
		}
	}
	// The store has the image of the tag, and the pin still wins.
	check("a", "", false, "two")
	check("b", digestOf(t, one), false, "one")
	// The next template needs no registry.
	n := reg.count.Load()
	check("c", digestOf(t, one), false, "one")
	if got := reg.count.Load() - n; got != 0 {
		t.Errorf("%d requests for a base that the store has", got)
	}
	// Refresh asks for the image of the tag.
	check("b", digestOf(t, one), true, "two")

	// The registry does not have the pinned image. The store has another
	// one with the same reference.
	gone := "sha256:" + strings.Repeat("0", 64)
	check("d", gone, false, "two")
	checkIdle(t, s)
	empty, _, _ := openStore(t)
	o, _ := agentLayer(t, baseRef, "sandpit.invalid/e:abc", "e")
	o.BaseDigest = gone
	if _, err := empty.Derive(t.Context(), o, nil); err == nil || !errors.Is(err, ErrNoImage) || !strings.Contains(err.Error(), "the base image "+baseRef) {
		t.Errorf("a pinned image that is not there: %v", err)
	}
	checkIdle(t, empty)

	for _, d := range []string{"abc", "sha256:abc", "md5:" + strings.Repeat("0", 32)} {
		if _, err := derive("f", d, false); err == nil || !strings.Contains(err.Error(), "pinned digest") {
			t.Errorf("the digest %q: %v", d, err)
		}
	}
	o.Base = baseRef + "@" + digestOf(t, one)
	if _, err := empty.Derive(t.Context(), o, nil); err == nil || !strings.Contains(err.Error(), "with no digest") {
		t.Errorf("two digests: %v", err)
	}
}

// A pull with a digest gets that image and records it with the tag.
func TestPullDigest(t *testing.T) {
	reg := newDeriveRegistry(t)
	ref := reg.host + "/test/base:1"
	one := testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "one"})
	push(t, ref, one)
	push(t, ref, testImage(t, runtime.GOARCH, map[string]string{}, map[string]string{"etc/base": "two"}))
	s, _, _ := openStore(t)
	tp, err := s.PullWith(t.Context(), ref, PullOptions{Digest: digestOf(t, one)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tp.Ref != ref || tp.Digest != digestOf(t, one) || readFile(t, filepath.Join(tp.RootfsDir, "etc/base")) != "one" {
		t.Errorf("template %+v", tp)
	}
	if got, err := s.Get(ref); err != nil || got.Digest != tp.Digest {
		t.Errorf("the tag gives %+v, %v", got, err)
	}
	// A pull with no digest gets the image of the tag.
	if tp, err = s.Pull(t.Context(), ref, nil); err != nil || readFile(t, filepath.Join(tp.RootfsDir, "etc/base")) != "two" {
		t.Errorf("template %+v, %v", tp, err)
	}
	for _, r := range []string{"oci-layout:" + filepath.Join(t.TempDir(), "nowhere"), ref + "@" + tp.Digest} {
		if _, err := s.PullWith(t.Context(), r, PullOptions{Digest: tp.Digest}, nil); err == nil || !strings.Contains(err.Error(), "with no digest") {
			t.Errorf("pull %s: %v", r, err)
		}
	}
}
