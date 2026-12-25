package templates

import (
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// sumSpace adds the space of the templates: the own part of each one, and
// each share one time.
func sumSpace(sizes map[string]Space) (total int64) {
	seen := map[string]bool{}
	for _, sp := range sizes {
		total += sp.Bytes - sp.Shared()
		for _, sh := range sp.Shares {
			if !seen[sh.ID] {
				seen[sh.ID] = true
				total += sh.Bytes
			}
		}
	}
	return total
}

// TestSpace checks that the sizes of the templates add up to the disk space
// of the store, and that the removal of a template frees its own part.
func TestSpace(t *testing.T) {
	s, _, dir := openStackStore(t)
	s.impl.minShared = 0
	src := filepath.Join(t.TempDir(), "layout")
	imgs := layerImages(t)
	imgs["other"] = testImage(t, "", nil, map[string]string{"other": "other"})
	writeLayout(t, src, map[string]v1.Image(imgs))
	b := &splitBuilder{}
	ids := map[string]string{}
	for _, name := range []string{"base", "alpha", "beta", "gamma", "other"} {
		tm, err := s.PullWith(t.Context(), "oci-layout:"+src+":"+name, PullOptions{Disk: b}, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = tm.Digest
	}
	// The index files belong to no template.
	usage := func() int64 {
		n := s.Usage()
		for _, f := range []string{"index.json", "oci-layout"} {
			fi, err := os.Stat(filepath.Join(dir, "layout", f))
			if err != nil {
				t.Fatal(err)
			}
			n -= fi.Size()
		}
		return n
	}
	for _, name := range []string{"beta", "base", "gamma", "alpha", "other"} {
		sizes := s.Space()
		if got, want := sumSpace(sizes), usage(); got != want {
			t.Errorf("before the removal of %s: the sizes add up to %d, the store uses %d", name, got, want)
		}
		sp := sizes[ids[name]]
		if shared := sp.Shared(); shared < 0 || shared > sp.Bytes || (name == "other" || name == "alpha") != (shared == 0) {
			t.Errorf("%s: %+v", name, sp)
		}
		before := usage()
		remove(t, s, ids[name])
		if freed := before - usage(); freed != sp.Bytes-sp.Shared() {
			t.Errorf("the removal of %s freed %d, want %d", name, freed, sp.Bytes-sp.Shared())
		}
	}
	if got := s.Space(); len(got) != 0 {
		t.Errorf("the sizes of an empty store: %+v", got)
	}
}
