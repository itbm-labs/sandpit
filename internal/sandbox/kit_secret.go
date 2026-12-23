package sandbox

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Kit-only secrets.
//
// A kit credential (credential@1) reads its value from the secret store
// with the name of its service: the scope of the sandbox first, then the
// global scope. A service that is not a built-in credential service has
// no custom definition. The server then lets "sandpit secret set NAME"
// store the value with no definition, when a kit credential uses NAME.
// Such a value has no host and no guest variable. Only the kit credential
// with this name sends it, to the hosts of the kit credential.

// KitCredentialUses tells whether a kit credential uses the secret name in
// scope. scope is secrets.ScopeGlobal or the name of a sandbox. For a
// sandbox, it looks at the approved kits of that sandbox. For the global
// scope, it looks at the approved kits of each sandbox and at the kits on
// the host.
func (m *Manager) KitCredentialUses(ctx context.Context, scope, name string) bool {
	return m.impl.kitCredentialUses(ctx, scope, name)
}

func (m *manager) kitCredentialUses(ctx context.Context, scope, name string) bool {
	if name == "" || scope == "" {
		return false
	}
	global := scope == secrets.ScopeGlobal
	m.mu.Lock()
	found := false
	for _, e := range m.byID {
		if e.gone || e.kit == nil || (!global && e.sb.Name != scope) {
			continue
		}
		if surfaceHasCredential(e.kit.Surface, name) {
			found = true
			break
		}
	}
	m.mu.Unlock()
	if found || !global {
		return found
	}
	return m.storedKitUses(ctx, name)
}

// surfaceHasCredential tells whether the approved surface s has the
// credential service name in a phase.
func surfaceHasCredential(s spec.Surface, name string) bool {
	return slices.Contains(s.CredentialsInstall, name) || slices.Contains(s.CredentialsRuntime, name)
}

// storedKitUses tells whether a kit on the host asks for the credential
// service name, also as an optional request or as the member of a group.
// A kit whose descriptor cannot be read does not count.
func (m *manager) storedKitUses(ctx context.Context, name string) bool {
	src := m.kitSource()
	if src == nil {
		return false
	}
	for _, t := range m.tpl.Kits() {
		if ctx.Err() != nil {
			return false
		}
		if len(t.Refs) == 0 {
			continue
		}
		st, err := src.Stored(ctx, t.Refs[0])
		if err != nil || st == nil {
			continue
		}
		if descriptorHasCredential(descriptorOf(st), name) {
			return true
		}
	}
	return false
}

// descriptorHasCredential tells whether the descriptor annotation raw asks
// for the credential service name. A descriptor that is too large or not
// valid gives false.
func descriptorHasCredential(raw []byte, name string) bool {
	if len(raw) == 0 || len(raw) > kits.MaxDescriptorBytes {
		return false
	}
	var d spec.Descriptor
	if json.Unmarshal(raw, &d) != nil {
		return false
	}
	creds, err := spec.CredentialsOf(spec.DeclaredCapabilities(d.Capabilities))
	if err != nil {
		return false
	}
	return slices.ContainsFunc(creds, func(c spec.CredentialCapability) bool { return c.Service == name })
}
