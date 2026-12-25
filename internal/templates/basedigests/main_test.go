package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// testBases starts a registry and makes it the source of the base
// templates.
func testBases(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	image := strings.TrimPrefix(srv.URL, "http://") + "/sandpit/base:1"
	restore, err := officialtemplates.ReplaceBases(image, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	return image
}

// layer adds a layer and the label of the base template base to img.
func layer(t *testing.T, img v1.Image, arch, base string) v1.Image {
	t.Helper()
	l, err := random.Layer(64, "application/vnd.oci.image.layer.v1.tar+gzip")
	if err != nil {
		t.Fatal(err)
	}
	if img, err = mutate.AppendLayers(img, l); err != nil {
		t.Fatal(err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS, cfg.Architecture = "linux", arch
	cfg.Config.Labels = map[string]string{officialtemplates.LabelBase: base}
	if img, err = mutate.ConfigFile(img, cfg); err != nil {
		t.Fatal(err)
	}
	return img
}

// push writes an index with images (by architecture) and an attestation
// manifest, as BuildKit makes it.
func push(t *testing.T, ref string, images map[string]v1.Image) {
	t.Helper()
	att, err := random.Image(16, 1)
	if err != nil {
		t.Fatal(err)
	}
	idx := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{
		Add: att, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "unknown", Architecture: "unknown"}},
	})
	for _, arch := range archs {
		if img := images[arch]; img != nil {
			idx = mutate.AppendManifests(idx, mutate.IndexAddendum{
				Add: img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: arch}},
			})
		}
	}
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(r, idx); err != nil {
		t.Fatal(err)
	}
}

// pushAll writes the three base templates of one build. It returns the
// images by base template and architecture.
func pushAll(t *testing.T) map[string]map[string]v1.Image {
	t.Helper()
	out := map[string]map[string]v1.Image{}
	last := map[string]v1.Image{"amd64": empty.Image, "arm64": empty.Image}
	for _, b := range officialtemplates.Bases() {
		out[b.Name] = map[string]v1.Image{}
		for _, arch := range archs {
			last[arch] = layer(t, last[arch], arch, b.Name)
			out[b.Name][arch] = last[arch]
		}
		push(t, b.Ref, out[b.Name])
	}
	return out
}

func TestRun(t *testing.T) {
	image := testBases(t)
	images := pushAll(t)
	var out, warn bytes.Buffer
	if err := run(context.Background(), false, &out, &warn); err != nil {
		t.Fatal(err)
	}
	if warn.Len() > 0 {
		t.Errorf("the command wrote a warning: %s", warn.String())
	}
	// A build with the output as the value of defaultBaseDigests has the
	// digest of each image.
	restore, err := officialtemplates.ReplaceBases(image, strings.TrimSuffix(out.String(), "\n"))
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	for _, b := range officialtemplates.Bases() {
		for _, arch := range archs {
			want, err := images[b.Name][arch].Digest()
			if err != nil {
				t.Fatal(err)
			}
			if got := b.Digest(arch); got != want.String() {
				t.Errorf("the digest of %s for %s is %q, want %s", b.Name, arch, got, want)
			}
		}
	}
}

func TestRunMissing(t *testing.T) {
	testBases(t)
	full, _ := officialtemplates.LookupBase(officialtemplates.BaseFull)
	push(t, full.Ref, map[string]v1.Image{
		"amd64": layer(t, empty.Image, "amd64", ""), "arm64": layer(t, empty.Image, "arm64", ""),
	})
	var out, warn bytes.Buffer
	err := run(context.Background(), false, &out, &warn)
	if err == nil || !strings.Contains(err.Error(), "base:1-slim: the registry does not have the image") || out.Len() > 0 {
		t.Errorf("run = %v with the output %q, want an error for base:1-slim", err, out.String())
	}
	if err := run(context.Background(), true, &out, &warn); err != nil || out.String() != "\n" ||
		!strings.Contains(warn.String(), "no pinned base templates") {
		t.Errorf("run with -allow-missing = %v, output %q, warning %q", err, out.String(), warn.String())
	}
}

func TestRunErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, slim officialtemplates.BaseTemplate, images map[string]v1.Image)
		want   string
	}{
		{"no arm64", func(t *testing.T, slim officialtemplates.BaseTemplate, images map[string]v1.Image) {
			push(t, slim.Ref, map[string]v1.Image{"amd64": images["amd64"]})
		}, "no image for linux/arm64"},
		{"another label", func(t *testing.T, slim officialtemplates.BaseTemplate, images map[string]v1.Image) {
			push(t, slim.Ref, map[string]v1.Image{"amd64": layer(t, empty.Image, "amd64", "full"), "arm64": images["arm64"]})
		}, `label io.sandpit.template.base="full", not "slim"`},
		{"another build", func(t *testing.T, slim officialtemplates.BaseTemplate, images map[string]v1.Image) {
			push(t, slim.Ref, map[string]v1.Image{"amd64": images["amd64"], "arm64": layer(t, empty.Image, "arm64", "slim")})
		}, "base:1-docker for linux/arm64 does not have the layers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testBases(t)
			images := pushAll(t)
			slim, _ := officialtemplates.LookupBase(officialtemplates.BaseSlim)
			tc.change(t, slim, images[slim.Name])
			var out bytes.Buffer
			// These images exist, so -allow-missing does not hide the error.
			err := run(context.Background(), true, &out, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) || out.Len() > 0 {
				t.Errorf("run = %v with the output %q, want %q", err, out.String(), tc.want)
			}
		})
	}
}
