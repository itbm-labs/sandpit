package sandbox

import (
	"maps"
	"slices"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The first start of an agent.
//
// An agent asks questions at its first start, for example about the trust
// in the workspace folder. The setup adapter of the agent (agents.Setup)
// knows the files with the answers. startFiles adds them at each start of a
// sandbox, because some of the values depend on the placeholders of the
// sandbox. The guest agent writes only the values that the files do not
// have (guestproto.AgentFileRuleDefaults), so a value of the user stays.
// The setting agent_setup turns the files off for one agent or for all
// agents.

// setupFiles returns the setup files of the agent of a sandbox. launch is
// the start command of the agent, env is its environment, and login tells
// that the sandbox has an OAuth login for the agent. A helper sandbox, an
// agent with no setup adapter and an agent that the setting agent_setup
// turns off get no files.
func (m *manager) setupFiles(sb *Sandbox, launch []string, env map[string]string, login bool) []guestproto.AgentFile {
	if sb.Helper != nil || !m.settings().AgentSetupEnabled(sb.Agent) {
		return nil
	}
	ag, ok := agents.Lookup(sb.Agent)
	if !ok || ag.Setup == nil {
		return nil
	}
	info := agents.SetupInfo{
		Workdir: sb.Workdir,
		Command: slices.Clone(launch),
		Env:     maps.Clone(env),
		Login:   login,
	}
	if ag.OAuth != nil {
		key := keyPlaceholder(sb, ag.OAuth.Service)
		if key != "" && slices.Contains(slices.Collect(maps.Values(env)), key) {
			// The guest has the variable only when the service has a key.
			info.Key = key
		}
	}
	return guestAgentFiles(ag.SetupFiles(info))
}

// keyPlaceholder returns the placeholder of the built-in credential service
// in a sandbox, or "" when the sandbox does not bind the service.
func keyPlaceholder(sb *Sandbox, service string) string {
	if sb.Creds == nil {
		return ""
	}
	for _, b := range sb.Creds.Bindings {
		if !b.Custom && b.Service == service {
			return b.Placeholder
		}
	}
	return ""
}
