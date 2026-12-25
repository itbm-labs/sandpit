package sandbox

import (
	"context"
	"slices"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// The lifecycle@1 and long-running@1 capabilities (Kit Specification v3).
//
// lifecycle@1 gives install hooks, startup hooks, files and the
// interactive tail of the workload. kits.Translate puts the hooks and the
// files in the guest part of the plan (guestproto.KitConfig), and the
// guest agent runs them (internal/guest/agent/kit.go and kitexec.go):
//
//   - The install hooks run once for each sandbox, at the first start,
//     before the workload (the guest step kit.install).
//   - At each start, the guest writes the files and runs the startup hooks
//     before the workload (the guest step kit.start). A background hook
//     keeps running.
//   - The hooks run in the guest only. They never run on the host, and a
//     kit can never add a host hook (Settings.Hooks): only the settings of
//     the user have those.
//   - A hook gets only its declared variables and the baseline variables
//     PATH, HOME and HOSTNAME, from the image and the sandbox.
//   - A hook has a time limit. The guest keeps the last 256 KiB of its
//     output for its result. The daemon gives the kit, the phase, the number
//     and the exit code of a hook that fails, never its output.
//
// The agent session of Sandpit is a TTY session, so it runs the
// interactive launch of the Kit Specification: the Entrypoint of the image
// config and the interactive tail. With no interactive tail, it runs the
// Entrypoint and the Cmd of the image config. The handler of lifecycle@1
// sets this launch command in the guest config at each start.
//
// long-running@1 asks that the workload keeps running when no session is
// attached. Sandpit never stops a sandbox or its agent session when an
// attach ends: only an explicit stop does. So its handler only claims the
// type.

func init() {
	registerKitHandler(lifecycleKit{})
	registerKitHandler(longRunningKit{})
}

// lifecycleKit is the handler of lifecycle@1.
type lifecycleKit struct{}

func (lifecycleKit) Types() []string { return []string{spec.CapabilityLifecycle} }

func (lifecycleKit) Prepare(context.Context, *kitCreate) error                  { return nil }
func (lifecycleKit) Recreate(context.Context, *kitCreate, *kits.KitState) error { return nil }
func (lifecycleKit) Started(context.Context, *entry) error                      { return nil }
func (lifecycleKit) Stopped(*entry)                                             {}
func (lifecycleKit) Removed(*entry)                                             {}
func (lifecycleKit) Recovered(context.Context, *entry) error                    { return nil }

// Phase sets the interactive launch command in the guest config. It runs
// before the guest boots (startKitRun). A second call in the same start
// changes nothing.
func (lifecycleKit) Phase(_ context.Context, kr *kitRun, _ string) error {
	cfg := &kr.tr.Config
	if cfg.Interactive == nil {
		// No interactive tail: the image config as it is.
		return nil
	}
	tpl, err := kitTemplate(kr)
	if err != nil {
		return err
	}
	cfg.Launch = interactiveLaunch(tpl.Config.Entrypoint, cfg.Interactive)
	cfg.Interactive = nil
	if err := cfg.Validate(); err != nil {
		return &Error{Code: CodeConflict, Reason: ReasonKitInvalid, Hint: kitRecreateHint(kr.sb.Name),
			Message: "the interactive command of the kits of sandbox " + kr.sb.Name + " is not valid"}
	}
	return nil
}

// interactiveLaunch returns the interactive launch command: the
// Entrypoint of the image config and the interactive tail. An empty
// result means that the kits have no workload command.
func interactiveLaunch(entrypoint, tail []string) []string {
	out := append(slices.Clone(entrypoint), tail...)
	if len(out) == 0 {
		return nil
	}
	return out
}

// kitTemplate returns the composed image of the kit sandbox of kr.
func kitTemplate(kr *kitRun) (*templates.Template, error) {
	m, sb := kr.m, kr.sb
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	t, err := m.tpl.Get(sb.Template.Digest)
	if err != nil || sb.Template.Digest == "" {
		return nil, newError(CodeConflict, kitRecreateHint(sb.Name), "the image of the kits of sandbox %s is not on the host", sb.Name)
	}
	return t, nil
}

// longRunningKit is the handler of long-running@1.
type longRunningKit struct{}

func (longRunningKit) Types() []string { return []string{spec.CapabilityLongRunning} }

func (longRunningKit) Prepare(context.Context, *kitCreate) error                  { return nil }
func (longRunningKit) Recreate(context.Context, *kitCreate, *kits.KitState) error { return nil }
func (longRunningKit) Started(context.Context, *entry) error                      { return nil }
func (longRunningKit) Stopped(*entry)                                             {}
func (longRunningKit) Removed(*entry)                                             {}
func (longRunningKit) Recovered(context.Context, *entry) error                    { return nil }
