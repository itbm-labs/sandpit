package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// moveMarker is a value that must never be in a log line.
const moveMarker = "MOVE-DATA-7f3a"

// fakeMoveManager adds the move methods to the fake manager.
type fakeMoveManager struct {
	*fakeManager

	mmu sync.Mutex
	// manifest is the answer of ExportManifest.
	manifest *move.Manifest
	// export is the data that Export writes, then it returns exportErr.
	export    []byte
	exportErr error
	// exportFill makes Export write until a write fails.
	exportFill bool
	// exportPause makes Export wait this time between the two halves of
	// export.
	exportPause time.Duration
	// exportDone gets the error of the last write of Export.
	exportDone chan error
	exports    []sandbox.ExportOptions
	exportKeys []string
	// plan is the answer of CheckImport.
	plan    *sandbox.ImportPlan
	checks  []*move.Manifest
	checkOs []sandbox.ImportOptions
	// imports holds the bodies and the options of Import.
	imports  [][]byte
	importOs []sandbox.ImportOptions
	noOp     bool
	moveErrs map[string]error
}

func (h *harness) withMoveManager() *fakeMoveManager {
	m := &fakeMoveManager{fakeManager: newFakeManager(), moveErrs: map[string]error{}, exportDone: make(chan error, 1)}
	h.mgr = m.fakeManager
	h.srv.mgr = m
	return m
}

func (m *fakeMoveManager) ExportManifest(_ context.Context, key string) (*move.Manifest, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	if err := m.moveErrs["ExportManifest"]; err != nil {
		return nil, err
	}
	m.exportKeys = append(m.exportKeys, key)
	return m.manifest, nil
}

func (m *fakeMoveManager) Export(_ context.Context, key string, o sandbox.ExportOptions, w io.Writer) error {
	m.mmu.Lock()
	m.exportKeys = append(m.exportKeys, key)
	m.exports = append(m.exports, o)
	data, exportErr, fill, pause := m.export, m.exportErr, m.exportFill, m.exportPause
	err := m.moveErrs["Export"]
	m.mmu.Unlock()
	if err != nil {
		return err
	}
	if pause > 0 {
		half := len(data) / 2
		if _, err := w.Write(data[:half]); err != nil {
			return err
		}
		time.Sleep(pause)
		data = data[half:]
	}
	if fill {
		chunk := bytes.Repeat([]byte{'x'}, 64<<10)
		for i := 0; i < 1<<12; i++ {
			if _, err := w.Write(chunk); err != nil {
				m.exportDone <- err
				return err
			}
		}
		m.exportDone <- nil
		return nil
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	return exportErr
}

func (m *fakeMoveManager) CheckImport(_ context.Context, man *move.Manifest, o sandbox.ImportOptions) (*sandbox.ImportPlan, error) {
	m.mmu.Lock()
	defer m.mmu.Unlock()
	if err := m.moveErrs["CheckImport"]; err != nil {
		return nil, err
	}
	m.checks = append(m.checks, man)
	m.checkOs = append(m.checkOs, o)
	return m.plan, nil
}

func (m *fakeMoveManager) Import(_ context.Context, r io.Reader, o sandbox.ImportOptions) (*sandbox.Operation, error) {
	data, err := io.ReadAll(r)
	m.mmu.Lock()
	defer m.mmu.Unlock()
	if err != nil {
		return nil, &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "the read of the bundle stream failed"}
	}
	if err := m.moveErrs["Import"]; err != nil {
		return nil, err
	}
	m.imports = append(m.imports, data)
	m.importOs = append(m.importOs, o)
	if m.noOp {
		return nil, nil
	}
	m.fakeManager.mu.Lock()
	defer m.fakeManager.mu.Unlock()
	name := o.Name
	if name == "" {
		name = "moved"
	}
	return m.newOp(sandbox.OpSandboxImport, name, nil), nil
}

