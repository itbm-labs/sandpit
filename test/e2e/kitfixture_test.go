//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The kit fixture of the kit tests.
//
// A workload kit needs an image that a sandbox can boot. The fixture takes
// the image of the test template (SANDPIT_E2E_TEMPLATE, by default
// alpine:3.22) from the template store of a daemon, gives it OCI media
// types and a kit descriptor, and writes it to an OCI layout on the host.
// The daemon then reads the kit from "oci-layout:DIR:TAG". The fixture
// needs no registry and no network.

// e2eKit describes a test kit for writeE2EKit.
type e2eKit struct {
	// version is the version of the descriptor. A new version gives a new
	// digest.
	version string
	// caps are the capability requests of the kit.
	caps []spec.Capability
	// args are the arguments that the kit declares.
	args map[string]spec.Arg
}

// templateImage returns the image of the test template from the template
// store of d.
func templateImage(t *testing.T, d *Daemon) v1.Image {
	t.Helper()
	d.PullTemplate(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	list, err := d.Client().ListTemplates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want, err := templates.NormaliseRef(suite.template)
	if err != nil {
		t.Fatalf("the test template %s: %v", suite.template, err)
	}
	var tpl *api.Template
	for i := range list {
		if list[i].Ref == want || len(list) == 1 {
			tpl = &list[i]
			break
		}
	}
	if tpl == nil {
		t.Fatalf("the daemon does not have the test template %s: %+v", want, list)
	}
	p, err := layout.FromPath(filepath.Join(d.Paths.TemplatesDir(), "layout"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := v1.NewHash(tpl.Digest)
	if err != nil {
		t.Fatal(err)
	}
	img, err := p.Image(h)
	if err != nil {
		t.Fatalf("read the test template from the store: %v", err)
	}
	return img
}

// kitImage returns src with OCI media types and the descriptor of k.
func kitImage(t *testing.T, src v1.Image, display string, k e2eKit) v1.Image {
	t.Helper()
	srcCfg, err := src.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	layers, err := src.Layers()
	if err != nil {
		t.Fatal(err)
	}
	img := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
	for _, l := range layers {
		// The bytes of a gzip layer are the same in the Docker and the
		// OCI formats; only the media type changes.
		if img, err = mutate.Append(img, mutate.Addendum{Layer: l, MediaType: types.OCILayer}); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS, cfg.Architecture, cfg.Variant = srcCfg.OS, srcCfg.Architecture, srcCfg.Variant
	cfg.Config = srcCfg.Config
	if img, err = mutate.ConfigFile(img, cfg); err != nil {
		t.Fatal(err)
	}
	version := k.version
	if version == "" {
		version = "1.0.0"
	}
	d := &spec.Descriptor{
		SchemaVersion: spec.SchemaVersion,
		Kind:          spec.KindWorkload,
		DisplayName:   display,
		Description:   "A workload kit of the e2e tests",
		Version:       version,
		Provides:      []string{"e2e-agent@" + version},
		Capabilities:  k.caps,
		Args:          k.args,
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	out, ok := mutate.Annotations(img, map[string]string{spec.AnnotationDescriptor: string(raw)}).(v1.Image)
	if !ok {
		t.Fatal("the annotated kit is not an image")
	}
	return out
}

// writeE2EKit writes the kit k, made from the test template of d, to the
// OCI layout dir under tag, and returns its reference. A layout that is
// there already is replaced, so that the tag moves to the new kit.
func writeE2EKit(t *testing.T, d *Daemon, dir, tag string, k e2eKit) string {
	t.Helper()
	img := kitImage(t, templateImage(t, d), "E2E workload kit", k)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": tag})); err != nil {
		t.Fatal(err)
	}
	return kits.PrefixLayout + dir + ":" + tag
}

// newE2EKit writes the kit k to a new OCI layout and returns its
// reference and its folder.
func newE2EKit(t *testing.T, d *Daemon, k e2eKit) (ref, dir string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "kit")
	return writeE2EKit(t, d, dir, "1.0", k), dir
}

// e2eCap returns a capability request of the type typ (short or full
// form).
func e2eCap(t *testing.T, typ string, optional bool) spec.Capability {
	t.Helper()
	full, err := kits.FullType(typ)
	if err != nil {
		t.Fatal(err)
	}
	return spec.Capability{Type: full, Optional: optional, Description: "A request of " + typ}
}
