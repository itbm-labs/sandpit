package sandbox

import (
	"context"
	"sync"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// The handler of network-policy@1 and network-policy@2.
//
// The translation of the kits (kits.Translation.Network) has the kit
// network rules of the install phase and of the runtime phase. The handler
// gives them to the policy engine (policy.Engine.SetKitRules), and sets
// the kit phase of the engine (policy.Engine.SetKitPhase):
//
//   - Prepare: the create applies the install phase, so that a policy
//     check shows the install decisions before the first start.
//   - Phase: the policy step of each kit phase (kitphase.go). The install
//     rules apply before the install hooks run. The runtime rules replace
//     them before the workload starts.
//   - Recreate: the new rules, in the install phase, because the install
//     runs again. A recreate that removes the network policy removes the
//     kit rules. A sandbox that runs keeps its old rules until the
//     recreate stops it (see Recreate).
//   - Recovered: a new daemon loads a running sandbox. The rules and the
//     phase come from the kit state.
//   - Removed: the kit rules go with the other rules of the sandbox
//     (policy.Engine.ForgetSandbox).
//
// The engine keeps the kit rules in memory only. After a daemon restart, a
// stopped sandbox gets them again at its next start. With a network
// policy, the default of the sandbox is deny (policy.RuleKitDefaultDeny),
// and the preset does not apply. The rules of mixin kits on a built-in
// agent add to the preset (policy.Engine.AddKitRules). Approval prompts are off in the install
// phase (see package policy).
//
// The hosts of the rules can hold argument values of the kits, so no error
// or log of the handler gives a host or the error text of the engine.

func init() { registerKitHandler(kitNetworkHandler{}) }

// kitNetworkHandler is the kit handler of the network policy types.
type kitNetworkHandler struct{}

func (kitNetworkHandler) Types() []string {
	return []string{spec.CapabilityNetworkPolicy, spec.CapabilityNetworkPolicyV2}
}

func (kitNetworkHandler) Prepare(_ context.Context, kc *kitCreate) error {
	return kc.m.applyKitNetwork(kc.sb.Name, kc.tr, policy.KitPhaseInstall)
}

// Recreate applies the new rules of a stopped sandbox at once. A sandbox
// that runs still has its old kits: the recreate can fail before it stops
// the sandbox, and the old workload must not get the rules of the new
// kits. So for a sandbox that runs, Recreate only checks the new rules,
// and the policy step of the next start applies them. When the new kits
// select no network policy, the next start has no policy step of this
// handler: the kit rules then go when the recreate stops the sandbox
// (Stopped).
func (kitNetworkHandler) Recreate(_ context.Context, kc *kitCreate, _ *kits.KitState) error {
	kitNetworkDrop.take(kc.e)
	if kc.sb.State != StateRunning && kc.sb.State != StateStarting {
		return kc.m.applyKitNetwork(kc.sb.Name, kc.tr, policy.KitPhaseInstall)
	}
	if kc.tr == nil || kc.tr.Network == nil {
		kitNetworkDrop.set(kc.e, kc.m)
		return nil
	}
	return kc.m.checkKitNetwork(kc.sb.Name, kc.tr)
}

func (kitNetworkHandler) Phase(_ context.Context, kr *kitRun, phase string) error {
	return kr.m.applyKitNetwork(kr.sb.Name, kr.tr, kitPolicyPhase(phase))
}

func (kitNetworkHandler) Recovered(_ context.Context, e *entry) error {
	// kitRecovered sets e.kitRun before it calls the handlers, in the same
	// goroutine, and the caller holds the operation lock of e.
	kr := e.kitRun
	if kr == nil {
		return newError(CodeInternal, "", "the kits of a recovered sandbox have no restored state")
	}
	return kr.m.applyKitNetwork(kr.sb.Name, kr.tr, kitPolicyPhase(kitStartPhase(kr)))
}

func (kitNetworkHandler) Started(context.Context, *entry) error { return nil }

// Stopped removes the kit rules of a sandbox whose recreate removes its
// network policy (see Recreate). When that recreate failed before it
// stopped the sandbox, the rules go at this stop all the same, and the
// policy step of the next start sets them again from the kit state.
func (kitNetworkHandler) Stopped(e *entry) {
	m := kitNetworkDrop.take(e)
	if m == nil || m.pol == nil {
		return
	}
	m.mu.Lock()
	name := e.sb.Name
	m.mu.Unlock()
	if err := m.pol.SetKitPhase(name, policy.KitPhaseNone); err != nil {
		m.log.Warn("cannot remove the kit network rules of a sandbox", "sandbox", name)
	}
}

// Removed forgets the sandbox. The removal of a sandbox calls
// policy.Engine.ForgetSandbox, which also removes the kit rules.
func (kitNetworkHandler) Removed(e *entry) { kitNetworkDrop.take(e) }

// kitNetworkDrop holds the sandboxes whose kit rules go at the next stop
// (see kitNetworkHandler.Recreate), each with its manager.
var kitNetworkDrop entrySet

// entrySet is a set of entries, each with its manager.
type entrySet struct {
	mu sync.Mutex
	m  map[*entry]*manager
}

func (s *entrySet) set(e *entry, m *manager) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[*entry]*manager{}
	}
	s.m[e] = m
}

// take removes e from the set, and returns its manager or nil.
func (s *entrySet) take(e *entry) *manager {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.m[e]
	delete(s.m, e)
	return m
}

// kitPolicyPhase converts a kit phase (kits.PhaseInstall or
// kits.PhaseRuntime) to the kit phase of the policy engine.
func kitPolicyPhase(phase string) policy.KitPhase {
	if phase == kits.PhaseRuntime {
		return policy.KitPhaseRuntime
	}
	return policy.KitPhaseInstall
}

// applyKitNetwork gives the kit network rules of tr to the policy engine,
// and sets the kit phase. A translation with no network policy removes the
// kit rules of the sandbox.
func (m *manager) applyKitNetwork(name string, tr *kits.Translation, phase policy.KitPhase) error {
	if m.pol == nil {
		return nil
	}
	if tr == nil || tr.Network == nil {
		if err := m.pol.SetKitPhase(name, policy.KitPhaseNone); err != nil {
			return kitNetworkError(name)
		}
		return nil
	}
	set := m.pol.SetKitRules
	if tr.Config.AgentBase {
		// The kits add to the rules of a built-in agent.
		set = m.pol.AddKitRules
	}
	if err := set(name, tr.Network.Install.Rules, tr.Network.Runtime.Rules); err != nil {
		return kitNetworkError(name)
	}
	if err := m.pol.SetKitPhase(name, phase); err != nil {
		return kitNetworkError(name)
	}
	return nil
}

// checkKitNetwork checks that the policy engine accepts the kit network
// rules of tr. It changes nothing.
func (m *manager) checkKitNetwork(name string, tr *kits.Translation) error {
	if m.pol == nil || tr == nil || tr.Network == nil {
		return nil
	}
	if err := policy.CheckKitRules(name, tr.Network.Install.Rules, tr.Network.Runtime.Rules); err != nil {
		return kitNetworkError(name)
	}
	return nil
}

// kitNetworkError is the error of a network policy that the engine
// refused. The error of the engine can give a host, so it is not here.
func kitNetworkError(name string) *Error {
	return &Error{
		Code:    CodeConflict,
		Reason:  ReasonKitInvalid,
		Hint:    kitRecreateHint(name),
		Message: "the policy engine refused the network rules of the kits of sandbox " + name,
	}
}
