package sandbox

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/policy"
)

const (
	mixinHost     = "tool.example.com"
	agentRuleHost = "template.example.com"
)

// writeMixinLayout writes an OCI layout with a mixin kit that needs one of
// requires, and allows the runtime network to mixinHost.
func writeMixinLayout(t *testing.T, requires ...string) string {
	t.Helper()
	full, err := kits.FullType("network-policy@2")
	if err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{"runtime": map[string]any{"allow": []any{map[string]any{"hosts": []string{mixinHost}}}}}
	raw, err := json.Marshal(&spec.Descriptor{SchemaVersion: spec.SchemaVersion, Kind: spec.KindMixin, DisplayName: "Tools",
		Requires: requires, Provides: []string{"tools@1.0.0"},
		Capabilities: []spec.Capability{{Type: full, Config: cfg}}})
	if err != nil {
		t.Fatal(err)
	}
	return writeKitLayout(t, string(raw))
}

// writeAgentTemplate writes an OCI layout with the template of an agent. Its
// labels add a network rule.
func writeAgentTemplate(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "template")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	img := testImage(t, map[string]string{"io.sandpit.agent.rules": `["` + agentRuleHost + `:443"]`}, "/tpl")
	if err := lp.AppendImage(img, layout.WithAnnotations(map[string]string{"org.opencontainers.image.ref.name": "v1"})); err != nil {
		t.Fatal(err)
	}
	return "oci-layout:" + dir + ":v1"
}

// TestMixinOnAgent runs a sandbox of a built-in agent with a mixin kit
// through a create, a start and a recreate. The sandbox stays a sandbox of
// the agent, and the kit adds to it.
func TestMixinOnAgent(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	mixin, tpl := writeMixinLayout(t, "claude"), writeAgentTemplate(t)
	req := CreateRequest{Agent: "claude", Name: "mix", Template: tpl, Workspace: workspaceDir(t, "app"), Kits: []kits.RefArgs{{Ref: mixin}}}

	// Without a grant, the create names the command for the agent.
	xerr := te.wantFailed(opOf(te.m.Create(bg, req)), CodeForbidden, ReasonKitApprovalRequired)
	if want := "sandpit kit grant --agent claude " + mixin; !strings.Contains(xerr.Hint, want) {
		t.Fatalf("hint %q, want %q", xerr.Hint, want)
	}
	insp, err := te.m.InspectKit(bg, KitInspectRequest{Kits: req.Kits, Agent: "claude"})
	if err != nil || len(insp.Kits) != 1 || len(insp.Widenings) == 0 {
		t.Fatalf("inspection %+v, %v", insp, err)
	}
	g, err := te.m.PutKitGrant(bg, KitGrantRequest{Kits: req.Kits, Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if id := g.DisplayIdentity(); !strings.Contains(id, "agent claude") || strings.Contains(id, kits.AgentRepository) {
		t.Errorf("grant identity %q", id)
	}

	sb := te.create(req)
	if sb.Kit == nil || !slices.Equal(sb.Kit.Refs, []string{mixin}) || !sb.Kit.OnAgent() || sb.Kit.Base.Template != tpl {
		t.Fatalf("kit summary %+v", sb.Kit)
	}
	if sb.Docker == nil || !*sb.Docker {
		t.Error("the sandbox of the agent has no Docker Engine")
	}
	decide := func(host string) policy.Decision {
		return te.pol.Decide(bg, policy.Request{Sandbox: "mix", Host: host, Port: 443, Phase: policy.PhaseConnection})
	}
	g2 := te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "mix"))
	for _, host := range []string{mixinHost, agentRuleHost, "api.anthropic.com", "registry.npmjs.org"} {
		if d := decide(host); d.Action != policy.Allow {
			t.Errorf("%s: %s by %s", host, d.Action, d.RuleID)
		}
	}
	if d := decide("other.example.net"); d.Action == policy.Allow || d.RuleID != policy.RulePresetDefault {
		t.Errorf("other.example.net: %s by %s", d.Action, d.RuleID)
	}
	s := te.drv.spec(sb.ID)
	kc := s.Guest.Kit
	if kc == nil || !kc.AgentBase || kc.ImageUser || len(kc.Confine.Caps) != 0 || !s.Guest.Docker {
		t.Fatalf("guest kit config %+v, docker %v", kc, s.Guest.Docker)
	}
	if len(kc.Launch) == 0 || kc.Launch[0] != "claude" {
		t.Errorf("launch %q, want the command of the agent", kc.Launch)
	}
	if len(g2.ops(guestproto.OpKitInstall)) != 1 {
		t.Error("the kits were not installed")
	}

	// The same request finds the sandbox, and the kit state has only the
	// kits of the user.
	req.Name = ""
	if op := te.mustOp(te.m.Create(bg, req)); op.Sandbox == nil || op.Sandbox.ID != sb.ID {
		t.Errorf("the same request made another sandbox: %+v", op.Sandbox)
	}
	st, err := te.m.KitState("mix")
	if err != nil || len(st.Refs) != 1 || len(st.Kits) != 1 || st.Refs[0].Ref != mixin {
		t.Fatalf("kit state %+v, %v", st, err)
	}

	// A recreate uses the template of the create again.
	te.mustOp(te.m.Recreate(bg, "mix", RecreateRequest{}))
	if got := te.get("mix"); !got.Kit.OnAgent() || got.Kit.Base.Template != tpl || got.Template.Digest != sb.Template.Digest || !*got.Docker {
		t.Errorf("after the recreate: %+v, template %+v", got.Kit, got.Template)
	}
	// A new daemon reads the state again.
	te.mustOp(te.m.Stop(bg, "mix", time.Second))
	te.reopenWithGrants()
	te.mustOp(te.m.Start(bg, "mix"))
}

