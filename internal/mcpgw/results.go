package mcpgw

import (
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
)

// maxResultSandboxes is the largest number of sandboxes with results. The
// oldest one goes first. mcpdef.MaxServersPerScope limits the results of a
// sandbox, and maxErrorText limits their texts.
const maxResultSandboxes = 256

// LastResult is the last known result of a server in a sandbox. Status with
// tools connects to the servers of a sandbox that has no state in the
// broker for a short time only. The result stays, so that a later status
// can tell why a server gave no tools.
type LastResult struct {
	State State
	// Error is the last error, cleaned, or empty.
	Error string
	// Tools is the number of tools that agents can use.
	Tools int
	// At is the time of the result.
	At time.Time
}

// serverResult is the result of one definition.
type serverResult struct {
	def mcpdef.Server
	LastResult
}

// sandboxResults are the results of one sandbox, by the name of the server.
type sandboxResults struct {
	id string
	at time.Time
	m  map[string]serverResult
}

// of returns the result of a definition, or nil. A definition that changed
// is a new server and has no result.
func (r *sandboxResults) of(def mcpdef.Server) *LastResult {
	if r == nil {
		return nil
	}
	e, ok := r.m[def.Name]
	if !ok || e.def.Key() != def.Key() || !e.def.SameSpec(def) {
		return nil
	}
	last := e.LastResult
	return &last
}

// results keeps the last results of the sandboxes, by name. Its methods are
// safe for concurrent use.
type results struct {
	mu sync.Mutex
	m  map[string]*sandboxResults
}

// keep replaces the results of a sandbox with the state s. A result of a
// definition that went away goes too.
func (r *results) keep(s *sandboxState) {
	now := time.Now()
	res := &sandboxResults{id: s.sb.ID, at: now, m: map[string]serverResult{}}
	s.mu.Lock()
	for name, ss := range s.servers {
		// A stopped server with no error had no request.
		if !ss.served || ss.state == StateStopped && ss.err == "" {
			continue
		}
		e := serverResult{def: ss.def.Clone(), LastResult: LastResult{State: ss.state, Error: ss.err, At: now}}
		if l := ss.lists[kindTools].l; l != nil {
			e.Tools = l.allowed
		}
		res.m[name] = e
	}
	s.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.m, s.sb.Name)
	if len(res.m) == 0 {
		return
	}
	if r.m == nil {
		r.m = map[string]*sandboxResults{}
	}
	if len(r.m) >= maxResultSandboxes {
		oldest := ""
		for name, sr := range r.m {
			if oldest == "" || sr.at.Before(r.m[oldest].at) {
				oldest = name
			}
		}
		delete(r.m, oldest)
	}
	r.m[s.sb.Name] = res
}

// get returns the results of a sandbox, or nil. A new sandbox with the name
// of an earlier one has another ID, and no results. The caller must not
// change the results.
func (r *results) get(sb Sandbox) *sandboxResults {
	r.mu.Lock()
	defer r.mu.Unlock()
	res := r.m[sb.Name]
	if res == nil || res.id != sb.ID {
		return nil
	}
	return res
}

// forget drops the results of a sandbox.
func (r *results) forget(sandbox string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.m, sandbox)
}

// dropFailedView drops the tool list of the /mcp route when a server of it
// failed, so that a status request tries that server again. The lists of
// the other servers stay in their caches.
func (s *sandboxState) dropFailedView() {
	s.sync()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ss := range s.servers {
		if ss.served && ss.state != StateReady {
			delete(s.views, viewKey{kind: kindTools})
			return
		}
	}
}
