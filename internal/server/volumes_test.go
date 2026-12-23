package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeVolumeManager adds the volume methods to the fake manager.
type fakeVolumeManager struct {
	*fakeManager

	vmu        sync.Mutex
	volumes    []sandbox.Volume
	hostMounts []sandbox.HostMount
	filters    []sandbox.VolumeFilter
	refs       []string
	removed    []string
	volErr     error
}

func (h *harness) withVolumeManager() *fakeVolumeManager {
	m := &fakeVolumeManager{fakeManager: newFakeManager()}
	h.mgr = m.fakeManager
	h.srv.mgr = m
	return m
}

func (m *fakeVolumeManager) Volumes(_ context.Context, f sandbox.VolumeFilter) ([]sandbox.Volume, error) {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	m.filters = append(m.filters, f)
	if m.volErr != nil {
		return nil, m.volErr
	}
	return append([]sandbox.Volume(nil), m.volumes...), nil
}

func (m *fakeVolumeManager) RemoveVolume(_ context.Context, name, sb string) error {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	m.removed = append(m.removed, "volume "+name+" "+sb)
	return m.volErr
}

func (m *fakeVolumeManager) HostMounts(_ context.Context, ref string) ([]sandbox.HostMount, error) {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	m.refs = append(m.refs, ref)
	if m.volErr != nil {
		return nil, m.volErr
	}
	return append([]sandbox.HostMount(nil), m.hostMounts...), nil
}

func (m *fakeVolumeManager) RemoveHostMount(_ context.Context, id string) error {
	m.vmu.Lock()
	defer m.vmu.Unlock()
	m.removed = append(m.removed, "host-mount "+id)
	return m.volErr
}

func TestVolumesNeedVolumeManager(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "GET", "/v1/volumes", nil)
	h.withFakeManager()
	for _, rt := range []stubRoute{
		{"GET", "/v1/kits/host-mounts", nil},
		{"DELETE", "/v1/kits/host-mounts/0123456789abcdef-0123456789abcdef", nil},
		{"GET", "/v1/volumes", nil},
		{"DELETE", "/v1/volumes/0123456789abcdef?sandbox=box", nil},
	} {
		e := h.expectError(http.StatusNotImplemented, "not_implemented", rt.method, rt.path, rt.body)
		if strings.Contains(e.Message, "phase") {
			t.Errorf("%s %s: message %q", rt.method, rt.path, e.Message)
		}
	}
}

func TestListVolumes(t *testing.T) {
	h := newHarness(t)
	m := h.withVolumeManager()
	var empty api.VolumeList
	h.expect(http.StatusOK, "GET", "/v1/volumes", nil, &empty)
	if empty.Items == nil || len(empty.Items) != 0 {
		t.Errorf("empty list = %+v", empty)
	}
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	m.volumes = []sandbox.Volume{
		{Name: "0123456789abcdef", Sandbox: "box", Path: "/cache", Owner: "docker.io/acme/kit", Size: "1g", SizeBytes: 1 << 30,
			UsedBytes: 42, InUse: true, CreatedAt: at},
		{Name: "fedcba9876543210", Sandbox: "box", Path: "/scratch", Tmpfs: true, UsedBytes: -1},
	}
	var list api.VolumeList
	h.expect(http.StatusOK, "GET", "/v1/volumes?sandbox=box&name=0123456789abcdef", nil, &list)
	if len(list.Items) != 2 {
		t.Fatalf("items = %+v", list.Items)
	}
	b := list.Items[0]
	if b.Name != "0123456789abcdef" || b.Sandbox != "box" || b.Path != "/cache" || b.Storage != api.VolumeStorageBlock ||
		deref(b.Owner) != "docker.io/acme/kit" || deref(b.SizeBytes) != 1<<30 || deref(b.UsedBytes) != 42 || !b.InUse ||
		b.CreatedAt == nil || !b.CreatedAt.Equal(at) {
		t.Errorf("block volume = %+v", b)
	}
	tm := list.Items[1]
	if tm.Storage != api.VolumeStorageTmpfs || tm.Owner != nil || tm.SizeBytes != nil || tm.UsedBytes != nil || tm.CreatedAt != nil || tm.InUse {
		t.Errorf("tmpfs volume = %+v", tm)
	}
	if len(m.filters) != 2 || m.filters[1] != (sandbox.VolumeFilter{Sandbox: "box", Name: "0123456789abcdef"}) {
		t.Errorf("filters = %+v", m.filters)
	}

	m.volErr = &sandbox.Error{Code: sandbox.CodeInvalid, Message: "the volume name is not valid"}
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/volumes?name=x", nil)
}

