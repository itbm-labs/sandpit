package sandbox

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// capWithConfig returns a request of the type typ with the config cfg.
func capWithConfig(t *testing.T, typ string, optional bool, cfg any) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(kitCap(t, typ, optional), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// sessionImage sets the Entrypoint and the Cmd of a kit image.
func sessionImage(c *v1.Config) {
	c.Entrypoint = []string{"/usr/bin/agent", "--yes"}
	c.Cmd = []string{"--default"}
}

// startSessionBox makes and starts a kit sandbox whose guest serves the
// kit operations and the session verbs, and returns the guest config of
// the kits.
func startSessionBox(te *testEnv, name, ref string, args ...string) *guestproto.KitConfig {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}, AgentArgs: args})
	g := te.setKitGuest(sb.ID, nil)
	g.mu.Lock()
	g.features = append(g.features, guestproto.FeatureKitSessions, guestproto.FeatureAgentConversation)
	g.mu.Unlock()
	te.mustOp(te.m.Start(bg, name))
	kc := te.drv.spec(sb.ID).Guest.Kit
	if kc == nil {
		te.t.Fatal("the guest config has no kit part")
	}
	return kc
}

func TestKitSessionsTypesClaimed(t *testing.T) {
	for _, typ := range []string{spec.CapabilityAgentSessions, spec.CapabilityAgentSessionsV2, spec.CapabilityAgentInteractiveSessions, spec.CapabilityACP} {
		if hs := kitHandlersFor(map[string]bool{typ: true}); len(hs) != 1 {
			t.Errorf("%d handlers claim %s, want 1", len(hs), typ)
		}
	}
	if guestproto.KitDefaultNamespace != spec.DefaultCapabilityNamespace+"/" {
		t.Errorf("guestproto.KitDefaultNamespace is %q, want %q", guestproto.KitDefaultNamespace, spec.DefaultCapabilityNamespace+"/")
	}
}

// TestKitSessionsTable checks the session table of a start: the headless
// verbs after the Entrypoint and the Cmd, the interactive verbs after the
// Entrypoint, the verb new from lifecycle@1, the list command, and only
// the ACP agents that a kit provides. The declarations grant nothing.
func TestKitSessionsTable(t *testing.T) {
	te := newTestEnv(t)
	ref := writeRuntimeKitLayout(t, sessionImage,
		capWithConfig(t, "agent-sessions@2", false, spec.AgentSessions{
			Prompt:   []string{"-p", spec.SessionPromptPlaceholder},
			Resume:   []string{"-p", "--resume", spec.SessionIDPlaceholder, spec.SessionPromptPlaceholder},
			Continue: []string{"-p", "--continue", spec.SessionPromptPlaceholder},
			List:     spec.CommandLine{"sh", "-c", "agent sessions"},
		}),
		capWithConfig(t, "agent-interactive-sessions@1", false, spec.AgentInteractiveSessions{
			Prompt:        []string{spec.SessionPromptPlaceholder},
			Continue:      []string{},
			SessionPicker: []string{"--resume"},
			List:          spec.CommandLine{"sh", "-c", "agent sessions"},
		}),
		capWithConfig(t, "acp@1", true, spec.ACP{Agent: "agent", Command: spec.CommandLine{"agent-acp"}, Env: map[string]string{"ACP_MODE": "1"}}),
		capWithConfig(t, "acp@1", true, spec.ACP{Agent: "missing", Command: spec.CommandLine{"missing-acp"}}),
		lifecycleCap(t, spec.Lifecycle{Interactive: []string{"--tui"}}),
	)
	kc := startSessionBox(te, "sessions", ref)
	s := kc.Sessions
	if s == nil {
		t.Fatal("no session table")
	}
	want := &guestproto.KitSessions{
		Launch:   []string{"/usr/bin/agent", "--yes", "--default"},
		Prompt:   []string{"-p", spec.SessionPromptPlaceholder},
		Resume:   []string{"-p", "--resume", spec.SessionIDPlaceholder, spec.SessionPromptPlaceholder},
		Continue: []string{"-p", "--continue", spec.SessionPromptPlaceholder},
		List:     []string{"sh", "-c", "agent sessions"},
		Interactive: &guestproto.KitInteractiveSessions{
			Launch:   []string{"/usr/bin/agent", "--yes"},
			Prompt:   []string{spec.SessionPromptPlaceholder},
			Continue: []string{},
			New:      []string{"--tui"},
			Picker:   []string{"--resume"},
		},
		ACP: []guestproto.KitACP{{Agent: spec.NormalizeCapabilityName("agent"), Command: []string{"agent-acp"}, Env: map[string]string{"ACP_MODE": "1"}, ProtocolVersion: 1}},
	}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("table\n%+v\nwant\n%+v", s, want)
	}
	if s.Interactive.Resume != nil {
		t.Error("an interactive verb that the kits do not declare has a tail")
	}
	// The workload is the interactive launch of lifecycle@1.
	if !slices.Equal(kc.Launch, []string{"/usr/bin/agent", "--yes", "--tui"}) {
		t.Errorf("launch %q", kc.Launch)
	}
	// The declarations grant nothing: no network rule, no credential, no
	// environment.
	if len(kc.RuntimeEnv) != 0 {
		t.Errorf("runtime env %v", kc.RuntimeEnv)
	}
	st, err := te.m.KitState(te.get("sessions").ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Selections) != 1 || len(st.Selections[0].Skipped) != 0 {
		t.Errorf("selections %+v", st.Selections)
	}
}

