package kits

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// maxFuzzGrant is the largest grant that FuzzKitPlan decodes.
const maxFuzzGrant = 64 << 10

func FuzzKitPlan(f *testing.F) {
	withClaims(f, planClaims...)
	grant := mustJSON(f, spec.SurfaceOf(webKit()))
	seeds := [][]byte{
		mustJSON(f, webKit()),
		mustJSON(f, workload(capability("privileged@1", nil), capability("fuse@1", nil), capability("guest-pid@1", nil))),
		mustJSON(f, workload(capability("lifecycle@1", map[string]any{
			"install": []any{map[string]any{"command": "make", "user": "nobody"}},
			"files":   []any{map[string]any{"path": "/usr/bin/x", "content": "x", "mode": "4755"}},
		}))),
		[]byte(`{"schemaVersion":"3","kind":"workload","args":{"h":{"default":"a.example"}},"capabilities":[{"type":"com.docker.sandbox/network-policy@2","config":{"runtime":{"allow":["${h}"]}}}]}`),
		[]byte(`{"schemaVersion":"3","kind":"workload","capabilities":[{"type":"com.docker.sandbox/kvm@1"}]}`),
	}
	// The kits of the translation goldens are seeds too.
	for _, golden := range []func(testing.TB) (*memSource, []RefArgs){goldenAgent, goldenDocker} {
		src, refs := golden(f)
		for _, u := range composeKits(f, src, refs).Kits {
			seeds = append(seeds, mustJSON(f, u.Descriptor))
		}
	}
	for _, raw := range seeds {
		f.Add(raw, "value", grant)
		f.Add(raw, "", []byte("{}"))
	}
	// A long value with a control character in a hook user and in a
	// volume path: the errors must not show a part of it.
	longArg := strings.Repeat("x", 2*maxClip) + "\t" + secret
	f.Add([]byte(`{"schemaVersion":"3","kind":"workload","args":{"t":{"required":true}},"capabilities":[{"type":"com.docker.sandbox/lifecycle@1","config":{"install":[{"command":"x","user":"${{ kit.args.t }}"}]}}]}`), longArg, []byte("{}"))
	f.Add([]byte(`{"schemaVersion":"3","kind":"workload","args":{"t":{"required":true}},"capabilities":[{"type":"com.docker.sandbox/volume@1","config":{"path":"/dev/${{ kit.args.t }}"}}]}`), longArg, []byte("{}"))
	f.Fuzz(func(t *testing.T, raw []byte, arg string, rawGrant []byte) {
		if err := CheckDescriptor(raw); err != nil {
			checkFuzzError(t, err)
			return
		}
		src := newMemSource()
		src.add(t, agentRef, kitSpec{raw: raw})
		refs := []RefArgs{{Ref: agentRef}}
		// Each argument value starts with secret, so that the test sees
		// a value in an error.
		if d, err := spec.Decode(raw); err == nil && arg != "" && len(d.Args) <= MaxArgs {
			refs[0].Args = map[string]string{}
			for name := range d.Args {
				refs[0].Args[name] = secret + arg
			}
		}
		leak := func(err error) {
			t.Helper()
			checkFuzzError(t, err)
			if strings.Contains(err.Error(), secret) && !bytes.Contains(raw, []byte(secret)) {
				t.Fatalf("the error repeats an argument value: %v", err)
			}
		}
		c, err := Compose(context.Background(), refs, ComposeOptions{Source: src})
		if err != nil {
			leak(err)
			return
		}
		in := PlanInput{Composition: c, Published: map[string][]byte{agentRef: raw}}
		var g spec.Surface
		if len(rawGrant) <= maxFuzzGrant && json.Unmarshal(rawGrant, &g) == nil {
			in.Grant = &g
		}
		p, err := NewPlan(in)
		if err != nil {
			leak(err)
			return
		}
		checkPlanText(t, p)
		if p.NeedsApproval() != (len(p.Widenings) > 0) {
			t.Fatalf("NeedsApproval is %v with %d widenings", p.NeedsApproval(), len(p.Widenings))
		}
		// The surface of the plan, as a grant, gives no widenings.
		again, err := NewPlan(PlanInput{Composition: c, Grant: &p.Surface})
		if err != nil {
			t.Fatalf("NewPlan with the plan surface: %v", err)
		}
		if len(again.Widenings) != 0 {
			t.Fatalf("widenings against the surface of the plan: %+v", again.Widenings)
		}

		tr, err := Translate(c, TranslateOptions{Sandbox: "fuzz-box", SandboxID: "0123456789ab", WorkspaceDir: "/workspace"})
		if err != nil {
			leak(err)
			return
		}
		if err := tr.Config.Validate(); err != nil {
			t.Fatalf("the kit config is not valid: %v", err)
		}
		if tr.Network != nil {
			n := 0
			for phase, rules := range map[policy.KitPhase][]policy.Rule{policy.KitPhaseInstall: tr.Network.Install.Rules, policy.KitPhaseRuntime: tr.Network.Runtime.Rules} {
				for _, r := range rules {
					if r.Source != policy.SourceKit || r.Sandbox != "fuzz-box" || r.KitPhase != phase || r.ID != KitRuleID(r) || !strings.HasPrefix(r.ID, "k-") {
						t.Fatalf("rule %+v", r)
					}
					n++
				}
			}
			if n > MaxKitRules {
				t.Fatalf("%d rules; the limit is %d", n, MaxKitRules)
			}
		}
		if len(tr.Volumes)+len(tr.HostMounts) > MaxKitMounts {
			t.Fatalf("%d mounts; the limit is %d", len(tr.Volumes)+len(tr.HostMounts), MaxKitMounts)
		}
	})
}

// checkPlanText fails when a text of p that comes from a kit is not
// plain text.
func checkPlanText(t *testing.T, p *Plan) {
	t.Helper()
	var texts []string
	for _, k := range p.Kits {
		texts = append(texts, k.DisplayName, k.Description)
	}
	for _, r := range p.Capabilities {
		texts = append(texts, r.Type, r.Name, r.Description, r.Group, r.Message)
	}
	for _, w := range p.Widenings {
		texts = append(texts, w.Kind, w.Type, w.Detail, w.Warning)
	}
	for _, s := range texts {
		if !plainText(s) {
			t.Fatalf("plan text %q is not plain text", s)
		}
	}
}
