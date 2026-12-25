package sandbox

import (
	"fmt"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// What a fork does not get from its source.
//
// The warnings of a fork name the ports, the secrets and the MCP servers
// that only its source has. The user can then add them to the fork. Each
// one that the fork gets goes away from ForkMissing and from the warnings.

// ForkMissing is what a fork does not have from its source.
type ForkMissing struct {
	Ports      []portfwd.Mapping `json:"ports,omitempty"`
	Secrets    []string          `json:"secrets,omitempty"`
	MCPServers []string          `json:"mcp_servers,omitempty"`
}

func (f *ForkMissing) clone() *ForkMissing {
	if f == nil {
		return nil
	}
	return &ForkMissing{Ports: slices.Clone(f.Ports), Secrets: slices.Clone(f.Secrets), MCPServers: slices.Clone(f.MCPServers)}
}

// The start of each warning of ForkMissing.
const (
	forkNoPorts   = "The fork does not publish the ports of sandbox "
	forkNoSecrets = "The fork does not have the secrets that only sandbox "
	forkNoServers = "The fork does not have the MCP servers that only sandbox "
)

// setForkMissing sets ForkMissing of the fork sb, and changes its warnings.
func (sb *Sandbox) setForkMissing(f *ForkMissing) {
	// A new list, so that a snapshot of before does not change.
	list := slices.DeleteFunc(slices.Clone(sb.Warnings), func(w string) bool {
		return strings.HasPrefix(w, forkNoPorts) || strings.HasPrefix(w, forkNoSecrets) || strings.HasPrefix(w, forkNoServers)
	})
	source := ""
	if sb.ForkedFrom != nil {
		source = sb.ForkedFrom.Name
	}
	if len(f.Ports) > 0 {
		var ports []string
		for _, p := range f.Ports {
			ports = append(ports, p.HostAddr().String())
		}
		list = append(list, fmt.Sprintf(forkNoPorts+"%s: %s. Publish a port with: sandpit port publish %s PORT", source, listNames(ports), sb.Name))
	}
	if len(f.Secrets) > 0 {
		list = append(list, fmt.Sprintf(forkNoSecrets+"%s has: %s. Set a secret with: sandpit secret set NAME --sandbox %s", source, listNames(f.Secrets), sb.Name))
	}
	if len(f.MCPServers) > 0 {
		list = append(list, fmt.Sprintf(forkNoServers+"%s has: %s. Add a server with: sandpit mcp add NAME --sandbox %s", source, listNames(f.MCPServers), sb.Name))
	}
	sb.Warnings, sb.ForkMissing = list, f
	if len(f.Ports)+len(f.Secrets)+len(f.MCPServers) == 0 {
		sb.ForkMissing = nil
	}
}

// forkGotPort drops the port of the guest that a fork publishes now.
func (m *manager) forkGotPort(e *entry, p portfwd.Mapping) {
	m.dropForkMissing(e, func(f *ForkMissing) {
		f.Ports = slices.DeleteFunc(f.Ports, func(o portfwd.Mapping) bool {
			o.HostIP = p.HostIP // each address of the host is good
			return o.SameGuest(p)
		})
	})
}

// forksGotSecret drops the secrets that forks have after a change of the
// secrets of a scope.
func (m *manager) forksGotSecret(scope string) {
	if m.sec == nil {
		return
	}
	var have []string // the names of the scope
	for _, e := range m.forksWithout(scope, func(f *ForkMissing) bool { return len(f.Secrets) > 0 }) {
		if have == nil {
			list, err := m.sec.List()
			if err != nil {
				m.log.Warn("cannot list the secrets, so a fork keeps its warnings", "err", cleanText(err.Error(), maxErrText))
				return
			}
			have = []string{}
			for _, en := range list {
				if en.Scope == scope {
					have = append(have, en.Name)
				}
			}
		}
		m.dropForkMissing(e, func(f *ForkMissing) {
			f.Secrets = slices.DeleteFunc(f.Secrets, func(n string) bool { return slices.Contains(have, n) })
		})
	}
}

// forksGotServer does the same for the MCP servers.
func (m *manager) forksGotServer(scope string) {
	if m.mcpServerNames == nil {
		return
	}
	for _, e := range m.forksWithout(scope, func(f *ForkMissing) bool { return len(f.MCPServers) > 0 }) {
		have := m.mcpServerNames(scope)
		m.dropForkMissing(e, func(f *ForkMissing) {
			f.MCPServers = slices.DeleteFunc(f.MCPServers, func(n string) bool { return slices.Contains(have, n) })
		})
	}
}

// forksWithout returns the forks that use the scope and that miss something.
func (m *manager) forksWithout(scope string, missing func(*ForkMissing) bool) []*entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*entry
	for _, e := range m.byID {
		if f := e.sb.ForkMissing; !e.gone && f != nil && missing(f) && (scope == secrets.ScopeGlobal || scope == e.sb.Name) {
			out = append(out, e)
		}
	}
	return out
}

// dropForkMissing changes ForkMissing of a fork with drop, and saves it when
// it is not the same any more.
func (m *manager) dropForkMissing(e *entry, drop func(*ForkMissing)) {
	m.mu.Lock()
	old := e.sb.ForkMissing
	if old == nil || e.gone {
		m.mu.Unlock()
		return
	}
	f := old.clone()
	drop(f)
	changed := len(f.Ports) != len(old.Ports) || len(f.Secrets) != len(old.Secrets) || len(f.MCPServers) != len(old.MCPServers)
	if changed {
		e.sb.setForkMissing(f)
	}
	name := e.sb.Name
	m.mu.Unlock()
	if !changed {
		return
	}
	if err := m.save(e); err != nil {
		m.log.Warn("cannot save the warnings of a fork", "sandbox", name, "err", cleanText(err.Error(), maxErrText))
	}
}
