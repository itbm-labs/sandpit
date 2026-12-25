package sandbox

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// Kit phases.
//
// Each start of a kit sandbox restores the composition from the kit state
// (kitRunFor), and runs the steps of the kit phases in this order:
//
//  1. the policy step of the install phase (the host part: the handlers
//     with a Phase method apply the install network rules and the install
//     credentials), before the guest boots,
//  2. the guest step kit.install (guestproto.OpKitInstall): the install
//     hooks run in the guest,
//  3. the policy step of the runtime phase: the install rules and the
//     install credentials go, and the runtime ones apply,
//  4. the guest step kit.start (guestproto.OpKitStart): the guest writes
//     the kit files, runs the startup hooks and starts the workload.
//
// Steps 1 to 3 run only until the install is complete: the kit state then
// has the phase kits.PhaseRuntime. A restart runs the policy step of the
// runtime phase before the guest boots, and then step 4. A recreate sets
// the phase back, so that the install runs again.
//
// The sandbox has the state starting until the last step ends. A daemon
// that stops during these steps leaves the sandbox running in this state,
// and the next daemon goes on (resumeStart). The guest agent keeps the
// result of the steps 2 and 4 for one boot, and a second call waits for the
// first one. So the next daemon calls the steps again, and no hook runs two
// times in one boot.
//
// Each step sends a kit.phase event (events.KitPhaseEvent) when it starts
// and when it ends. A step that fails stops the sandbox, which gets the
// error state. No event, error or log holds a hook output, an argument
// value or a credential value: an error gives the kit reference, the phase
// and the number of the hook, and its exit code.

// Time limits of the guest steps. A hook can also have its own limit,
// which the guest agent applies.
const (
	kitInstallTimeout = 30 * time.Minute
	kitStartTimeout   = 10 * time.Minute
)

// Step names of the kit.phase events.
const (
	kitStepPolicy  = "policy"
	kitStepInstall = guestproto.OpKitInstall
	kitStepStart   = guestproto.OpKitStart
)

// kitRecreateHint is the hint of an error that only a recreate repairs.
func kitRecreateHint(name string) string {
	return "Make the sandbox again from its kits: sandpit recreate " + name
}

// kitRunFor restores the composition of the kit state of e and translates
// it for one start. tpl is the composed image: its configuration gives the
// environment of the container and the workload command, which the kit
// state does not keep. A sandbox with no kits gives nil.
func (m *manager) kitRunFor(e *entry, sb *Sandbox, tpl *templates.Template) (*kitRun, error) {
	if sb.Kit == nil {
		return nil, nil
	}
	m.mu.Lock()
	st := e.kit
	m.mu.Unlock()
	if st == nil {
		return nil, newError(CodeConflict, kitRecreateHint(sb.Name)+" --kit REF",
			"the kit state of sandbox %s is missing or not valid", sb.Name)
	}
	comp, err := st.Restore()
	if err != nil {
		var ke *kits.Error
		msg := "the kit state is not valid"
		if errors.As(err, &ke) {
			msg = ke.Message
		}
		return nil, &Error{Code: CodeConflict, Reason: ReasonKitInvalid, Hint: kitRecreateHint(sb.Name),
			Message: "sandbox " + sb.Name + ": " + cleanText(msg, maxErrText)}
	}
	var launch []string
	if tpl != nil {
		launch = append(slices.Clone(tpl.Config.Entrypoint), tpl.Config.Cmd...)
	}
	tr, err := kitTranslation(comp, sb, kitStartEnv(tpl, comp, sb))
	if err != nil {
		return nil, err
	}
	if tr.Config.AgentBase {
		// The command of the agent, and never that of a kit.
		m.mu.Lock()
		launch = sb.startCommand(e.ag)
		m.mu.Unlock()
	}
	tr.Config.Launch = launch
	// The agent arguments of the sandbox go at the end of the workload
	// command: after the interactive tail of lifecycle@1 (the handler of
	// lifecycle@1 puts the tail after the Entrypoint), else after the
	// Entrypoint and the Cmd. A command with no program gets none.
	if len(sb.AgentArgs) > 0 && tpl != nil {
		switch {
		case tr.Config.Interactive != nil:
			if len(tpl.Config.Entrypoint)+len(tr.Config.Interactive) > 0 {
				tr.Config.Interactive = append(slices.Clone(tr.Config.Interactive), sb.AgentArgs...)
			}
		case len(launch) > 0:
			tr.Config.Launch = append(launch, sb.AgentArgs...)
		}
	}
	if err := tr.Config.Validate(); err != nil {
		return nil, &Error{Code: CodeConflict, Reason: ReasonKitInvalid, Hint: kitRecreateHint(sb.Name),
			Message: "the workload command of the kits of sandbox " + sb.Name + " is not valid"}
	}
	opts := KitOptions{}
	if o := sb.Kit.Options.clone(); o != nil {
		opts = *o
	}
	kr := &kitRun{m: m, e: e, sb: sb, state: st, comp: comp, tr: tr, opts: opts}
	if tpl != nil {
		kr.rootfs = tpl.Rootfs()
	}
	return kr, nil
}

