//go:build linux

package agent

import (
	"maps"
	"net"
	"sync"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The environment of new sessions (guestproto.OpAgentEnv). It starts as
// Config.Env. The log has no variable names and no values.

func init() { registerFeature(guestproto.FeatureAgentEnv) }

// envState is the environment that guestproto.OpAgentEnv changed. The zero
// value is no change. It is safe for concurrent use.
type envState struct {
	mu sync.Mutex
	// env replaces Config.Env after the first change. A change makes a new
	// map, so a map that a session has does not change.
	env map[string]string
}

// sessionEnv returns the environment for a new session. The caller must not
// change the map.
func (a *agent) sessionEnv() map[string]string {
	a.env.mu.Lock()
	defer a.env.mu.Unlock()
	if a.env.env != nil {
		return a.env.env
	}
	return a.cfg.Env
}

// changeEnv sets and removes variables of the environment for new sessions.
// It returns true when a variable changed.
func (a *agent) changeEnv(set map[string]string, unset []string) bool {
	a.env.mu.Lock()
	defer a.env.mu.Unlock()
	old := a.env.env
	if old == nil {
		old = a.cfg.Env
	}
	env := maps.Clone(old)
	if env == nil {
		env = make(map[string]string, len(set))
	}
	maps.Copy(env, set)
	for _, k := range unset {
		delete(env, k)
	}
	if maps.Equal(env, old) {
		return false
	}
	a.env.env = env
	return true
}

// agentEnv handles guestproto.OpAgentEnv.
func (a *agent) agentEnv(req guestproto.Request, st net.Conn) {
	if err := guestproto.CheckAgentEnv(req.Env, req.Unset); err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	changed := a.changeEnv(req.Env, req.Unset)
	if changed {
		a.log.printf("changed the environment for new sessions")
	}
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Changed: changed})
}
