package templates

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// TestImportLayout imports an OCI layout with one image. The store records
// the references of the import, never the layout folder, so the folder can
// go after the import.
func TestImportLayout(t *testing.T) {
	s, _, _ := openStore(t)
	img := testImage(t, runtime.GOARCH, map[string]string{"k": "v"}, map[string]string{"hello": "world"})
	dir := filepath.Join(t.TempDir(), "stage")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	// An annotation with another name: Import does not record it.
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{annotationRefName: "other:9"})); err != nil {
		t.Fatal(err)
	}
	var lines []string
	tmpl, err := s.Import(context.Background(), ImportOptions{
		Source: "oci-layout:" + dir,
		Refs:   []string{"my-template:1", " my-template:1 ", "example.com/team/tool:2"},
	}, func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if tmpl.Digest != digestOf(t, img) {
		t.Errorf("digest %s, want %s", tmpl.Digest, digestOf(t, img))
	}
	want := []string{"docker.io/library/my-template:1", "example.com/team/tool:2"}
	if !slices.Equal(tmpl.Refs, want) {
		t.Errorf("refs %q, want %q", tmpl.Refs, want)
	}
	if got := readFile(t, filepath.Join(tmpl.RootfsDir, "hello")); got != "world" {
		t.Errorf("hello = %q", got)
	}
	if tmpl.Config.Labels["k"] != "v" {
		t.Errorf("labels %v", tmpl.Config.Labels)
	}
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "importing docker.io/library/my-template:1") ||
		!strings.HasPrefix(lines[len(lines)-1], "imported docker.io/library/my-template:1") {
		t.Errorf("progress %q", lines)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"my-template:1", "example.com/team/tool:2", tmpl.ID} {
		if got, err := s.Get(key); err != nil || got.Digest != tmpl.Digest {
			t.Errorf("Get %s after the stage is gone: %v, %v", key, got, err)
		}
	}
	for _, tp := range s.List() {
		for _, r := range tp.Refs {
			if strings.Contains(r, dir) || strings.HasPrefix(r, "oci-layout:") {
				t.Errorf("the store records the stage %q", r)
			}
		}
	}
}

