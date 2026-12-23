package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// testKitDescriptor returns a published descriptor of a workload kit.
func testKitDescriptor(t *testing.T, name string, caps ...spec.Capability) string {
	t.Helper()
	d := &spec.Descriptor{SchemaVersion: spec.SchemaVersion, Kind: spec.KindWorkload, DisplayName: name,
		Description: "A test kit", Provides: []string{"agent@1.0.0"}, Capabilities: caps}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func kitCap(t *testing.T, typ string, optional bool) spec.Capability {
	t.Helper()
	full, err := kits.FullType(typ)
	if err != nil {
		t.Fatal(err)
	}
	return spec.Capability{Type: full, Optional: optional, Description: "Needs\x1b " + typ}
}

// writeKitLayout writes an OCI layout with one image under tag "v1". raw is
// the descriptor annotation; empty means no annotation. It returns the kit
// reference.
func writeKitLayout(t *testing.T, raw string) string {
	t.Helper()
	img := testImage(t, nil, "/work")
	if raw != "" {
		img = mutate.Annotations(img, map[string]string{spec.AnnotationDescriptor: raw}).(v1.Image)
	}
	dir := filepath.Join(t.TempDir(), "kit")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "v1"})); err != nil {
		t.Fatal(err)
	}
	return "oci-layout:" + dir + ":v1"
}

func wantReason(t *testing.T, e *Error, reason string) {
	t.Helper()
	if e.Reason != reason {
		t.Fatalf("reason %q (%s), want %q", e.Reason, e.Message, reason)
	}
}

func TestKitPullListRemove(t *testing.T) {
	te := newTestEnv(t)
	ref := writeKitLayout(t, testKitDescriptor(t, "Test kit", kitCap(t, "sbx@1", true)))

	op, err := te.m.PullKit(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if op.Kind != OpKitPull || op.Target != ref {
		t.Errorf("operation = %s %s", op.Kind, op.Target)
	}
	o := te.wait(op)
	if o.State != OpSucceeded {
		t.Fatalf("pull: %+v", o.Err)
	}

	list := te.m.Kits()
	if len(list) != 1 || list[0].InUse || list[0].Kit == nil || list[0].Kit.DisplayName != "Test kit" {
		t.Fatalf("Kits = %+v", list)
	}
	if !slices.Equal(list[0].Kit.Capabilities, []string{"sbx@1"}) {
		t.Errorf("Capabilities = %v", list[0].Kit.Capabilities)
	}
	for _, tm := range te.m.Templates() {
		if tm.Digest == list[0].Digest {
			t.Error("the template list shows the kit")
		}
	}

	wantCode(t, te.m.RemoveKit(""), CodeInvalid)
	e := wantCode(t, te.m.RemoveKit("example.com/nosuch:1"), CodeNotFound)
	if !strings.Contains(e.Hint, "sandpit kit ls") {
		t.Errorf("hint = %q", e.Hint)
	}
	// A template is not a kit.
	te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app")})
	wantCode(t, te.m.RemoveKit("oci-layout:"+te.layout+":shell"), CodeNotFound)

	if err := te.m.RemoveKit(list[0].ID); err != nil {
		t.Fatal(err)
	}
	if l := te.m.Kits(); len(l) != 0 {
		t.Errorf("Kits after RemoveKit = %+v", l)
	}
}

func TestPullKitRefused(t *testing.T) {
	te := newTestEnv(t)
	_, err := te.m.PullKit(context.Background(), " ")
	wantCode(t, err, CodeInvalid)

	_, err = te.m.PullKit(context.Background(), "./my-kit")
	e := wantCode(t, err, CodeInvalid)
	wantReason(t, e, ReasonKitInvalid)
	if !strings.Contains(e.Hint, "sandpit kit build ./my-kit") {
		t.Errorf("hint = %q", e.Hint)
	}
	_, err = te.m.PullKit(context.Background(), "docker-archive:/x.tar")
	wantReason(t, wantCode(t, err, CodeInvalid), ReasonKitInvalid)

	// An image with no descriptor is not a kit.
	o := te.wait(mustStart(t)(te.m.PullKit(context.Background(), writeKitLayout(t, ""))))
	if o.State != OpFailed || o.Err.Code != CodeInvalid || o.Err.Reason != ReasonKitInvalid {
		t.Fatalf("pull of a plain image = %s %+v", o.State, o.Err)
	}

	// A kit whose layers are larger than the limit.
	dir := t.TempDir()
	cfg := []byte(`{"architecture":"` + goruntime.GOARCH + `","os":"linux","rootfs":{"type":"layers","diff_ids":[]}}`)
	m := ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    ocispec.Descriptor{MediaType: ocispec.MediaTypeImageConfig, Digest: digest.FromBytes(cfg), Size: int64(len(cfg))},
		Layers: []ocispec.Descriptor{{MediaType: ocispec.MediaTypeImageLayerGzip, Digest: digest.FromString("big"),
			Size: kits.MaxKitBytes + 1}},
		Annotations: map[string]string{spec.AnnotationDescriptor: testKitDescriptor(t, "Big")},
	}
	writeRawLayout(t, dir, m)
	o = te.wait(mustStart(t)(te.m.PullKit(context.Background(), "oci-layout:"+dir+":v1")))
	if o.State != OpFailed || o.Err.Reason != ReasonKitTooLarge {
		t.Fatalf("pull of a large kit = %s %+v", o.State, o.Err)
	}
	if len(te.m.Kits()) != 0 {
		t.Error("a refused pull left a kit")
	}

	// A missing layout gives an error that names the kit.
	missing := "oci-layout:" + filepath.Join(t.TempDir(), "nothing") + ":v1"
	o = te.wait(mustStart(t)(te.m.PullKit(context.Background(), missing)))
	if o.State != OpFailed || !strings.Contains(o.Err.Message, "nothing") {
		t.Fatalf("pull of a missing layout = %s %+v", o.State, o.Err)
	}
}

