package kits

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
)

func TestClaims(t *testing.T) {
	withClaims(t)
	if got := Claimed(); len(got) != 0 {
		t.Fatalf("Claimed() = %v, want none", got)
	}
	Claim("volume@1")
	Claim(Namespace + "/sbx@1")
	Claim("example.com/gadget@2")
	Claim("volume@1")
	want := []string{"example.com/gadget@2", "sbx@1", "volume@1"}
	if got := Claimed(); !slices.Equal(got, want) {
		t.Fatalf("Claimed() = %v, want %v", got, want)
	}
	if !IsClaimed(Namespace+"/volume@1") || !IsClaimed("sbx@1") || IsClaimed("volume@2") || IsClaimed("not a type") {
		t.Fatal("IsClaimed gives a wrong answer")
	}
	got := Unsupported([]string{"volume@1", Namespace + "/kvm@1", "gpu@1", "kvm@1", "BAD"})
	if want := []string{"BAD", "gpu@1", "kvm@1"}; !slices.Equal(got, want) {
		t.Fatalf("Unsupported = %v, want %v", got, want)
	}
	if got := Unsupported([]string{"bad\x1b[2Jtype\u202e"}); len(got) != 1 || !plainText(got[0]) {
		t.Fatalf("Unsupported of a type with control characters = %q", got)
	}
	if got := Unsupported(nil); len(got) != 0 {
		t.Fatalf("Unsupported(nil) = %v", got)
	}
}

func TestClaimPanics(t *testing.T) {
	withClaims(t)
	for _, bad := range []string{"", "volume", "Volume@1", "volume@0", "a/b/c@1", "x@1@2", "/volume@1"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Claim(%q) did not panic", bad)
				}
			}()
			Claim(bad)
		}()
	}
}

func TestTypeForms(t *testing.T) {
	if got, err := FullType("volume@1"); err != nil || got != Namespace+"/volume@1" {
		t.Fatalf("FullType = %q, %v", got, err)
	}
	if got, err := FullType("example.com/x@3"); err != nil || got != "example.com/x@3" {
		t.Fatalf("FullType = %q, %v", got, err)
	}
	if _, err := FullType(strings.Repeat("a", 300) + "@1"); err == nil {
		t.Fatal("FullType accepts a long type")
	}
	if got := ShortType(Namespace + "/volume@1"); got != "volume@1" {
		t.Fatalf("ShortType = %q", got)
	}
	if got := ShortType("example.com/x@3"); got != "example.com/x@3" {
		t.Fatalf("ShortType = %q", got)
	}
}

func TestRequiredTypes(t *testing.T) {
	d := workload(
		capability("sbx@1", nil),
		optional("port@1", map[string]any{"container": 8080}),
		group("cache", true, capability("volume@1", map[string]any{"path": "/cache"})),
		group("gpu", false, capability("kvm@1", nil), capability("resources@1", map[string]any{"cpus": 2})),
		capability("sbx@1", nil),
	)
	want := []string{Namespace + "/kvm@1", Namespace + "/resources@1", Namespace + "/sbx@1"}
	if got := RequiredTypes(d); !slices.Equal(got, want) {
		t.Fatalf("RequiredTypes = %v, want %v", got, want)
	}
	if RequiredTypes(nil) != nil {
		t.Fatal("RequiredTypes(nil) is not nil")
	}
}

func TestSelector(t *testing.T) {
	withClaims(t, "sbx@1", "volume@1", "port@1")
	if _, err := NewSelector([]string{"not a type"}); err == nil {
		t.Fatal("NewSelector accepts a bad type")
	}
	if _, err := NewSelector(make([]string, MaxRejects+1)); err == nil {
		t.Fatal("NewSelector accepts too many types")
	}
	sel, err := NewSelector([]string{" port@1 ", Namespace + "/volume@1"})
	if err != nil {
		t.Fatal(err)
	}
	// A later claim does not change a Selector that exists.
	Claim("kvm@1")
	if got := sel.Rejected(); !slices.Equal(got, []string{"port@1", "volume@1"}) {
		t.Fatalf("Rejected = %v", got)
	}
	ctx := context.Background()
	for typ, want := range map[string]spec.CapabilityDecision{
		"sbx@1":    {Accepted: true},
		"port@1":   {Message: msgRejected + "port@1"},
		"volume@1": {Message: msgRejected + "volume@1"},
		"kvm@1":    {Message: msgUnsupported + "kvm@1"},
		"x.io/y@1": {Message: msgUnsupported + "x.io/y@1"},
	} {
		got := sel.Select(ctx, spec.SelectionTarget{}, spec.Descriptor{}, capability(typ, nil))
		if got != want {
			t.Errorf("Select(%s) = %+v, want %+v", typ, got, want)
		}
	}
}

func TestRequiredPath(t *testing.T) {
	d := *workload(
		capability("sbx@1", nil),
		optional("port@1", nil),
		group("g", true, capability("volume@1", nil)),
		group("h", false, capability("volume@1", nil)),
	)
	for path, want := range map[string]bool{
		"capabilities[0]":                       true,
		"capabilities[1]":                       false,
		"capabilities[2].group.capabilities[0]": false,
		"capabilities[3].group.capabilities[0]": true,
		"capabilities[9]":                       true,
		"capabilities[-1]":                      true,
		"capabilities[x]":                       true,
		"capabilities[1":                        true,
		"other":                                 true,
	} {
		if got := required(d, path); got != want {
			t.Errorf("required(%q) = %v, want %v", path, got, want)
		}
	}
}