// kitStartEnv returns the environment of the container for the hooks of
// one start (Kit Specification, SPEC-v3 §6.1): the image defaults of tpl,
// then the argument exports of the kits, then the environment of the
// sandbox. The sandbox variables of sbx@1 come from the translation.
func kitStartEnv(tpl *templates.Template, comp *kits.Composition, sb *Sandbox) map[string]string {
	env := map[string]string{}
	if tpl != nil {
		env = imageEnv(tpl.Config.Env)
	}
	maps.Copy(env, comp.ContainerEnv)
	maps.Copy(env, sb.Env)
	return env
}

// kitImageEnv returns the environment of the image for a kit sandbox: the
// items of the image, where the argument exports of the kits replace the
// defaults (Kit Specification, SPEC-v3 §6.1). The environment of the sandbox
// and of a request still wins. The exports are not in the composed image,
// because their values can be private.
func kitImageEnv(image []string, exports map[string]string) []string {
	out := slices.DeleteFunc(image, func(item string) bool {
		name, _, _ := strings.Cut(item, "=")
		_, ok := exports[name]
		return ok
	})
	for _, name := range slices.Sorted(maps.Keys(exports)) {
		out = append(out, name+"="+exports[name])
	}
	return out
}

// imageEnv converts the NAME=VALUE items of an image configuration to a
// map. A later item replaces an earlier one with the same name.
func imageEnv(items []string) map[string]string {
	out := make(map[string]string, len(items))
	for _, it := range items {
		name, value, ok := strings.Cut(it, "=")
		if !ok || name == "" {
			continue
		}
		out[name] = value
	}
	return out
}

// checkOrgKitStart checks the kits of the kit state of e against the
// organisation policy before a start. A policy that changed after the
// create can refuse a kit or a capability type of the sandbox; then only
// a recreate with other kits helps. A sandbox with no kit state gives no
// error here: kitRunFor refuses it.
func (m *manager) checkOrgKitStart(e *entry, sb *Sandbox) *Error {
	if sb.Kit == nil {
		return nil
	}
	oc := m.orgConstraints()
	if oc == nil {
		return nil
	}
	m.mu.Lock()
	st := e.kit
	m.mu.Unlock()
	hint := "Make the sandbox again with kits and capabilities that the organisation policy allows: sandpit recreate " +
		sb.Name + " --reject-capability TYPE. Run: sandpit policy org show"
	refs := slices.Clone(sb.Kit.Refs)
	if st != nil {
		for _, k := range st.Kits {
			refs = append(refs, k.Reference)
		}
	}
	if xerr := checkOrgKitRefs(oc, refs, hint); xerr != nil {
		return xerr
	}
	return checkOrgKitTypes(oc, stateTypes(st), hint)
}

// kitStartPhase returns the phase of the policy step before the guest
// boots: kits.PhaseRuntime when the install is complete, else
// kits.PhaseInstall.
func kitStartPhase(kr *kitRun) string {
	if kr.state.Phase == kits.PhaseRuntime {
		return kits.PhaseRuntime
	}
	return kits.PhaseInstall
}

// publishKitStep sends a kit.phase event. msg is a clean error text with
// no private value, or "".
func (m *manager) publishKitStep(sb *Sandbox, phase, step, state, msg string) {
	if m.bus == nil {
		return
	}
	m.bus.Publish(events.Event{
		Type:    events.TypeKitPhase,
		Sandbox: sb.Name,
		Data:    events.KitPhaseEvent{Sandbox: sb.ID, Phase: phase, Step: step, State: state, Error: msg},
	})
}

