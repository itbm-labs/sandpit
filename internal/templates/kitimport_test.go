package templates

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"

	"github.com/itbm-labs/sandpit/internal/kits"
)

// TestImportKit imports an OCI layout with a kit image, as sandpit kit
// build sends it. The store keeps a kit with the references of the
// import, and the layout can go after the import.
func TestImportKit(t *testing.T) {
	s, _, _ := openStore(t)
	img := kitImage(t, kitDescriptor(t, spec.KindWorkload, "Built"), map[string]string{"opt/built/x": "x"})
	dir := filepath.Join(t.TempDir(), "stage")
	writeLayout(t, dir, map[string]v1.Image{"other:9": img})

	var lines []string
	k, err := s.Import(context.Background(), ImportOptions{
		Source: "oci-layout:" + dir,
		Refs:   []string{"sandpit.invalid/kit/built:0123456789ab", "example.com/team/built:1"},
	}, func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if !k.IsKit() || k.Kit.DisplayName != "Built" || k.Kit.Kind != spec.KindWorkload || k.Digest != digestOf(t, img) {
		t.Fatalf("kit = %+v, %+v", k, k.Kit)
	}
	want := []string{"example.com/team/built:1", "sandpit.invalid/kit/built:0123456789ab"}
	got := slices.Clone(k.Refs)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("refs %q, want %q", k.Refs, want)
	}
	if k.RootfsDir != "" || k.BaseDisk != "" {
		t.Errorf("a kit import makes artefacts: %+v", k)
	}
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "importing kit sandpit.invalid/kit/built:0123456789ab") ||
		!strings.HasPrefix(lines[len(lines)-1], "imported kit sandpit.invalid/kit/built:0123456789ab") {
		t.Errorf("progress %q", lines)
	}

	// The layout can go: the store has copies of the blobs.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	for _, key := range append(want, k.ID) {
		got, err := s.FindKit(key)
		if err != nil || got.Digest != k.Digest || !got.IsKit() {
			t.Errorf("FindKit %s: %+v, %v", key, got, err)
		}
	}
	if _, err := s.Get("example.com/team/built:1"); err == nil {
		t.Error("the kit is a template")
	}
	for _, tp := range append(s.List(), s.Kits()...) {
		for _, r := range append([]string{tp.Ref}, tp.Refs...) {
			if strings.Contains(r, dir) || strings.HasPrefix(r, kits.PrefixLayout) {
				t.Errorf("the store records the stage %q", r)
			}
		}
	}
	src := s.KitSource(KitSourceOptions{})
	defer src.Close()
	c, err := kits.Compose(context.Background(), []kits.RefArgs{{Ref: "example.com/team/built:1"}}, kits.ComposeOptions{Source: src, VerifyLayers: true})
	if err != nil {
		t.Fatalf("Compose from the store = %v", err)
	}
	if len(c.Kits) != 1 || c.Kits[0].Digest != k.Digest {
		t.Errorf("composition pins %+v", c.Kits)
	}

	// A second import of the same image moves no other reference.
	again, err := s.Import(context.Background(), ImportOptions{Source: "oci-layout:" + rewriteLayout(t, img), Refs: []string{"example.com/team/built:2"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.Digest != k.Digest || !slices.Contains(again.Refs, "example.com/team/built:2") || !slices.Contains(again.Refs, "example.com/team/built:1") {
		t.Errorf("second import = %+v", again)
	}
}

// TestImportKitIndex imports a kit with the descriptor on the image index,
// as some builders write it.
func TestImportKitIndex(t *testing.T) {
	s, _, _ := openStore(t)
	raw := kitDescriptor(t, spec.KindMixin, "Indexed")
	img := kitImage(t, "", map[string]string{"opt/m/x": "x"})
	idx := kitIndex(t, img, raw)
	dir := filepath.Join(t.TempDir(), "stage")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendIndex(idx); err != nil {
		t.Fatal(err)
	}
	k, err := s.Import(context.Background(), ImportOptions{Source: "oci-layout:" + dir, Refs: []string{"example.com/m:1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !k.IsKit() || k.Kit.Kind != spec.KindMixin || k.Digest != digestOf(t, img) || k.Kit.Indexes["example.com/m:1"] != indexDigest(t, idx) {
		t.Fatalf("kit = %+v, %+v", k, k.Kit)
	}
}

// TestImportKitErrors checks that a layout with a kit descriptor that is
// not valid gives a kit error and leaves no template.
func TestImportKitErrors(t *testing.T) {
	s, _, _ := openStore(t)
	for name, raw := range map[string]string{
		"not JSON":    "{",
		"wrong kind":  strings.Replace(kitDescriptor(t, spec.KindWorkload, "Bad"), `"kind":"workload"`, `"kind":"set"`, 1),
		"old version": strings.Replace(kitDescriptor(t, spec.KindWorkload, "Bad"), `"schemaVersion":"3"`, `"schemaVersion":"2"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			img := kitImage(t, raw, map[string]string{"x": "x"})
			dir := filepath.Join(t.TempDir(), "stage")
			writeLayout(t, dir, map[string]v1.Image{"x": img})
			_, err := s.Import(context.Background(), ImportOptions{Source: "oci-layout:" + dir, Refs: []string{"example.com/bad:1"}}, nil)
			if err == nil {
				t.Fatal("no error")
			}
			wantKitReason(t, err, kits.ReasonInvalid)
			if !strings.Contains(err.Error(), "example.com/bad:1") {
				t.Errorf("error %q does not name the reference", err)
			}
			if _, err := s.FindKit("example.com/bad:1"); err == nil {
				t.Error("the store has the kit")
			}
			if _, err := s.Get("example.com/bad:1"); err == nil {
				t.Error("the store has the reference")
			}
		})
	}
}

// TestImportTemplateNoDescriptor checks that a layout without a kit
// descriptor stays a template.
func TestImportTemplateNoDescriptor(t *testing.T) {
	s, _, _ := openStore(t)
	img := kitImage(t, "", map[string]string{"hello": "world"})
	dir := filepath.Join(t.TempDir(), "stage")
	writeLayout(t, dir, map[string]v1.Image{"x": img})
	tmpl, err := s.Import(context.Background(), ImportOptions{Source: "oci-layout:" + dir, Refs: []string{"plain:1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tmpl.Kit != nil || tmpl.RootfsDir == "" {
		t.Fatalf("template = %+v", tmpl)
	}
}

// rewriteLayout writes img into a new OCI layout and returns its folder.
func rewriteLayout(t *testing.T, img v1.Image) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "stage")
	writeLayout(t, dir, map[string]v1.Image{"y": img})
	return dir
}
