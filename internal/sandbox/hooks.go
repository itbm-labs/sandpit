package sandbox

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"
)

// Lifecycle hook events.
const (
	hookCreate = "create"
	hookStart  = "start"
	hookStop   = "stop"
)

// runHooks runs the lifecycle hooks of an event in the background. Each
// hook is one executable with an absolute path. It runs with no shell, with
// the environment of the daemon and the SANDPIT_* variables. A hook that
// fails or times out is logged; it never fails the operation.
func (m *manager) runHooks(event string, e *entry) {
	h := m.settings().Hooks
	var list []string
	switch event {
	case hookCreate:
		list = h.Create
	case hookStart:
		list = h.Start
	case hookStop:
		list = h.Stop
	}
	if len(list) == 0 {
		return
	}
	list = slices.Clone(list)
	sb, _ := m.snapshot(e)
	env := append(os.Environ(),
		"SANDPIT_EVENT="+event,
		"SANDPIT_SANDBOX_ID="+sb.ID,
		"SANDPIT_SANDBOX_NAME="+sb.Name,
		"SANDPIT_AGENT="+sb.Agent,
		"SANDPIT_WORKSPACE="+sb.Workspace,
	)
	m.goBackground(func() {
		for _, p := range list {
			m.runHook(event, sb.Name, p, env)
		}
	})
}

func (m *manager) runHook(event, name, p string, env []string) {
	if !filepath.IsAbs(p) {
		m.log.Warn("lifecycle hook skipped: the path is not absolute", "event", event, "hook", p)
		return
	}
	ctx, cancel := context.WithTimeout(m.ctx, m.hookTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, p)
	cmd.Env = env
	cmd.Dir = "/"
	cmd.Stdin = nil
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	start := time.Now()
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			m.log.Warn("lifecycle hook timed out", "event", event, "sandbox", name, "hook", p, "timeout", m.hookTimeout)
			return
		}
		m.log.Warn("lifecycle hook failed", "event", event, "sandbox", name, "hook", p, "err", err)
		return
	}
	m.log.Debug("lifecycle hook done", "event", event, "sandbox", name, "hook", p, "duration", time.Since(start))
}