// testManifest returns a valid manifest.
func testManifest() *move.Manifest {
	return &move.Manifest{
		Format: move.Format,
		Source: move.Source{DaemonID: strings.Repeat("a", 32), Version: "0.4.0", OS: "linux", Arch: "amd64", Backend: "gvisor"},
		Sandbox: move.Sandbox{
			Name: "box", Agent: "shell", Mode: "direct", Workspace: "/src/box",
			Template:  move.TemplateRef{Ref: "ghcr.io/itbm-labs/sandpit/shell:1"},
			Env:       map[string]string{"NOTE": moveMarker},
			CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		},
		SandboxSecrets: []string{"TOKEN"},
		Disk:           move.Disk{Formats: []string{move.DiskFormatLayer}, LayerBytes: 4096},
	}
}

func TestMoveNoManagerMethods(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager()
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/v1/sandboxes/box/export/manifest", nil},
		{"GET", "/v1/sandboxes/box/export", nil},
		{"POST", "/v1/sandboxes/import/check", map[string]any{"manifest": testManifest()}},
		{"POST", "/v1/sandboxes/import", []byte("not a tar stream")},
	} {
		e := h.expectError(http.StatusNotImplemented, sandbox.CodeNotImplemented, rt.method, rt.path, rt.body)
		if strings.Contains(e.Message, "phase") {
			t.Errorf("%s %s: %q", rt.method, rt.path, e.Message)
		}
	}
}

func TestMoveExportManifest(t *testing.T) {
	h := newHarness(t)
	m := h.withMoveManager()
	m.manifest = testManifest()
	resp, body := h.do("GET", "/v1/sandboxes/box/export/manifest", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("answer %d %v %s", resp.StatusCode, resp.Header, body)
	}
	// The answer is the schema SandboxBundleManifest, with no other field.
	var out api.SandboxBundleManifest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if out.Format != move.Format || out.Sandbox.Name != "box" || out.Source.DaemonId != strings.Repeat("a", 32) ||
		deref(out.SandboxSecrets)[0] != "TOKEN" {
		t.Errorf("manifest %+v", out)
	}
	if want, _ := move.EncodeManifest(m.manifest); !bytes.Equal(bytes.TrimSpace(body), want) {
		t.Errorf("answer %s, want the manifest of the export %s", body, want)
	}

	m.moveErrs["ExportManifest"] = notFoundErr("sandbox", "nobox")
	h.expectError(http.StatusNotFound, sandbox.CodeNotFound, "GET", "/v1/sandboxes/nobox/export/manifest", nil)
	delete(m.moveErrs, "ExportManifest")
	m.manifest = nil
	h.expectError(http.StatusInternalServerError, sandbox.CodeInternal, "GET", "/v1/sandboxes/box/export/manifest", nil)
	m.manifest = &move.Manifest{Format: move.Format}
	h.expectError(http.StatusInternalServerError, sandbox.CodeInternal, "GET", "/v1/sandboxes/box/export/manifest", nil)
}