// kitStep runs one step of a kit phase between its two events.
func (m *manager) kitStep(sb *Sandbox, phase, step string, f func() error) error {
	m.publishKitStep(sb, phase, step, events.KitStepStarted, "")
	if err := f(); err != nil {
		xerr := asError(err, CodeInternal)
		m.publishKitStep(sb, phase, step, events.KitStepFailed, xerr.Message)
		m.log.Warn("a kit step failed", "sandbox", sb.Name, "phase", phase, "step", step, "err", xerr.Message)
		return xerr
	}
	m.publishKitStep(sb, phase, step, events.KitStepDone, "")
	return nil
}

// kitPolicyStep runs the policy step of phase: the Phase method of each
// handler of the kit run that has one.
func (m *manager) kitPolicyStep(ctx context.Context, kr *kitRun, phase string) error {
	return m.kitStep(kr.sb, phase, kitStepPolicy, func() error {
		types := selectedTypes(kr.comp)
		for _, h := range kitHandlersFor(types) {
			ph, ok := h.(kitPhaseHandler)
			if !ok {
				continue
			}
			if err := ph.Phase(ctx, kr, phase); err != nil {
				return asError(err, CodeInternal)
			}
		}
		return nil
	})
}

// startKitRun is the part of a start before the guest boots: it records
// the kit run in e and runs the first policy step. The caller puts
// kr.tr.Config in the guest config.
func (m *manager) startKitRun(ctx context.Context, e *entry, kr *kitRun) error {
	m.mu.Lock()
	e.kitRun = kr
	m.mu.Unlock()
	return m.kitPolicyStep(ctx, kr, kitStartPhase(kr))
}

// runKitPhases is the part of a start after the guest boots: the guest
// steps and the rest of the policy steps (see the comment at the top of
// the file), then kitHandler.Started of each handler. When no clone must
// come first, it then gives the sandbox the state running and starts the
// agent session, because the guest config of a kit sandbox does not start
// it (buildSpec). An error stops the sandbox, and gives it the error state.
// A stop of the sandbox ends the steps, and the sandbox gets the state
// stopped. When the manager closes, the sandbox keeps running in the state
// starting.
func (m *manager) runKitPhases(ctx context.Context, e *entry, kr *kitRun, progress func(string)) error {
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	sb := kr.sb
	if rt == nil {
		if m.ctx.Err() != nil {
			return errClosed()
		}
		xerr := newError(CodeUnavailable, "Start the sandbox again: sandpit start "+sb.Name, "sandbox %s stopped before its kits started", sb.Name)
		m.kitStopped(e)
		m.update(e, func(s *Sandbox) { s.State, s.Error, s.StartedAt = StateError, xerr.Message, time.Time{} })
		return xerr
	}
	bctx, done := m.bootContext(ctx, e)
	defer done()
	err := m.kitGuestPhases(bctx, e, rt, kr, progress)
	if err == nil {
		for _, h := range kitHandlersFor(selectedTypes(kr.comp)) {
			if herr := h.Started(bctx, e); herr != nil {
				err = asError(herr, CodeInternal)
				break
			}
		}
	}
	if err != nil {
		if m.ctx.Err() != nil {
			// The next manager goes on.
			return errClosed()
		}
		xerr := asError(err, CodeInternal)
		if xerr.Hint == "" {
			xerr.Hint = "Start the sandbox again (sandpit start " + sb.Name + "), or make it again from its kits: sandpit recreate " + sb.Name
		}
		state, msg := StateError, xerr.Message
		switch cause := context.Cause(bctx); {
		case errors.Is(cause, errBootStopped):
			state, msg = StateStopped, ""
			xerr = newError(CodeConflict, "Start it again: sandpit start "+sb.Name, "the start of the kits of sandbox %s did not finish: %v", sb.Name, cause)
		case errors.Is(cause, errPullRemoved):
			xerr = newError(CodeUnavailable, "", "the start of the kits of sandbox %s did not finish: %v", sb.Name, cause)
			msg = xerr.Message
		}
		m.stopAfterClone(ctx, e, rt)
		m.kitStopped(e)
		m.update(e, func(s *Sandbox) { s.State, s.Error, s.StartedAt = state, msg, time.Time{} })
		return xerr
	}
	m.sendKitSetup(ctx, rt, kr)
	cur, _ := m.snapshot(e)
	if !needsClone(cur) {
		m.update(e, func(s *Sandbox) { s.State, s.Error = StateRunning, "" })
	}
	if !needsClone(cur) && !IsWithoutAgent(ctx) {
		resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpExecStart, ExecID: guestproto.AgentExecID, TTY: true, Stdin: true})
		if err != nil {
			m.log.Warn("cannot start the agent session after the kits", "sandbox", sb.Name, "err", guestCallError(sb.Name, resp, err).Message)
		}
	}
	return nil
}

