package server

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

const testLease = "00112233445566778899aabbccddeeff"

// fakeBuilders is a fake manager with builder sandboxes and with the export
// of templates.
type fakeBuilders struct {
	*fakeManager
	calls     []string
	exportErr error
}

func (f *fakeBuilders) RenewLease(key, lease string) error {
	if lease != testLease {
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: "the lease ended"}
	}
	f.calls = append(f.calls, "renew "+key)
	return nil
}

func (f *fakeBuilders) ReleaseBuilder(key, lease string, keep bool) (*sandbox.Operation, error) {
	if lease != testLease {
		return nil, &sandbox.Error{Code: sandbox.CodeConflict, Message: "the lease ended"}
	}
	f.calls = append(f.calls, "release "+key)
	if keep {
		f.calls = append(f.calls, "keep")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.newOp(sandbox.OpBuilderRelease, key, nil), nil
}

func (f *fakeBuilders) PruneBuildCache(context.Context) (*sandbox.BuildCachePruned, error) {
	return &sandbox.BuildCachePruned{Removed: 2, FreedBytes: 300, InUse: 1}, nil
}

func (f *fakeBuilders) BuildCacheUsage(context.Context) int64 { return 700 }

func (f *fakeBuilders) ExportTemplate(_ context.Context, key string, w io.Writer) error {
	if key == "cut:1" {
		_, _ = io.WriteString(w, "half")
		return &sandbox.Error{Code: sandbox.CodeInternal, Message: "the disk failed"}
	}
	if f.exportErr != nil {
		return f.exportErr
	}
	_, err := io.WriteString(w, "archive of "+key)
	return err
}

func (f *fakeBuilders) PushTemplate(_ context.Context, key, dest string) (*sandbox.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.newOp(sandbox.OpTemplatePush, dest+" from "+key, nil), nil
}

func newBuilderHarness(t *testing.T) (*harness, *fakeBuilders) {
	t.Helper()
	h := newHarness(t)
	f := &fakeBuilders{fakeManager: h.withFakeManager()}
	h.srv.mgr = f
	return h, f
}

// TestBuilderAPI checks the requests of a build: the create, the lease and
// the release. No answer has the lease ID.
func TestBuilderAPI(t *testing.T) {
	h, f := newBuilderHarness(t)
	var op api.Operation
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "shell", "template": "base:1",
		"builder": map[string]any{"cache": "docker", "lease_id": testLease, "lease_seconds": 60, "local_images": true}}, &op)
	b := f.lastReq.Builder
	if b == nil || b.Cache != "docker" || b.Lease != testLease || b.LeaseTime != time.Minute || !b.LocalImages {
		t.Fatalf("builder request %+v", b)
	}
	// A large number of seconds does not wrap around to a good value.
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "shell",
		"builder": map[string]any{"lease_id": testLease, "lease_seconds": int64(1) << 60}}, &op)
	if d := f.lastReq.Builder.LeaseTime; d <= sandbox.MaxLease {
		t.Errorf("lease time %s", d)
	}

	f.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "sandpit-build-aabbcc", Agent: "shell", State: sandbox.StateRunning, Mode: sandbox.ModeMountless,
		Builder: &sandbox.BuilderInfo{Cache: "docker", CacheLimit: 20 << 30, InUse: true, Lease: testLease, LeaseSeconds: 60, UsedAt: time.Now()}})
	var list []api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes", nil, &list)
	for _, sb := range list {
		if sb.Builder != nil {
			t.Error("the list shows a builder with no helpers=true")
		}
	}
	h.expect(http.StatusOK, "GET", "/v1/sandboxes?helpers=true", nil, &list)
	found := false
	for _, sb := range list {
		if sb.Builder != nil {
			b := sb.Builder
			found = b.InUse && *b.Cache == "docker" && b.UsedAt != nil && b.CacheLimitBytes != nil && *b.CacheLimitBytes == 20<<30
		}
	}
	if !found {
		t.Errorf("no builder with helpers=true: %+v", list)
	}
	var raw map[string]any
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/0123456789ab", nil, &raw)
	if b, _ := raw["builder"].(map[string]any); b == nil || b["lease"] != nil || b["lease_id"] != nil {
		t.Errorf("builder of the answer: %v", raw["builder"])
	}

	c := serveLocal(t, h)
	ctx := context.Background()
	if err := c.RenewLease(ctx, "b1", testLease); err != nil {
		t.Error(err)
	}
	if err := c.RenewLease(ctx, "b1", strings.Repeat("0", 32)); !client.IsConflict(err) {
		t.Errorf("another lease: %v", err)
	}
	if o, err := c.ReleaseBuilder(ctx, "b1", testLease, true); err != nil || o.Kind != api.OperationKindBuilderRelease {
		t.Errorf("release: %+v, %v", o, err)
	}
	if got := strings.Join(f.calls, ", "); got != "renew b1, release b1, keep" {
		t.Errorf("calls %q", got)
	}
	if strings.Contains(h.logs.String(), testLease) {
		t.Error("the log has the lease ID")
	}
	cl, err := c.ClearBuildCache(ctx)
	if err != nil || *cl != (api.BuildCacheClear{Removed: 2, FreedBytes: 300, InUse: 1}) {
		t.Errorf("clear: %+v, %v", cl, err)
	}
	var du api.DiskUsage
	h.expect(http.StatusOK, "GET", "/v1/system/df", nil, &du)
	sum := du.TemplatesBytes + 700
	for _, sb := range du.Sandboxes {
		sum += sb.Bytes
	}
	if du.BuildCacheBytes == nil || *du.BuildCacheBytes != 700 || du.TotalBytes != sum {
		t.Errorf("df %+v", du)
	}
}