// TestKitSessionsV1 checks agent-sessions@1 with no lifecycle@1: the
// interactive verbs run the Entrypoint and the Cmd, and new is that
// command alone.
func TestKitSessionsV1(t *testing.T) {
	te := newTestEnv(t)
	ref := writeRuntimeKitLayout(t, sessionImage,
		capWithConfig(t, "agent-sessions@1", false, spec.AgentSessions{
			Prompt: []string{"-p", spec.SessionPromptPlaceholder},
			Resume: []string{"--resume", spec.SessionIDPlaceholder},
		}),
		capWithConfig(t, "agent-interactive-sessions@1", false, spec.AgentInteractiveSessions{
			Resume: []string{"--resume", spec.SessionIDPlaceholder},
		}),
	)
	s := startSessionBox(te, "v1", ref).Sessions
	if s == nil || !slices.Equal(s.Resume, []string{"--resume", spec.SessionIDPlaceholder}) || s.Continue != nil || len(s.List) != 0 {
		t.Fatalf("table %+v", s)
	}
	in := s.Interactive
	if in == nil || !slices.Equal(in.Launch, []string{"/usr/bin/agent", "--yes", "--default"}) || in.New == nil || len(in.New) != 0 || in.Prompt != nil {
		t.Errorf("interactive %+v", in)
	}
}

// TestKitSessionsOldGuest checks that a guest agent that cannot run the
// session verbs stops the start.
func TestKitSessionsOldGuest(t *testing.T) {
	te := newTestEnv(t)
	ref := writeRuntimeKitLayout(t, sessionImage, capWithConfig(t, "agent-sessions@2", false, spec.AgentSessions{
		Prompt: []string{"-p", spec.SessionPromptPlaceholder},
	}))
	sb := te.create(CreateRequest{Agent: "shell", Name: "old", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setKitGuest(sb.ID, nil)
	op, err := te.m.Start(bg, "old")
	xerr := te.wantOpFailed(op, err, CodeUnavailable, "")
	if !strings.Contains(xerr.Message, "agent-sessions@2") || !strings.Contains(xerr.Message, "update Sandpit") {
		t.Errorf("message %q", xerr.Message)
	}
}

// TestKitAgentArgs checks that the agent arguments of the sandbox go at
// the end of the workload command.
func TestKitAgentArgs(t *testing.T) {
	te := newTestEnv(t)
	hook := []spec.StartupHook{{Command: spec.CommandLine{"true"}}}
	tests := []struct {
		name string
		l    *spec.Lifecycle
		want []string
	}{
		{name: "no-lifecycle", want: []string{"/usr/bin/agent", "--yes", "--default", "--model", "a b"}},
		{name: "tail", l: &spec.Lifecycle{Startup: hook, Interactive: []string{"--tui"}}, want: []string{"/usr/bin/agent", "--yes", "--tui", "--model", "a b"}},
		{name: "empty-tail", l: &spec.Lifecycle{Startup: hook, Interactive: []string{}}, want: []string{"/usr/bin/agent", "--yes", "--model", "a b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var caps []spec.Capability
			if tt.l != nil {
				caps = append(caps, lifecycleCap(t, *tt.l))
			}
			ref := writeRuntimeKitLayout(t, sessionImage, caps...)
			_, _, kc := startKitBoxArgs(te, "args-"+tt.name, ref, "--model", "a b")
			if !slices.Equal(kc.Launch, tt.want) || kc.Interactive != nil {
				t.Errorf("launch %q, interactive %q; want launch %q", kc.Launch, kc.Interactive, tt.want)
			}
		})
	}
	// An image with no Entrypoint and no Cmd has no workload: the
	// arguments do not become a command.
	ref := writeRuntimeKitLayout(t, func(c *v1.Config) { c.Entrypoint, c.Cmd = nil, nil },
		lifecycleCap(t, spec.Lifecycle{Startup: hook, Interactive: []string{}}))
	_, _, kc := startKitBoxArgs(te, "args-none", ref, "--model")
	if len(kc.Launch) != 0 {
		t.Errorf("launch %q", kc.Launch)
	}
}

// startKitBoxArgs is startKitBox with agent arguments.
func startKitBoxArgs(te *testEnv, name, ref string, args ...string) (*Sandbox, *fakeGuest, *guestproto.KitConfig) {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}, AgentArgs: args})
	g := te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, name))
	kc := te.drv.spec(sb.ID).Guest.Kit
	if kc == nil {
		te.t.Fatal("the guest config has no kit part")
	}
	return sb, g, kc
}