// TestPullKitCancelled cancels a kit pull while the registry has not
// answered: the operation fails as cancelled, and the store keeps no kit.
func TestPullKitCancelled(t *testing.T) {
	te := newTestEnv(t)
	asked := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			return
		}
		select {
		case asked <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	ref := strings.TrimPrefix(srv.URL, "http://") + "/kits/slow:1"

	op := mustStart(t)(te.m.PullKit(context.Background(), ref))
	select {
	case <-asked:
	case <-time.After(30 * time.Second):
		t.Fatal("the pull did not reach the registry")
	}
	if _, err := te.m.CancelOperation(op.ID); err != nil {
		t.Fatalf("cancel of a kit pull: %v", err)
	}
	end := waitEnd(t, te, op.ID)
	if end.State != OpFailed || end.Err == nil || end.Err.Message != "the operation was cancelled" {
		t.Fatalf("the kit.pull operation = %s %+v", end.State, end.Err)
	}
	if len(te.m.Kits()) != 0 {
		t.Error("a cancelled pull left a kit")
	}
}

func mustStart(t *testing.T) func(*Operation, error) *Operation {
	return func(op *Operation, err error) *Operation {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
}

// writeRawLayout writes an OCI layout with the manifest m under tag "v1",
// and no other blob.
func writeRawLayout(t *testing.T, dir string, m ocispec.Manifest) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	d := digest.FromBytes(raw)
	if err := os.MkdirAll(filepath.Join(dir, "blobs", "sha256"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blobs", "sha256", d.Encoded()), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	idx := ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{{MediaType: ocispec.MediaTypeImageManifest, Digest: d, Size: int64(len(raw)),
			Annotations: map[string]string{"org.opencontainers.image.ref.name": "v1"}}}}
	b, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveKitInUse(t *testing.T) {
	te := newTestEnv(t)
	ref := writeKitLayout(t, testKitDescriptor(t, "Used kit"))
	te.mustOp(te.m.PullKit(context.Background(), ref))
	k := te.m.Kits()[0]

	// The store makes the image of a kit sandbox from the kit.
	src := te.tpl.KitSource(templates.KitSourceOptions{})
	c, err := kits.Compose(context.Background(), []kits.RefArgs{{Ref: ref}}, kits.ComposeOptions{Source: src})
	src.Close()
	if err != nil {
		t.Fatal(err)
	}
	composed, err := te.tpl.CommitAssembled(context.Background(), templates.AssembledOptions{
		Image: c.Image, Tag: c.Tag(), Kits: []string{c.Kits[0].Digest}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "kitbox"), Template: composed.Ref})
	if sb.Template.Digest != composed.Digest {
		t.Fatalf("sandbox template %s, want %s", sb.Template.Digest, composed.Digest)
	}

	if l := te.m.Kits(); len(l) != 1 || !l[0].InUse {
		t.Fatalf("Kits = %+v, want the kit in use", l)
	}
	e := wantCode(t, te.m.RemoveKit(k.ID), CodeConflict)
	if !strings.Contains(e.Hint, "sandpit rm "+sb.Name) {
		t.Errorf("hint = %q", e.Hint)
	}

	te.mustOp(te.m.Remove(context.Background(), sb.ID, true))
	if err := te.m.RemoveKit(ref); err != nil {
		t.Fatalf("RemoveKit after the sandbox is gone = %v", err)
	}
}