func TestRemoveVolume(t *testing.T) {
	h := newHarness(t)
	m := h.withVolumeManager()
	h.expect(http.StatusNoContent, "DELETE", "/v1/volumes/0123456789abcdef?sandbox=box", nil, nil)
	h.expect(http.StatusNoContent, "DELETE", "/v1/volumes/0123456789abcdef", nil, nil)
	if got := strings.Join(m.removed, ","); got != "volume 0123456789abcdef box,volume 0123456789abcdef " {
		t.Errorf("removed = %q", got)
	}
	m.volErr = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the volume is in use", Hint: "Stop the sandbox first: sandpit stop box"}
	e := h.expectError(http.StatusConflict, "conflict", "DELETE", "/v1/volumes/0123456789abcdef", nil)
	if deref(e.Hint) != "Stop the sandbox first: sandpit stop box" {
		t.Errorf("error = %+v", e)
	}
	m.volErr = &sandbox.Error{Code: sandbox.CodeNotFound, Message: "no volume"}
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/volumes/0123456789abcdef", nil)
}

func TestHostMounts(t *testing.T) {
	h := newHarness(t)
	m := h.withVolumeManager()
	m.hostMounts = []sandbox.HostMount{
		{ID: "0123456789abcdef-fedcba9876543210", Identity: "docker.io/acme/kit", Path: "/home/agent/.cache/pip",
			HostPath: "/var/lib/sandpit/host-mounts/0123456789abcdef/fedcba9876543210", SizeBytes: 7, InUse: true},
		{ID: "0123456789abcdef-0000000000000000", Identity: "docker.io/acme/kit", Path: "/data", SizeBytes: -1},
	}
	var list api.HostMountList
	h.expect(http.StatusOK, "GET", "/v1/kits/host-mounts?ref=docker.io%2Facme%2Fkit%3A1", nil, &list)
	if len(list.Items) != 2 {
		t.Fatalf("items = %+v", list.Items)
	}
	a, b := list.Items[0], list.Items[1]
	if a.Id != "0123456789abcdef-fedcba9876543210" || a.Identity != "docker.io/acme/kit" || a.Path != "/home/agent/.cache/pip" ||
		a.HostPath != "/var/lib/sandpit/host-mounts/0123456789abcdef/fedcba9876543210" || deref(a.SizeBytes) != 7 || !deref(a.InUse) {
		t.Errorf("host mount = %+v", a)
	}
	if b.SizeBytes != nil || b.InUse == nil || *b.InUse {
		t.Errorf("host mount = %+v", b)
	}
	if len(m.refs) != 1 || m.refs[0] != "docker.io/acme/kit:1" {
		t.Errorf("refs = %q", m.refs)
	}

	h.expect(http.StatusNoContent, "DELETE", "/v1/kits/host-mounts/0123456789abcdef-fedcba9876543210", nil, nil)
	if len(m.removed) != 1 || m.removed[0] != "host-mount 0123456789abcdef-fedcba9876543210" {
		t.Errorf("removed = %q", m.removed)
	}
	m.volErr = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the host-mount folder is in use"}
	h.expectError(http.StatusConflict, "conflict", "DELETE", "/v1/kits/host-mounts/0123456789abcdef-fedcba9876543210", nil)
	h.expectError(http.StatusConflict, "conflict", "GET", "/v1/kits/host-mounts", nil)
}
