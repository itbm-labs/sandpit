package orgpolicy

import (
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/signing"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
)

// DefaultCapabilityNamespace is the namespace of a kit capability type
// that does not give one. "docker-auth@1" is
// "com.docker.sandbox/docker-auth@1".
const DefaultCapabilityNamespace = "com.docker.sandbox"

// Constraints are the limits that the organisation policy puts on the
// settings and the requests of the user. The sandbox manager, the server,
// the secret store, the kit code and the event sinks read them.
//
// A nil *Constraints means that there is no organisation policy: each
// method allows all. A Constraints with Closed set comes from a bundle
// that is not valid or that expired: each method refuses all, so that the
// daemon fails closed.
type Constraints struct {
	// Closed is not empty when the bundle is not valid or expired. It
	// tells why. Each Allowed method then returns false.
	Closed string
	// Backends are the backends that sandboxes can use. Empty means all.
	Backends []string
	// WorkspaceModes are the workspace modes that sandboxes can use.
	// Empty means all.
	WorkspaceModes []string
	// SSHAgent, BrowserShim, Docker, Plugins, ImportEnv and
	// MirrorHostCredentials are the switches of the document.
	SSHAgent              Switch
	BrowserShim           Switch
	Docker                Switch
	Plugins               Switch
	ImportEnv             Switch
	MirrorHostCredentials Switch
	// Display is the sandboxes.display switch of the document.
	Display Switch
	// Helpers are the credential helpers that secrets can use. Empty
	// means all.
	Helpers []string
	// KitsAllowed are the patterns of the kit references that sandboxes
	// can use. Empty means all, unless NoKits is true.
	KitsAllowed []string
	// NoKits is true when the document does not allow kits
	// (kits.allowed: false).
	NoKits bool
	// DeniedKitCapabilities are the kit capability types that sandboxes
	// cannot use.
	DeniedKitCapabilities []string
	// Sinks are the event sinks of the organisation.
	Sinks []config.EventSink
	// Signatures are the signature rules of the organisation for the images
	// of kits and templates.
	Signatures []signing.Rule
}

// Constraints returns the limits of a valid bundle. The lists are copies.
func (b *Bundle) Constraints() *Constraints {
	if b == nil {
		return nil
	}
	d := &b.Doc
	return &Constraints{
		Backends:              slices.Clone(d.Sandboxes.Backends),
		WorkspaceModes:        slices.Clone(d.Sandboxes.WorkspaceModes),
		SSHAgent:              d.Sandboxes.SSHAgent,
		BrowserShim:           d.Sandboxes.BrowserShim,
		Docker:                d.Sandboxes.Docker,
		Plugins:               d.Sandboxes.Plugins,
		Display:               d.Sandboxes.Display,
		ImportEnv:             d.Secrets.ImportEnv,
		MirrorHostCredentials: d.Mirror.HostCredentials,
		Helpers:               slices.Clone(d.Secrets.Helpers),
		KitsAllowed:           slices.Clone(d.Kits.Allowed),
		NoKits:                d.Kits.DenyAll,
		DeniedKitCapabilities: slices.Clone(d.Kits.DeniedCapabilities),
		Sinks:                 slices.Clone(d.EventSinks),
		Signatures:            slices.Clone(d.Signatures),
	}
}

// ConstraintsFor returns the limits for a state of the organisation
// policy: nil for StateNone, the limits of the bundle for StateActive, and
// limits that refuse all (Closed set) for StateInvalid and StateExpired.
func ConstraintsFor(b *Bundle, st Status) *Constraints {
	switch st.State {
	case StateNone:
		return nil
	case StateActive:
		if b != nil {
			return b.Constraints()
		}
	}
	reason := st.Error
	if reason == "" {
		reason = "the organisation policy is not valid"
	}
	return &Constraints{Closed: reason}
}

// FailClosed tells if the bundle is not valid or expired. The daemon then
// refuses new sandboxes and all network traffic.
func (c *Constraints) FailClosed() bool { return c != nil && c.Closed != "" }

// BackendAllowed tells if a sandbox can use the backend name.
func (c *Constraints) BackendAllowed(name string) bool {
	return c.listAllows(c.backends(), name)
}

// WorkspaceModeAllowed tells if a sandbox can use the workspace mode.
func (c *Constraints) WorkspaceModeAllowed(mode string) bool {
	return c.listAllows(c.workspaceModes(), mode)
}

// HelperAllowed tells if a secret can use the credential helper name.
func (c *Constraints) HelperAllowed(name string) bool {
	return c.listAllows(c.helpers(), name)
}

// SSHAgentAllowed tells if a sandbox can use the SSH agent of the host.
func (c *Constraints) SSHAgentAllowed() bool { return c.switchAllows(c.sw().SSHAgent) }

// BrowserShimAllowed tells if a sandbox can get the browser shim.
func (c *Constraints) BrowserShimAllowed() bool { return c.switchAllows(c.sw().BrowserShim) }