func TestInspectKit(t *testing.T) {
	te := newTestEnv(t)
	// Sandpit never claims kvm@1 and usb-device@1: it has no nested KVM
	// and no USB passthrough.
	usb := kitCap(t, "usb-device@1", true)
	usb.Config = map[string]any{"class": "smart-card"}
	ref := writeKitLayout(t, testKitDescriptor(t, "Inspect", kitCap(t, "kvm@1", true), usb))

	// A kit that is not on the host needs Remote.
	_, err := te.m.InspectKit(context.Background(), KitInspectRequest{Kits: []kits.RefArgs{{Ref: ref}}})
	e := wantCode(t, err, CodeNotFound)
	if !strings.Contains(e.Hint, "sandpit kit pull "+ref) {
		t.Errorf("hint = %q", e.Hint)
	}

	ins, err := te.m.InspectKit(context.Background(), KitInspectRequest{Kits: []kits.RefArgs{{Ref: ref}}, Remote: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(ins.Kits) != 1 || ins.Kits[0].Kit.DisplayName != "Inspect" || !ins.Kits[0].PulledAt.IsZero() {
		t.Errorf("Kits = %+v", ins.Kits)
	}
	if len(ins.Capabilities) != 2 || len(ins.Unsupported) != 0 {
		t.Errorf("Capabilities = %+v, Unsupported = %v", ins.Capabilities, ins.Unsupported)
	}
	for _, c := range ins.Capabilities {
		if c.Selected || c.Claimed || c.Message == "" || strings.ContainsRune(c.Description, 0x1b) {
			t.Errorf("capability %+v: an unclaimed optional type is skipped, with clean text", c)
		}
	}
	if len(te.m.Kits()) != 0 {
		t.Error("an inspection stored a kit")
	}

	// After a pull, the store gives the kit.
	te.mustOp(te.m.PullKit(context.Background(), ref))
	ins, err = te.m.InspectKit(context.Background(), KitInspectRequest{Kits: []kits.RefArgs{{Ref: ref}}, RejectCapabilities: []string{"kvm@1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ins.Kits) != 1 || ins.Kits[0].PulledAt.IsZero() {
		t.Errorf("Kits = %+v", ins.Kits)
	}

	// A required type that this daemon does not support is listed.
	req := writeKitLayout(t, testKitDescriptor(t, "Needs", kitCap(t, "kvm@1", false)))
	ins, err = te.m.InspectKit(context.Background(), KitInspectRequest{Kits: []kits.RefArgs{{Ref: req}}, Remote: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ins.Unsupported, []string{"kvm@1"}) || len(ins.Capabilities) != 1 || ins.Capabilities[0].Type != "kvm@1" ||
		ins.Capabilities[0].Optional || ins.Capabilities[0].Claimed || len(ins.Kits) != 1 {
		t.Errorf("inspection = %+v", ins)
	}

	// Bad requests.
	_, err = te.m.InspectKit(context.Background(), KitInspectRequest{})
	wantReason(t, wantCode(t, err, CodeInvalid), ReasonKitInvalid)
	_, err = te.m.InspectKit(context.Background(), KitInspectRequest{Kits: []kits.RefArgs{{Ref: ref}}, RejectCapabilities: []string{"bad type!"}})
	wantCode(t, err, CodeInvalid)
	_, err = te.m.InspectKit(context.Background(), KitInspectRequest{Kits: []kits.RefArgs{{Ref: ref}, {Ref: ref}}})
	wantCode(t, err, CodeInvalid)
	_, err = te.m.InspectKit(context.Background(), KitInspectRequest{Kits: []kits.RefArgs{{Ref: "./folder"}}})
	wantCode(t, err, CodeInvalid)
	// A secret argument value never shows in an error.
	_, err = te.m.InspectKit(context.Background(), KitInspectRequest{Kits: []kits.RefArgs{{Ref: ref, Args: map[string]string{"bad name": "s3cr3tvalue"}}}})
	if err == nil || strings.Contains(err.Error(), "s3cr3tvalue") {
		t.Errorf("error = %v", err)
	}
}

func TestKitErrorMapping(t *testing.T) {
	if kitError(nil, CodeInternal, "") != nil {
		t.Error("kitError(nil) is not nil")
	}
	e := wantCode(t, kitError(&kits.Error{Reason: kits.ReasonTooLarge, Message: "big\x1b"}, CodeInternal, ""), CodeInvalid)
	if e.Reason != ReasonKitTooLarge || e.Message != "big" {
		t.Errorf("error = %+v", e)
	}
	wantCode(t, kitError(context.Canceled, CodeInternal, ""), CodeUnavailable)
	wantCode(t, kitError(templates.ErrNotFound, CodeInternal, "x"), CodeNotFound)
	wantCode(t, kitError(os.ErrNotExist, CodeInternal, ""), CodeNotFound)
	own := &Error{Code: CodeConflict, Message: "own"}
	if kitError(own, CodeInternal, "") != own {
		t.Error("kitError changed an *Error")
	}
}

func TestKitSourceKeepsNoLease(t *testing.T) {
	te := newTestEnv(t)
	stored := writeKitLayout(t, testKitDescriptor(t, "Stored kit"))
	other := writeKitLayout(t, testKitDescriptor(t, "Layout kit"))
	te.mustOp(te.m.PullKit(context.Background(), stored))

	src := te.m.impl.kitSource()
	if src == nil {
		t.Fatal("kitSource = nil with a template store")
	}
	// A stored kit and an OCI layout that is not in the store compose.
	for _, ref := range []string{stored, other} {
		refs, err := kits.NormaliseRefArgs([]kits.RefArgs{{Ref: ref}})
		if err != nil {
			t.Fatal(err)
		}
		c, err := kits.Compose(context.Background(), refs, kits.ComposeOptions{Source: src})
		if err != nil {
			t.Fatalf("Compose %s = %v", ref, err)
		}
		if len(c.Kits) != 1 {
			t.Fatalf("Compose %s gave %d kits, want 1", ref, len(c.Kits))
		}
	}
	if len(te.m.Kits()) != 1 {
		t.Error("a composition stored the OCI layout")
	}
	// A registry kit that is not in the store is not found.
	if _, err := src.Stored(context.Background(), "docker.io/acme/missing:1"); !errors.Is(err, templates.ErrNotFound) {
		t.Errorf("Stored of a missing registry kit = %v, want ErrNotFound", err)
	}
	// The source keeps no lease, so the kit can go at once.
	if err := te.m.RemoveKit(stored); err != nil {
		t.Fatalf("RemoveKit after a composition = %v", err)
	}
	if (&manager{}).kitSource() != nil {
		t.Error("kitSource of a manager without a template store is not nil")
	}
}