func TestMoveExport(t *testing.T) {
	h := newHarness(t)
	m := h.withMoveManager()
	m.export = []byte("bundle " + moveMarker)
	resp, body := h.do("GET", "/v1/sandboxes/box/export?template=false&disk=disk-image", nil)
	if resp.StatusCode != http.StatusOK || string(body) != string(m.export) ||
		resp.Header.Get("Content-Type") != "application/x-tar" || resp.Header.Get("Cache-Control") != "no-store" ||
		resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("answer %d %v %q", resp.StatusCode, resp.Header, body)
	}
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/export?template=true", nil, nil)
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/export", nil, nil)
	want := []sandbox.ExportOptions{{NoTemplate: true, Disk: move.DiskFormatImage}, {}, {}}
	if len(m.exports) != len(want) || m.exports[0] != want[0] || m.exports[1] != want[1] || m.exports[2] != want[2] {
		t.Errorf("export options %+v, want %+v", m.exports, want)
	}
	h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, "GET", "/v1/sandboxes/box/export?disk=floppy", nil)

	// An error before the first byte is a JSON error.
	m.moveErrs["Export"] = &sandbox.Error{Code: sandbox.CodeConflict, Message: "sandbox box is running", Hint: "Stop it first: sandpit stop box"}
	if e := h.expectError(http.StatusConflict, sandbox.CodeConflict, "GET", "/v1/sandboxes/box/export", nil); deref(e.Hint) != "Stop it first: sandpit stop box" {
		t.Errorf("error %+v", e)
	}
	delete(m.moveErrs, "Export")
	m.export = nil
	h.expectError(http.StatusInternalServerError, sandbox.CodeInternal, "GET", "/v1/sandboxes/box/export", nil)

	// An error after the first byte breaks the connection.
	m.export = bytes.Repeat([]byte(moveMarker), 8<<10)
	m.exportErr = errors.New("the disk broke")
	res, err := h.ts.Client().Get(h.ts.URL + "/v1/sandboxes/box/export")
	if err == nil {
		_, err = io.ReadAll(res.Body)
		res.Body.Close()
	}
	if err == nil {
		t.Error("a broken export gave a complete answer")
	}
	waitFor(t, func() bool { return strings.Contains(h.logs.String(), "the export of a sandbox stopped") })
	if strings.Contains(h.logs.String(), moveMarker) {
		t.Errorf("the log has the data of the export: %s", h.logs.String())
	}
}

