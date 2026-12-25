package templates

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
)

// exportedLayout runs ExportBlobs for key and stages the files with
// layoutstage. It returns the stage, the names in order and the manifest
// digest of the staged layout.
func exportedLayout(t *testing.T, s *Store, key string) (string, []string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "stage")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := layoutstage.NewStager(dir, layoutstage.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var names []string
	err = s.ExportBlobs(context.Background(), key, func(b Blob) error {
		names = append(names, b.Name)
		rc, err := b.Open()
		if err != nil {
			return err
		}
		defer rc.Close()
		return st.Add(b.Name, b.Size, rc)
	})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := st.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return dir, names, digest
}

// TestExportBlobs exports a template as an OCI layout, stages it as a
// move import does, and imports it into another store.
func TestExportBlobs(t *testing.T) {
	s, _, _ := openStore(t)
	img := testImage(t, runtime.GOARCH, map[string]string{"k": "v"},
		map[string]string{"a": "1"}, map[string]string{"b": "2"}, map[string]string{"a": "1"})
	src := filepath.Join(t.TempDir(), "src")
	writeLayout(t, src, map[string]v1.Image{"x": img})
	tmpl, err := s.Import(context.Background(), ImportOptions{Source: "oci-layout:" + src, Refs: []string{"exported:1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, names, digest := exportedLayout(t, s, "exported:1")
	if digest != tmpl.Digest {
		t.Errorf("staged digest %s, want %s", digest, tmpl.Digest)
	}
	// oci-layout, index.json, the manifest, the config and two layers: the
	// third layer is the same as the first.
	if len(names) != 6 || names[0] != layoutstage.LayoutFile || names[1] != layoutstage.IndexFile ||
		names[2] != layoutstage.BlobPrefix+strings.TrimPrefix(tmpl.Digest, "sha256:") {
		t.Errorf("names %q", names)
	}
	for _, n := range names[2:] {
		if !strings.HasPrefix(n, layoutstage.BlobPrefix) {
			t.Errorf("blob name %q", n)
		}
	}

	other, _, _ := openStore(t)
	got, err := other.Import(context.Background(), ImportOptions{Source: "oci-layout:" + dir, Refs: []string{"moved:1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != tmpl.Digest || got.Config.Labels["k"] != "v" {
		t.Errorf("imported %+v", got)
	}
	if v := readFile(t, filepath.Join(got.RootfsDir, "b")); v != "2" {
		t.Errorf("b = %q", v)
	}
}

// TestSameLayers checks an image that has the same layer some times: the
// store downloads the layer one time, and its bytes count one time.
func TestSameLayers(t *testing.T) {
	s, _, _ := openStore(t)
	same := map[string]string{"a": "1"}
	img := testImage(t, runtime.GOARCH, nil, same, map[string]string{"b": "2"}, same, same)
	mf, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var lines []string
	var most, total int64
	if err := s.impl.writeLayers(context.Background(), img, mf.Layers, "Download", func(m string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, m)
	}, func(done, n int64) { most, total = max(most, done), max(total, n) }); err != nil {
		t.Fatal(err)
	}
	// The progress has one line for all layers, with the size of the
	// downloads.
	want := "Download (" + formatBytes(mf.Layers[0].Size+mf.Layers[1].Size) + ")"
	if len(lines) != 1 || lines[0] != want {
		t.Errorf("the downloads are %q, want %q", lines, want)
	}
	if want := mf.Layers[0].Size + mf.Layers[1].Size; total != want || most != want {
		t.Errorf("the download has %d of %d bytes, want %d", most, total, want)
	}
}

// TestWriteBlobTogether checks that writers of the same blob do not disturb
// each other. On Windows, a rename to a file fails while another rename to
// the same file runs.
func TestWriteBlobTogether(t *testing.T) {
	s, _, _ := openStore(t)
	for i := range 20 {
		data := fmt.Appendf(nil, "blob %d", i)
		h, size, err := v1.SHA256(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if err := s.impl.writeBlob(context.Background(), h, size, bytesOpener(data)); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		p, err := s.impl.blobPath(h)
		if err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, p); got != string(data) {
			t.Errorf("the blob has %q", got)
		}
	}
}

// TestExportBlobsErrors checks a missing template, an error of fn, the end
// of the context and a blob file with the wrong length.
func TestExportBlobsErrors(t *testing.T) {
	s, _, dir := openStore(t)
	if err := s.ExportBlobs(context.Background(), "missing:1", func(Blob) error { return nil }); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing template: %v", err)
	}
	img := testImage(t, runtime.GOARCH, nil, map[string]string{"a": "1"})
	src := filepath.Join(t.TempDir(), "src")
	writeLayout(t, src, map[string]v1.Image{"x": img})
	tmpl, err := s.Import(context.Background(), ImportOptions{Source: "oci-layout:" + src, Refs: []string{"exported:1"}}, nil)
	if err != nil {
		t.Fatal(err)
	}

	stop := errors.New("stop")
	n := 0
	err = s.ExportBlobs(context.Background(), tmpl.ID, func(Blob) error {
		n++
		if n == 3 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || n != 3 {
		t.Errorf("error of fn: %v after %d blobs", err, n)
	}

	// The lease holds the template while fn runs.
	err = s.ExportBlobs(context.Background(), tmpl.ID, func(Blob) error {
		if err := s.Remove(tmpl.ID, nil); !errors.Is(err, ErrInUse) {
			t.Errorf("Remove during the export: %v", err)
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Errorf("export: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	err = s.ExportBlobs(ctx, tmpl.ID, func(b Blob) error {
		rc, err := b.Open()
		if err != nil {
			return err
		}
		defer rc.Close()
		cancel()
		_, err = io.Copy(io.Discard, rc)
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled export: %v", err)
	}

	// A layer blob with the wrong length.
	img2, err := storeImage(t, dir, tmpl.Digest).Layers()
	if err != nil {
		t.Fatal(err)
	}
	h, err := img2[0].Digest()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "layout", "blobs", "sha256", h.Hex)
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("short"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = s.ExportBlobs(context.Background(), tmpl.ID, func(Blob) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "pull the template again") {
		t.Errorf("short blob: %v", err)
	}
}
