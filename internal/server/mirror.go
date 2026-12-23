package server

import (
	"net/http"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// errNoMirror is the error of a mirror request when the daemon has no
// registry mirror, because its cache did not open at the start.
func errNoMirror() *apiError {
	return unavailable("the registry mirror is not available, because its cache did not open when the daemon started").
		withHint("Look for the cause in the daemon log (sandpit daemon logs), then restart the daemon.")
}

// ClearMirror implements api.ServerInterface. It removes all manifests and
// blobs from the cache of the registry mirror, and answers with the number
// of bytes that it removed. An entry that a guest reads at this time
// stays. A download that runs at this time does not go into the cache.
// When a file cannot be removed, it answers 500, and the other entries are
// gone.
func (s *server) ClearMirror(w http.ResponseWriter, r *http.Request) {
	m := s.opts.Mirror
	if m == nil {
		s.writeError(w, r, errNoMirror())
		return
	}
	freed, err := m.Clear()
	if err != nil {
		s.writeError(w, r, newError(http.StatusInternalServerError, sandbox.CodeInternal,
			"the cache of the registry mirror is not empty: %s; %d bytes were removed", err.Error(), freed).
			withHint("Look for the files that cannot be removed in the daemon log (sandpit daemon logs)."))
		return
	}
	s.log.Info("registry mirror cleared", "bytes", freed)
	writeJSON(w, http.StatusOK, api.MirrorClear{FreedBytes: freed})
}

// mirrorInfo returns the registry mirror of the system information, or nil
// when the daemon has no mirror.
func (s *server) mirrorInfo() *api.MirrorInfo {
	m := s.opts.Mirror
	if m == nil {
		return nil
	}
	return apiMirrorInfo(s.opts.Settings.Get(), netconf.MirrorURL, m.Usage())
}

// mirrorBytes returns the size of the cache of the registry mirror for the
// disk usage, or nil when the daemon has no mirror.
func (s *server) mirrorBytes() *int64 {
	m := s.opts.Mirror
	if m == nil {
		return nil
	}
	return ptr(m.Usage())
}
