package sandbox

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// The session capabilities of the kits (Kit Specification v3):
// agent-sessions@1, agent-sessions@2, agent-interactive-sessions@1 and
// acp@1.
//
// These capabilities grant nothing. They tell Sandpit how to drive the
// agent that the workload already runs, so they have no permission
// surface, and they add no network rule, no credential and no mount.
//
// Each session verb is an exec. The first policy step of each start
// (Phase) puts the session table in the guest config
// (guestproto.KitSessions). A daemon that finds a running sandbox makes the
// same table again (Recovered). It makes the table from the composed
// descriptor and from the image config:
//
//   - A headless verb (prompt, resume and continue of agent-sessions@1 or
//     @2) runs the Entrypoint and the Cmd of the image config, and then the
//     tail of the verb.
//   - An interactive verb (agent-interactive-sessions@1) runs the
//     Entrypoint, and then the tail of the verb. When lifecycle@1 has no
//     interactive tail, the Cmd comes after the Entrypoint, as in the
//     interactive launch of lifecycle@1. Without newSession, the verb new
//     runs the interactive launch of lifecycle@1.
//   - The verb list runs the list command as it is.
//   - The verb acp runs the command of an ACP agent of acp@1. An ACP
//     agent that no kit of the sandbox provides does not apply, so it is
//     not in the table.
//
// The guest agent runs a verb for an exec whose command is
// guestproto.KitSessionCommand (internal/guest/agent/kitsessions.go).
// GuestReady stops the start when the guest agent cannot.
//
// The tool agent_run of the MCP server of Sandpit runs the prompt verb for
// a sandbox with kits when the agent of the sandbox has no prompt command
// (internal/mcpserve/agent.go). A built-in agent with a prompt command
// keeps it.
//
// No log line, event or error holds a tail, a command or an environment
// value of the table.

func init() { registerKitHandler(kitSessionsHandler{}) }

// kitSessionsHandler is the handler of agent-sessions@1, agent-sessions@2,
// agent-interactive-sessions@1 and acp@1.
type kitSessionsHandler struct{}

func (kitSessionsHandler) Types() []string {
	return []string{spec.CapabilityAgentSessions, spec.CapabilityAgentSessionsV2, spec.CapabilityAgentInteractiveSessions, spec.CapabilityACP}
}

// Prepare checks that the kits give a valid session table, so that a
// create fails before the root disk exists.
func (kitSessionsHandler) Prepare(_ context.Context, kc *kitCreate) error {
	return checkKitSessions(kc)
}

// Recreate checks the session table of the new kits, as Prepare does.
func (kitSessionsHandler) Recreate(_ context.Context, kc *kitCreate, _ *kits.KitState) error {
	return checkKitSessions(kc)
}

func (kitSessionsHandler) Started(context.Context, *entry) error { return nil }
func (kitSessionsHandler) Stopped(*entry)                        {}
func (kitSessionsHandler) Removed(*entry)                        {}

// Recovered makes the session table again for a sandbox that kept running
// when the daemon ended. The guest has its table since its boot. The daemon
// reads this one to continue a conversation (planAgent). The sandbox runs on
// with no table when the daemon cannot make it: then each run starts a new
// conversation.
func (h kitSessionsHandler) Recovered(ctx context.Context, e *entry) error {
	// kitRecovered sets e.kitRun before it calls the handlers, in the same
	// goroutine.
	kr := e.kitRun
	if kr == nil {
		return nil
	}
	if err := h.Phase(ctx, kr, ""); err != nil {
		kr.m.log.Warn("cannot read the session commands of the kits of a running sandbox", "sandbox", kr.sb.Name, "err", asError(err, CodeInternal).Message)
	}
	return nil
}

// Phase puts the session table in the guest config. It runs before the
// guest boots (startKitRun). A second call in the same start makes the
// same table.
func (kitSessionsHandler) Phase(_ context.Context, kr *kitRun, _ string) error {
	tpl, err := kitTemplate(kr)
	if err != nil {
		return err
	}
	s, err := kitSessionsFor(kr.tr, kr.comp, tpl.Config.Entrypoint, tpl.Config.Cmd)
	cfg := &kr.tr.Config
	if err == nil {
		old := cfg.Sessions
		cfg.Sessions = s
		if err = cfg.Validate(); err != nil {
			cfg.Sessions = old
		}
	}
	if err != nil {
		return &Error{Code: CodeConflict, Reason: ReasonKitInvalid, Hint: kitRecreateHint(kr.sb.Name),
			Message: "the session commands of the kits of sandbox " + kr.sb.Name + " are not valid"}
	}
	return nil
}

// GuestReady refuses a guest agent that cannot run the session verbs.
func (kitSessionsHandler) GuestReady(ctx context.Context, kr *kitRun, rt *runtime) error {
	if kr.tr.Config.Sessions == nil {
		return nil
	}
	return kitGuestFeature(ctx, rt, kr.sb, guestproto.FeatureKitSessions, kitSessionTypes(kr.tr))
}

