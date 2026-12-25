package sandbox

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/kits"
)

// kitExamples is the folder of the example kits.
const kitExamples = "../../examples/kits"

// recipeFrom matches the image of each build stage of a recipe.
var recipeFrom = regexp.MustCompile(`(?m)^FROM\s+(\S+)`)

// TestKitExamples checks each kit folder in examples/kits: the descriptor
// is valid, Sandpit supports each type that the kit needs, the base images
// are public, and docs/kits.md shows the same files.
func TestKitExamples(t *testing.T) {
	dirs, err := os.ReadDir(kitExamples)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile("../../docs/kits.md")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, e := range dirs {
		if !e.IsDir() {
			continue
		}
		t.Run(e.Name(), func(t *testing.T) {
			dir, err := filepath.Abs(filepath.Join(kitExamples, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			f, err := kits.OpenFolder(dir)
			if err != nil {
				t.Fatal(err)
			}
			kinds[f.Kind()] = true
			raw, err := os.ReadFile(filepath.Join(dir, f.File))
			if err != nil {
				t.Fatal(err)
			}
			warnings, err := spec.ValidateDeclarations(raw, f.Descriptor)
			if err != nil || len(warnings) > 0 {
				t.Errorf("the descriptor is not valid: %v, warnings %q", err, warnings)
			}
			for _, cp := range spec.DeclaredCapabilities(f.Descriptor.Capabilities) {
				if !cp.Optional && !kits.IsClaimed(cp.Type) {
					t.Errorf("Sandpit does not support the type %s", cp.Type)
				}
			}
			files, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				text, err := os.ReadFile(filepath.Join(dir, file.Name()))
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(strings.ReplaceAll(string(doc), "\n   ", "\n"), "\n"+string(text)+"```\n") {
					t.Errorf("docs/kits.md does not show the file %s/%s", e.Name(), file.Name())
				}
				for _, m := range recipeFrom.FindAllStringSubmatch(string(text), -1) {
					if !slices.Contains([]string{"scratch", "alpine:3.22"}, m[1]) {
						t.Errorf("%s has the base image %s: use a public image that the balanced preset allows", file.Name(), m[1])
					}
				}
			}
		})
	}
	if !kinds[spec.KindWorkload] || !kinds[spec.KindMixin] {
		t.Errorf("the examples have the kinds %v, want a workload and a mixin", kinds)
	}
}