// kitGuestPhases runs the guest steps of a start, and the policy step of
// the runtime phase after the install.
func (m *manager) kitGuestPhases(ctx context.Context, e *entry, rt *runtime, kr *kitRun, progress func(string)) error {
	sb := kr.sb
	hasKit, err := guestHasKit(ctx, rt)
	if err != nil {
		return newError(CodeUnavailable, "", "cannot reach the guest agent of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	if err := m.kitGuestReady(ctx, kr, rt); err != nil {
		return err
	}
	cfg := &kr.tr.Config
	if kitStartPhase(kr) == kits.PhaseInstall {
		if err := m.setKitPhase(e, kits.PhaseInstall); err != nil {
			return err
		}
		if hasKit {
			progress("installing the kits")
			if err := m.kitStep(sb, kits.PhaseInstall, kitStepInstall, func() error {
				return m.kitGuestCall(ctx, rt, sb, guestproto.OpKitInstall, cfg.Install, kitInstallTimeout)
			}); err != nil {
				return err
			}
		} else if len(cfg.Install) > 0 {
			return kitGuestUnsupported(sb, kits.PhaseInstall)
		}
		if err := m.kitPolicyStep(ctx, kr, kits.PhaseRuntime); err != nil {
			return err
		}
		if err := m.setKitPhase(e, kits.PhaseRuntime); err != nil {
			return err
		}
	}
	switch {
	case hasKit:
		if err := checkKitConfine(ctx, rt, sb, cfg); err != nil {
			return err
		}
		if err := checkKitDockerd(ctx, rt, sb, cfg); err != nil {
			return err
		}
		progress("starting the kits")
		return m.kitStep(sb, kits.PhaseRuntime, kitStepStart, func() error {
			return m.kitGuestCall(ctx, rt, sb, guestproto.OpKitStart, cfg.Startup, kitStartTimeout)
		})
	case len(cfg.Startup) > 0 || len(cfg.Files) > 0 || cfg.Dockerd != nil:
		return kitGuestUnsupported(sb, kits.PhaseRuntime)
	case len(cfg.Launch) > 0:
		m.log.Info("the guest agent cannot start the workload of the kits; only the agent session starts", "sandbox", sb.Name)
	}
	return nil
}

// guestHasKit tells if the guest agent serves the kit operations
// (guestproto.FeatureKit). It tries again while the guest agent
// connection changes.
func guestHasKit(ctx context.Context, rt *runtime) (bool, error) {
	cctx, cancel := context.WithTimeout(ctx, guestDialTimeout*3)
	defer cancel()
	for {
		features, err := rt.guestFeatures(cctx)
		if err == nil {
			return slices.Contains(features, guestproto.FeatureKit), nil
		}
		if !errors.Is(err, errGuestChanged) || cctx.Err() != nil {
			return false, err
		}
	}
}

// kitGuestUnsupported is the error for kits with guest steps when the
// guest agent does not serve the kit operations.
func kitGuestUnsupported(sb *Sandbox, phase string) *Error {
	return &Error{
		Code:    CodeUnavailable,
		Reason:  ReasonKitCapabilityUnsupported,
		Message: "the guest agent of sandbox " + sb.Name + " cannot run the " + phase + " phase of its kits",
		Hint:    "Update Sandpit and its guest artefacts, then make the sandbox again: sandpit recreate " + sb.Name,
	}
}

// kitGuestCall sends one kit operation to the guest and checks the hook
// results. hooks are the hooks of the step, in their order. The error gives
// the kit reference of the hook that failed, its phase, its number and its
// exit code, but never its output or the error text of the guest. The number
// counts all the hooks of the step, as in the log of the guest agent.
func (m *manager) kitGuestCall(ctx context.Context, rt *runtime, sb *Sandbox, op string, hooks []guestproto.KitHook, timeout time.Duration) error {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// A background hook gives no result.
	var results []int
	for i, h := range hooks {
		if !h.Background {
			results = append(results, i)
		}
	}
	// TimeoutMS makes the guest client wait for the answer for the time
	// of the step. Without it, the stream of the call ends after the
	// short call timeout of the client, while the hooks still run.
	resp, err := rt.call(cctx, guestproto.Request{Op: op, TimeoutMS: int(timeout / time.Millisecond)})
	if cerr := guestproto.CheckKitHookResults(resp.Kit, len(results)); cerr != nil {
		return newError(CodeInternal, "", "sandbox %s: the guest gave results for %s that are not valid", sb.Name, op)
	}
	for i, r := range resp.Kit {
		if r.Exit != 0 {
			n := results[i]
			return newError(CodeInternal, kitHookHint(sb.Name), "sandbox %s: %s hook %d of %d, from the kit %s, ended with the exit code %d",
				sb.Name, kitHookPhase(op), n+1, len(hooks), cleanText(hooks[n].Kit, 512), r.Exit)
		}
	}
	if err != nil {
		if cctx.Err() != nil && ctx.Err() == nil {
			return newError(CodeUnavailable, "", "sandbox %s: %s did not finish in %s", sb.Name, op, timeout)
		}
		if ctx.Err() != nil {
			return asError(ctx.Err(), CodeUnavailable)
		}
		if !resp.OK {
			if xerr := kitDockerdFailure(sb, op, resp.Error); xerr != nil {
				return xerr
			}
			if xerr := kitSkillFailure(sb, op, resp.Error); xerr != nil {
				return xerr
			}
			// The error text of the guest can hold a hook output. The log of
			// the sandbox tells the cause.
			return newError(CodeInternal, "Look for the cause in the log of the sandbox: sandpit logs "+sb.Name+". Then make it again from its kits: sandpit recreate "+sb.Name,
				"sandbox %s: the guest could not run %s", sb.Name, op)
		}
		return guestError(sb.Name, err)
	}
	return nil
}

// kitHookPhase returns the name of the hooks of the step op: install or
// startup, as in the log of the guest agent.
func kitHookPhase(op string) string {
	if op == guestproto.OpKitInstall {
		return "install"
	}
	return "startup"
}

// kitHookHint is the hint for a hook that failed. It tells how to find the
// cause, because no error has the output of a hook. The log of the guest
// agent has the start, the time limit and the exit code of each hook, and no
// output.
func kitHookHint(name string) string {
	return "Sandpit does not show the output of a hook, because it can have credentials. To see the output, run the command of the hook with sandpit exec in a sandbox without the kit. " +
		"To see if the hook started, and if it stopped at its time limit, run: sandpit logs " + name + " --source helper"
}

// kitUnfinished tells if the kit steps of the running sandbox e are perhaps
// not complete. sb is the sandbox before this look at its helper. A daemon
// of an earlier version gave a sandbox the state running before these steps,
// but the phase of the kit state then tells about an open install.
func (m *manager) kitUnfinished(e *entry, sb *Sandbox) bool {
	if sb.Kit == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return sb.State != StateRunning || e.kit == nil || e.kit.Phase != kits.PhaseRuntime
}

// kitRecovered restores the kit run of a kit sandbox that runs when a new
// daemon loads it, and tells the handlers (kitHandler.Recovered). An error
// tells that the sandbox must stop.
func (m *manager) kitRecovered(ctx context.Context, e *entry) error {
	sb, _ := m.snapshot(e)
	if sb.Kit == nil {
		return nil
	}
	var tpl *templates.Template
	if m.tpl != nil && sb.Template.Digest != "" {
		if t, err := m.tpl.Get(sb.Template.Digest); err == nil {
			tpl = t
		}
	}
	kr, err := m.kitRunFor(e, sb, tpl)
	if err != nil {
		return err
	}
	m.mu.Lock()
	e.kitRun = kr
	m.mu.Unlock()
	for _, h := range kitHandlersFor(selectedTypes(kr.comp)) {
		if err := h.Recovered(ctx, e); err != nil {
			return asError(err, CodeInternal)
		}
	}
	return nil
}
