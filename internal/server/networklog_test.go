package server

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The system info tells about records that the network log lost.
func TestSystemInfoNetworkLog(t *testing.T) {
	h := newHarness(t)
	get := func() api.NetworkLogInfo {
		t.Helper()
		var info api.SystemInfo
		h.expect(http.StatusOK, http.MethodGet, "/v1/system/info", nil, &info)
		if info.NetworkLog == nil {
			t.Fatal("the system info has no network_log")
		}
		return *info.NetworkLog
	}
	if l := get(); l != (api.NetworkLogInfo{}) {
		t.Errorf("network_log %+v, want no lost record", l)
	}
	// The log rotates at each record, and a folder with a file stops the
	// rotation. So the log fills up.
	path := h.paths.AuditLog()
	if err := os.MkdirAll(filepath.Join(path+".1", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	aud, err := audit.Open(audit.Options{Path: path, MaxBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { aud.Close() })
	h.srv.opts.Audit = aud
	for range 3 {
		aud.Write(audit.Record{Sandbox: "box", Host: "a.example", Decision: "allow"})
	}
	if l := get(); l.Lost != 2 || !l.Failing || l.Error == nil || l.LastLostAt == nil {
		t.Errorf("network_log %+v, want 2 lost records", l)
	}
}
