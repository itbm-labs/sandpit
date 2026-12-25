package server

import (
	"net/http"

	"github.com/itbm-labs/sandpit/internal/scrub"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// ReloadReport is the result of a reload of the daemon (Options.Reload).
type ReloadReport struct {
	Parts []ReloadPart
	// RestartKeys are the settings that differ from the settings of the
	// start of the daemon, and that apply only after a restart.
	RestartKeys []string
	// Warnings are problems that did not stop the reload.
	Warnings []string
}

// ReloadPart is the result of one part of a reload.
type ReloadPart struct {
	// Name is a name of the Reload constants.
	Name string
	// Err tells why the part keeps its old state. Nil means that the part
	// has its new state.
	Err error
	// Detail describes the new state.
	Detail string
}

// The parts of a reload.
const (
	ReloadSettings = "settings"
	ReloadPolicy   = "policy"
	ReloadOrg      = "org_policy"
	ReloadSinks    = "event_sinks"
	ReloadMCP      = "mcp"
)

// ReloadDaemon implements api.ServerInterface. An error of a part is a
// result, and not an error of the request: the other parts have their new
// state.
func (s *server) ReloadDaemon(w http.ResponseWriter, r *http.Request, _ api.ReloadDaemonParams) {
	if s.opts.Reload == nil {
		s.writeError(w, r, unavailable("this server cannot reload the daemon").
			withHint("Send the signal SIGHUP to the daemon."))
		return
	}
	writeJSON(w, http.StatusOK, s.reload())
}

// reload makes the daemon read its files again. With no Options.Reload, the
// result has only the settings: a change of the settings (config.Live)
// reads them again itself.
func (s *server) reload() api.ReloadResult {
	rep := ReloadReport{Parts: []ReloadPart{{Name: ReloadSettings}}}
	if s.opts.Reload != nil {
		rep = s.opts.Reload()
	}
	out := api.ReloadResult{Ok: true, Parts: []api.ReloadPart{}, RestartKeys: nonNil(rep.RestartKeys), Warnings: nonNil(rep.Warnings)}
	for _, p := range rep.Parts {
		x := api.ReloadPart{Name: p.Name, Ok: p.Err == nil, Detail: ptrIf(p.Detail)}
		if p.Err != nil {
			out.Ok = false
			x.Error = ptr(scrub.Secrets(p.Err.Error()))
		}
		out.Parts = append(out.Parts, x)
	}
	return out
}
