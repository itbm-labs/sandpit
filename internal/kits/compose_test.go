package kits

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/fetch"
	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"
)

const (
	agentRef = "example.com/kits/agent:1"
	toolsRef = "example.com/kits/tools:1"
	cacheRef = "example.com/kits/cache:1"
	secret   = "s3cretvalue42"
)

// netPolicy returns a network-policy@2 request that allows host.
func netPolicy(host string) spec.Capability {
	return capability("network-policy@2", map[string]any{
		"runtime": map[string]any{"allow": []any{map[string]any{"hosts": []any{host}}}},
	})
}

// agentKit is a workload with a required argument that the kit exports,
// an optional port and an optional group that needs kvm@1.
func agentKit() *spec.Descriptor {
	w := workload(
		capability("sbx@1", nil),
		netPolicy("api.example.com"),
		optional("port@1", map[string]any{"name": "http", "container": 8080}),
		group("accel", true, capability("kvm@1", nil), capability("long-running@1", nil)),
	)
	w.Args = map[string]spec.Arg{"token": {Required: true, Env: "KIT_TOKEN", Pattern: "^[a-z0-9]+$"}}
	return w
}

// toolsKit is a mixin with a volume and a required group.
func toolsKit() *spec.Descriptor {
	return mixin("tools",
		capability("volume@1", map[string]any{"path": "/data", "size": "1g"}),
		group("work", false, capability("long-running@1", nil)),
	)
}

// newTestSource returns a source with the agent and tools kits.
func newTestSource(t *testing.T) *memSource {
	t.Helper()
	src := newMemSource()
	src.add(t, agentRef, kitSpec{desc: agentKit(), env: []string{"PATH=/usr/bin", "MODE=base"}})
	src.add(t, toolsRef, kitSpec{desc: toolsKit()})
	return src
}

func agentRefs() []RefArgs {
	return []RefArgs{{Ref: agentRef, Args: map[string]string{"token": secret}}, {Ref: toolsRef}}
}

func recordPaths(rs []spec.SelectionRecord) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Path)
	}
	return out
}