// TestExportTemplateAPI checks the export and the push of a template.
func TestExportTemplateAPI(t *testing.T) {
	h, f := newBuilderHarness(t)
	c := serveLocal(t, h)
	ctx := context.Background()
	read := func(id string) (string, error) {
		rc, err := c.ExportTemplate(ctx, id)
		if err != nil {
			return "", err
		}
		defer rc.Close()
		b, err := io.ReadAll(rc)
		return string(b), err
	}
	if got, err := read("ghcr.io/acme/agent:1"); err != nil || got != "archive of ghcr.io/acme/agent:1" {
		t.Errorf("export %q, %v", got, err)
	}
	if got, err := read("cut:1"); err == nil {
		t.Errorf("an export that stopped gave %q with no error", got)
	}
	f.exportErr = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the template has secret material"}
	if _, err := read("a:1"); !client.IsConflict(err) {
		t.Errorf("an export of a secret: %v", err)
	}
	op, err := c.PushTemplate(ctx, "a:1", "ghcr.io/acme/a:1")
	if err != nil || op.Kind != api.OperationKindTemplatePush || *op.Target != "ghcr.io/acme/a:1 from a:1" {
		t.Errorf("push: %+v, %v", op, err)
	}
	h.expect(http.StatusBadRequest, "POST", "/v1/templates/push", map[string]any{"template": " ", "destination": "x"}, nil)
}

// TestNoBuilders checks the answers of a manager with no builders.
func TestNoBuilders(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager()
	h.expect(http.StatusNotImplemented, "DELETE", "/v1/system/build-cache", nil, nil)
	h.expect(http.StatusNotImplemented, "POST", "/v1/sandboxes/x/lease", map[string]any{"lease_id": testLease}, nil)
	h.expect(http.StatusNotImplemented, "GET", "/v1/templates/x/archive", nil, nil)
	var du api.DiskUsage
	h.expect(http.StatusOK, "GET", "/v1/system/df", nil, &du)
	if du.BuildCacheBytes != nil {
		t.Errorf("df %+v", du)
	}
}