// TestMixinOnAgentRefusals checks the requests that mix the agent base with
// a workload kit.
func TestMixinOnAgentRefusals(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	workload, mixin, tpl := writeGrantKitLayout(t), writeMixinLayout(t), writeAgentTemplate(t)
	one := func(refs ...string) (out []kits.RefArgs) {
		for _, r := range refs {
			out = append(out, kits.RefArgs{Ref: r})
		}
		return out
	}
	for _, ks := range [][]kits.RefArgs{one(workload), one(workload, mixin), one(mixin)} {
		if _, err := te.m.PutKitGrant(bg, KitGrantRequest{Kits: ks}); err != nil {
			t.Fatal(err)
		}
	}
	yes := true
	te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "a1", Template: tpl, Kits: one(workload)})), CodeInvalid, "")
	te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "claude", Name: "a2", AgentConfig: &yes, Kits: one(workload)})), CodeInvalid, "")
	_, err := te.m.Create(bg, CreateRequest{Agent: "claude", Name: "a3", Kits: one(kits.AgentRef("claude"), mixin)})
	wantReason(t, wantCode(t, err, CodeInvalid), ReasonKitInvalid)

	// A recreate keeps the kind of the workload.
	te.create(CreateRequest{Agent: "shell", Name: "onkit", Kits: one(workload)})
	te.wantFailed(opOf(te.m.Recreate(bg, "onkit", RecreateRequest{Kits: one(mixin)})), CodeConflict, "")
	te.create(CreateRequest{Agent: "shell", Name: "onagent", Template: tpl, Kits: one(mixin)})
	te.wantFailed(opOf(te.m.Recreate(bg, "onagent", RecreateRequest{Kits: one(workload)})), CodeConflict, "")
	if sb := te.get("onkit"); sb.Kit.OnAgent() || sb.Docker == nil || *sb.Docker {
		t.Errorf("the sandbox with a workload kit: %+v, docker %v", sb.Kit, sb.Docker)
	}
}

// TestAgentSkillFolder checks the skills folder that the skills of mixin kits
// use on a built-in agent.
func TestAgentSkillFolder(t *testing.T) {
	te := newTestEnv(t)
	for agent, want := range map[string]string{"claude": "/home/agent/.claude/skills", "codex": "/home/agent/.agents/skills", "shell": ""} {
		got := te.mi.agentSkillFolder(&Sandbox{Name: "s", Agent: agent})
		if want == "" {
			if len(got) != 0 {
				t.Errorf("%s: %+v", agent, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Path != want || spec.SkillsMode(got[0].AgentSkills) != spec.SkillsOff {
			t.Errorf("%s: %+v, want %s", agent, got, want)
		}
	}
}

// TestAgentBaseOrg checks that kits_allowed of the organisation policy does
// not need a pattern for the agent, and that a policy with no kits refuses
// all.
func TestAgentBaseOrg(t *testing.T) {
	refs := []string{kits.AgentRef("claude"), "example.com/kits/tools:1"}
	if xerr := checkOrgKitRefs(&orgpolicy.Constraints{KitsAllowed: []string{"example.com/kits/**"}}, refs, ""); xerr != nil {
		t.Error(xerr)
	}
	if xerr := checkOrgKitRefs(&orgpolicy.Constraints{NoKits: true}, refs, ""); xerr == nil {
		t.Error("a policy with no kits allows an agent base")
	}
}

// TestMoveMixinOnAgent moves a sandbox of a built-in agent with a mixin kit
// to another host.
func TestMoveMixinOnAgent(t *testing.T) {
	const name = "mixmove"
	var xd *exportDriver
	src := newTestEnv(t, withExporter(&xd), withKitGrants)
	src.mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }
	writeDaemonID(t, src)
	xd.setLayer(reg("home/agent/notes.txt", "my notes"))
	mixin, tpl := writeMixinLayout(t, "claude"), writeAgentTemplate(t)
	src.mustOp(src.m.PullKit(bg, mixin))
	ks := []kits.RefArgs{{Ref: mixin}}
	grant := KitGrantRequest{Kits: ks, Agent: "claude"}
	if _, err := src.m.PutKitGrant(bg, grant); err != nil {
		t.Fatal(err)
	}
	sb := src.create(CreateRequest{Agent: "claude", Name: name, Template: tpl, Kits: ks})
	src.setKitGuest(sb.ID, nil)
	src.mustOp(src.m.Start(bg, name))
	src.mustOp(src.m.Stop(bg, name, time.Second))

	var buf bytes.Buffer
	if err := src.m.Export(bg, name, ExportOptions{Disk: move.DiskFormatLayer}, &buf); err != nil {
		t.Fatal(err)
	}
	dst := newMoveTarget(t, withKitGrants)
	dst.mustOp(dst.m.PullKit(bg, mixin))
	if _, err := dst.m.PutKitGrant(bg, grant); err != nil {
		t.Fatal(err)
	}
	dst.mustOp(dst.m.Import(bg, &buf, ImportOptions{}))
	got := dst.get(name)
	if !got.Kit.OnAgent() || !slices.Equal(got.Kit.Refs, []string{mixin}) || got.Kit.Phase != kits.PhaseRuntime || !*got.Docker {
		t.Fatalf("the moved sandbox: %+v, docker %v", got.Kit, got.Docker)
	}
	dst.setKitGuest(got.ID, nil)
	dst.mustOp(dst.m.Start(bg, name))
	if kc := dst.drv.spec(got.ID).Guest.Kit; kc == nil || !kc.AgentBase || kc.Launch[0] != "claude" {
		t.Errorf("guest kit config after the move %+v", kc)
	}
}
