package sandbox

import (
	"context"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates"
)

// The restart of a sandbox (Manager.Restart), and the restart policy.
//
// With RestartUnlessStopped, a daemon that loads the sandboxes (recover)
// starts a sandbox that does not run, when it ran before and nobody stopped
// it (Sandbox.KeepRunning). This is the case after a restart of the
// computer, and after a crash of the sandbox. The start is that of
// auto-restart@1 (kit_restart.go): the sandbox gets the state starting, and
// the daemon starts it after a short delay. A start that fails gives the
// sandbox the error state. The daemon tries again when it starts the next
// time, because the reason can be gone then, for example a disk that was not
// mounted.
//
// The daemon does not start a sandbox again while it runs: a sandbox that
// needs more memory than its limit would stop again and again.

// RestartPolicy tells what the daemon does with a sandbox when it starts.
type RestartPolicy string

// Restart policies.
const (
	// RestartNo leaves the sandbox stopped.
	RestartNo RestartPolicy = "no"
	// RestartUnlessStopped starts the sandbox, unless somebody stopped it.
	RestartUnlessStopped RestartPolicy = "unless-stopped"
)

// normalPolicy returns the form of p for the state file: empty for
// RestartNo.
func normalPolicy(p RestartPolicy) RestartPolicy {
	if p == RestartNo {
		return ""
	}
	return p
}

// minIdleTimeout is the smallest idle timeout. The manager measures the use
// only each useInterval.
const minIdleTimeout = time.Minute

// MaxIdleTimeout is the largest idle timeout, one year.
const MaxIdleTimeout = 365 * 24 * time.Hour

// checkLifecycle checks the restart policy, the idle timeout and the
// automatic removal of a sandbox.
func checkLifecycle(p RestartPolicy, idle time.Duration, remove bool) *Error {
	switch p {
	case "", RestartNo, RestartUnlessStopped:
	default:
		return errInvalid("Use no or unless-stopped.", "unknown restart policy %q", cleanText(string(p), 64))
	}
	if idle != 0 && idle < minIdleTimeout {
		return errInvalid("Use 1m or more. Use 0 to turn the idle timeout off.", "the idle timeout %s is too short", idle)
	}
	if idle > MaxIdleTimeout {
		return errInvalid("Use 0 to turn the idle timeout off.", "the idle timeout is longer than a year")
	}
	if remove && p == RestartUnlessStopped {
		return errInvalid("Use the restart policy no, or turn the automatic removal off.", "a sandbox that the daemon removes when it stops cannot have the restart policy unless-stopped")
	}
	return nil
}

// restart stops a sandbox and starts it again (Manager.Restart). When the
// daemon stops during the restart, the next daemon starts the sandbox
// (Sandbox.StartAgain).
func (m *manager) restart(_ context.Context, key string, timeout time.Duration) (*Operation, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	if timeout < 0 {
		return nil, errInvalid("Give a timeout of 0 or more seconds.", "the stop timeout must not be negative")
	}
	sb, _ := m.snapshot(e)
	switch sb.State {
	case StateRemoving:
		return nil, newError(CodeConflict, "", "sandbox %s is being removed", sb.Name)
	case StateCreating:
		return nil, newError(CodeConflict, "Wait for the create, then try again.", "sandbox %s is not created yet", sb.Name)
	}
	if xerr := checkRepair(sb); xerr != nil {
		return nil, xerr
	}
	return m.runOp(OpRestart, sb.ID, sb.Name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		if err := lockEntry(ctx, e); err != nil {
			return nil, nil, err
		}
		defer unlockEntry(e)
		if xerr := m.checkGone(e); xerr != nil {
			return nil, nil, xerr
		}
		if sb, _ := m.snapshot(e); sb.Repair != "" {
			// A sandbox that cannot start must not stop.
			return nil, nil, checkRepair(sb)
		}
		// Also when the daemon stops before the start ends.
		m.update(e, func(s *Sandbox) { s.StartAgain = true })
		if timeout > 0 {
			m.checkAtStop(ctx, e, timeout, cloneStopTimeout, m.progress(opID, sb.Name))
		}
		m.progress(opID, sb.Name)("stopping the sandbox")
		// Not the context of the operation: a stop of the daemon does not
		// leave a sandbox that is half stopped. Close waits for the
		// operations.
		err := m.doStop(context.WithoutCancel(ctx), e, timeout)
		if err != nil {
			m.dropStartAgain(e)
		} else {
			err = m.doStart(ctx, e, opID)
			m.endStartAgain(e, err)
			// The user wants the sandbox to run, also when this start fails.
			m.update(e, func(s *Sandbox) { s.KeepRunning = true })
		}
		sb := m.answer(e)
		if err == nil {
			m.warnModel(ctx, sb)
		}
		return sb, nil, err
	})
}

// restartWanted tells if the restart policy of e starts the sandbox when the
// daemon starts.
func (m *manager) restartWanted(e *entry) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return e.sb.RestartPolicy == RestartUnlessStopped && e.sb.KeepRunning
}

// restartAtLoad starts the sandbox of e again when its restart policy or its
// kits ask for it. recover calls it for a sandbox that does not run. was is
// the state in the state file.
func (m *manager) restartAtLoad(e *entry, name string, was State) {
	if !m.restartWanted(e) {
		m.kitAutoRestart(e, name, was)
		return
	}
	m.log.Info("the sandbox ran and nobody stopped it; the daemon starts it again", "sandbox", name)
	m.restartLater(e)
}
