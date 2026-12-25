package credentials

import (
	"slices"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// ServicesForHost returns the names of the available services whose bound
// hosts have the host and the port, sorted by name.
func ServicesForHost(host string, port uint16) []string {
	var out []string
	for _, s := range Services() {
		if s.Available() && compiled[s.Name].matchHost(host, port) {
			out = append(out, s.Name)
		}
	}
	return out
}

// CustomForHost returns the custom secrets whose bound host is the host with
// the port, for a sandbox with the name: first the secrets of the scope of
// the sandbox, then the global ones, each sorted by name. custom can be nil.
func CustomForHost(custom CustomLookup, sandbox, host string, port uint16) []Custom {
	if custom == nil {
		return nil
	}
	var local, global []Custom
	for _, c := range custom.List() {
		cs, ok := compileCustom(c)
		if !ok || !cs.matchHost(host, port) {
			continue
		}
		switch {
		case c.Scope == secrets.ScopeGlobal:
			global = append(global, c)
		case c.Scope == sandbox && validSandboxScope(sandbox):
			local = append(local, c)
		}
	}
	sortCustom(local)
	sortCustom(global)
	return slices.Concat(local, global)
}
