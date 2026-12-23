package sandbox

import (
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// TestKitCredentialUses checks the secret names that a kit credential
// uses, in the scope of a sandbox and in the global scope.
func TestKitCredentialUses(t *testing.T) {
	te := newTestEnv(t, withKitGrants)

	// A kit on the host that no sandbox uses. Its credential is optional.
	pulled := writeRuntimeKitLayout(t, nil, credNetCap(t), credCap(t, true, spec.Credential{
		Service: "pulled-svc", Phase: spec.Phases{"runtime"},
		APIKey: &spec.APIKey{Name: "PULLED_TOKEN", Inject: []spec.Inject{{Domain: "up.example.com", Header: "X-Pulled"}}},
	}))
	if o := te.wait(mustStart(t)(te.m.PullKit(bg, pulled))); o.State != OpSucceeded {
		t.Fatalf("pull: %+v", o.Err)
	}

	ref := writeRuntimeKitLayout(t, nil, credKitCaps(t)...)
	grantKit(te, ref)
	te.create(CreateRequest{Agent: "shell", Name: "credbox", Kits: []kits.RefArgs{{Ref: ref}}})
	te.create(CreateRequest{Agent: "shell", Name: "plainbox"})

	tests := []struct {
		scope, name string
		want        bool
	}{
		{"credbox", "acme-install", true},
		{"credbox", "acme-run", true},
		{"credbox", "acme-opt", true},
		{"credbox", "pulled-svc", false},
		{"credbox", "nosuch", false},
		{"credbox", "", false},
		{"plainbox", "acme-run", false},
		{"nobox", "acme-run", false},
		{secrets.ScopeGlobal, "acme-run", true},
		{secrets.ScopeGlobal, "pulled-svc", true},
		{secrets.ScopeGlobal, "nosuch", false},
		{"", "acme-run", false},
	}
	for _, tt := range tests {
		if got := te.m.KitCredentialUses(bg, tt.scope, tt.name); got != tt.want {
			t.Errorf("KitCredentialUses(%q, %q) = %v, want %v", tt.scope, tt.name, got, tt.want)
		}
	}

	// A removed sandbox does not count.
	te.wait(mustStart(t)(te.m.Remove(bg, "credbox", true)))
	if te.m.KitCredentialUses(bg, "credbox", "acme-run") {
		t.Error("the kit credential of a removed sandbox counts")
	}
}

// TestDescriptorHasCredential checks the descriptor reader for kits on the
// host.
func TestDescriptorHasCredential(t *testing.T) {
	raw := testKitDescriptor(t, "Kit", credNetCap(t), credCap(t, false, spec.Credential{
		Service: "acme", Phase: spec.Phases{"runtime"},
		APIKey: &spec.APIKey{Name: "ACME_TOKEN", Inject: []spec.Inject{{Domain: "api.example.com", Header: "X-Key"}}},
	}))
	for _, tt := range []struct {
		raw  string
		name string
		want bool
	}{
		{raw, "acme", true},
		{raw, "other", false},
		{"", "acme", false},
		{"{not json", "acme", false},
		{`{"capabilities":[{"type":"credential@1","config":"no object"}]}`, "acme", false},
		{raw + strings.Repeat(" ", kits.MaxDescriptorBytes), "acme", false},
	} {
		if got := descriptorHasCredential([]byte(tt.raw), tt.name); got != tt.want {
			t.Errorf("descriptorHasCredential(%.40q, %q) = %v, want %v", tt.raw, tt.name, got, tt.want)
		}
	}
}
