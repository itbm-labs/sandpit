package client

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// testTar returns a small tar stream with one file.
func testTar(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	data := []byte(`{"format":"sandpit-move/1"}`)
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// stream hides the length of a reader, so that the client sends it as a
// stream, as it does with a file or a pipe.
type stream struct{ r io.Reader }

func (s stream) Read(p []byte) (int, error) { return s.r.Read(p) }

// TestImportTemplateShape checks the request of ImportTemplate: a tar body
// with the query and no Idempotency-Key.
func TestImportTemplateShape(t *testing.T) {
	body := testTar(t)
	c, requests := newShapeClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(w, http.StatusAccepted, testOp(api.OperationKindTemplateImport))
	})
	ctx := context.Background()
	op, err := c.ImportTemplate(ctx, stream{bytes.NewReader(body)}, ImportTemplateOptions{Format: api.ImportTemplateParamsFormatOciLayout, Tag: "my-template:1"})
	if err != nil {
		t.Fatal(err)
	}
	if op.Kind != api.OperationKindTemplateImport {
		t.Errorf("operation %+v", op)
	}
	if _, err := c.ImportTemplate(ctx, bytes.NewReader(body), ImportTemplateOptions{Format: api.ImportTemplateParamsFormatDockerArchive}); err != nil {
		t.Fatal(err)
	}
	reqs := requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	for i, wantQuery := range []string{"format=oci-layout&tag=my-template%3A1", "format=docker-archive"} {
		r := reqs[i]
		if r.method != http.MethodPost || r.path != "/v1/templates/import" || !sameQuery(t, r.query, wantQuery) {
			t.Errorf("request %d: %s %s?%s, want POST /v1/templates/import?%s", i, r.method, r.path, r.query, wantQuery)
		}
		if r.contentType != "application/x-tar" || r.key != "" || !bytes.Equal(r.body, body) {
			t.Errorf("request %d: Content-Type %q, key %q, body of %d bytes (want %d)", i, r.contentType, r.key, len(r.body), len(body))
		}
	}
	if _, err := c.ImportTemplate(ctx, bytes.NewReader(body), ImportTemplateOptions{Format: "zip"}); err == nil {
		t.Error("no error for the format zip")
	}
	if len(requests()) != 2 {
		t.Error("a bad format sent a request")
	}
}

// TestImportSandboxShape checks the request of ImportSandbox, and that it
// does not go again after a broken connection.
func TestImportSandboxShape(t *testing.T) {
	body := testTar(t)
	drop := make(chan struct{}, 1)
	c, requests := newShapeClient(t, func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-drop:
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					conn.Close()
					return
				}
			}
		default:
		}
		writeTestJSON(w, http.StatusAccepted, testOp(api.OperationKindSandboxImport))
	})
	ctx := context.Background()
	opts := ImportOptions{Name: "moved", Workspace: "/home/u/work", Backend: "gvisor", DropMounts: true, AllowSensitive: true, Start: true}
	if _, err := c.ImportSandbox(ctx, stream{bytes.NewReader(body)}, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ImportSandbox(ctx, stream{bytes.NewReader(body)}, ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	reqs := requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	for i, wantQuery := range []string{"name=moved&workspace=%2Fhome%2Fu%2Fwork&backend=gvisor&drop_mounts=true&allow_sensitive_folders=true&start=true", ""} {
		r := reqs[i]
		if r.method != http.MethodPost || r.path != "/v1/sandboxes/import" || !sameQuery(t, r.query, wantQuery) {
			t.Errorf("request %d: %s %s?%s, want POST /v1/sandboxes/import?%s", i, r.method, r.path, r.query, wantQuery)
		}
		if r.contentType != "application/x-tar" || r.key != "" || !bytes.Equal(r.body, body) {
			t.Errorf("request %d: Content-Type %q, key %q, body of %d bytes (want %d)", i, r.contentType, r.key, len(r.body), len(body))
		}
	}
	drop <- struct{}{}
	if _, err := c.ImportSandbox(ctx, stream{bytes.NewReader(body)}, opts); err == nil {
		t.Error("no error after a broken connection")
	}
	if n := len(requests()); n != 3 {
		t.Errorf("%d requests, want 3 (no retry)", n)
	}
}

// TestExportSandbox checks the query of ExportSandbox, that it streams the
// bundle, and that an error has no body to read.
func TestExportSandbox(t *testing.T) {
	bundle := testTar(t)
	c, requests := newShapeClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/sandboxes/running/export" {
			writeTestJSON(w, http.StatusConflict, api.Error{Code: CodeConflict, Message: "the sandbox is running", Hint: ptr("Stop the sandbox first.")})
			return
		}
		w.Header().Set("Content-Type", "application/x-tar")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bundle)
	})
	ctx := context.Background()
	rc, err := c.ExportSandbox(ctx, "sb1", ExportOptions{NoTemplate: true, Disk: api.ExportSandboxParamsDiskDiskImage})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Equal(got, bundle) {
		t.Fatalf("bundle of %d bytes (%v), want %d", len(got), err, len(bundle))
	}
	rc, err = c.ExportSandbox(ctx, "sb1", ExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	_, err = c.ExportSandbox(ctx, "running", ExportOptions{})
	var e *Error
	if !IsConflict(err) || !errors.As(err, &e) || e.Hint != "Stop the sandbox first." {
		t.Errorf("error %#v, want a conflict with a hint", err)
	}
	reqs := requests()
	if len(reqs) != 3 {
		t.Fatalf("%d requests, want 3", len(reqs))
	}
	if r := reqs[0]; r.method != http.MethodGet || r.path != "/v1/sandboxes/sb1/export" || !sameQuery(t, r.query, "template=false&disk=disk-image") {
		t.Errorf("request %s %s?%s", r.method, r.path, r.query)
	}
	if r := reqs[1]; r.query != "" {
		t.Errorf("query %q, want none", r.query)
	}
}

