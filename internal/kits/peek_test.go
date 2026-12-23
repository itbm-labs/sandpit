package kits

import (
	"context"
	"encoding/json"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// TestPeekWorkload checks the facts of the workload kit: sbx@1 as a
// request or as a member of a group, and the WORKDIR of the workload kit. PeekWorkload does not read a layer.
func TestPeekWorkload(t *testing.T) {
	ctx := context.Background()
	src := newMemSource()
	plain := src.add(t, agentRef, kitSpec{desc: workload(), files: map[string]string{"a": "x"}})
	src.add(t, "example.com/kits/sbx:1", kitSpec{desc: workload(capability("sbx@1", nil))})
	src.add(t, "example.com/kits/grouped:1", kitSpec{desc: workload(group("identity", true, capability("sbx@1", nil)))})
	src.add(t, cacheRef, kitSpec{desc: mixin("cache")})

	for _, tc := range []struct {
		name string
		refs []string
		sbx  bool
	}{
		{"no sbx", []string{agentRef, cacheRef}, false},
		{"request", []string{"example.com/kits/sbx:1"}, true},
		{"group member", []string{"example.com/kits/grouped:1"}, true},
		{"with a mixin", []string{"example.com/kits/sbx:1", cacheRef}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refs []RefArgs
			for _, r := range tc.refs {
				refs = append(refs, RefArgs{Ref: r})
			}
			w, err := PeekWorkload(ctx, refs, src)
			if err != nil {
				t.Fatal(err)
			}
			// buildKit gives each image config the WORKDIR /work.
			if w.Sbx != tc.sbx || w.WorkingDir != "/work" {
				t.Errorf("workload %+v; want sbx %v and WORKDIR /work", w, tc.sbx)
			}
		})
	}
	// Only a mixin: no workload kit, no WORKDIR.
	if w, err := PeekWorkload(ctx, []RefArgs{{Ref: cacheRef}}, src); err != nil || w.WorkingDir != "" || w.Sbx {
		t.Errorf("mixin only: %+v, %v", w, err)
	}
	var m ocispec.Manifest
	if err := json.Unmarshal(plain.stored.Manifest, &m); err != nil || len(m.Layers) == 0 {
		t.Fatalf("manifest: %v", err)
	}
	for _, l := range m.Layers {
		if n := src.opens[l.Digest]; n != 0 {
			t.Errorf("PeekWorkload read the layer %s %d times", l.Digest, n)
		}
	}
	if _, err := PeekWorkload(ctx, []RefArgs{{Ref: agentRef}}, nil); reasonOf(err) != ReasonInvalid {
		t.Errorf("no source: %v", err)
	}
	if _, err := PeekWorkload(ctx, []RefArgs{{Ref: "example.com/kits/missing:1"}}, src); err == nil {
		t.Error("a missing kit passed")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := PeekWorkload(cancelled, []RefArgs{{Ref: agentRef}}, src); err == nil {
		t.Error("a cancelled context passed")
	}
}
