package sandbox

import (
	"context"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/backend"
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
//
//   - A file in the workspace or in a mount of the host gets no answer. The
//     answers are for the sandbox only: on the host, the agent must ask for
//     the trust in a folder again. The sandbox gets a warning.
//   - A kit sandbox gets the files after the files and the hooks of its kits
//     (runKitPhases), and before the agent starts. A kit file that does not
//     replace a file would else stay out.

// setupFiles returns the setup files of the agent of a sandbox. launch is
// the start command of the agent, env is its environment, and login tells
// that the sandbox has an OAuth login for the agent. A helper sandbox, an
// agent with no setup adapter and an agent that the setting agent_setup
// turns off get no files. left are the files that setupFiles leaves out,
// because they are in a folder of the host.
func (m *manager) setupFiles(sb *Sandbox, launch []string, env map[string]string, login bool) (files []guestproto.AgentFile, left []string) {
	if sb.Helper != nil || !m.settings().AgentSetupEnabled(sb.Agent) {
		return nil, nil
	}
	ag, ok := agents.Lookup(sb.Agent)
	if !ok || ag.Setup == nil {
		return nil, nil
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
	_, home, _, _ := m.agentIdentity(sb)
	for _, f := range guestAgentFiles(ag.SetupFiles(info)) {
		if setupInHostFolder(sb, home, f.Path) {
			left = append(left, "~/"+f.Path)
			continue
		}
		files = append(files, f)
	}
	return files, left
}

// setupInHostFolder tells if the file rel of the home folder is in a folder of
// the host.
func setupInHostFolder(sb *Sandbox, home, rel string) bool {
	if inHostFolder(sb, path.Join(home, rel)) {
		return true
	}
	if !hasWorkloadKit(sb) {
		return false
	}
	// The kits can run the agent as a user of their image, and only the guest
	// knows the home folder of that user. So a mount such as
	// /home/node/.claude counts too.
	for p := rel; p != "."; p = path.Dir(p) {
		if slices.ContainsFunc(sb.Mounts, func(mt backend.Mount) bool { return strings.HasSuffix(mt.Destination, "/"+p) }) {
			return true
		}
	}
	return false
}

// setupPrefix starts the warning about the setup files.
const setupPrefix = "The first start of the agent: "

// setSetupWarning replaces the warning about the setup files that the sandbox
// does not get.
func (m *manager) setSetupWarning(e *entry, left []string) {
	var notes []string
	if len(left) > 0 {
		notes = []string{"Sandpit does not write its answers to " + strings.Join(left, " and ") +
			", because it writes no answers to a folder of the host. The agent can ask its first questions"}
	}
	m.replaceWarnings(e, setupPrefix, notes)
}

// sendKitSetup gives the setup files to a kit sandbox whose kits started. An
// error goes to the log: the agent then asks its first questions.
func (m *manager) sendKitSetup(ctx context.Context, rt *runtime, kr *kitRun) {
	if err := m.sendFiles(ctx, rt, kr.sb, kr.setup); err != nil {
		m.log.Warn(noSetupFiles, "sandbox", kr.sb.Name, "err", cleanText(err.Error(), maxErrText))
	}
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