// TestMoveShapes checks the requests of ExportManifest and CheckImport.
func TestMoveShapes(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	manifest := api.SandboxBundleManifest{
		Format: api.SandboxBundleManifestFormatV1,
		Disk:   api.BundleDisk{Formats: []string{"rootfs-layer"}, LayerBytes: 1024},
		Sandbox: api.BundleSandbox{
			Name: "web", Agent: "codex", Mode: api.Direct, CreatedAt: now,
		},
		Source:         api.BundleSource{Arch: "amd64", Os: "linux", Backend: "gvisor", DaemonId: "d1", Version: "0.4.0"},
		SandboxSecrets: &[]string{"GITHUB_TOKEN"},
	}
	check := api.SandboxImportCheck{Manifest: manifest, Name: ptr("web-2"), DropMounts: ptr(true)}
	runShapes(t, []shapeCase{
		{
			name: "ExportManifest", method: http.MethodGet, path: "/v1/sandboxes/sb1/export/manifest",
			call:   func(ctx context.Context, c *Client) (any, error) { return c.ExportManifest(ctx, "sb1") },
			status: http.StatusOK, answer: manifest,
			check: func(t *testing.T, v any) {
				m := decodeAs[api.SandboxBundleManifest](t, v)
				if m.Format != api.SandboxBundleManifestFormatV1 || m.Sandbox.Name != "web" || m.SandboxSecrets == nil || (*m.SandboxSecrets)[0] != "GITHUB_TOKEN" {
					t.Errorf("manifest %+v", m)
				}
			},
		},
		{
			name: "CheckImport", method: http.MethodPost, path: "/v1/sandboxes/import/check", key: true,
			body:   mustJSON(t, check),
			call:   func(ctx context.Context, c *Client) (any, error) { return c.CheckImport(ctx, check) },
			status: http.StatusOK,
			answer: api.SandboxImportPlan{Ok: false, Name: "web-2", Backend: "gvisor", Mode: api.Direct,
				Problems: []api.ImportProblem{{Code: "backend_missing", Message: "this host has no microvm backend"}}},
			check: func(t *testing.T, v any) {
				p := decodeAs[api.SandboxImportPlan](t, v)
				if p.Ok || len(p.Problems) != 1 || p.Problems[0].Code != "backend_missing" {
					t.Errorf("plan %+v", p)
				}
			},
		},
	})
}