// TestImportDockerArchive imports a Docker archive. The store records the
// references of the import, not the RepoTags of the archive: the archive
// comes from a client and cannot move the references of other templates.
func TestImportDockerArchive(t *testing.T) {
	s, _, _ := openStore(t)
	s.SetInUse(func(string) bool { return false })
	other := testImage(t, runtime.GOARCH, nil, map[string]string{"a": "1"})
	otherLayout := filepath.Join(t.TempDir(), "other")
	writeLayout(t, otherLayout, map[string]v1.Image{"x": other})
	if _, err := s.Import(context.Background(), ImportOptions{Source: "oci-layout:" + otherLayout, Refs: []string{"victim:1"}}, nil); err != nil {
		t.Fatal(err)
	}

	img := testImage(t, runtime.GOARCH, nil, map[string]string{"hello": "archive"})
	p := filepath.Join(t.TempDir(), "image.tar")
	if err := tarball.WriteToFile(p, name.MustParseReference("victim:1"), img); err != nil {
		t.Fatal(err)
	}
	tmpl, err := s.Import(context.Background(), ImportOptions{Source: "docker-archive:" + p, Refs: []string{"new:1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tmpl.Refs, []string{"docker.io/library/new:1"}) {
		t.Errorf("refs %q", tmpl.Refs)
	}
	if got := readFile(t, filepath.Join(tmpl.RootfsDir, "hello")); got != "archive" {
		t.Errorf("hello = %q", got)
	}
	if got, err := s.Get("victim:1"); err != nil || got.Digest != digestOf(t, other) {
		t.Errorf("the archive tag moved the reference victim:1: %v, %v", got, err)
	}

	// A second import of the same image adds a reference.
	again, err := s.Import(context.Background(), ImportOptions{Source: "docker-archive:" + p, Refs: []string{"new:2"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.Digest != tmpl.Digest || !slices.Contains(again.Refs, "docker.io/library/new:2") ||
		!slices.Contains(again.Refs, "docker.io/library/new:1") {
		t.Errorf("second import %+v", again)
	}

	// An import moves a reference, as a pull does. The old template has no
	// reference and no sandbox, so it goes.
	moved, err := s.Import(context.Background(), ImportOptions{Source: "docker-archive:" + p, Refs: []string{"victim:1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if moved.Digest != tmpl.Digest {
		t.Errorf("moved %+v", moved)
	}
	if _, err := s.Get(digestOf(t, other)); !errors.Is(err, ErrNotFound) {
		t.Errorf("the template with no reference is still there: %v", err)
	}
}

// TestImportErrors checks the options and the image checks of Import.
func TestImportErrors(t *testing.T) {
	s, _, _ := openStore(t)
	img := testImage(t, runtime.GOARCH, nil, map[string]string{"hello": "world"})
	dir := filepath.Join(t.TempDir(), "stage")
	writeLayout(t, dir, map[string]v1.Image{"x": img})
	wrongArch := testImage(t, "s390x-nope", nil, map[string]string{"hello": "world"})
	wrongDir := filepath.Join(t.TempDir(), "wrong")
	writeLayout(t, wrongDir, map[string]v1.Image{"x": wrongArch})
	two := filepath.Join(t.TempDir(), "two")
	writeLayout(t, two, map[string]v1.Image{"a": img, "b": wrongArch})

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		o    ImportOptions
		want string
	}{
		{"no ref", nil, ImportOptions{Source: "oci-layout:" + dir}, "needs a reference"},
		{"too many refs", nil, ImportOptions{Source: "oci-layout:" + dir, Refs: slices.Repeat([]string{"a:1"}, 17)}, "at most 16"},
		{"digest ref", nil, ImportOptions{Source: "oci-layout:" + dir, Refs: []string{"a@sha256:" + strings.Repeat("0", 64)}}, "no digest"},
		{"layout ref", nil, ImportOptions{Source: "oci-layout:" + dir, Refs: []string{"oci-layout:" + dir}}, "registry reference"},
		{"bad ref", nil, ImportOptions{Source: "oci-layout:" + dir, Refs: []string{"Bad Ref"}}, "invalid template reference"},
		{"registry source", nil, ImportOptions{Source: "ubuntu:24.04", Refs: []string{"a:1"}}, "needs an OCI layout or a Docker archive"},
		{"layout tag", nil, ImportOptions{Source: "oci-layout:" + dir + ":x", Refs: []string{"a:1"}}, "no tag"},
		{"relative path", nil, ImportOptions{Source: "oci-layout:stage", Refs: []string{"a:1"}}, "absolute"},
		{"no disk builder", nil, ImportOptions{Source: "oci-layout:" + dir, Refs: []string{"a:1"}, Artefacts: PullOptions{NoRootfs: true}}, "disk builder"},
		{"wrong platform", nil, ImportOptions{Source: "oci-layout:" + wrongDir, Refs: []string{"a:1"}}, "this host needs"},
		{"two images", nil, ImportOptions{Source: "oci-layout:" + two, Refs: []string{"a:1"}}, "import docker.io/library/a:1"},
		{"no archive", nil, ImportOptions{Source: "docker-archive:" + filepath.Join(dir, "none.tar"), Refs: []string{"a:1"}}, "import docker.io/library/a:1"},
		{"cancelled", cancelled, ImportOptions{Source: "oci-layout:" + dir, Refs: []string{"a:1"}}, "context canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := tc.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			_, err := s.Import(ctx, tc.o, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
		})
	}
	if list := s.List(); len(list) != 0 {
		t.Errorf("the failed imports left templates: %+v", list)
	}
}
