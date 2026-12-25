package sandbox

import (
	"path"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The context of Sandpit for the agent.
//
// With the setting agent_context, each start puts a short section in the
// instruction file of the agent in the home folder of the guest
// (agents.Agent.ContextFile), for example ~/.claude/CLAUDE.md. The section
// tells the agent that it runs in a sandbox, how a policy block looks, what
// does not work, and how the user gets the files. The guest agent writes
// it (guest/agent/agentcontext.go) and keeps the other text of the file.
//
//   - The instruction files of the other agents get an item that removes
//     the section: a template that a user saved from a sandbox of another
//     agent can have a section with an old sandbox name. With the setting
//     off, the file of the agent gets such an item too.
//   - A file that is in the workspace or in a mount of the host gets no
//     item. Sandpit never writes this text to the host.
//   - A sandbox with a workload kit has no agent file of an adapter that
//     Sandpit can rely on. Its kits name the profile files (kit_context.go),
//     and the section of these files starts with the same text. With mixin
//     kits on an agent, the section of a kit replaces this section in a file
//     that both name.
//   - An agent file that extends a built-in agent has the instruction file
//     of that agent. Another agent file has none.
//   - A helper, a builder and a setup sandbox have no agent, and get no items.
//
// The agent sends the section to its model with each request. Thus the text
// is short: TestAgentContextText limits it.

// contextFiles returns guestproto.Config.Context for a start of sb. home is
// the home folder of the agent user.
func (m *manager) contextFiles(sb *Sandbox, home string) []guestproto.ContextFile {
	if sb.Helper != nil || sb.Builder != nil || sb.Setup != nil || hasWorkloadKit(sb) || home == "" {
		return nil
	}
	on := m.settings().AgentContextEnabled()
	own := ""
	if ag, ok := sb.adapter(nil); ok && on {
		own = ag.ContextFile
	}
	var out []guestproto.ContextFile
	seen := map[string]bool{"": true}
	for _, ag := range agents.Builtin() {
		if seen[ag.ContextFile] {
			continue
		}
		seen[ag.ContextFile] = true
		if onHost(sb, path.Join(home, ag.ContextFile)) {
			if ag.ContextFile == own {
				m.log.Info("the instruction file of the agent is in a mount, so it gets no text of Sandpit", "sandbox", sb.Name, "file", ag.ContextFile)
			}
			continue
		}
		f := guestproto.ContextFile{Path: ag.ContextFile}
		if ag.ContextFile == own {
			f.Section = agentContextText(sb)
		}
		out = append(out, f)
	}
	return out
}

// onHost tells if the guest path p is in the workspace of sb or in one of
// its mounts.
func onHost(sb *Sandbox, p string) bool {
	if sb.Workdir != "" && guestWithin(p, sb.Workdir) {
		return true
	}
	for _, mt := range sb.Mounts {
		if guestWithin(p, mt.Destination) {
			return true
		}
	}
	return false
}

// agentContextText returns the section for the agent of sb.
func agentContextText(sb *Sandbox) string {
	return "## Sandpit\n\n" +
		"You run in the Sandpit sandbox `" + sb.Name + "`, not directly on the computer of the user.\n\n" +
		agentContextFacts(sb)
}

// agentContextFacts returns the list of facts of the section. Only the
// sandbox name, the guest path of the workspace and the port text change,
// and a workspace path with a character that can end the code span or the
// line does not go in the text.
func agentContextFacts(sb *Sandbox) string {
	var b strings.Builder
	b.WriteString("- Network: a policy of the user limits the hosts. A block looks like HTTP 403 \"Blocked by Sandpit policy\", " +
		"\"CONNECT tunnel failed, response 403\" or a DNS error (ENOTFOUND, NXDOMAIN). Do not try to go around it. " +
		"Ask the user to run this command on the host, then try again: `sandpit policy allow network HOST:443 --sandbox " + sb.Name + "`\n")
	b.WriteString("- `ping`, UDP and HTTP/3 do not work. Use TCP, for example `curl`.\n")
	b.WriteString("- Services on the host: use `" + netconf.HostName + ":PORT`, not `localhost`. The policy must allow them too.\n")
	b.WriteString("- API keys and tokens here are placeholders. Sandpit writes the real value in the requests to the correct host. " +
		"Do not ask the user for a real key, and do not send a placeholder to other hosts.\n")
	ws := "The workspace"
	if p := sb.Workdir; p != "" && !strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f || r == '`' }) && len(p) <= 256 &&
		!strings.Contains(p, guestproto.KitContextMarker) {
		ws += " `" + strings.ToValidUTF8(p, "\uFFFD") + "`"
	}
	switch sb.Mode {
	case ModeDirect:
		b.WriteString("- " + ws + " is the folder of the user: each change is on the host at once. Sandpit restores Git hooks that you change.\n")
	case ModeClone:
		b.WriteString("- " + ws + " is a private Git clone. The user gets only your commits, with `git fetch sandpit-" + sb.Name + "`. Commit your work. You do not need to push.\n")
	case ModeReview:
		b.WriteString("- " + ws + " is a copy-on-write view. The user examines your file changes, then applies them with `sandpit apply " + sb.Name + "`. Commits do not go to the host.\n")
	case ModeMountless:
		b.WriteString("- " + ws + " is only in this sandbox. The user gets files with `sandpit cp " + sb.Name + ":PATH .`\n")
	}
	return b.String()
}
