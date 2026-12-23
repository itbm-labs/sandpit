package clienttest

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// importTar returns a tar stream with the files, in the order of names.
func importTar(t *testing.T, names []string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, n := range names {
		body := files[n]
		if err := tw.WriteHeader(&tar.Header{Name: n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// wantAPIError checks that err is a *client.Error with the status and the
// code.
func wantAPIError(t *testing.T, err error, status int, code string) *client.Error {
	t.Helper()
	var e *client.Error
	if !errors.As(err, &e) || e.Status != status || e.Code != code {
		t.Fatalf("error %v, want %d %s", err, status, code)
	}
	return e
}

func TestTemplateImport(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	archive := importTar(t, []string{"config.json", "manifest.json"}, map[string]string{
		"config.json":   "{}",
		"manifest.json": `[{"Config":"config.json","RepoTags":["registry.example/team/base:1"],"Layers":[]}]`,
	})
	layout := importTar(t, []string{"oci-layout", "index.json"}, map[string]string{
		"oci-layout": `{"imageLayoutVersion":"1.0.0"}`,
		"index.json": `{"schemaVersion":2,"manifests":[{"annotations":{"org.opencontainers.image.ref.name":"layout:2"}}]}`,
	})

	// A Docker archive with the name in the stream.
	op, err := c.ImportTemplate(ctx, bytes.NewReader(archive), client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatDockerArchive})
	if err != nil {
		t.Fatal(err)
	}
	if op.Kind != api.OperationKindTemplateImport || deref(op.Target) != "registry.example/team/base:1" {
		t.Errorf("operation %+v", op)
	}
	end, err := c.Wait(ctx, op.Id)
	if err != nil || end.State != api.OperationStateSucceeded || end.Template == nil || end.Template.Ref != "registry.example/team/base:1" {
		t.Fatalf("end %+v, error %v", end, err)
	}

	// An OCI layout with a tag, and one with the name in the stream.
	op, err = c.ImportTemplate(ctx, bytes.NewReader(layout), client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatOciLayout, Tag: "my-template:1"})
	if err != nil {
		t.Fatal(err)
	}
	if end, err = c.Wait(ctx, op.Id); err != nil || end.Template == nil || end.Template.Ref != "docker.io/library/my-template:1" {
		t.Fatalf("end %+v, error %v", end, err)
	}
	op, err = c.ImportTemplate(ctx, bytes.NewReader(layout), client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatOciLayout})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	// An official name is allowed: the CLI imports the official templates
	// that it builds.
	op, err = c.ImportTemplate(ctx, bytes.NewReader(layout), client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatOciLayout,
		Tag: officialtemplates.Registry + "/claude:1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	// A second import of a reference replaces the template.
	op, err = c.ImportTemplate(ctx, bytes.NewReader(archive), client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatDockerArchive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	list, err := c.ListTemplates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	refs := map[string]int{}
	for _, tpl := range list {
		refs[tpl.Ref]++
	}
	if refs["registry.example/team/base:1"] != 1 || refs["docker.io/library/my-template:1"] != 1 || refs["docker.io/library/layout:2"] != 1 {
		t.Errorf("templates %v", refs)
	}
	got := srv.Imports()
	if len(got) != 5 || got[0].Ref != "registry.example/team/base:1" || got[0].Bytes != int64(len(archive)) ||
		got[1].Tag != "my-template:1" || got[1].Format != api.ImportTemplateParamsFormatOciLayout {
		t.Errorf("imports %+v", got)
	}

	// A failed operation does not add a template.
	srv.SetFailImport(&api.Error{Code: "invalid_argument", Message: "cannot import the template"})
	op, err = c.ImportTemplate(ctx, bytes.NewReader(archive), client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatDockerArchive, Tag: "failed:1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Wait(ctx, op.Id); err == nil {
		t.Error("the failed import succeeded")
	}
	srv.SetFailImport(nil)

	// A cancel.
	srv.OpPolls = 1000
	op, err = c.ImportTemplate(ctx, bytes.NewReader(archive), client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatDockerArchive, Tag: "cancel:1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelOperation(ctx, op.Id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if _, err = c.Wait(ctx, op.Id); err == nil {
		t.Error("the cancelled import succeeded")
	}
	list, _ = c.ListTemplates(ctx)
	for _, tpl := range list {
		if tpl.Ref == "docker.io/library/failed:1" || tpl.Ref == "docker.io/library/cancel:1" {
			t.Errorf("template %s", tpl.Ref)
		}
	}
}

func TestTemplateImportErrors(t *testing.T) {
	c, srv := newStubClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	da := api.ImportTemplateParamsFormatDockerArchive
	noTags := importTar(t, []string{"manifest.json"}, map[string]string{"manifest.json": `[{"Config":"c.json"}]`})
	for _, tc := range []struct {
		name   string
		body   []byte
		o      client.ImportTemplateOptions
		status int
		msg    string
	}{
		{"not tar", []byte(strings.Repeat("not a tar stream ", 64)), client.ImportTemplateOptions{Format: da}, http.StatusBadRequest, "not a valid tar stream"},
		{"no manifest", importTar(t, []string{"x"}, nil), client.ImportTemplateOptions{Format: da}, http.StatusBadRequest, "has no manifest.json"},
		{"no name", noTags, client.ImportTemplateOptions{Format: da}, http.StatusBadRequest, "does not name the image"},
		{"two images", importTar(t, []string{"manifest.json"}, map[string]string{"manifest.json": `[{},{}]`}),
			client.ImportTemplateOptions{Format: da}, http.StatusBadRequest, "2 images"},
		{"digest tag", noTags, client.ImportTemplateOptions{Format: da, Tag: "x@sha256:" + strings.Repeat("a", 64)},
			http.StatusBadRequest, "has a digest"},
		{"path tag", noTags, client.ImportTemplateOptions{Format: da, Tag: "oci-layout:/tmp/x"}, http.StatusBadRequest, "registry reference"},
		{"layout with two images", importTar(t, []string{"index.json"}, map[string]string{"index.json": `{"manifests":[{},{}]}`}),
			client.ImportTemplateOptions{Format: api.ImportTemplateParamsFormatOciLayout, Tag: "a:1"}, http.StatusBadRequest, "2 images"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.ImportTemplate(ctx, bytes.NewReader(tc.body), tc.o)
			e := wantAPIError(t, err, tc.status, "invalid_argument")
			if !strings.Contains(e.Message, tc.msg) {
				t.Errorf("message %q, want %q", e.Message, tc.msg)
			}
		})
	}

	// The size limit.
	srv.SetImportLimit(100)
	_, err := c.ImportTemplate(ctx, bytes.NewReader(noTags), client.ImportTemplateOptions{Format: da, Tag: "a:1"})
	wantAPIError(t, err, http.StatusRequestEntityTooLarge, "invalid_argument")
	srv.SetImportLimit(DefaultImportLimit)

	// The SDK checks the format; the fake checks it too.
	if _, err := c.ImportTemplate(ctx, bytes.NewReader(noTags), client.ImportTemplateOptions{Format: "tar"}); err == nil {
		t.Error("the SDK sent a bad format")
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", srv.Socket)
	}}}
	resp, err := hc.Post("http://sandpit/v1/templates/import?format=tar", "application/x-tar", bytes.NewReader(noTags))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status %d for a bad format", resp.StatusCode)
	}
	resp, err = hc.Post("http://sandpit/v1/templates/import?format=oci-layout", "application/json", bytes.NewReader(noTags))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("status %d for a JSON body", resp.StatusCode)
	}
	if n := len(srv.Imports()); n != 0 {
		t.Errorf("%d imports", n)
	}
}

func TestTemplateImportSettings(t *testing.T) {
	c, srv := newStubClient(t)
	ctx := context.Background()
	s, err := c.DaemonSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.TemplatesBaseImage == nil || *s.TemplatesBaseImage != officialtemplates.DefaultBaseImage() || s.Agents == nil || len(*s.Agents) != 0 {
		t.Errorf("settings %+v", s)
	}
	srv.Lock()
	srv.Settings.TemplatesBaseImage = ptr("registry.example/base:2")
	srv.Settings.Agents = &map[string]string{"claude": "registry.example/claude:2"}
	srv.Unlock()
	if s, err = c.DaemonSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if *s.TemplatesBaseImage != "registry.example/base:2" || (*s.Agents)["claude"] != "registry.example/claude:2" {
		t.Errorf("settings %+v", s)
	}
}