// waitFor waits until ok is true.
func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestMoveExportIdle checks that an export stops when the client reads no
// data.
func TestMoveExportIdle(t *testing.T) {
	old := exportIdleTimeout
	exportIdleTimeout = 200 * time.Millisecond
	t.Cleanup(func() { exportIdleTimeout = old })
	h := newHarness(t)
	m := h.withMoveManager()
	m.exportFill = true
	res, err := h.ts.Client().Get(h.ts.URL + "/v1/sandboxes/box/export")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	select {
	case err := <-m.exportDone:
		if err == nil {
			t.Fatal("the export wrote all data to a client that reads nothing")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the export did not stop")
	}
	// The client stopped the export, so the server logs no warning.
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(h.logs.String(), "the export of a sandbox stopped") {
		t.Errorf("log %s", h.logs.String())
	}
}

// TestMoveExportSlowSource checks that an export that takes more than
// the idle time to make its next data does not stop, when the client reads
// all the data.
func TestMoveExportSlowSource(t *testing.T) {
	old := exportIdleTimeout
	// The client has this time to read a part of the data, also on a busy
	// host.
	exportIdleTimeout = time.Second
	t.Cleanup(func() { exportIdleTimeout = old })
	h := newHarness(t)
	m := h.withMoveManager()
	m.export = bytes.Repeat([]byte("b"), 256<<10)
	m.exportPause = 1500 * time.Millisecond
	res, err := h.ts.Client().Get(h.ts.URL + "/v1/sandboxes/box/export")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK || !bytes.Equal(data, m.export) {
		t.Fatalf("status %d, %d bytes of %d, %v", res.StatusCode, len(data), len(m.export), err)
	}
	if strings.Contains(h.logs.String(), "the export of a sandbox stopped") {
		t.Errorf("log %s", h.logs.String())
	}
}

func TestMoveImportCheck(t *testing.T) {
	h := newHarness(t)
	m := h.withMoveManager()
	m.plan = &sandbox.ImportPlan{OK: true, Name: "box", Backend: "gvisor", Mode: sandbox.ModeDirect, DiskFormat: move.DiskFormatLayer}
	var plan api.SandboxImportPlan
	h.expect(http.StatusOK, "POST", "/v1/sandboxes/import/check", map[string]any{"manifest": testManifest()}, &plan)
	if !plan.Ok || plan.Name != "box" || plan.Backend != "gvisor" || plan.Mode != api.Direct || deref(plan.DiskFormat) != move.DiskFormatLayer ||
		plan.NeedsTemplate == nil || *plan.NeedsTemplate || plan.Problems == nil || len(plan.Problems) != 0 || plan.Warnings == nil {
		t.Errorf("plan %+v", plan)
	}
	if len(m.checks) != 1 || m.checks[0].Sandbox.Name != "box" || m.checkOs[0] != (sandbox.ImportOptions{}) {
		t.Fatalf("checks %+v %+v", m.checks, m.checkOs)
	}

	// The options, and a plan with problems.
	m.plan = &sandbox.ImportPlan{Name: "copy", Backend: "libkrun", Mode: sandbox.ModeMountless, NeedsTemplate: true,
		Problems: []sandbox.ImportProblem{
			{Code: sandbox.ProblemNameTaken, Message: "the name copy is taken on this host", Hint: "Give another name with --name."},
			{Code: sandbox.ProblemBackendUnavailable, Message: "the backend libkrun is not available"},
		},
		Warnings: []string{"Secret values never move."},
	}
	plan = api.SandboxImportPlan{}
	h.expect(http.StatusOK, "POST", "/v1/sandboxes/import/check", map[string]any{
		"manifest": testManifest(), "name": "copy", "workspace": "/dst/box", "drop_mounts": true, "allow_sensitive_folders": true, "backend": "libkrun",
	}, &plan)
	wantOs := sandbox.ImportOptions{Name: "copy", Workspace: "/dst/box", DropMounts: true, AllowSensitive: true, Backend: "libkrun"}
	if m.checkOs[1] != wantOs {
		t.Errorf("options %+v, want %+v", m.checkOs[1], wantOs)
	}
	if plan.Ok || plan.DiskFormat != nil || !*plan.NeedsTemplate || len(plan.Problems) != 2 ||
		plan.Problems[0].Code != sandbox.ProblemNameTaken || deref(plan.Problems[0].Hint) != "Give another name with --name." ||
		plan.Problems[1].Hint != nil || len(deref(plan.Warnings)) != 1 {
		t.Errorf("plan %+v", plan)
	}

	// The manifest goes to move.ParseManifest as the client sent it: a
	// field that the daemon does not know is ignored, and an extension
	// that it does not know is kept for the plan.
	raw, err := move.EncodeManifest(testManifest())
	if err != nil {
		t.Fatal(err)
	}
	future := `{"later_field":1,"extensions":{"future.thing":{"a":1}},` + string(raw[1:])
	h.expect(http.StatusOK, "POST", "/v1/sandboxes/import/check", `{"manifest":`+future+`}`, nil)
	if got := m.checks[2]; got.Extensions == nil || len(got.Extensions.Unknown) != 1 || got.Extensions.Unknown[0] != "future.thing" {
		t.Errorf("extensions %+v", got.Extensions)
	}

	// Bodies that are not valid.
	n := len(m.checks)
	for _, body := range []any{
		`{}`,
		`{"manifest":null}`,
		`{"manifest":{"format":"sandpit-move/1"}}`,
		`{"manifest":` + string(raw) + `,"other":1}`,
		`{"manifest":` + string(raw) + `} {}`,
		`[]`,
	} {
		h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, "POST", "/v1/sandboxes/import/check", body)
	}
	if len(m.checks) != n {
		t.Errorf("the manager checked %d bodies that are not valid", len(m.checks)-n)
	}
	h.expectError(http.StatusUnsupportedMediaType, sandbox.CodeInvalid, "POST", "/v1/sandboxes/import/check", []byte(`{}`),
		"Content-Type", "text/plain")

	// The errors of the manager.
	m.moveErrs["CheckImport"] = &sandbox.Error{Code: sandbox.CodeNotImplemented, Message: "this daemon cannot move a sandbox with kits"}
	h.expectError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "POST", "/v1/sandboxes/import/check", map[string]any{"manifest": testManifest()})
	delete(m.moveErrs, "CheckImport")
	m.plan = nil
	h.expectError(http.StatusInternalServerError, sandbox.CodeInternal, "POST", "/v1/sandboxes/import/check", map[string]any{"manifest": testManifest()})
	if strings.Contains(h.logs.String(), moveMarker) {
		t.Errorf("the log has the manifest: %s", h.logs.String())
	}
}