// DockerAllowed tells if a sandbox can get a Docker engine.
func (c *Constraints) DockerAllowed() bool { return c.switchAllows(c.sw().Docker) }

// DisplayAllowed tells if a sandbox can have a display.
func (c *Constraints) DisplayAllowed() bool { return c.switchAllows(c.sw().Display) }

// PluginsAllowed tells if the daemon can use driver plug-ins.
func (c *Constraints) PluginsAllowed() bool { return c.switchAllows(c.sw().Plugins) }

// ImportEnvAllowed tells if the user can import secrets from environment
// variables.
func (c *Constraints) ImportEnvAllowed() bool { return c.switchAllows(c.sw().ImportEnv) }

// MirrorHostCredentialsAllowed tells if the registry mirror can use the
// registry credentials of the host.
func (c *Constraints) MirrorHostCredentialsAllowed() bool {
	return c.switchAllows(c.sw().MirrorHostCredentials)
}

// KitAllowed tells if a sandbox can use the kit with the reference ref.
// Give the reference in the form that the kit store uses, for example
// ghcr.io/acme/kits/node:1.2. With no patterns, each kit is allowed,
// unless NoKits is true.
//
// A pattern matches the whole reference. "*" matches any text in one
// part between "/" characters, and a part "**" matches any number of
// parts. A pattern with no tag and no digest also matches the reference
// with a tag or a digest: "ghcr.io/acme/node" matches
// "ghcr.io/acme/node:1.2" and "ghcr.io/acme/node@sha256:...".
func (c *Constraints) KitAllowed(ref string) bool {
	if c == nil {
		return true
	}
	if c.Closed != "" || c.NoKits || ref == "" {
		return false
	}
	if len(c.KitsAllowed) == 0 {
		return true
	}
	for _, p := range c.KitsAllowed {
		if MatchKitRef(p, ref) {
			return true
		}
	}
	return false
}

// KitCapabilityAllowed tells if a sandbox can use a kit capability of
// the type kind, for example "com.docker.sandbox/docker-auth@1". An entry
// of the denied list with no namespace is in DefaultCapabilityNamespace,
// and an entry with no version denies each version.
func (c *Constraints) KitCapabilityAllowed(kind string) bool {
	if c == nil {
		return true
	}
	if c.Closed != "" || kind == "" {
		return false
	}
	kns, kname, kver := splitCapability(kind)
	for _, d := range c.DeniedKitCapabilities {
		ns, name, ver := splitCapability(d)
		if ns == kns && name == kname && (ver == "" || ver == kver) {
			return false
		}
	}
	return true
}

// SinkNames returns the names of the event sinks of the organisation.
func (c *Constraints) SinkNames() []string {
	if c == nil {
		return nil
	}
	names := make([]string, 0, len(c.Sinks))
	for _, s := range c.Sinks {
		names = append(names, s.Name)
	}
	return names
}

// SignedImages returns the patterns of the images that need a signature.
func (c *Constraints) SignedImages() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, r := range c.Signatures {
		out = append(out, r.Images...)
	}
	return out
}

// noSwitches gives the switches of a nil receiver: all allowed.
var noSwitches Constraints

// sw returns c, or noSwitches when c is nil.
func (c *Constraints) sw() *Constraints {
	if c == nil {
		return &noSwitches
	}
	return c
}

func (c *Constraints) backends() []string {
	if c == nil {
		return nil
	}
	return c.Backends
}

func (c *Constraints) workspaceModes() []string {
	if c == nil {
		return nil
	}
	return c.WorkspaceModes
}

func (c *Constraints) helpers() []string {
	if c == nil {
		return nil
	}
	return c.Helpers
}

// listAllows tells if a list allows name: an empty list allows each name.
func (c *Constraints) listAllows(list []string, name string) bool {
	if c == nil {
		return true
	}
	if c.Closed != "" {
		return false
	}
	return len(list) == 0 || slices.Contains(list, name)
}

// switchAllows tells if a switch allows its feature.
func (c *Constraints) switchAllows(s Switch) bool {
	if c == nil {
		return true
	}
	return c.Closed == "" && s.Allowed()
}

// splitCapability splits a kit capability type into its namespace, name
// and version. The namespace is DefaultCapabilityNamespace when s has no
// "/", and the version is "" when s has no "@".
func splitCapability(s string) (ns, name, version string) {
	ns = DefaultCapabilityNamespace
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		ns, s = s[:i], s[i+1:]
	}
	name = s
	if i := strings.IndexByte(s, '@'); i >= 0 {
		name, version = s[:i], s[i+1:]
	}
	return ns, name, version
}

// MatchKitRef tells if the kit reference pattern matches ref. See
// Constraints.KitAllowed.
func MatchKitRef(pattern, ref string) bool {
	return imageref.Match(pattern, ref)
}
