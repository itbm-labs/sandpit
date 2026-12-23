package clienttest

import (
	"net/http"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The registry mirror.
//
// As in the daemon, the fake has a registry mirror by default. GET
// /v1/system/info shows it (mirror, from MirrorBytes, unless Info.Mirror
// is set), GET /v1/system/df gives mirror_bytes and adds it to
// total_bytes, and DELETE /v1/system/mirror sets MirrorBytes to 0 and
// answers with the bytes that it freed. MirrorClears counts the clears.
// With NoMirror, the fake is a daemon whose mirror cache did not open: the
// system information and the disk usage have no mirror, and DELETE
// /v1/system/mirror answers 503 unavailable.

// ClearMirror implements api.ServerInterface.
func (s *Server) ClearMirror(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.NoMirror {
		writeError(w, http.StatusServiceUnavailable, "unavailable",
			"the registry mirror is not available, because its cache did not open when the daemon started",
			"Look for the cause in the daemon log (sandpit daemon logs), then restart the daemon.")
		return
	}
	freed := s.MirrorBytes
	s.MirrorBytes = 0
	s.mirrorClears++
	writeJSON(w, http.StatusOK, api.MirrorClear{FreedBytes: freed})
}

// MirrorClears returns the number of DELETE /v1/system/mirror requests
// that emptied the cache.
func (s *Server) MirrorClears() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mirrorClears
}

// mirrorInfoLocked returns the mirror of GET /v1/system/info. The caller
// holds s.mu.
func (s *Server) mirrorInfoLocked() *api.MirrorInfo {
	switch {
	case s.NoMirror:
		return nil
	case s.Info.Mirror != nil:
		m := *s.Info.Mirror
		return &m
	}
	return &api.MirrorInfo{Enabled: true, Url: netconf.MirrorURL, Bytes: s.MirrorBytes, MaxBytes: config.DefaultMirrorSize, HostCredentials: true}
}