// TestKitSessionsFor checks the table of translations directly.
func TestKitSessionsFor(t *testing.T) {
	if s, err := kitSessionsFor(nil, nil, nil, nil); s != nil || err != nil {
		t.Errorf("nil translation: %+v %v", s, err)
	}
	if s, err := kitSessionsFor(&kits.Translation{}, nil, []string{"x"}, nil); s != nil || err != nil {
		t.Errorf("no sessions: %+v %v", s, err)
	}
	// With no launch command, the headless tails do not apply, and the
	// list command stays.
	tr := &kits.Translation{AgentSessions: &spec.AgentSessions{Prompt: []string{"-p", spec.SessionPromptPlaceholder}, List: spec.CommandLine{"ls"}}, AgentSessionsVersion: 1}
	s, err := kitSessionsFor(tr, nil, nil, nil)
	if err != nil || s == nil || s.Prompt != nil || len(s.Launch) != 0 || !slices.Equal(s.List, []string{"ls"}) {
		t.Errorf("no launch: %+v %v", s, err)
	}
	// With no verb that applies, the table is empty, so that the guest
	// agent tells that each verb is not supported.
	tr.AgentSessions.List = nil
	if s, err := kitSessionsFor(tr, nil, nil, nil); err != nil || s == nil || len(s.Verbs()) != 0 {
		t.Errorf("no launch and no list: %+v %v", s, err)
	}
	// An ACP agent that no kit provides does not apply.
	tr = &kits.Translation{ACPs: []spec.ACPCapability{{ACP: spec.ACP{Agent: "agent", Command: spec.CommandLine{"a"}}}}}
	comp := &kits.Composition{Descriptor: &spec.Descriptor{Provides: []string{"other@1.0.0", "not valid name@@"}}}
	if s, err := kitSessionsFor(tr, comp, nil, nil); err != nil || s == nil || len(s.ACP) != 0 || len(s.Verbs()) != 0 {
		t.Errorf("ACP agent not provided: %+v %v", s, err)
	}
	comp.Descriptor.Provides = append(comp.Descriptor.Provides, "com.docker.kit/agent")
	two := 2
	tr.ACPs[0].ProtocolVersion = &two
	s, err = kitSessionsFor(tr, comp, nil, nil)
	if err != nil || s == nil || len(s.ACP) != 1 || s.ACP[0].Agent != "com.docker.kit/agent" || s.ACP[0].ProtocolVersion != 2 {
		t.Errorf("ACP agent: %+v %v", s, err)
	}
}

func TestKitSessionTypes(t *testing.T) {
	tests := []struct {
		tr   *kits.Translation
		want string
	}{
		{nil, "the session capabilities"},
		{&kits.Translation{AgentSessions: &spec.AgentSessions{}, AgentSessionsVersion: 2}, "agent-sessions@2"},
		{&kits.Translation{AgentSessions: &spec.AgentSessions{}, AgentSessionsVersion: 1, AgentInteractiveSessions: &spec.AgentInteractiveSessions{}}, "agent-sessions@1 and agent-interactive-sessions@1"},
		{&kits.Translation{AgentSessions: &spec.AgentSessions{}, AgentInteractiveSessions: &spec.AgentInteractiveSessions{}, ACPs: []spec.ACPCapability{{}}}, "agent-sessions@1, agent-interactive-sessions@1 and acp@1"},
	}
	for _, tt := range tests {
		if got := kitSessionTypes(tt.tr); got != tt.want {
			t.Errorf("kitSessionTypes = %q, want %q", got, tt.want)
		}
	}
}
