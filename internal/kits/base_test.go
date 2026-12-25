package kits

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"
)

// TestAgentBase composes a mixin that needs an agent on the template of the
// built-in agent.
func TestAgentBase(t *testing.T) {
	withClaims(t, testClaims...)
	src := newMemSource()
	tools := toolsKit()
	tools.Requires = []string{"claude"}
	src.add(t, toolsRef, kitSpec{desc: tools})
	src.add(t, agentRef, kitSpec{desc: agentKit()})
	// The template: a normal image with no kit descriptor.
	tpl := buildKit(t, kitSpec{raw: []byte("{}"), env: []string{"PATH=/usr/bin", "MODE=template"}, files: map[string]string{"usr/bin/claude": "x"}})
	manifest, err := AgentManifest(tpl.blobs[tpl.manifestDigest], "claude", "2.1.7")
	if err != nil {
		t.Fatal(err)
	}
	base := &Stored{Digest: digest.FromBytes(manifest), Manifest: manifest, Image: AgentRef("claude"), Blob: tpl.stored.Blob}
	if base.Blob == nil {
		base.Blob = (&memSource{blobs: tpl.blobs, opens: map[digest.Digest]int{}}).open
	}

	ctx := context.Background()
	mixins := []RefArgs{{Ref: toolsRef}}
	if ok, err := OnlyMixins(ctx, mixins, src); err != nil || !ok {
		t.Errorf("OnlyMixins(tools) = %v, %v", ok, err)
	}
	if ok, err := OnlyMixins(ctx, agentRefs(), src); err != nil || ok {
		t.Errorf("OnlyMixins(agent, tools) = %v, %v", ok, err)
	}
	if _, err := Compose(ctx, mixins, ComposeOptions{Source: src}); err == nil {
		t.Error("a mixin with no base composes")
	}

	refs := append([]RefArgs{{Ref: AgentRef("claude")}}, mixins...)
	for name, st := range map[string]*Stored{"template": base, "plan": mustPlanBase(t)} {
		c, err := Compose(ctx, refs, ComposeOptions{Source: WithBase(src, AgentRef("claude"), st), VerifyLayers: true})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(c.Image.Layers) != 2 || len(c.Refs) != 2 || !IsAgentRef(c.Refs[0].Ref) {
			t.Errorf("%s: %d layers, refs %v", name, len(c.Image.Layers), c.Refs)
		}
		if got := UserRefs(c.Refs); len(got) != 1 || got[0].Ref != toolsRef {
			t.Errorf("%s: UserRefs = %v", name, got)
		}
		if name == "template" && c.Environment["MODE"] != "template" {
			t.Errorf("the environment of the template is not in %v", c.Environment)
		}
		// The state gives the composition again.
		state, err := c.State()
		if err != nil {
			t.Fatal(err)
		}
		data, err := state.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		back, err := ParseState(data)
		if err != nil {
			t.Fatal(err)
		}
		if r, err := back.Restore(); err != nil || len(r.Refs) != 2 {
			t.Errorf("%s: Restore: %v", name, err)
		}
	}
	// Another agent does not give what the mixin requires.
	other, err := PlanBase("codex", "", runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	refs[0].Ref = AgentRef("codex")
	if _, err := Compose(ctx, refs, ComposeOptions{Source: WithBase(src, AgentRef("codex"), other)}); err == nil || !strings.Contains(err.Error(), "claude") {
		t.Errorf("a mixin for claude on codex: %v", err)
	}
}

func mustPlanBase(t *testing.T) *Stored {
	t.Helper()
	st, err := PlanBase("claude", "2.1.7", runtime.GOARCH)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestAgentManifestNames(t *testing.T) {
	for _, name := range []string{"", "Claude", "a/b", "a:b", "-a"} {
		if _, err := AgentManifest([]byte("{}"), name, ""); err == nil {
			t.Errorf("the name %q is valid", name)
		}
	}
	raw, err := AgentManifest([]byte(`{"annotations":{"a":"b"}}`), "claude", "not a version")
	if err != nil {
		t.Fatal(err)
	}
	if s := string(raw); strings.Contains(s, "not a version") || strings.Contains(s, `"a":"b"`) || !strings.Contains(s, spec.AnnotationDescriptor) {
		t.Errorf("manifest %s", s)
	}
}
