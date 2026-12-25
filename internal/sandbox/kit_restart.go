package sandbox

import (
	"context"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/kits"
)

// auto-restart@1: a sandbox whose kits select auto-restart@1 starts again
// after the daemon host or the daemon stopped while the sandbox ran.
//
// When a new daemon loads the sandboxes (recover), a sandbox whose state
// file says running or starting, but whose helper does not run, gets the
// state stopped. For such a sandbox, kitAutoRestart sets the state
// starting, and starts the sandbox again after kitRestartDelay, with a
// normal start operation and no client: the startup hooks run again, and
// the install hooks run only when the install did not finish. The delay
// lets the daemon finish its own start first.
//
// The state starting goes into the state file before the delay. Thus a
// daemon that stops in the delay leaves the restart to the next daemon,
// and a stop by the user in the delay sets the state stopped, so that the
// start does not happen.
//
// These sandboxes stay as they are:
//
//   - a sandbox that the user stopped. Its state file says stopped, or
//     stopping when the daemon stopped during the stop;
//   - a sandbox whose helper still runs. The daemon connects to it again
//     (Recovered does nothing);
//   - a sandbox that stopped while the daemon ran, for example with an
//     error;
//   - a sandbox whose kits do not select auto-restart@1.
//
// The start can fail, for example when the organisation policy changed.
// Then the sandbox gets the error state with the error of the start, and
// the daemon does not try again.

func init() { registerKitHandler(kitAutoRestartHandler{}) }

// kitRestartDelay is the time between the load of a sandbox and its
// start for auto-restart@1. Tests change it.
var kitRestartDelay = 2 * time.Second

// kitAutoRestartHandler is the handler of auto-restart@1. The daemon acts
// only when it loads the sandboxes (kitAutoRestart).
type kitAutoRestartHandler struct{}

func (kitAutoRestartHandler) Types() []string { return []string{spec.CapabilityAutoRestart} }

func (kitAutoRestartHandler) Prepare(context.Context, *kitCreate) error { return nil }

func (kitAutoRestartHandler) Recreate(context.Context, *kitCreate, *kits.KitState) error {
	return nil
}

func (kitAutoRestartHandler) Started(context.Context, *entry) error { return nil }

func (kitAutoRestartHandler) Stopped(*entry) {}

func (kitAutoRestartHandler) Removed(*entry) {}

// Recovered does nothing: the helper of the sandbox still runs, so the
// sandbox does not need a start.
func (kitAutoRestartHandler) Recovered(context.Context, *entry) error { return nil }

// kitAutoRestart starts the sandbox of e again after kitRestartDelay when
// its kits select auto-restart@1 and was, the state in its state file, is
// running or starting. recover calls it for a sandbox whose helper does
// not run. name is the name of the sandbox, for the log.
func (m *manager) kitAutoRestart(e *entry, name string, was State) {
	if was != StateRunning && was != StateStarting {
		return
	}
	if !m.kitAutoRestartSelected(e) {
		return
	}
	m.log.Info("auto-restart@1: the sandbox ran when the daemon stopped; the daemon starts it again", "sandbox", name)
	m.restartLater(e)
}

// restartLater sets the state starting, and starts the sandbox of e after
// kitRestartDelay. The restart policy uses it too (restart.go).
func (m *manager) restartLater(e *entry) {
	m.setState(e, StateStarting, "")
	m.goBackground(func() {
		if d := kitRestartDelay; d > 0 {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-m.ctx.Done():
				// The state file keeps the state starting.
				return
			case <-t.C:
			}
		}
		m.kitRestart(e)
	})
}

// kitAutoRestartSelected tells if the kit state of e selects
// auto-restart@1.
func (m *manager) kitAutoRestartSelected(e *entry) bool {
	m.mu.Lock()
	st := e.kit
	m.mu.Unlock()
	return stateTypes(st)[spec.CapabilityAutoRestart]
}

// kitRestartPending tells if the sandbox of e still waits for the start
// of auto-restart@1: it is not gone, it has no runtime, and its state is
// starting. Another operation, for example a stop, changes the state.
func (m *manager) kitRestartPending(e *entry) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !e.gone && e.rt == nil && e.sb.State == StateStarting
}

// kitRestart starts the sandbox of e and waits for the start. It does
// nothing when the sandbox does not wait for the start any more. When the
// kits do not select auto-restart@1 any more, and the restart policy does
// not ask for the start, the sandbox gets the state stopped. When the start
// fails, the sandbox gets the error state.
func (m *manager) kitRestart(e *entry) {
	if !m.kitRestartPending(e) {
		return
	}
	sb, _ := m.snapshot(e)
	if !m.kitAutoRestartSelected(e) && !m.restartWanted(e) {
		m.kitRestartEnd(e, StateStopped, "")
		return
	}
	op, err := m.start(m.ctx, sb.ID)
	if err == nil {
		err = m.waitOp(m.ctx, op.ID)
	}
	if m.ctx.Err() != nil {
		// The daemon stops. When the start did not begin, the state
		// file keeps the state starting for the next daemon.
		return
	}
	if err != nil {
		msg := cleanText(asError(err, CodeInternal).Message, maxErrText)
		m.log.Warn("the start of a sandbox after the start of the daemon failed", "sandbox", sb.Name, "err", msg)
		// A start that failed before it changed the state, for example
		// at the check of the organisation policy, leaves the state
		// starting.
		m.kitRestartEnd(e, StateError, msg)
		return
	}
	m.log.Info("started the sandbox again", "sandbox", sb.Name)
}

// kitRestartEnd sets the state s and the error msg when the sandbox of e
// still waits for the start of auto-restart@1. It takes the operation
// lock, so that it does not change the state of a start or a stop that
// runs.
func (m *manager) kitRestartEnd(e *entry, s State, msg string) {
	if err := lockEntry(m.ctx, e); err != nil {
		return
	}
	defer unlockEntry(e)
	if m.kitRestartPending(e) {
		m.setState(e, s, msg)
	}
}
