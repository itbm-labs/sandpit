package server

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestBackendKind checks BackendInfo.kind: microvm for libkrun and vz,
// gvisor for gvisor, and no kind for a backend of unknown type.
func TestBackendKind(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		o.Drivers = map[string]backend.Driver{
			"gvisor":  fakeDriver{check: backend.Check{Name: "gvisor", Available: true}},
			"libkrun": fakeDriver{check: backend.Check{Name: "libkrun", Reason: "/dev/kvm does not exist"}},
			"other":   fakeDriver{check: backend.Check{Name: "other", Available: true}},
		}
		o.DefaultBackend = func() string { return "gvisor" }
	})
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	want := map[string]*api.BackendInfoKind{
		"gvisor":  apiBackendKind("gvisor"),
		"libkrun": apiBackendKind("libkrun"),
		"other":   nil,
	}
	if len(info.Backends) != len(want) {
		t.Fatalf("backends %+v", info.Backends)
	}
	for _, b := range info.Backends {
		w := want[b.Name]
		switch {
		case w == nil && b.Kind != nil:
			t.Errorf("%s: kind %q, want none", b.Name, *b.Kind)
		case w != nil && (b.Kind == nil || *b.Kind != *w):
			t.Errorf("%s: kind %v, want %q", b.Name, b.Kind, *w)
		}
	}
	for name, kind := range map[string]api.BackendInfoKind{"gvisor": api.BackendInfoKindGvisor, "libkrun": api.BackendInfoKindMicrovm, "openvmm": api.BackendInfoKindMicrovm, "vz": api.BackendInfoKindMicrovm} {
		if k := apiBackendKind(name); k == nil || *k != kind {
			t.Errorf("apiBackendKind(%q) = %v, want %q", name, k, kind)
		}
	}
}

// TestTemplateBaseDisk checks base_disk_bytes: set only for a template
// with a base disk.
func TestTemplateBaseDisk(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	now := time.Now().UTC()
	mgr.tmpls = []sandbox.TemplateInfo{
		{Template: &templates.Template{ID: "abcdef012345", Ref: "example.com/disk:1", Digest: "sha256:abcdef012345", PulledAt: now,
			BaseDisk: "/data/templates/disks/abcdef012345.ext4", BaseDiskBytes: 300 << 20}},
		{Template: &templates.Template{ID: "abcdef012346", Ref: "example.com/rootfs:1", Digest: "sha256:abcdef012346", PulledAt: now,
			SizeBytes: 42, RootfsDir: "/data/templates/rootfs/abcdef012346"},
			Space: templates.Space{Bytes: 100, Shares: []templates.Share{{ID: "a", Bytes: 30}, {ID: "b", Bytes: 5}}}},
	}
	var list []api.Template
	h.expect(http.StatusOK, "GET", "/v1/templates", nil, &list)
	if len(list) != 2 {
		t.Fatalf("templates %+v", list)
	}
	if b := list[0].BaseDiskBytes; b == nil || *b != 300<<20 || list[0].SizeBytes != 0 {
		t.Errorf("template with a base disk: base_disk_bytes %v, size_bytes %d", b, list[0].SizeBytes)
	}
	if b := list[1].BaseDiskBytes; b != nil || list[1].SizeBytes != 42 {
		t.Errorf("template with no base disk: base_disk_bytes %v, size_bytes %d", b, list[1].SizeBytes)
	}
	tp := list[1]
	if tp.DiskBytes == nil || *tp.DiskBytes != 100 || tp.SharedBytes == nil || *tp.SharedBytes != 35 ||
		tp.Shares == nil || !slices.Equal(*tp.Shares, []api.TemplateShare{{Id: "a", Bytes: 30}, {Id: "b", Bytes: 5}}) {
		t.Errorf("the disk space of a template: %+v", tp)
	}
}
