package clienttest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// moveFakes starts a source and a target fake with their own daemon IDs.
func moveFakes(t *testing.T) (src, dst *client.Client, srcSrv, dstSrv *Server) {
	t.Helper()
	src, srcSrv = newStubClient(t)
	dst, dstSrv = newStubClient(t)
	srcSrv.SetDaemonID(strings.Repeat("a", 32))
	dstSrv.SetDaemonID(strings.Repeat("b", 32))
	return src, dst, srcSrv, dstSrv
}

// exportBundle reads the export of a sandbox.
func exportBundle(t *testing.T, c *client.Client, id string, o client.ExportOptions) []byte {
	t.Helper()
	rc, err := c.ExportSandbox(context.Background(), id, o)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestMoveExportImport(t *testing.T) {
	src, dst, srcSrv, dstSrv := moveFakes(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ws := t.TempDir()
	extra := t.TempDir()
	sb := srcSrv.AddSandbox(api.Sandbox{
		Name: "box", Agent: "shell", State: api.SandboxStateStopped, Workspace: &ws,
		Mounts: []api.Mount{
			{Source: ws, Destination: ws},
			{Source: extra, Destination: "/data", ReadOnly: ptr(true)},
		},
		Labels:   &map[string]string{"team": "a"},
		Services: &[]string{"anthropic"},
	})
	srcSrv.Lock()
	srcSrv.Secrets["box/TOKEN"] = api.Secret{Name: "TOKEN", Scope: "box", Kind: "custom"}
	srcSrv.Secrets["global/OTHER"] = api.Secret{Name: "OTHER", Scope: "global", Kind: "custom"}
	srcSrv.Unlock()

	man, err := src.ExportManifest(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	if man.Format != move.Format || man.Source.DaemonId != strings.Repeat("a", 32) || man.Sandbox.Name != "box" ||
		man.Sandbox.Mode != api.Direct || deref(man.Sandbox.Workspace) != ws || !slices.Equal(deref(man.SandboxSecrets), []string{"TOKEN"}) ||
		!slices.Equal(man.Disk.Formats, []string{move.DiskFormatLayer}) || man.Sandbox.Mounts == nil || len(*man.Sandbox.Mounts) != 1 {
		t.Fatalf("manifest %+v", man)
	}

	plan, err := dst.CheckImport(ctx, api.SandboxImportCheck{Manifest: *man})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Ok || plan.Name != "box" || plan.Backend != "gvisor" || plan.Mode != api.Direct ||
		deref(plan.DiskFormat) != move.DiskFormatLayer || !deref(plan.NeedsTemplate) || len(plan.Problems) != 0 {
		t.Fatalf("plan %+v", plan)
	}
	if w := strings.Join(deref(plan.Warnings), "\n"); !strings.Contains(w, "TOKEN") || !strings.Contains(w, "anthropic") {
		t.Errorf("warnings %q", w)
	}

	bundle := exportBundle(t, src, sb.Id, client.ExportOptions{})
	mr := move.NewReader(bytes.NewReader(bundle), move.DefaultLimits())
	parts := 0
	for {
		_, err := mr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		parts++
	}
	if end := mr.End(); end.DiskFormat != move.DiskFormatLayer || end.LayerBytes != defaultExportSize || parts != 5 {
		t.Errorf("bundle: %d parts, end %+v", parts, end)
	}

	op, err := dst.ImportSandbox(ctx, bytes.NewReader(bundle), client.ImportOptions{Start: true})
	if err != nil {
		t.Fatal(err)
	}
	if op.Kind != api.OperationKindSandboxImport || deref(op.Target) != "box" {
		t.Errorf("operation %+v", op)
	}
	// The name is taken while the import runs.
	if p, err := dst.CheckImport(ctx, api.SandboxImportCheck{Manifest: *man}); err != nil || p.Ok || p.Problems[0].Code != problemNameTaken {
		t.Errorf("plan during the import %+v, %v", p, err)
	}
	done, err := dst.Wait(ctx, op.Id)
	if err != nil {
		t.Fatal(err)
	}
	got := done.Sandbox
	if got == nil || got.Name != "box" || got.State != api.SandboxStateRunning || got.Id == sb.Id ||
		deref(got.Workspace) != ws || len(got.Mounts) != 2 || got.Mounts[1].Destination != "/data" ||
		(*got.Labels)["team"] != "a" || len(deref(got.Warnings)) == 0 {
		t.Fatalf("new sandbox %+v", got)
	}
	imports := dstSrv.SandboxImports()
	if len(imports) != 1 || !imports[0].Start || imports[0].DiskFormat != move.DiskFormatLayer || !imports[0].Template ||
		imports[0].Bytes != int64(len(bundle)) || imports[0].Manifest.Sandbox.Name != "box" {
		t.Errorf("imports %+v", imports)
	}
	// The source does not change.
	if s, err := src.GetSandbox(ctx, "box"); err != nil || s.State != api.SandboxStateStopped {
		t.Errorf("source %+v, %v", s, err)
	}

	// A second import of the same bundle: the name is taken.
	_, err = dst.ImportSandbox(ctx, bytes.NewReader(bundle), client.ImportOptions{})
	wantAPIError(t, err, http.StatusConflict, "conflict")
	if n := len(dstSrv.SandboxImports()); n != 1 {
		t.Errorf("%d imports", n)
	}
}

func TestMoveExportRefused(t *testing.T) {
	src, _, srcSrv, _ := moveFakes(t)
	ctx := context.Background()
	srcSrv.AddSandbox(api.Sandbox{Name: "run", Agent: "shell", State: api.SandboxStateRunning})
	srcSrv.AddSandbox(api.Sandbox{Name: "kit", Agent: "shell", State: api.SandboxStateStopped, Kit: &api.SandboxKitSummary{}})
	srcSrv.AddSandbox(api.Sandbox{Name: "helper", Agent: "shell", State: api.SandboxStateStopped, Helper: &api.SandboxHelper{}})
	srcSrv.AddSandbox(api.Sandbox{Name: "new", Agent: "shell", State: api.SandboxStateCreating})

	// The manifest of a running sandbox is there, but not its export.
	if _, err := src.ExportManifest(ctx, "run"); err != nil {
		t.Fatal(err)
	}
	_, err := src.ExportSandbox(ctx, "run", client.ExportOptions{})
	if e := wantAPIError(t, err, http.StatusConflict, "conflict"); e.Hint != "Stop it first: sandpit stop run" {
		t.Errorf("hint %q", e.Hint)
	}
	// A kit sandbox with no kit state cannot move.
	_, err = src.ExportManifest(ctx, "kit")
	wantAPIError(t, err, http.StatusConflict, "conflict")
	wantAPIError(t, closeErr(src.ExportSandbox(ctx, "kit", client.ExportOptions{})), http.StatusConflict, "conflict")
	_, err = src.ExportManifest(ctx, "helper")
	wantAPIError(t, err, http.StatusConflict, "conflict")
	_, err = src.ExportManifest(ctx, "new")
	wantAPIError(t, err, http.StatusConflict, "conflict")
	_, err = src.ExportManifest(ctx, "nobox")
	wantAPIError(t, err, http.StatusNotFound, "not_found")
	srcSrv.AddSandbox(api.Sandbox{Name: "stopped", Agent: "shell", State: api.SandboxStateStopped})
	err = closeErr(src.ExportSandbox(ctx, "stopped", client.ExportOptions{Disk: api.ExportSandboxParamsDiskDiskImage}))
	wantAPIError(t, err, http.StatusBadRequest, "invalid_argument")
}

func TestMoveKitSandbox(t *testing.T) {
	src, dst, srcSrv, dstSrv := moveFakes(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sb := srcSrv.AddSandbox(api.Sandbox{Name: "kbox", Agent: "shell", State: api.SandboxStateStopped, Mode: api.Mountless,
		Kit: &api.SandboxKitSummary{Refs: []string{"docker.io/acme/kit:1"}}})
	srcSrv.Lock()
	srcSrv.sandboxKits()["kbox"] = &sandboxKitData{
		refs:   []api.KitRefArgs{{Ref: "docker.io/acme/kit:1", Args: &map[string]string{"user": redactedValue}}},
		reject: []string{"port@1"},
		phase:  "runtime",
	}
	srcSrv.Unlock()

	man, err := src.ExportManifest(ctx, "kbox")
	if err != nil {
		t.Fatal(err)
	}
	ext := man.Extensions
	if ext == nil || ext.Kit == nil || len(ext.Kit.Refs) != 1 || ext.Kit.Refs[0].Ref != "docker.io/acme/kit:1" ||
		!slices.Equal(deref(ext.Kit.Rejected), []string{"port@1"}) || deref(ext.Kit.Phase) != api.KitPhaseRuntime ||
		!strings.Contains(ext.Kit.Lock, "docker.io/acme/kit:1") {
		t.Fatalf("kit extension %+v", ext)
	}

	// The target does not have the kit.
	plan, err := dst.CheckImport(ctx, api.SandboxImportCheck{Manifest: *man})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Ok || len(plan.Problems) != 1 || plan.Problems[0].Code != problemKitMissing ||
		!strings.Contains(deref(plan.Problems[0].Hint), "sandpit kit pull docker.io/acme/kit:1") {
		t.Fatalf("plan %+v", plan)
	}
	bundle := exportBundle(t, src, sb.Id, client.ExportOptions{})
	_, err = dst.ImportSandbox(ctx, bytes.NewReader(bundle), client.ImportOptions{})
	wantAPIError(t, err, http.StatusConflict, "conflict")

	// With the kit, the sandbox moves with its kits and its phase.
	dstSrv.AddKit(api.Kit{Ref: "docker.io/acme/kit:1"})
	plan, err = dst.CheckImport(ctx, api.SandboxImportCheck{Manifest: *man})
	if err != nil || !plan.Ok {
		t.Fatalf("plan %+v, %v", plan, err)
	}
	if w := strings.Join(deref(plan.Warnings), "\n"); !strings.Contains(w, "Kit volumes") {
		t.Errorf("warnings %q", w)
	}
	op, err := dst.ImportSandbox(ctx, bytes.NewReader(bundle), client.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	done, err := dst.Wait(ctx, op.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got := done.Sandbox; got == nil || got.Kit == nil || !slices.Equal(got.Kit.Refs, []string{"docker.io/acme/kit:1"}) {
		t.Fatalf("new sandbox %+v", got)
	}
	sk, err := dst.SandboxKit(ctx, "kbox")
	if err != nil {
		t.Fatal(err)
	}
	if deref(sk.Phase) != api.KitPhaseRuntime || len(sk.Refs) != 1 || (*sk.Refs[0].Args)["user"] != redactedValue {
		t.Errorf("kit state %+v", sk)
	}
}

func TestMoveExportOptions(t *testing.T) {
	src, _, srcSrv, _ := moveFakes(t)
	srcSrv.Lock()
	srcSrv.Info.Backends = append(srcSrv.Info.Backends, api.BackendInfo{Name: "libkrun", Available: true, Kind: ptr(api.BackendInfoKind("microvm"))})
	srcSrv.Unlock()
	srcSrv.AddSandbox(api.Sandbox{Name: "vm", Agent: "shell", Backend: "libkrun", State: api.SandboxStateStopped})
	srcSrv.SetExportSize(64 << 10)
	man, err := src.ExportManifest(context.Background(), "vm")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(man.Disk.Formats, []string{move.DiskFormatLayer, move.DiskFormatImage}) || deref(man.Disk.ImageBytes) != fakeImageBytes ||
		man.Disk.LayerBytes != 64<<10 {
		t.Errorf("disk %+v", man.Disk)
	}
	for _, tc := range []struct {
		o        client.ExportOptions
		format   string
		template bool
	}{
		{client.ExportOptions{}, move.DiskFormatLayer, true},
		{client.ExportOptions{NoTemplate: true, Disk: api.ExportSandboxParamsDiskDiskImage}, move.DiskFormatImage, false},
	} {
		mr := move.NewReader(bytes.NewReader(exportBundle(t, src, "vm", tc.o)), move.DefaultLimits())
		template := false
		for {
			p, err := mr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			template = template || p.Kind == move.PartTemplate
		}
		if mr.End().DiskFormat != tc.format || template != tc.template {
			t.Errorf("%+v: end %+v, template %v", tc.o, mr.End(), template)
		}
	}

	// A broken export stream.
	srcSrv.SetFailExport(1000)
	rc, err := src.ExportSandbox(context.Background(), "vm", client.ExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err == nil || len(data) > 1000 {
		t.Errorf("broken export: %d bytes, %v", len(data), err)
	}
}

func TestMoveCheckProblems(t *testing.T) {
	src, dst, srcSrv, dstSrv := moveFakes(t)
	ctx := context.Background()
	ws := t.TempDir()
	extra := t.TempDir()
	srcSrv.AddSandbox(api.Sandbox{
		Name: "box", Agent: "shell", Mode: api.Review, State: api.SandboxStateStopped, Workspace: &ws,
		Mounts: []api.Mount{
			{Source: ws, Destination: ws, ReadOnly: ptr(true), Review: ptr(true)},
			{Source: extra, Destination: "/data", ReadOnly: ptr(true)},
		},
		Template: api.TemplateRef{Ref: "ghcr.io/itbm-labs/sandpit/shell:1", Digest: ptr("sha256:" + strings.Repeat("0", 64))},
	})
	srcSrv.SetReview("box", api.ReviewDiff{Changes: []api.ReviewChange{{Path: "a"}, {Path: "b"}}}, "")
	man, err := src.ExportManifest(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	if deref(man.ReviewChanges) != 2 {
		t.Fatalf("review changes %v", man.ReviewChanges)
	}
	codes := func(p *api.SandboxImportPlan) []string {
		var out []string
		for _, pr := range p.Problems {
			out = append(out, pr.Code)
		}
		return out
	}
	check := func(req api.SandboxImportCheck, want ...string) *api.SandboxImportPlan {
		t.Helper()
		req.Manifest = *man
		p, err := dst.CheckImport(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if got := codes(p); !slices.Equal(got, want) || p.Ok != (len(want) == 0) {
			t.Errorf("problems %v, want %v", got, want)
		}
		return p
	}
	check(api.SandboxImportCheck{}, problemReviewChanges)

	srcSrv.SetReview("box", api.ReviewDiff{Changes: []api.ReviewChange{}}, "")
	if man, err = src.ExportManifest(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	p := check(api.SandboxImportCheck{})
	if p.Mode != api.Review || !deref(p.NeedsTemplate) {
		t.Errorf("plan %+v", p)
	}
	dstSrv.Lock()
	dstSrv.Templates = append(dstSrv.Templates, api.Template{Ref: "ghcr.io/itbm-labs/sandpit/shell:1", Digest: "sha256:" + strings.Repeat("0", 64)})
	dstSrv.Unlock()
	if p := check(api.SandboxImportCheck{}); deref(p.NeedsTemplate) {
		t.Error("the plan needs a template that the target has")
	}

	missing := filepath.Join(ws, "missing")
	check(api.SandboxImportCheck{Workspace: &missing}, problemWorkspaceMissing)
	check(api.SandboxImportCheck{Backend: ptr("libkrun")}, problemBackendUnavailable)
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	check(api.SandboxImportCheck{}, problemMountMissing)
	p = check(api.SandboxImportCheck{DropMounts: ptr(true)})
	if !strings.Contains(strings.Join(deref(p.Warnings), "\n"), "extra mounts") {
		t.Errorf("warnings %q", deref(p.Warnings))
	}
	dstSrv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", Mode: api.Review, Workspace: &ws})
	check(api.SandboxImportCheck{DropMounts: ptr(true)}, problemNameTaken, problemWorkspaceInUse)
	check(api.SandboxImportCheck{DropMounts: ptr(true), Name: ptr("box2")}, problemWorkspaceInUse)
	dstSrv.SetImportProblems(api.ImportProblem{Code: problemNoSpace, Message: "not enough free disk space"})
	check(api.SandboxImportCheck{DropMounts: ptr(true), Name: ptr("box2"), Workspace: ptr(t.TempDir())}, problemNoSpace)
	dstSrv.SetImportProblems()

	// A manifest that is not valid, and a workspace for a mountless
	// sandbox.
	bad := *man
	bad.Format = "sandpit-move/0"
	_, err = dst.CheckImport(ctx, api.SandboxImportCheck{Manifest: bad})
	wantAPIError(t, err, http.StatusBadRequest, "invalid_argument")
	srcSrv.AddSandbox(api.Sandbox{Name: "ml", Agent: "shell", Mode: api.Mountless, State: api.SandboxStateStopped})
	ml, err := src.ExportManifest(ctx, "ml")
	if err != nil {
		t.Fatal(err)
	}
	_, err = dst.CheckImport(ctx, api.SandboxImportCheck{Manifest: *ml, Workspace: &ws})
	wantAPIError(t, err, http.StatusBadRequest, "invalid_argument")
}

func TestMoveImportRefused(t *testing.T) {
	src, dst, srcSrv, dstSrv := moveFakes(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srcSrv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", Mode: api.Mountless, State: api.SandboxStateStopped})
	bundle := exportBundle(t, src, "box", client.ExportOptions{})

	// The Content-Type, the body and the limit.
	resp, err := unixClient(dstSrv.Socket).Post("http://sandpit/v1/sandboxes/import", "application/json", bytes.NewReader(bundle))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("status %d for a JSON body", resp.StatusCode)
	}
	_, err = dst.ImportSandbox(ctx, bytes.NewReader(nil), client.ImportOptions{})
	wantAPIError(t, err, http.StatusBadRequest, "invalid_argument")
	_, err = dst.ImportSandbox(ctx, strings.NewReader("not a tar stream"), client.ImportOptions{})
	wantAPIError(t, err, http.StatusBadRequest, "invalid_argument")
	_, err = dst.ImportSandbox(ctx, bytes.NewReader(bundle[:len(bundle)/2]), client.ImportOptions{})
	wantAPIError(t, err, http.StatusBadRequest, "invalid_argument")
	dstSrv.SetSandboxImportLimit(int64(len(bundle) - 1))
	_, err = dst.ImportSandbox(ctx, bytes.NewReader(bundle), client.ImportOptions{})
	wantAPIError(t, err, http.StatusRequestEntityTooLarge, "invalid_argument")
	dstSrv.SetSandboxImportLimit(DefaultSandboxImportLimit)

	// A bundle with no template, which the target needs.
	noTpl := exportBundle(t, src, "box", client.ExportOptions{NoTemplate: true})
	_, err = dst.ImportSandbox(ctx, bytes.NewReader(noTpl), client.ImportOptions{})
	wantAPIError(t, err, http.StatusBadRequest, "invalid_argument")

	// A plan with problems.
	_, err = dst.ImportSandbox(ctx, bytes.NewReader(bundle), client.ImportOptions{Backend: "libkrun"})
	wantAPIError(t, err, http.StatusServiceUnavailable, "unavailable")
	if n := len(dstSrv.SandboxImports()); n != 0 {
		t.Fatalf("%d imports", n)
	}

	// An import that fails at its end, and an import that the client
	// cancels.
	dstSrv.SetFailSandboxImport(&api.Error{Code: "internal", Message: "the disk broke"})
	op, err := dst.ImportSandbox(ctx, bytes.NewReader(bundle), client.ImportOptions{Name: "copy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Wait(ctx, op.Id); err == nil || !strings.Contains(err.Error(), "the disk broke") {
		t.Errorf("wait %v", err)
	}
	dstSrv.SetFailSandboxImport(nil)
	op, err = dst.ImportSandbox(ctx, bytes.NewReader(bundle), client.ImportOptions{Name: "copy"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dst.CancelOperation(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Wait(ctx, op.Id); err == nil {
		t.Error("a cancelled import succeeded")
	}
	if _, err := dst.GetSandbox(ctx, "copy"); !client.IsNotFound(err) {
		t.Errorf("sandbox of a failed import: %v", err)
	}
	// The name of a cancelled import is free again.
	op, err = dst.ImportSandbox(ctx, bytes.NewReader(bundle), client.ImportOptions{Name: "copy"})
	if err != nil {
		t.Fatal(err)
	}
	if done, err := dst.Wait(ctx, op.Id); err != nil || done.Sandbox == nil || done.Sandbox.State != api.SandboxStateStopped {
		t.Errorf("import %+v, %v", done, err)
	}
}
