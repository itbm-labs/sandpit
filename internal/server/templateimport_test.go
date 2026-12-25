package server

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeImport is an import that the fake manager accepted.
type fakeImport struct {
	req  sandbox.TemplateImportRequest
	body []byte
}

// fakeImportState is the import state of one fake manager.
type fakeImportState struct {
	calls []fakeImport
	// readErr gets the error of each body read that failed.
	readErr chan error
}

// fakeImports holds the import state of each fake manager, by
// *fakeManager. The mutex of the fake manager guards the calls.
var fakeImports sync.Map

func (m *fakeManager) importState() *fakeImportState {
	v, _ := fakeImports.LoadOrStore(m, &fakeImportState{readErr: make(chan error, 8)})
	return v.(*fakeImportState)
}

// ImportTemplate reads the whole stream, records the request and starts an
// operation of the kind template.import. The operation does not end.
func (m *fakeManager) ImportTemplate(_ context.Context, r io.Reader, req sandbox.TemplateImportRequest) (*sandbox.Operation, error) {
	if err := m.check("ImportTemplate"); err != nil {
		return nil, err
	}
	st := m.importState()
	body, err := io.ReadAll(r)
	if err != nil {
		st.readErr <- err
		return nil, &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "the read of the image stream failed"}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st.calls = append(st.calls, fakeImport{req: req, body: body})
	target := req.Tag
	if target == "" {
		target = "docker.io/library/from-stream:latest"
	}
	return m.newOp(sandbox.OpTemplateImport, target, nil), nil
}

// imports returns the imports that m accepted.
func (m *fakeManager) imports() []fakeImport {
	st := m.importState()
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]fakeImport(nil), st.calls...)
}

// noImportManager hides the ImportTemplate method of a manager.
type noImportManager struct{ sandboxManager }

// newImportHarness returns a harness with a fake manager.
func newImportHarness(t *testing.T) (*harness, *fakeManager) {
	t.Helper()
	h := newHarness(t)
	m := h.withFakeManager()
	t.Cleanup(func() { fakeImports.Delete(m) })
	return h, m
}

// TestImportTemplate checks POST /v1/templates/import against the fake
// manager: the request, the operation and the errors of the handler.
func TestImportTemplate(t *testing.T) {
	h, m := newImportHarness(t)
	const marker = "body-marker-must-not-be-logged"
	body := []byte("tar stream " + marker)

	var op api.Operation
	resp := h.expect(http.StatusAccepted, http.MethodPost, "/v1/templates/import?format=docker-archive&tag=my-template:1",
		body, &op, "Content-Type", "application/x-tar")
	if resp.Header.Get("Location") != "/v1/operations/"+op.Id {
		t.Errorf("Location %q", resp.Header.Get("Location"))
	}
	if op.Kind != api.OperationKindTemplateImport || op.State != api.OperationStateRunning {
		t.Errorf("operation %+v", op)
	}
	// No Content-Type and the oci-layout format.
	h.expect(http.StatusAccepted, http.MethodPost, "/v1/templates/import?format=oci-layout", body, nil)
	// application/octet-stream is a tar stream too.
	h.expect(http.StatusAccepted, http.MethodPost, "/v1/templates/import?format=oci-layout", body, nil,
		"Content-Type", "application/octet-stream")
	got := m.imports()
	if len(got) != 3 {
		t.Fatalf("imports %+v", got)
	}
	if got[0].req != (sandbox.TemplateImportRequest{Format: "docker-archive", Tag: "my-template:1"}) || !bytes.Equal(got[0].body, body) {
		t.Errorf("first import %+v", got[0])
	}
	if got[1].req != (sandbox.TemplateImportRequest{Format: "oci-layout"}) {
		t.Errorf("second import %+v", got[1])
	}

	// Bad requests. The manager does not get them.
	e := h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, http.MethodPost, "/v1/templates/import?format=tar%0a", body)
	if !strings.Contains(e.Message, `"tar?"`) {
		t.Errorf("message %q", e.Message)
	}
	h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, http.MethodPost, "/v1/templates/import", body)
	h.expectError(http.StatusUnsupportedMediaType, sandbox.CodeInvalid, http.MethodPost, "/v1/templates/import?format=oci-layout",
		body, "Content-Type", "application/json")
	h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, http.MethodPost, "/v1/templates/import?format=oci-layout", []byte{})
	if n := len(m.imports()); n != 3 {
		t.Errorf("the manager got %d imports, want 3", n)
	}

	// An error of the manager.
	m.mu.Lock()
	m.errs["ImportTemplate"] = &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "4 template imports run"}
	m.mu.Unlock()
	h.expectError(http.StatusServiceUnavailable, sandbox.CodeUnavailable, http.MethodPost, "/v1/templates/import?format=oci-layout", body)
	m.mu.Lock()
	delete(m.errs, "ImportTemplate")
	m.mu.Unlock()

	// The log names the operation, but has no body data.
	logs := h.logs.String()
	if !strings.Contains(logs, "template import started") {
		t.Errorf("no log line for the import: %s", logs)
	}
	if strings.Contains(logs, marker) || strings.Contains(string(h.allBodies()), marker) {
		t.Error("the body data is in the log or in an answer")
	}
}

