//go:build e2e

package e2e

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of template import. A client sends an image as a tar stream
// (POST /v1/templates/import), and the daemon keeps it as a template. The
// tests send the test template of the daemon back to it, as a Docker
// archive and as an OCI layout, each with a new label so that it is a new
// image.

// importTimeout limits one template import.
const importTimeout = 10 * time.Minute

// importSource returns the image of the test template of the daemon with
// the label io.sandpit.e2e.import=value.
func (d *Daemon) importSource(t *testing.T, value string) v1.Image {
	t.Helper()
	norm, err := templates.NormaliseRef(Template())
	if err != nil {
		t.Fatal(err)
	}
	tpl := d.findTemplate(t, norm)
	if tpl == nil {
		t.Fatalf("the daemon has no template %s", norm)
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
		t.Fatal(err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	if cfg.Config.Labels == nil {
		cfg.Config.Labels = map[string]string{}
	}
	cfg.Config.Labels["io.sandpit.e2e.import"] = value
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// layoutStream writes img to an OCI layout with the annotations ann, and
// returns the layout as a tar stream.
func layoutStream(t *testing.T, img v1.Image, ann map[string]string) []byte {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "layout")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(img, layout.WithAnnotations(ann)); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if e.IsDir() {
			return tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel) + "/", Typeflag: tar.TypeDir, Mode: 0o755})
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel), Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(data))}); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// importStages returns the staging folders of template imports in the
// import folder of the daemon.
func (d *Daemon) importStages(t *testing.T) []string {
	t.Helper()
	out, err := d.importStageNames()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// importStageNames returns the staging folders of template imports in the
// import folder of the daemon. Other goroutines than the test goroutine
// can call it.
func (d *Daemon) importStageNames() ([]string, error) {
	ents, err := os.ReadDir(d.Paths.ImportDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "template-") {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// noImportStages waits until the import folder of the daemon has no
// staging folder of a template import.
func (d *Daemon) noImportStages(t *testing.T) {
	t.Helper()
	Poll(t, 30*time.Second, "the staging folders of the template imports go away", func() error {
		if left := d.importStages(t); len(left) > 0 {
			return fmt.Errorf("staging folders %v", left)
		}
		return nil
	})
}

// importWait imports the stream r and waits for the template.
func (d *Daemon) importWait(t *testing.T, r io.Reader, o client.ImportTemplateOptions) *api.Template {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), importTimeout)
	defer cancel()
	c := d.Client()
	op, err := c.ImportTemplate(ctx, r, o)
	if err != nil {
		t.Fatalf("import (%s): %v", o.Format, err)
	}
	if op.Kind != api.OperationKindTemplateImport {
		t.Errorf("operation kind %s", op.Kind)
	}
	end, err := c.Wait(ctx, op.Id)
	if err != nil {
		t.Fatalf("the import (%s) failed: %v", o.Format, err)
	}
	if end.Template == nil {
		t.Fatalf("the import operation has no template: %+v", end)
	}
	return end.Template
}

// TestTemplateImport imports a Docker archive and an OCI layout, runs a
// sandbox of each template, and checks the errors and the clean-up of the
// staging folders.
func TestTemplateImport(t *testing.T) {
	d := Shared(t)
	c := d.Client()

	// A Docker archive with the reference in the stream. The client
	// streams the archive while it writes it.
	ref, norm := d.saveRef(t, "imported")
	tag, err := name.NewTag(ref)
	if err != nil {
		t.Fatal(err)
	}
	img := d.importSource(t, "archive")
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(tarball.Write(tag, img, pw)) }()
	tpl := d.importWait(t, pr, client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatDockerArchive})
	if tpl.Ref != norm || tpl.Labels == nil || (*tpl.Labels)["io.sandpit.e2e.import"] != "archive" {
		t.Errorf("template %+v, want the reference %s and the label", tpl, norm)
	}
	if got := d.findTemplate(t, norm); got == nil || got.Digest != tpl.Digest {
		t.Errorf("template ls has %+v, want %s", got, tpl.Digest)
	}
	d.noImportStages(t)
	name1 := d.runSaved(t, norm)
	if out := d.Sh(t, name1, "echo imported"); strings.TrimSpace(out) != "imported" {
		t.Errorf("the sandbox of the imported template: %q", out)
	}

	// An OCI layout with a tag. The digest stays the digest of the image.
	ref2, norm2 := d.saveRef(t, "imported")
	img2 := d.importSource(t, "layout")
	digest, err := img2.Digest()
	if err != nil {
		t.Fatal(err)
	}
	tpl = d.importWait(t, bytes.NewReader(layoutStream(t, img2, map[string]string{"org.opencontainers.image.ref.name": "latest"})),
		client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatOciLayout, Tag: ref2})
	if tpl.Ref != norm2 || tpl.Digest != digest.String() {
		t.Errorf("template %+v, want %s %s", tpl, norm2, digest)
	}
	d.noImportStages(t)
	name2 := d.runSaved(t, norm2)
	d.Sh(t, name2, "true")

	// The template settings for a client on another host.
	s, err := c.DaemonSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.TemplatesBaseImage == nil || *s.TemplatesBaseImage == "" || s.Agents == nil {
		t.Errorf("the settings have no template fields: %+v", s)
	}
}

// TestTemplateImportErrors checks streams that are not valid and a client
// that stops in the middle of the stream. The daemon removes the staging
// folder each time.
func TestTemplateImportErrors(t *testing.T) {
	d := Shared(t)
	c := d.Client()
	ctx, cancel := context.WithTimeout(context.Background(), importTimeout)
	defer cancel()
	img := d.importSource(t, "errors")

	// A stream that is not an OCI layout, a layout with no name, and a
	// Docker archive with no manifest.json.
	for _, tc := range []struct {
		name string
		data []byte
		o    client.ImportTemplateOptions
	}{
		{"not a tar stream", []byte(strings.Repeat("not a tar stream ", 100)),
			client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatOciLayout, Tag: "bad-import:1"}},
		{"layout with no name", layoutStream(t, img, nil), client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatOciLayout}},
		{"archive that is a layout", layoutStream(t, img, nil),
			client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatDockerArchive, Tag: "bad-import:1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.ImportTemplate(ctx, bytes.NewReader(tc.data), tc.o)
			var e *client.Error
			if !errors.As(err, &e) || e.Status != http.StatusBadRequest || e.Code != "invalid_argument" {
				t.Fatalf("error %v, want 400 invalid_argument", err)
			}
			d.noImportStages(t)
		})
	}
	if tp := d.findTemplate(t, "docker.io/library/bad-import:1"); tp != nil {
		t.Errorf("a bad stream made the template %s", tp.Ref)
	}

	// The client stops in the middle of the stream.
	data := layoutStream(t, img, nil)
	cctx, ccancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(data[:len(data)/2])
		// Wait until the daemon has a staging folder, then go away.
		_ = PollErr(30*time.Second, func() error {
			names, err := d.importStageNames()
			if err != nil {
				return err
			}
			if len(names) == 0 {
				return errors.New("no staging folder yet")
			}
			return nil
		})
		ccancel()
		pw.CloseWithError(context.Canceled)
	}()
	if _, err := c.ImportTemplate(cctx, pr, client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatOciLayout, Tag: "stopped-import:1"}); err == nil {
		t.Fatal("the import of a stopped stream succeeded")
	}
	d.noImportStages(t)
	if tp := d.findTemplate(t, "docker.io/library/stopped-import:1"); tp != nil {
		t.Errorf("a stopped stream made the template %s", tp.Ref)
	}
}