// bigManifest returns a manifest of about size bytes.
func bigManifest(t *testing.T, size int) []byte {
	t.Helper()
	man := testManifest()
	data, err := move.EncodeManifest(man)
	if err != nil {
		t.Fatal(err)
	}
	man.Sandbox.Env["PAD"] = strings.Repeat("p", size-len(data)-len(`,"PAD":""`))
	if data, err = move.EncodeManifest(man); err != nil {
		t.Fatal(err)
	}
	if len(data) != size {
		t.Fatalf("manifest of %d bytes, want %d", len(data), size)
	}
	return data
}

// TestMoveImportCheckLimit checks the limit of the body of a check: a
// manifest of move.MaxManifest bytes with the other fields, also with an
// Idempotency-Key, whose cache reads the body first.
func TestMoveImportCheckLimit(t *testing.T) {
	h := newHarness(t)
	m := h.withMoveManager()
	m.plan = &sandbox.ImportPlan{OK: true, Name: "box", Backend: "gvisor", Mode: sandbox.ModeDirect}
	full := bigManifest(t, move.MaxManifest)
	ws := "/" + strings.Repeat("w", 4000)
	body := `{"manifest":` + string(full) + `,"workspace":"` + ws + `","name":"box"}`
	if int64(len(body)) <= maxJSONBody {
		t.Fatalf("the body has %d bytes, which is not more than the JSON limit", len(body))
	}
	h.expect(http.StatusOK, "POST", "/v1/sandboxes/import/check", body, nil)
	h.expect(http.StatusOK, "POST", "/v1/sandboxes/import/check", body, nil, "Idempotency-Key", "check-1")
	if len(m.checks) != 2 || m.checkOs[1].Workspace != ws {
		t.Fatalf("%d checks", len(m.checks))
	}

	// A manifest larger than move.MaxManifest, and a body larger than the
	// limit.
	over := bytes.Replace(full, []byte(`"PAD":"`), []byte(`"PAD":"p`), 1)
	h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, "POST", "/v1/sandboxes/import/check", `{"manifest":`+string(over)+`}`)
	huge := `{"manifest":` + string(full) + `,"workspace":"/` + strings.Repeat("w", 64<<10) + `"}`
	h.expectError(http.StatusRequestEntityTooLarge, sandbox.CodeInvalid, "POST", "/v1/sandboxes/import/check", huge)
	h.expectError(http.StatusRequestEntityTooLarge, sandbox.CodeInvalid, "POST", "/v1/sandboxes/import/check", huge, "Idempotency-Key", "check-2")
	if len(m.checks) != 2 {
		t.Errorf("%d checks", len(m.checks))
	}
}

