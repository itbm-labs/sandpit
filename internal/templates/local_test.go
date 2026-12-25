package templates

import (
	"context"
	"io"
	"runtime"
	"testing"

	"github.com/google/go-containerregistry/pkg/v1/types"
)

// TestLocalImages checks the access to the store by registry, repository and
// tag or digest: only the images of the repository are visible.
func TestLocalImages(t *testing.T) {
	s, _, _ := openStore(t)
	host := testRegistry(t)
	img := testImage(t, runtime.GOARCH, nil, map[string]string{"v": "1"})
	other := testImage(t, runtime.GOARCH, nil, map[string]string{"v": "2"})
	push(t, host+"/team/app:1", img)
	push(t, host+"/team/other:1", other)
	for _, ref := range []string{"/team/app:1", "/team/other:1"} {
		if _, err := s.Pull(context.Background(), host+ref, nil); err != nil {
			t.Fatal(err)
		}
	}
	want := digestOf(t, img)
	body, err := img.RawManifest()
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"1", want} {
		d, mt, b, ok := s.LocalManifest(host, "team/app", ref)
		if !ok || d != want || string(b) != string(body) {
			t.Errorf("manifest %s: %v %s", ref, ok, d)
		}
		if mm, _ := img.MediaType(); mt != string(mm) || !types.MediaType(mt).IsImage() {
			t.Errorf("manifest %s: media type %q", ref, mt)
		}
	}
	for _, c := range [][3]string{
		{host, "team/app", "2"}, {host, "team/app", digestOf(t, other)}, {host, "team", "1"},
		{"index.docker.io", "team/app", "1"}, {host, "team/app", ""}, {host, "team/app", "sha256:x"},
	} {
		if d, _, _, ok := s.LocalManifest(c[0], c[1], c[2]); ok {
			t.Errorf("LocalManifest%q gave %s", c, d)
		}
	}

	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	ld, _ := layers[0].Digest()
	cd, _ := img.ConfigName()
	for _, d := range []string{ld.String(), cd.String()} {
		r, size, ok := s.LocalBlob(host, "team/app", d)
		if !ok {
			t.Fatalf("no blob %s", d)
		}
		b, err := io.ReadAll(r)
		r.Close()
		if err != nil || int64(len(b)) != size || size == 0 {
			t.Errorf("blob %s: %d bytes of %d, %v", d, len(b), size, err)
		}
		// A client must know the repository of a blob.
		if r, _, ok := s.LocalBlob(host, "team/other", d); ok {
			r.Close()
			t.Errorf("the blob %s is visible in another repository", d)
		}
	}
	for _, d := range []string{"", "sha256:x", "../../index.json", want[:len(want)-1] + "0"} {
		if r, _, ok := s.LocalBlob(host, "team/app", d); ok {
			r.Close()
			t.Errorf("LocalBlob(%q) gave a file", d)
		}
	}
}
