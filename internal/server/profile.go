package server

import (
	"bytes"
	"net/http"
	"runtime"
	"runtime/pprof"
	"strconv"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The time of a CPU profile, in seconds.
const (
	defaultProfileSeconds = 30
	maxProfileSeconds     = 120
)

// GetDaemonProfile implements api.ServerInterface. It records a profile of
// the daemon process in the format of pprof. The profile has names of
// functions and counts, and no arguments and no memory content, so it has no
// secrets.
//
// Only the local socket has it: a client on another computer has no use for
// the inner parts of the daemon, and a CPU profile costs time of the daemon.
func (s *server) GetDaemonProfile(w http.ResponseWriter, r *http.Request, params api.GetDaemonProfileParams) {
	if transportOf(r) != TransportLocal {
		s.writeError(w, r, forbidden("a profile of the daemon is available only on its local socket").
			withHint("Run sandpit system profile on the computer of the daemon."))
		return
	}
	kind, seconds := api.ProfileCPU, defaultProfileSeconds
	if params.Kind != nil {
		kind = *params.Kind
	}
	if params.Seconds != nil {
		seconds = *params.Seconds
	}
	var buf bytes.Buffer
	var err error
	switch kind {
	case api.ProfileCPU:
		if seconds < 1 || seconds > maxProfileSeconds {
			s.writeError(w, r, invalid("seconds must be 1 to %d", maxProfileSeconds))
			return
		}
		// The process has one CPU profile at a time.
		if pprof.StartCPUProfile(&buf) != nil {
			s.writeError(w, r, conflict("the daemon records a CPU profile now").
				withHint("Wait until the other profile ends, then try again."))
			return
		}
		t := time.NewTimer(time.Duration(seconds) * time.Second)
		select {
		case <-t.C:
		case <-r.Context().Done():
			// The client is gone, or the daemon stops.
		}
		t.Stop()
		pprof.StopCPUProfile()
		if r.Context().Err() != nil {
			s.writeError(w, r, unavailable("the CPU profile ended too early"))
			return
		}
	case api.ProfileHeap:
		// The heap profile is of the last garbage collection.
		runtime.GC()
		err = pprof.Lookup("heap").WriteTo(&buf, 0)
	case api.ProfileGoroutine:
		err = pprof.Lookup("goroutine").WriteTo(&buf, 0)
	default:
		s.writeError(w, r, invalid("kind must be cpu, heap or goroutine"))
		return
	}
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.Itoa(buf.Len()))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(streamWriteTimeout))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}