func TestMoveImport(t *testing.T) {
	h := newHarness(t)
	m := h.withMoveManager()
	bundle := []byte("bundle " + moveMarker)
	var op api.Operation
	resp := h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/import?name=copy&workspace=%2Fdst%2Fbox&drop_mounts=true&allow_sensitive_folders=true&backend=libkrun&start=true",
		bundle, &op, "Content-Type", "application/x-tar")
	if op.Kind != api.OperationKindSandboxImport || deref(op.Target) != "copy" || resp.Header.Get("Location") != "/v1/operations/"+op.Id {
		t.Errorf("operation %+v, Location %q", op, resp.Header.Get("Location"))
	}
	want := sandbox.ImportOptions{Name: "copy", Workspace: "/dst/box", DropMounts: true, AllowSensitive: true, Backend: "libkrun", Start: true}
	if len(m.imports) != 1 || !bytes.Equal(m.imports[0], bundle) || m.importOs[0] != want {
		t.Fatalf("imports %q %+v", m.imports, m.importOs)
	}
	// No Content-Type and application/octet-stream are a tar stream too.
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/import", bundle, nil)
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/import", bundle, nil, "Content-Type", "application/octet-stream")
	if m.importOs[1] != (sandbox.ImportOptions{}) {
		t.Errorf("options %+v", m.importOs[1])
	}

	h.expectError(http.StatusUnsupportedMediaType, sandbox.CodeInvalid, "POST", "/v1/sandboxes/import", bundle, "Content-Type", "application/json")
	h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, "POST", "/v1/sandboxes/import", nil)
	m.moveErrs["Import"] = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the name copy is taken on this host"}
	h.expectError(http.StatusConflict, sandbox.CodeConflict, "POST", "/v1/sandboxes/import", bundle)
	delete(m.moveErrs, "Import")
	m.noOp = true
	h.expectError(http.StatusInternalServerError, sandbox.CodeInternal, "POST", "/v1/sandboxes/import", bundle)
	m.noOp = false

	// The cache of the Idempotency-Key does not read a bundle, so a bundle
	// can be larger than its limit.
	large := bytes.Repeat([]byte("b"), maxJSONBody+1)
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/import", large, nil, "Idempotency-Key", "import-1")
	if got := m.imports[len(m.imports)-1]; len(got) != len(large) {
		t.Errorf("the manager read %d bytes, want %d", len(got), len(large))
	}
	if strings.Contains(h.logs.String(), moveMarker) || !strings.Contains(h.logs.String(), "sandbox import started") {
		t.Errorf("log %s", h.logs.String())
	}
}

func TestMoveImportLimit(t *testing.T) {
	old := maxMoveBody
	maxMoveBody = 1000
	t.Cleanup(func() { maxMoveBody = old })
	h := newHarness(t)
	m := h.withMoveManager()
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/import", bytes.Repeat([]byte("b"), 1000), nil)
	e := h.expectError(http.StatusRequestEntityTooLarge, sandbox.CodeInvalid, "POST", "/v1/sandboxes/import", bytes.Repeat([]byte("b"), 1001))
	if !strings.Contains(e.Message, "1000 bytes") || e.Hint == nil {
		t.Errorf("error %+v", e)
	}
	if len(m.imports) != 1 {
		t.Errorf("%d imports", len(m.imports))
	}
}

func TestMoveBodyLimit(t *testing.T) {
	d := move.DefaultLimits()
	got := moveBodyLimit(d)
	// The limit holds the largest template and the larger of the largest
	// layer and the largest disk image, with the tar headers.
	low := d.MaxManifest + d.MaxTemplateBytes + max(d.MaxDiskBytes, d.MaxLayerBytes)
	if got <= low || got > low+low/8 {
		t.Errorf("limit %d, want a little more than %d", got, low)
	}
	if maxMoveBody != got {
		t.Errorf("maxMoveBody %d, want %d", maxMoveBody, got)
	}
	if maxImportCheckBody <= move.MaxManifest || maxImportCheckBody <= maxJSONBody {
		t.Errorf("check limit %d", maxImportCheckBody)
	}
	huge := move.Limits{MaxManifest: math.MaxInt64, MaxTemplateBytes: math.MaxInt64, MaxTemplateFiles: math.MaxInt,
		MaxLayerBytes: math.MaxInt64, MaxLayerEntries: math.MaxInt64, MaxDiskBytes: math.MaxInt64}
	if got := moveBodyLimit(huge); got != math.MaxInt64 {
		t.Errorf("limit %d for huge limits", got)
	}
	for _, tc := range []struct {
		got, want int64
	}{
		{satAdd(1, 2, 3), 6},
		{satAdd(math.MaxInt64, 1), math.MaxInt64},
		{satAdd(-1), math.MaxInt64},
		{satMul(3, 4), 12},
		{satMul(0, math.MaxInt64), 0},
		{satMul(math.MaxInt64/2, 3), math.MaxInt64},
		{satMul(-1, 2), math.MaxInt64},
	} {
		if tc.got != tc.want {
			t.Errorf("got %d, want %d", tc.got, tc.want)
		}
	}
}
