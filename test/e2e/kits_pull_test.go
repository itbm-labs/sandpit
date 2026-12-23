//go:build e2e

package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// kitRepo is the repository of the test kits on the fake ghcr.io.
const kitRepo = "ghcr.io/sandpit-e2e"

// e2eKitDescriptor returns the descriptor annotation of a test kit. The
// description has a control character, which the daemon must remove. The
// kit asks for kvm@1, a type that the daemon does not claim.
func e2eKitDescriptor(t *testing.T, display, provides, description string) string {
	t.Helper()
	full, err := kits.FullType("kvm@1")
	if err != nil {
		t.Fatal(err)
	}
	d := &spec.Descriptor{
		SchemaVersion: spec.SchemaVersion,
		Kind:          spec.KindWorkload,
		DisplayName:   display,
		Description:   description,
		Version:       "1.0.0",
		Licenses:      []string{"Apache-2.0"},
		Provides:      []string{provides + "@1.0.0"},
		Capabilities:  []spec.Capability{{Type: full, Optional: true}},
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// e2eKitImage makes an image for linux and the architecture of the host,
// with one small layer. raw is the descriptor annotation; with no raw,
// the image is not a kit.
func e2eKitImage(t *testing.T, raw string) v1.Image {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	data := []byte("kit file\n")
	if err := tw.WriteHeader(&tar.Header{Name: "kit/file.txt", Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
	}, tarball.WithMediaType(types.OCILayer))
	if err != nil {
		t.Fatal(err)
	}
	img := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS, cfg.Architecture = "linux", runtime.GOARCH
	if img, err = mutate.ConfigFile(img, cfg); err != nil {
		t.Fatal(err)
	}
	if img, err = mutate.AppendLayers(img, layer); err != nil {
		t.Fatal(err)
	}
	if raw != "" {
		img = mutate.Annotations(img, map[string]string{spec.AnnotationDescriptor: raw}).(v1.Image)
	}
	return img
}

// pushKitImages pushes images to reg by repository and tag, for example
// "kit:1", with no authentication.
func pushKitImages(t *testing.T, reg http.Handler, imgs map[string]v1.Image) {
	t.Helper()
	srv := httptest.NewServer(reg)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	for tag, img := range imgs {
		ref, err := name.ParseReference(host+"/sandpit-e2e/"+tag, name.Insecure)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Write(ref, img); err != nil {
			t.Fatalf("push %s: %v", tag, err)
		}
	}
}

func imageDigest(t *testing.T, img v1.Image) string {
	t.Helper()
	d, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d.String()
}

// waitKitPull starts a kit pull and waits for its operation. It returns
// the error of the start or of the operation.
func waitKitPull(ctx context.Context, c *client.Client, ref string) error {
	op, err := c.PullKit(ctx, ref)
	if err != nil {
		return err
	}
	if op.Kind != api.OperationKindKitPull {
		return errors.New("the operation has the kind " + string(op.Kind))
	}
	_, err = c.Wait(ctx, op.Id)
	return err
}

func wantKitPullErr(t *testing.T, err error, code, reason string) *client.Error {
	t.Helper()
	var e *client.Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v (%T), want a *client.Error", err, err)
	}
	if e.Code != code || e.Reason != reason {
		t.Fatalf("error = %s %q (%s), want %s %q", e.Code, e.Reason, e.Message, code, reason)
	}
	return e
}

// TestKitPull pulls kits from a registry and from an OCI layout on the
// host into the template store of the daemon, and checks the list, the
// inspection, the limits and the removal. The registry is an in-memory
// registry that the FakeNet serves as ghcr.io; the daemon reaches it
// through the proxy of the FakeNet.
func TestKitPull(t *testing.T) {
	f := NewFakeNet(t)
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	f.Handle("ghcr.io", reg)

	kitImg := e2eKitImage(t, e2eKitDescriptor(t, "E2E kit", "e2e-kit", "A kit\x1b[31m for the e2e tests"))
	bigRaw := e2eKitDescriptor(t, "Big kit", "big-kit", strings.Repeat("x", kits.MaxDescriptorBytes))
	pushKitImages(t, reg, map[string]v1.Image{
		"kit:1":   kitImg,
		"plain:1": e2eKitImage(t, ""),
		"big:1":   e2eKitImage(t, bigRaw),
	})
	kitDigest := imageDigest(t, kitImg)

	d := NewDaemon(t, WithoutTemplate(), WithEnv(
		"HTTPS_PROXY="+f.ProxyURL, "https_proxy="+f.ProxyURL, "NO_PROXY=", "no_proxy=",
		"SSL_CERT_FILE="+f.CAFile,
	))
	c := d.Client()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// A pull by tag.
	ref := kitRepo + "/kit:1"
	if err := waitKitPull(ctx, c, ref); err != nil {
		t.Fatalf("pull %s: %v", ref, err)
	}
	if len(f.RequestsTo("ghcr.io")) == 0 {
		t.Error("the fake registry got no request")
	}
	list, err := c.ListKits(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("ListKits = %+v, want one kit", list)
	}
	k := list[0]
	if k.Ref != ref || k.Digest != kitDigest || k.Kind != api.KitKindWorkload || k.SizeBytes <= 0 ||
		k.InUse == nil || *k.InUse || !slices.Equal(k.Capabilities, []string{"kvm@1"}) {
		t.Errorf("kit = %+v", k)
	}
	if k.DisplayName == nil || *k.DisplayName != "E2E kit" || k.Description == nil || strings.ContainsRune(*k.Description, 0x1b) {
		t.Errorf("kit text: display name %v, description %q", k.DisplayName, str(k.Description))
	}

	// The template list does not show the kit.
	tpls, err := c.ListTemplates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tp := range tpls {
		if strings.Contains(tp.Ref, "sandpit-e2e") || tp.Digest == kitDigest {
			t.Errorf("the template list has the kit: %+v", tp)
		}
	}
	if out := d.MustRun(t, "template", "ls").Stdout; strings.Contains(out, "sandpit-e2e") {
		t.Errorf("template ls shows the kit:\n%s", out)
	}

	// A pull by digest gives the same kit.
	if err := waitKitPull(ctx, c, kitRepo+"/kit@"+kitDigest); err != nil {
		t.Fatalf("pull by digest: %v", err)
	}
	if list, err = c.ListKits(ctx); err != nil || len(list) != 1 || list[0].Id != k.Id {
		t.Fatalf("ListKits after a pull by digest = %+v, %v", list, err)
	}

	// An inspection of the stored kit: the daemon does not claim kvm@1,
	// so the optional request is skipped and nothing is unsupported.
	ins, err := c.InspectKit(ctx, api.KitInspectRequest{Kits: []api.KitRefArgs{{Ref: ref}}})
	if err != nil {
		t.Fatalf("InspectKit: %v", err)
	}
	if len(ins.Kits) != 1 || ins.Kits[0].Digest != kitDigest || len(ins.Capabilities) != 1 || ins.Unsupported != nil {
		t.Errorf("inspection = %+v", ins)
	} else if cp := ins.Capabilities[0]; cp.Type != "kvm@1" || cp.Claimed || cp.Decision == nil || cp.Decision.Accepted {
		t.Errorf("capability = %+v", cp)
	}

	// Kits that the daemon refuses.
	err = waitKitPull(ctx, c, kitRepo+"/plain:1")
	wantKitPullErr(t, err, client.CodeInvalid, client.ReasonKitInvalid)
	err = waitKitPull(ctx, c, kitRepo+"/big:1")
	e := wantKitPullErr(t, err, client.CodeInvalid, client.ReasonKitTooLarge)
	if strings.Contains(e.Message, "xxxxxxxx") {
		t.Error("the error repeats the descriptor")
	}
	err = waitKitPull(ctx, c, "./my-kit")
	e = wantKitPullErr(t, err, client.CodeInvalid, client.ReasonKitInvalid)
	if !strings.Contains(e.Hint, "sandpit kit build ./my-kit") {
		t.Errorf("hint for a kit folder = %q", e.Hint)
	}
	err = waitKitPull(ctx, c, kitRepo+"/missing:1")
	wantKitPullErr(t, err, client.CodeNotFound, "")

	// A pull from an OCI layout on the host (the socket has the admin
	// scope).
	dir := filepath.Join(t.TempDir(), "layout")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	layoutImg := e2eKitImage(t, e2eKitDescriptor(t, "Layout kit", "layout-kit", "A kit in a folder"))
	if err := lp.AppendImage(layoutImg, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "v1"})); err != nil {
		t.Fatal(err)
	}
	if err := waitKitPull(ctx, c, "oci-layout:"+dir+":v1"); err != nil {
		t.Fatalf("pull from an OCI layout: %v", err)
	}
	if list, err = c.ListKits(ctx); err != nil || len(list) != 2 {
		t.Fatalf("ListKits after the layout pull = %+v, %v", list, err)
	}

	// Removal.
	for _, kk := range list {
		if err := c.RemoveKit(ctx, kk.Id); err != nil {
			t.Fatalf("RemoveKit %s: %v", kk.Ref, err)
		}
	}
	if list, err = c.ListKits(ctx); err != nil || len(list) != 0 {
		t.Fatalf("ListKits after the removals = %+v, %v", list, err)
	}
	if err := c.RemoveKit(ctx, k.Id); !client.IsNotFound(err) {
		t.Errorf("RemoveKit of a removed kit = %v, want not found", err)
	}
}
