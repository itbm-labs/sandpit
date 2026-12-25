package templates

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
)

// sharedStore returns a store with one image that has two tags in host.
func sharedStore(t *testing.T) (*Store, string, v1.Image) {
	t.Helper()
	s, _, _ := openStore(t)
	host := testRegistry(t)
	layer := map[string]string{"etc/a": "1"}
	img := testImage(t, runtime.GOARCH, nil, layer, map[string]string{"etc/token": "hunter2-hunter2"}, layer)
	for _, tag := range []string{"1", "2"} {
		push(t, host+"/team/app:"+tag, img)
		if _, err := s.Pull(context.Background(), host+"/team/app:"+tag, nil); err != nil {
			t.Fatal(err)
		}
	}
	return s, host, img
}

// TestWriteArchive checks that the archive is a Docker archive and an OCI
// layout with the same image and its names.
func TestWriteArchive(t *testing.T) {
	s, host, img := sharedStore(t)
	want := digestOf(t, img)
	id := strings.TrimPrefix(want, "sha256:")[:12]
	both := []string{host + "/team/app:1", host + "/team/app:2"}
	for key, tags := range map[string][]string{host + "/team/app:2": both[1:], id: both, want: both} {
		var b bytes.Buffer
		if err := s.WriteArchive(context.Background(), key, &b); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		p := filepath.Join(dir, "image.tar")
		if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := tarball.LoadManifest(func() (io.ReadCloser, error) { return os.Open(p) })
		if err != nil || len(m) != 1 {
			t.Fatalf("%s: manifest.json %+v, %v", key, m, err)
		}
		slices.Sort(m[0].RepoTags)
		if !slices.Equal(m[0].RepoTags, tags) || len(m[0].Layers) != 3 {
			t.Errorf("%s: tags %v, want %v; %d layers", key, m[0].RepoTags, tags, len(m[0].Layers))
		}
		// A Docker archive has another manifest digest, but the same
		// config.
		got, err := tarball.ImageFromPath(p, nil)
		if err != nil {
			t.Fatal(err)
		}
		gc, _ := got.ConfigName()
		wc, _ := img.ConfigName()
		if gc != wc {
			t.Errorf("%s: config %s, want %s", key, gc, wc)
		}
		// Another store reads it with its names.
		other, _, _ := openStore(t)
		tpl, err := other.Pull(context.Background(), "docker-archive:"+p, nil)
		if err != nil {
			t.Fatal(err)
		}
		refs := slices.Clone(tpl.Refs)
		slices.Sort(refs)
		if !slices.Equal(refs, tags) {
			t.Errorf("%s: the names after an import %v, want %v", key, refs, tags)
		}

		// The OCI layout.
		layoutDir := filepath.Join(dir, "layout")
		untar(t, b.Bytes(), layoutDir)
		data, err := os.ReadFile(filepath.Join(layoutDir, "index.json"))
		if err != nil {
			t.Fatal(err)
		}
		var idx v1.IndexManifest
		if err := json.Unmarshal(data, &idx); err != nil {
			t.Fatal(err)
		}
		if len(idx.Manifests) != len(tags) || idx.Manifests[0].Digest.String() != want {
			t.Fatalf("%s: index %s", key, data)
		}
		if a := idx.Manifests[0].Annotations; a["io.containerd.image.name"] == "" || strings.Contains(a["org.opencontainers.image.ref.name"], "/") {
			t.Errorf("%s: annotations %v", key, a)
		}
		tag := tags[0][strings.LastIndex(tags[0], ":")+1:]
		oci, _, _ := openStore(t)
		if tpl, err = oci.Pull(context.Background(), "oci-layout:"+layoutDir+":"+tag, nil); err != nil || tpl.Digest != want {
			t.Errorf("%s: pull of the layout: %+v, %v", key, tpl, err)
		}
	}
	if err := s.WriteArchive(context.Background(), "nothing:1", io.Discard); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown template: %v", err)
	}
}

// untar writes the files of a tar into dir.
func untar(t *testing.T, b []byte, dir string) {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, filepath.FromSlash(h.Name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestScanTemplate checks the scan of a template for secrets.
func TestScanTemplate(t *testing.T) {
	s, host, _ := sharedStore(t)
	sc := savelayer.NewScanner([]savelayer.Pattern{{Name: "the token", Value: []byte("hunter2-hunter2")}})
	r, err := s.Scan(context.Background(), host+"/team/app:1", sc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Findings) != 1 || r.Findings[0].Path != "/etc/token" || r.Findings[0].Name != "the token" {
		t.Errorf("findings %+v", r.Findings)
	}
	clean := savelayer.NewScanner([]savelayer.Pattern{{Name: "x", Value: []byte("not in the image")}})
	if r, err = s.Scan(context.Background(), host+"/team/app:1", clean, func(string) {}); err != nil || len(r.Findings) != 0 || r.Entries < 4 {
		t.Errorf("a clean image: %+v, %v", r, err)
	}
}

// TestPush checks the push of a template to a registry.
func TestPush(t *testing.T) {
	s, host, img := sharedStore(t)
	dest, err := ParseDestination(host + "/other/copy")
	if err != nil || dest != host+"/other/copy:latest" {
		t.Fatalf("destination %q, %v", dest, err)
	}
	if err := s.Push(context.Background(), host+"/team/app:1", dest, func(string) {}); err != nil {
		t.Fatal(err)
	}
	ref, _ := name.ParseReference(dest)
	d, err := remote.Head(ref)
	if err != nil || d.Digest.String() != digestOf(t, img) {
		t.Errorf("the registry has %+v, %v", d, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Push(ctx, host+"/team/app:1", dest, func(string) {}); err == nil {
		t.Error("a cancelled push worked")
	}
	for _, bad := range []string{"", "oci-layout:/tmp/x", "docker-archive:/tmp/x.tar", host + "/a@sha256:" + strings.Repeat("0", 64), "UPPER/x:1"} {
		if d, err := ParseDestination(bad); err == nil {
			t.Errorf("ParseDestination(%q) = %q", bad, d)
		}
	}
}