func TestCompose(t *testing.T) {
	withClaims(t, testClaims...)
	src := newTestSource(t)
	sel, err := NewSelector([]string{"port@1"})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var stages []fetch.Stage
	c, err := Compose(context.Background(), agentRefs(), ComposeOptions{
		Source:     src,
		Selector:   sel,
		Env:        map[string]string{"EXTRA": "1"},
		WorkingDir: "/home/agent",
		OnProgress: func(p fetch.Progress) {
			mu.Lock()
			stages = append(stages, p.Stage)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Refs) != 2 || c.Refs[0].Ref != agentRef || c.Refs[1].Ref != toolsRef {
		t.Errorf("Refs = %+v", c.Refs)
	}
	if len(c.Kits) != 2 {
		t.Fatalf("%d kits, want 2", len(c.Kits))
	}
	if c.Image == nil || len(c.Image.Layers) != 2 {
		t.Errorf("Image = %+v, want 2 layers", c.Image)
	}
	if got := c.Environment["KIT_TOKEN"]; got != secret {
		t.Errorf("KIT_TOKEN = %q", got)
	}
	if c.Environment["MODE"] != "base" || c.Environment["EXTRA"] != "1" || c.ContainerEnv["KIT_TOKEN"] != secret {
		t.Errorf("Environment = %v, ContainerEnv = %v", c.Environment, c.ContainerEnv)
	}
	if c.WorkingDir != "/home/agent" {
		t.Errorf("WorkingDir = %q", c.WorkingDir)
	}
	if !slices.Equal(c.Rejected, []string{"port@1"}) {
		t.Errorf("Rejected = %v", c.Rejected)
	}
	if len(c.Selections) != 2 {
		t.Fatalf("Selections = %+v", c.Selections)
	}
	memberTypes := func(s Selection, rs []spec.SelectionRecord) []string {
		var out []string
		for _, r := range rs {
			out = append(out, s.MemberTypes(r)...)
		}
		slices.Sort(out)
		return out
	}
	for _, s := range c.Selections {
		switch s.Reference {
		case agentRef:
			// Each member has its type, also a member that is skipped.
			if got := memberTypes(s, s.Selected); !slices.Equal(got, []string{"network-policy@2", "sbx@1"}) {
				t.Errorf("types of the selected requests: %v", got)
			}
			if got := memberTypes(s, s.Skipped); !slices.Equal(got, []string{"kvm@1", "long-running@1", "port@1"}) {
				t.Errorf("types of the skipped requests: %v", got)
			}
			if got := recordPaths(s.Selected); !slices.Equal(got, []string{"capabilities[0]", "capabilities[1]"}) {
				t.Errorf("agent selected %v", got)
			}
			if got := recordPaths(s.Skipped); !slices.Equal(got, []string{"capabilities[2]", "capabilities[3]"}) {
				t.Errorf("agent skipped %v", got)
			}
			for _, r := range s.Skipped {
				for _, d := range r.Decisions {
					if !d.Accepted && !strings.HasPrefix(d.Message, msgUnsupported) && !strings.HasPrefix(d.Message, msgRejected) {
						t.Errorf("decision message %q", d.Message)
					}
				}
			}
		case toolsRef:
			if len(s.Skipped) != 0 || len(s.Selected) != 2 {
				t.Errorf("tools selection %+v", s)
			}
		default:
			t.Errorf("selection for %q", s.Reference)
		}
	}
	// The kits hold only the selected requests.
	for _, u := range c.Kits {
		for _, cp := range u.Descriptor.Capabilities {
			if cp.Group != nil || cp.Type == Namespace+"/port@1" || cp.Type == Namespace+"/kvm@1" {
				t.Errorf("kit %s has the request %s (group %v)", u.Reference, cp.Type, cp.Group != nil)
			}
		}
	}
	var types []string
	for _, cp := range c.Descriptor.Capabilities {
		types = append(types, ShortType(cp.Type))
	}
	slices.Sort(types)
	want := []string{"long-running@1", "network-policy@2", "sbx@1", "volume@1"}
	if !slices.Equal(slices.Compact(types), want) {
		t.Errorf("composed types %v, want %v", types, want)
	}
	if strings.Contains(string(c.LockJSON), "port@1") || strings.Contains(string(c.LockJSON), "kvm@1") {
		t.Errorf("the lock has a skipped type: %s", c.LockJSON)
	}
	if !strings.HasPrefix(c.Tag(), "sandbox-kit-assembled:") {
		t.Errorf("Tag = %q", c.Tag())
	}
	if len(c.Lock.Kits) != 2 || c.Lock.Kits[0].Reference != agentRef {
		t.Errorf("lock kits %+v", c.Lock.Kits)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, s := range []fetch.Stage{fetch.StageLoad, fetch.StageCompose, fetch.StageResolve} {
		if !slices.Contains(stages, s) {
			t.Errorf("no progress for stage %v (got %v)", s, stages)
		}
	}
}

func TestComposeDefaultSelector(t *testing.T) {
	withClaims(t, testClaims...)
	c, err := Compose(context.Background(), agentRefs(), ComposeOptions{Source: newTestSource(t)})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Rejected) != 0 {
		t.Errorf("Rejected = %v", c.Rejected)
	}
	// The port is claimed and not turned off, so only the group is
	// skipped.
	for _, s := range c.Selections {
		if s.Reference == agentRef {
			if got := recordPaths(s.Skipped); !slices.Equal(got, []string{"capabilities[3]"}) {
				t.Errorf("skipped %v", got)
			}
		}
	}
}

// TestComposeClaimSnapshot checks that a claim after NewSelector does not
// change the selection of that selector.
func TestComposeClaimSnapshot(t *testing.T) {
	withClaims(t, testClaims...)
	sel, err := NewSelector(nil)
	if err != nil {
		t.Fatal(err)
	}
	Claim("kvm@1")
	c, err := Compose(context.Background(), agentRefs(), ComposeOptions{Source: newTestSource(t), Selector: sel})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range c.Selections {
		if s.Reference == agentRef && len(s.Skipped) != 1 {
			t.Errorf("skipped %v", recordPaths(s.Skipped))
		}
	}
	c, err = Compose(context.Background(), agentRefs(), ComposeOptions{Source: newTestSource(t)})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range c.Selections {
		if s.Reference == agentRef && len(s.Skipped) != 0 {
			t.Errorf("with kvm@1 claimed, skipped %v", recordPaths(s.Skipped))
		}
	}
}

func TestComposeUnsupported(t *testing.T) {
	withClaims(t, testClaims...)
	src := newMemSource()
	src.add(t, agentRef, kitSpec{desc: workload(
		capability("sbx@1", nil),
		capability("kvm@1", nil),
		group("gadgets", false, capability("example.com/gadget@2", map[string]any{"size": 1}), capability("long-running@1", nil)),
		optional("privileged@1", nil),
	)})
	_, err := Compose(context.Background(), []RefArgs{{Ref: agentRef}}, ComposeOptions{Source: src})
	// The error names each refused request: the type, the path and the
	// kit (SPEC-v3 §7.1).
	wantReason(t, err, ReasonCapabilityUnsupported, "does not support: example.com/gadget@2 (request capabilities[2].group.capabilities[0] of the kit "+agentRef+"), kvm@1 (request capabilities[1] of the kit "+agentRef+")")
	var e *Error
	if !errors.As(err, &e) || !slices.Equal(e.Types, []string{"example.com/gadget@2", "kvm@1"}) {
		t.Errorf("Types = %v", e.Types)
	}
	if strings.Contains(err.Error(), "privileged") {
		t.Errorf("the error names an optional type: %v", err)
	}
}

func TestComposeRejectRequired(t *testing.T) {
	withClaims(t, testClaims...)
	sel, err := NewSelector([]string{"com.docker.sandbox/volume@1", "port@1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Compose(context.Background(), agentRefs(), ComposeOptions{Source: newTestSource(t), Selector: sel})
	wantReason(t, err, ReasonInvalid, "cannot turn them off: volume@1 (request capabilities[")
	if !strings.Contains(err.Error(), " of the kit ") {
		t.Errorf("the error does not name the kit: %v", err)
	}
	if strings.Contains(err.Error(), "port@1") {
		t.Errorf("the error names an optional type: %v", err)
	}
}

func TestComposeLockDeterministic(t *testing.T) {
	withClaims(t, testClaims...)
	src := newTestSource(t)
	cache := mixin("cache", capability("volume@1", map[string]any{"path": "/cache", "size": "2g"}))
	cache.Requires = []string{"tools"}
	src.add(t, cacheRef, kitSpec{desc: cache})
	orders := [][]RefArgs{
		{{Ref: agentRef, Args: map[string]string{"token": secret}}, {Ref: toolsRef}, {Ref: cacheRef}},
		{{Ref: cacheRef}, {Ref: toolsRef}, {Ref: agentRef, Args: map[string]string{"token": secret}}},
		{{Ref: toolsRef}, {Ref: agentRef, Args: map[string]string{"token": secret}}, {Ref: cacheRef}},
	}
	var first []byte
	var tag string
	for i := 0; i < 2; i++ {
		for _, refs := range orders {
			c, err := Compose(context.Background(), refs, ComposeOptions{Source: src})
			if err != nil {
				t.Fatal(err)
			}
			if first == nil {
				first, tag = c.LockJSON, c.Tag()
				continue
			}
			if !bytes.Equal(c.LockJSON, first) {
				t.Errorf("lock differs:\n%s\n%s", c.LockJSON, first)
			}
			if c.Tag() != tag {
				t.Errorf("tag %s, want %s", c.Tag(), tag)
			}
		}
	}
	// The workload is first in the lock. The provider (tools) comes
	// before the kit that needs it (cache) in the kits of the graph.
	c, err := Compose(context.Background(), orders[1], ComposeOptions{Source: src})
	if err != nil {
		t.Fatal(err)
	}
	var locked, graph []string
	for _, k := range c.Lock.Kits {
		locked = append(locked, k.Reference)
	}
	for _, u := range c.Kits {
		graph = append(graph, u.Reference)
	}
	if locked[0] != agentRef {
		t.Errorf("lock order %v", locked)
	}
	if slices.Index(graph, toolsRef) > slices.Index(graph, cacheRef) {
		t.Errorf("graph order %v", graph)
	}
}

func TestComposePublishedSet(t *testing.T) {
	withClaims(t, testClaims...)
	src := newMemSource()
	set := []byte(`{"schemaVersion":"3","kind":"set","displayName":"A set","kits":[{"ref":"example.com/kits/agent:1"}]}`)
	src.add(t, agentRef, kitSpec{raw: set})
	_, err := Compose(context.Background(), []RefArgs{{Ref: agentRef}}, ComposeOptions{Source: src})
	wantReason(t, err, ReasonInvalid, "kind: set", "sandpit kit build")
}

func TestComposeErrors(t *testing.T) {
	withClaims(t, testClaims...)
	big := workload(capability("sbx@1", nil))
	big.Description = strings.Repeat("x", MaxDescriptorBytes)
	tests := []struct {
		name   string
		setup  func(t *testing.T, src *memSource)
		refs   []RefArgs
		o      ComposeOptions
		reason string
		parts  []string
	}{
		{name: "no refs", refs: nil, reason: ReasonInvalid},
		{name: "no source", refs: agentRefs(), o: ComposeOptions{Source: nil}, reason: ReasonInvalid, parts: []string{"no source"}},
		{name: "folder", refs: []RefArgs{{Ref: "./kit"}}, reason: ReasonInvalid, parts: []string{"sandpit kit build"}},
		{name: "duplicate", refs: []RefArgs{{Ref: toolsRef}, {Ref: "example.com/kits/tools:1"}}, reason: ReasonInvalid, parts: []string{"more than once"}},
		{name: "unknown kit", refs: []RefArgs{{Ref: "example.com/kits/none:1"}}, reason: ReasonInvalid},
		{name: "not a kit", setup: func(t *testing.T, src *memSource) {
			src.add(t, agentRef, kitSpec{raw: []byte{}})
		}, refs: []RefArgs{{Ref: agentRef}}, reason: ReasonInvalid, parts: []string{"not a kit"}},
		{name: "descriptor too large", setup: func(t *testing.T, src *memSource) {
			src.add(t, agentRef, kitSpec{desc: big})
		}, refs: []RefArgs{{Ref: agentRef}}, reason: ReasonTooLarge},
		{name: "two workloads", setup: func(t *testing.T, src *memSource) {
			src.add(t, agentRef, kitSpec{desc: workload(capability("sbx@1", nil))})
			other := workload(capability("sbx@1", nil))
			other.Provides = []string{"other@1.0.0"}
			src.add(t, toolsRef, kitSpec{desc: other})
		}, refs: []RefArgs{{Ref: agentRef}, {Ref: toolsRef}}, reason: ReasonInvalid},
		{name: "missing provider", setup: func(t *testing.T, src *memSource) {
			w := workload(capability("sbx@1", nil))
			w.Requires = []string{"python"}
			src.add(t, agentRef, kitSpec{desc: w})
		}, refs: []RefArgs{{Ref: agentRef}}, reason: ReasonInvalid},
		{name: "missing argument", setup: func(t *testing.T, src *memSource) {
			src.add(t, agentRef, kitSpec{desc: agentKit()})
		}, refs: []RefArgs{{Ref: agentRef}}, reason: ReasonInvalid},
		{name: "unknown argument", setup: func(t *testing.T, src *memSource) {
			src.add(t, agentRef, kitSpec{desc: agentKit()})
		}, refs: []RefArgs{{Ref: agentRef, Args: map[string]string{"token": secret, "other": secret}}}, reason: ReasonInvalid},
		{name: "argument pattern", setup: func(t *testing.T, src *memSource) {
			src.add(t, agentRef, kitSpec{desc: agentKit()})
		}, refs: []RefArgs{{Ref: agentRef, Args: map[string]string{"token": "NOT-" + secret}}}, reason: ReasonInvalid, parts: []string{`kit argument "token"`}},
		{name: "argument with quotes", setup: func(t *testing.T, src *memSource) {
			src.add(t, agentRef, kitSpec{desc: agentKit()})
		}, refs: []RefArgs{{Ref: agentRef, Args: map[string]string{"token": `"` + secret + "\n\""}}}, reason: ReasonInvalid, parts: []string{`kit argument "token"`}},
		{name: "relative working folder", setup: func(t *testing.T, src *memSource) {
			src.add(t, agentRef, kitSpec{desc: workload(capability("sbx@1", nil))})
		}, refs: []RefArgs{{Ref: agentRef}}, o: ComposeOptions{WorkingDir: "work"}, reason: ReasonInvalid},
		{name: "bad image environment", setup: func(t *testing.T, src *memSource) {
			src.add(t, agentRef, kitSpec{desc: workload(capability("sbx@1", nil)), env: []string{"NOEQUALS" + secret}})
		}, refs: []RefArgs{{Ref: agentRef}}, reason: ReasonInvalid},
		{name: "wrong digest", setup: func(t *testing.T, src *memSource) {
			b := buildKit(t, kitSpec{desc: workload(capability("sbx@1", nil))})
			b.stored.Digest = digest.FromString("other")
			src.put(agentRef, b)
		}, refs: []RefArgs{{Ref: agentRef}}, reason: ReasonInvalid, parts: []string{"digest"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := newMemSource()
			if tt.setup != nil {
				tt.setup(t, src)
			}
			o := tt.o
			if o.Source == nil && tt.name != "no source" {
				o.Source = src
			}
			_, err := Compose(context.Background(), tt.refs, o)
			wantReason(t, err, tt.reason, tt.parts...)
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error repeats an argument value: %v", err)
			}
		})
	}
}

func TestComposeContext(t *testing.T) {
	withClaims(t, testClaims...)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Compose(ctx, agentRefs(), ComposeOptions{Source: newTestSource(t)})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	src := &cancelSource{Source: newTestSource(t), cancel: cancel}
	_, err = Compose(ctx, agentRefs(), ComposeOptions{Source: src})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// cancelSource cancels the context at the first Stored call.
type cancelSource struct {
	Source
	cancel context.CancelFunc
}

func (c *cancelSource) Stored(ctx context.Context, ref string) (*Stored, error) {
	c.cancel()
	return nil, ctx.Err()
}

func TestComposeVerifyLayers(t *testing.T) {
	withClaims(t, testClaims...)
	src := newTestSource(t)
	c, err := Compose(context.Background(), agentRefs(), ComposeOptions{Source: src, VerifyLayers: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Kits) != 2 {
		t.Fatalf("%d kits", len(c.Kits))
	}
	src.mu.Lock()
	opened := 0
	for _, n := range src.opens {
		opened += n
	}
	src.mu.Unlock()
	if opened == 0 {
		t.Error("VerifyLayers read no blob")
	}

	t.Run("corrupt layer", func(t *testing.T) {
		src := newTestSource(t)
		b := buildKit(t, kitSpec{desc: toolsKit()})
		var m struct {
			Layers []struct {
				Digest digest.Digest `json:"digest"`
			} `json:"layers"`
		}
		if err := json.Unmarshal(b.stored.Manifest, &m); err != nil {
			t.Fatal(err)
		}
		data := b.blobs[m.Layers[0].Digest]
		bad := bytes.Clone(data)
		bad[len(bad)-5] ^= 0xff
		b.blobs[m.Layers[0].Digest] = bad
		src.put(toolsRef, b)
		_, err := Compose(context.Background(), agentRefs(), ComposeOptions{Source: src, VerifyLayers: true})
		wantReason(t, err, ReasonInvalid)
		// Without VerifyLayers, Compose reads no layer.
		if _, err := Compose(context.Background(), agentRefs(), ComposeOptions{Source: src}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("collision", func(t *testing.T) {
		src := newMemSource()
		src.add(t, agentRef, kitSpec{desc: agentKit(), files: map[string]string{"opt/same": "a"}})
		src.add(t, toolsRef, kitSpec{desc: toolsKit(), files: map[string]string{"opt/same": "b"}})
		_, err := Compose(context.Background(), agentRefs(), ComposeOptions{Source: src, VerifyLayers: true})
		wantReason(t, err, ReasonInvalid)
	})
}

func TestComposeLayerBudget(t *testing.T) {
	withClaims(t, testClaims...)
	b := &budget{}
	if err := b.add("a", MaxLayers, 1); err != nil {
		t.Fatal(err)
	}
	wantReason(t, b.add("b", 1, 1), ReasonTooLarge, "layers")
	b = &budget{}
	if err := b.add("a", 1, MaxCompositionBytes); err != nil {
		t.Fatal(err)
	}
	wantReason(t, b.add("b", 1, 1), ReasonTooLarge, "GiB")
	var none *budget
	if err := none.add("a", MaxLayers+1, 1); err != nil {
		t.Fatal(err)
	}
}

func TestComposeWarnings(t *testing.T) {
	withClaims(t, testClaims...)
	w := workload(capability("sbx@1", nil))
	w.Description = strings.Repeat("y", WarnDescriptorBytes+1)
	src := newMemSource()
	src.add(t, agentRef, kitSpec{desc: w})
	c, err := Compose(context.Background(), []RefArgs{{Ref: agentRef}}, ComposeOptions{Source: src})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range c.Warnings {
		if strings.Contains(w, "advisory limit") {
			found = true
		}
	}
	if !found {
		t.Errorf("Warnings = %v", c.Warnings)
	}
}

func TestComposeErrorRedaction(t *testing.T) {
	err := composeError(errors.New("bad value "+secret+"\nnext"), &refusals{}, []string{secret, "abc"})
	wantReason(t, err, ReasonInvalid, "bad value <value> next")
	if strings.Contains(err.Error(), secret) {
		t.Errorf("error %q", err)
	}
	err = composeError(errors.New("assembly inventory exceeds the entry limit"), &refusals{}, nil)
	wantReason(t, err, ReasonTooLarge)
	err = composeError(spec.ErrDescriptorTooLarge, &refusals{}, nil)
	wantReason(t, err, ReasonTooLarge)
	err = composeError(fetch.ErrNotAKit, &refusals{}, nil)
	wantReason(t, err, ReasonInvalid)
}

func TestComposeTooManyLayers(t *testing.T) {
	withClaims(t, testClaims...)
	src := newMemSource()
	src.add(t, agentRef, kitSpec{desc: workload(capability("sbx@1", nil)), copies: MaxKitLayers})
	refs := []RefArgs{{Ref: agentRef}}
	for _, name := range []string{"one", "two", "three"} {
		ref := "example.com/kits/" + name + ":1"
		src.add(t, ref, kitSpec{desc: mixin(name), copies: MaxKitLayers})
		refs = append(refs, RefArgs{Ref: ref})
	}
	// Three kits are in the limit.
	if _, err := Compose(context.Background(), refs[:3], ComposeOptions{Source: src}); err != nil {
		t.Fatal(err)
	}
	_, err := Compose(context.Background(), refs, ComposeOptions{Source: src})
	wantReason(t, err, ReasonTooLarge, "layers")
}

func TestComposeLayouts(t *testing.T) {
	withClaims(t, testClaims...)
	ctx := context.Background()
	w := layoutRef(t, "workload", "1.0")
	m := layoutRef(t, "mixin", "2.0")
	c, err := Compose(ctx, []RefArgs{{Ref: w, Args: map[string]string{"token": secret}}, {Ref: m}},
		ComposeOptions{Source: NewLayoutSource(), VerifyLayers: true})
	if err != nil {
		t.Fatal(err)
	}
	images := map[string]string{}
	for _, u := range c.Kits {
		images[u.Reference] = u.Image
	}
	if images[w] != w || images[m] != m {
		t.Errorf("images %v", images)
	}
	for _, s := range c.Selections {
		if s.Reference == w {
			if got := recordPaths(s.Skipped); !slices.Equal(got, []string{"capabilities[3]"}) {
				t.Errorf("skipped %v", got)
			}
		}
	}
	_, err = Compose(ctx, []RefArgs{{Ref: layoutRef(t, "set", "1.0")}}, ComposeOptions{Source: NewLayoutSource()})
	wantReason(t, err, ReasonInvalid, "kind: set")
	_, err = Compose(ctx, []RefArgs{{Ref: layoutRef(t, "mixin", "")}}, ComposeOptions{Source: NewLayoutSource()})
	wantReason(t, err, ReasonInvalid, "give a tag")
}

// lifecycle returns a lifecycle@1 request with n install hooks and m files.
func lifecycle(n, m int, content string) spec.Capability {
	var install, files []any
	for i := range n {
		install = append(install, map[string]any{"command": []any{"true", fmt.Sprint(i)}})
	}
	for i := range m {
		files = append(files, map[string]any{"path": fmt.Sprintf("/etc/kit/f%d", i), "content": content})
	}
	config := map[string]any{}
	if len(install) > 0 {
		config["install"] = install
	}
	if len(files) > 0 {
		config["files"] = files
	}
	return capability("lifecycle@1", config)
}

func TestComposeLifecycleLimits(t *testing.T) {
	withClaims(t, testClaims...)
	for _, tc := range []struct {
		name   string
		cap    spec.Capability
		reason string
		part   string
	}{
		{name: "in the limits", cap: lifecycle(MaxHooks, MaxFiles, "x")},
		{name: "too many hooks", cap: lifecycle(MaxHooks+1, 1, "x"), reason: ReasonTooLarge, part: "hooks"},
		{name: "too many files", cap: lifecycle(1, MaxFiles+1, "x"), reason: ReasonTooLarge, part: "lifecycle files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := newMemSource()
			src.add(t, agentRef, kitSpec{desc: workload(capability("sbx@1", nil), tc.cap)})
			c, err := Compose(context.Background(), []RefArgs{{Ref: agentRef}}, ComposeOptions{Source: src})
			if tc.reason == "" {
				if err != nil {
					t.Fatal(err)
				}
				// A restore checks the same limits.
				s, err := c.State()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Restore(); err != nil {
					t.Fatal(err)
				}
				return
			}
			wantReason(t, err, tc.reason, tc.part)
		})
	}
	// A file can grow past the limit only through argument values, so
	// check the content limit on a composed descriptor.
	d := workload(lifecycle(1, 1, strings.Repeat("y", MaxFileBytes+1)))
	wantReason(t, checkLifecycle(d), ReasonTooLarge, "lifecycle file")
	if err := checkLifecycle(workload(group("g", true, lifecycle(MaxHooks+1, 0, "")))); reasonOf(err) != ReasonTooLarge {
		t.Errorf("a lifecycle request in a group: %v", err)
	}
	if err := checkLifecycle(nil); err != nil {
		t.Error(err)
	}
}

// TestComposeCredentialTargets checks the targets of the credentials in
// the surface of a composition: each host that gets the value of a
// credential, in the list of each phase of the request. A kit state whose
// surface does not have a target cannot be restored.
func TestComposeCredentialTargets(t *testing.T) {
	withClaims(t, planClaims...)
	src := newMemSource()
	src.add(t, agentRef, kitSpec{desc: workload(
		capability("sbx@1", nil),
		capability("network-policy@2", map[string]any{
			"install": map[string]any{"allow": []any{"dl.example.com", "api.example.com"}},
			"runtime": map[string]any{"allow": []any{"dl.example.com", "api.example.com"}},
		}),
		capability("credential@1", map[string]any{
			"service": "acme",
			"phase":   []any{"install", "runtime"},
			"apiKey": map[string]any{"inject": []any{
				map[string]any{"domain": "dl.example.com", "header": "X-Key"},
				map[string]any{"domain": "api.example.com", "scheme": "basic", "username": "u"},
			}},
		}),
		capability("credential@1", map[string]any{
			"service": "named",
			"phase":   "runtime",
			"apiKey":  map[string]any{"name": "NAMED_TOKEN"},
		}),
	)})
	c := composeKits(t, src, []RefArgs{{Ref: agentRef}})
	both := []string{"acme", "acme -> api.example.com", "acme -> dl.example.com"}
	if got := c.Surface.CredentialsInstall; !slices.Equal(got, both) {
		t.Errorf("install credentials %q, want %q", got, both)
	}
	// A credential with no inject rule and no oauth form sends its value
	// to no host, so it has no target.
	if got, want := c.Surface.CredentialsRuntime, append(slices.Clone(both), "named"); !slices.Equal(got, want) {
		t.Errorf("runtime credentials %q, want %q", got, want)
	}
	if got := CredentialTargets(spec.Credential{Service: "named", APIKey: &spec.APIKey{Name: "NAMED_TOKEN"}}); got != nil {
		t.Errorf("targets of a credential with no host %q", got)
	}

	s, err := c.State()
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Restore()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Surface.CredentialsInstall, both) {
		t.Errorf("restored install credentials %q", r.Surface.CredentialsInstall)
	}
	// A state from the surface of the library alone has the services but
	// not the targets.
	s.Surface = spec.SurfaceOf(c.Descriptor)
	if _, err := s.Restore(); reasonOf(err) != ReasonInvalid {
		t.Errorf("restore of a surface with no targets: %v", err)
	}
}

// TestRefusalPlaces checks the names of refused requests: the cleaned
// path and reference, the limit, and the types that no place names.
func TestRefusalPlaces(t *testing.T) {
	if got := refusalPlace("com.docker.sandbox/volume@1", spec.SelectionTarget{}); got != "volume@1" {
		t.Errorf("no target: %q", got)
	}
	got := refusalPlace("com.docker.sandbox/volume@1", spec.SelectionTarget{Reference: "k\x1b[31m:1", Path: "capabilities[0]"})
	if strings.ContainsRune(got, 0x1b) || !strings.HasPrefix(got, "volume@1 (request capabilities[0] of the kit ") {
		t.Errorf("place %q", got)
	}
	var r refusals
	for i := range maxRefusalPlaces + 4 {
		r.rejectedAt = appendPlace(r.rejectedAt, fmt.Sprintf("volume@1 (request capabilities[%02d])", i))
	}
	r.rejectedAt = appendPlace(r.rejectedAt, "volume@1 (request capabilities[00])")
	if len(r.rejectedAt) != maxRefusalPlaces {
		t.Errorf("%d places, want %d", len(r.rejectedAt), maxRefusalPlaces)
	}
	if got := r.places(false, []string{"port@1", "volume@1"}); !strings.HasPrefix(got, "volume@1 (request capabilities[00]), ") || !strings.HasSuffix(got, ", port@1") {
		t.Errorf("places %q", got)
	}
	if got := r.places(true, []string{"kvm@1"}); got != "kvm@1" {
		t.Errorf("unsupported places %q", got)
	}
}