// checkKitSessions makes the session table of a create or a recreate from
// the composed image, and checks it with the guest config.
func checkKitSessions(kc *kitCreate) error {
	if kc.comp == nil || kc.comp.Image == nil || kc.tr == nil {
		return nil
	}
	ic := kc.comp.Image.Config.Config
	s, err := kitSessionsFor(kc.tr, kc.comp, ic.Entrypoint, ic.Cmd)
	if err == nil {
		cfg := kc.tr.Config
		cfg.Sessions = s
		err = cfg.Validate()
	}
	if err != nil {
		return &Error{Code: CodeInvalid, Reason: ReasonKitInvalid,
			Message: "the session commands of the kits are not valid: " + kitSessionTypes(kc.tr)}
	}
	return nil
}

// kitSessionsFor makes the session table of the kits from tr, from the
// composed descriptor of comp and from the Entrypoint and the Cmd of the
// image config. It returns nil when the kits declare no session
// capability. When they declare one, it returns a table also when no verb
// applies, so that the guest agent tells that each verb is not supported.
func kitSessionsFor(tr *kits.Translation, comp *kits.Composition, entrypoint, cmd []string) (*guestproto.KitSessions, error) {
	if tr == nil || (tr.AgentSessions == nil && tr.AgentInteractiveSessions == nil && len(tr.ACPs) == 0) {
		return nil, nil
	}
	s := &guestproto.KitSessions{}
	headless := append(slices.Clone(entrypoint), cmd...)
	if a := tr.AgentSessions; a != nil {
		// A tail needs a launch command. With no Entrypoint and no Cmd,
		// the headless verbs do not apply.
		if len(headless) > 0 && headless[0] != "" {
			s.Launch = headless
			s.Prompt, s.Resume, s.Continue = slices.Clone(a.Prompt), slices.Clone(a.Resume), slices.Clone(a.Continue)
		}
		s.List = slices.Clone(a.List)
	}
	if a := tr.AgentInteractiveSessions; a != nil {
		tail, err := kitLifecycleTail(comp)
		if err != nil {
			return nil, err
		}
		launch := slices.Clone(entrypoint)
		if tail == nil {
			launch = append(launch, cmd...)
		}
		// slices.Clone keeps nil apart from an empty tail.
		in := &guestproto.KitInteractiveSessions{
			Launch:   launch,
			Prompt:   slices.Clone(a.Prompt),
			Resume:   slices.Clone(a.Resume),
			Continue: slices.Clone(a.Continue),
			New:      slices.Clone(a.NewSession),
			Picker:   slices.Clone(a.SessionPicker),
		}
		if in.New == nil {
			// The interactive launch of lifecycle@1.
			in.New = slices.Clone(tail)
			if in.New == nil {
				in.New = []string{}
			}
		}
		s.Interactive = in
		if len(s.List) == 0 {
			s.List = slices.Clone(a.List)
		}
	}
	if len(tr.ACPs) > 0 {
		provided := kitProvides(comp)
		for _, a := range tr.ACPs {
			name := spec.NormalizeCapabilityName(strings.TrimSpace(a.Agent))
			if !provided[name] {
				continue
			}
			s.ACP = append(s.ACP, guestproto.KitACP{
				Agent:           name,
				Command:         slices.Clone(a.Command),
				Env:             maps.Clone(a.Env),
				ProtocolVersion: spec.ACPProtocolVersion(a.ACP),
			})
		}
	}
	return s, nil
}

// kitLifecycleTail returns the interactive tail of lifecycle@1 of the
// composed descriptor, or nil when there is none. The handler of
// lifecycle@1 moves the tail into the launch command of the guest config
// (kit_lifecycle.go), so the table reads the descriptor.
func kitLifecycleTail(comp *kits.Composition) ([]string, error) {
	if comp == nil || comp.Descriptor == nil {
		return nil, nil
	}
	l, err := spec.LifecycleOf(spec.DeclaredCapabilities(comp.Descriptor.Capabilities))
	if err != nil || l == nil {
		return nil, err
	}
	return slices.Clone(l.Interactive), nil
}

// kitProvides returns the full names of the capabilities that the kits of
// comp provide: the names of the composed descriptor and of each kit. A
// provides entry that is not valid gives no name.
func kitProvides(comp *kits.Composition) map[string]bool {
	out := map[string]bool{}
	if comp == nil {
		return out
	}
	add := func(d *spec.Descriptor) {
		if d == nil {
			return
		}
		for _, p := range d.Provides {
			if pv, err := spec.ParseProvide(p); err == nil {
				out[pv.Name] = true
			}
		}
	}
	add(comp.Descriptor)
	for _, u := range comp.Kits {
		if u != nil {
			add(u.Descriptor)
		}
	}
	return out
}

// kitSessionTypes names the session capabilities of tr for a message, for
// example "agent-sessions@2 and acp@1".
func kitSessionTypes(tr *kits.Translation) string {
	var types []string
	if tr != nil {
		if tr.AgentSessions != nil {
			types = append(types, "agent-sessions@"+strconv.Itoa(max(tr.AgentSessionsVersion, 1)))
		}
		if tr.AgentInteractiveSessions != nil {
			types = append(types, "agent-interactive-sessions@1")
		}
		if len(tr.ACPs) > 0 {
			types = append(types, "acp@1")
		}
	}
	switch len(types) {
	case 0:
		return "the session capabilities"
	case 1:
		return types[0]
	}
	return strings.Join(types[:len(types)-1], ", ") + " and " + types[len(types)-1]
}
