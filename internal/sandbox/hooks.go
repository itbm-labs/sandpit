package sandbox

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// Lifecycle hook events.
const (
	hookCreate = "create"
	hookStart  = "start"
	hookStop   = "stop"
	hookNotify = "notify"
)

// lifecycleEnvNames are the variables of the daemon environment that a
// lifecycle hook gets in addition to the list of policy.HookEnv. With
// them, a hook can send a desktop notification on the session bus (for
// example with notify-send). They hold paths, not secrets.
var lifecycleEnvNames = []string{"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"}

// lifecycleHookEnv returns the environment of a lifecycle hook: the
// variables of policy.HookEnv, the variables of lifecycleEnvNames and the
// SANDPIT_* variables of the event. No other variable of the daemon goes
// to the hook, so that the hook never gets a secret, a token or a proxy
// setting from the environment of the daemon.
func lifecycleHookEnv(event string, sb *Sandbox) []string {
	var vars []string
	for _, k := range lifecycleEnvNames {
		if v, ok := os.LookupEnv(k); ok {
			vars = append(vars, k+"="+v)
		}
	}
	return policy.HookEnv(append(vars,
		"SANDPIT_HOOK=lifecycle",
		"SANDPIT_EVENT="+event,
		"SANDPIT_SANDBOX_ID="+sb.ID,
		"SANDPIT_SANDBOX_NAME="+sb.Name,
		"SANDPIT_AGENT="+sb.Agent,
		"SANDPIT_WORKSPACE="+sb.Workspace,
		"SANDPIT_BACKEND="+sb.Backend,
	)...)
}

// runHooks runs the lifecycle hooks of an event in the background. Only the
// settings file can add a hook. Each hook is one program with an absolute
// path. It runs with no shell, with the environment of lifecycleHookEnv.
// Before each run, the program must pass policy.CheckHookFile. A hook that
// is not safe, that fails or that times out is logged; it never fails the
// operation.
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
	if sb.Setup != nil {
		return // not a sandbox of the user
	}
	env := lifecycleHookEnv(event, sb)
	m.goBackground(func() {
		for _, p := range list {
			m.runHook(event, sb.Name, p, env)
		}
	})
}

// notifyHooks runs the hooks.notify programs for a notification about a
// sandbox. message can hold guest data. It never starts with "-", so that a
// hook that gives it to another program does not give it an option.
func (m *manager) notifyHooks(name, kind, title, message string) {
	list := slices.Clone(m.settings().Hooks.Notify)
	if len(list) == 0 {
		return
	}
	e, xerr := m.lookup(name)
	if xerr != nil {
		return
	}
	sb, _ := m.snapshot(e)
	env := append(lifecycleHookEnv(hookNotify, sb),
		"SANDPIT_NOTIFICATION="+kind,
		"SANDPIT_TITLE="+title,
		"SANDPIT_MESSAGE="+strings.TrimLeft(message, "- "),
	)
	m.goBackground(func() {
		for _, p := range list {
			m.runHook(hookNotify, sb.Name, p, env)
		}
	})
}

// notifyTaskHooks does the same for the end of a task. The variables of the
// sandbox are empty, because the task has more than one sandbox.
func (m *manager) notifyTaskHooks(task, repository, kind, title, message string) {
	list := slices.Clone(m.settings().Hooks.Notify)
	if len(list) == 0 {
		return
	}
	env := append(lifecycleHookEnv(hookNotify, &Sandbox{Workspace: repository}),
		"SANDPIT_TASK="+task,
		"SANDPIT_NOTIFICATION="+kind,
		"SANDPIT_TITLE="+title,
		"SANDPIT_MESSAGE="+strings.TrimLeft(message, "- "),
	)
	m.goBackground(func() {
		for _, p := range list {
			m.runHook(hookNotify, "", p, env)
		}
	})
}

func (m *manager) runHook(event, name, p string, env []string) {
	if !filepath.IsAbs(p) {
		m.log.Warn("lifecycle hook skipped: the path is not absolute", "event", event, "hook", p)
		return
	}
	// The daemon runs the checked path with no symbolic links, so that a
	// change of a link after the check has no effect.
	real, err := policy.CheckHookFile(p)
	if err != nil {
		m.log.Warn("lifecycle hook skipped: the program is not safe to run", "event", event, "sandbox", name, "hook", p, "err", err, "hint", policy.HookFileHint)
		return
	}
	ctx, cancel := context.WithTimeout(m.ctx, m.hookTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, real)
	cmd.Args[0] = p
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