// TestImportTemplateLimits checks the body limit, the idle timeout and the
// answer of a manager without the method.
func TestImportTemplateLimits(t *testing.T) {
	h, m := newImportHarness(t)
	st := m.importState()

	// A body over the limit gives 413.
	old := maxImportBody
	maxImportBody = 16
	e := h.expectError(http.StatusRequestEntityTooLarge, sandbox.CodeInvalid, http.MethodPost, "/v1/templates/import?format=docker-archive",
		bytes.Repeat([]byte("x"), 64))
	maxImportBody = old
	if !strings.Contains(e.Message, "16 bytes") {
		t.Errorf("message %q", e.Message)
	}
	select {
	case err := <-st.readErr:
		var mbe *http.MaxBytesError
		if !errors.As(err, &mbe) {
			t.Errorf("read error %v", err)
		}
	default:
		t.Error("the manager did not see the limit")
	}

	// A client that stops sending data is cut off.
	oldIdle := importIdleTimeout
	importIdleTimeout = 200 * time.Millisecond
	t.Cleanup(func() { importIdleTimeout = oldIdle })
	pr, pw := io.Pipe()
	defer pw.Close()
	req, err := http.NewRequest(http.MethodPost, h.ts.URL+"/v1/templates/import?format=oci-layout", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-tar")
	go func() { _, _ = pw.Write([]byte("start")) }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := h.ts.Client().Do(req)
		if err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case err := <-st.readErr:
		var ne interface{ Timeout() bool }
		if !errors.Is(err, os.ErrDeadlineExceeded) && (!errors.As(err, &ne) || !ne.Timeout()) {
			t.Errorf("read error %v, want a timeout", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not stop the read of an idle body")
	}
	pw.Close()
	<-done

	// A manager without the method gives 501.
	h.srv.mgr = noImportManager{m}
	h.expectError(http.StatusNotImplemented, sandbox.CodeNotImplemented, http.MethodPost, "/v1/templates/import?format=docker-archive", []byte("x"))
}

// TestTemplateImportHooks checks that the settings answers have the
// template fields.
func TestTemplateImportHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	want := config.Settings{}.BaseImage()
	rec.expect(t, "fillSettingsImport", func() {
		var got api.DaemonSettings
		h.expect(http.StatusOK, "GET", "/v1/system/settings", nil, &got)
		if got.TemplatesBaseImage == nil || *got.TemplatesBaseImage != want || got.Agents == nil || len(*got.Agents) != 0 || got.Backend == "" {
			t.Errorf("settings %+v", got)
		}
	})
	rec.expect(t, "fillSettingsImport", func() {
		var got api.DaemonSettings
		h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{"backend": "gvisor"}, &got)
		if got.TemplatesBaseImage == nil || got.Agents == nil {
			t.Errorf("settings %+v", got)
		}
	})

	// The values of the settings file.
	file := "templates:\n  base_image: registry.example/base:2\nagents:\n  claude: registry.example/claude:2\n  codex: {version: latest}\n"
	if err := os.WriteFile(h.paths.SettingsFile(), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.live.Reload(); err != nil {
		t.Fatal(err)
	}
	var got api.DaemonSettings
	h.expect(http.StatusOK, "GET", "/v1/system/settings", nil, &got)
	if got.TemplatesBaseImage == nil || *got.TemplatesBaseImage != "registry.example/base:2" ||
		got.Agents == nil || len(*got.Agents) != 1 || (*got.Agents)["claude"] != "registry.example/claude:2" {
		t.Errorf("settings %+v", got)
	}
}

// importArchive returns a Docker archive of the test image with the tag
// ref.
func importArchive(t *testing.T, ref string) []byte {
	t.Helper()
	tag, err := name.NewTag(ref)
	if err != nil {
		t.Fatal(err)
	}
	img := pipeImage(t, map[string]string{templates.LabelAgentName: "claude"})
	var buf bytes.Buffer
	if err := tarball.Write(tag, img, &buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// tarFolder returns a tar stream of the files in dir.
func tarFolder(t *testing.T, dir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if d.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if d.Type().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			_, err = tw.Write(data)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// importDirEmpty fails the test when the import folder has entries.
func importDirEmpty(t *testing.T, e *realEnv) {
	t.Helper()
	ents, err := os.ReadDir(e.paths.ImportDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Errorf("the import folder has %d entries", len(ents))
	}
}

// TestImportTemplateRealManager imports both formats through a real
// manager.
func TestImportTemplateRealManager(t *testing.T) {
	e := newRealEnv(t)

	// A Docker archive with the reference in the stream.
	var op api.Operation
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/templates/import?format=docker-archive",
		importArchive(t, "registry.example/team/imported:1"), &op, "Content-Type", "application/x-tar")
	if op.Kind != api.OperationKindTemplateImport {
		t.Errorf("operation %+v", op)
	}
	op = e.waitOp(op)
	if op.Template == nil || op.Template.Ref != "registry.example/team/imported:1" || op.Template.Agent == nil || *op.Template.Agent != "claude" {
		t.Fatalf("template of the operation %+v", op.Template)
	}
	importDirEmpty(t, e)

	// An OCI layout with a tag. The tag gets its normal form.
	e.expect(http.StatusAccepted, http.MethodPost, "/v1/templates/import?format=oci-layout&tag=layout-import:2",
		tarFolder(t, pipeLayout(t)), &op, "Content-Type", "application/x-tar")
	op = e.waitOp(op)
	if op.Template == nil || op.Template.Ref != "docker.io/library/layout-import:2" {
		t.Fatalf("template of the operation %+v", op.Template)
	}
	importDirEmpty(t, e)

	var list []api.Template
	e.expect(http.StatusOK, http.MethodGet, "/v1/templates", nil, &list)
	refs := map[string]bool{}
	for _, tpl := range list {
		refs[tpl.Ref] = true
	}
	if !refs["registry.example/team/imported:1"] || !refs["docker.io/library/layout-import:2"] {
		t.Errorf("templates %+v", list)
	}

	// Streams that are not valid. The import folder stays empty.
	e.expectError(http.StatusBadRequest, sandbox.CodeInvalid, http.MethodPost, "/v1/templates/import?format=docker-archive&tag=bad:1",
		[]byte("not a tar stream"))
	e.expectError(http.StatusBadRequest, sandbox.CodeInvalid, http.MethodPost, "/v1/templates/import?format=oci-layout&tag=bad:1",
		[]byte("not a tar stream"))
	// An OCI layout that does not name the image needs a tag.
	e.expectError(http.StatusBadRequest, sandbox.CodeInvalid, http.MethodPost, "/v1/templates/import?format=oci-layout",
		tarFolder(t, pipeLayout(t)))
	e.expectError(http.StatusBadRequest, sandbox.CodeInvalid, http.MethodPost, "/v1/templates/import?format=docker-archive&tag=a@b",
		[]byte("x"))
	importDirEmpty(t, e)
}
