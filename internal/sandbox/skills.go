package sandbox

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/agentconfig"
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/skills"
)

// The skills of the store ("sandpit skill add").
//
// Each start copies the skills of the scope of the sandbox to its folder
// agent-config, next to the configuration of the user, and the guest gets a
// link to each one in the skills folder of its agent. The copy is read-only in
// the sandbox. The store needs no setting: the user adds each skill. An error
// with a skill does not stop the start, and gives a warning.

// skillsPrefix starts each warning about a skill of the store.
const skillsPrefix = "Skills: "

// SkillSource gives the skills of the store. *skills.Store has it.
type SkillSource interface {
	// Read calls fn for each skill that a sandbox gets, with the folder of
	// its files.
	Read(agent, workspace string, fn func(sk skills.Skill, dir string)) error
}

// addSkills adds the skills of the store to the copy dir and to the links of
// res.
func (m *manager) addSkills(e *entry, sb *Sandbox, dir string, res *agentconfig.Result) {
	var notes []string
	defer func() { m.replaceWarnings(e, skillsPrefix, notes) }()
	ag, _ := agents.Lookup(sb.Agent)
	d, ok := agents.SkillFolder(ag)
	if m.skills == nil || !ok {
		return
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		notes = append(notes, "the sandbox does not get them: "+err.Error())
		return
	}
	// The guest agent refuses a configuration over its limits, so the skills
	// stop before them.
	left := guestproto.MaxAgentConfigPaths - 16<<10
	for _, l := range res.Links {
		left -= len(l)
	}
	err := m.skills.Read(sb.Agent, sb.Workspace, func(sk skills.Skill, src string) {
		links, err := agentconfig.AddSkill(dir, d, sk.Name, src)
		size := 0
		for _, l := range links {
			size += len(l)
		}
		switch {
		case errors.Is(err, agentconfig.ErrTaken):
			notes = append(notes, "the sandbox does not get the skill "+sk.Name+" of the store, because your configuration of the agent has a skill with this name")
		case err != nil:
			m.log.Warn("cannot copy a skill", "sandbox", sb.Name, "skill", sk.Name, "err", err)
			notes = append(notes, "the sandbox does not get the skill "+sk.Name+": "+err.Error())
		case size > left || len(res.Links)+len(links) > guestproto.MaxAgentConfigLinks:
			notes = append(notes, "the sandbox does not get the skill "+sk.Name+", because it has too many skills")
			_ = os.RemoveAll(filepath.Join(dir, filepath.FromSlash(d.Path), sk.Name))
		default:
			res.Links = append(res.Links, links...)
			left -= size
		}
	})
	if err != nil {
		m.log.Warn("cannot read the skills", "sandbox", sb.Name, "err", err)
		notes = append(notes, "the sandbox does not get them: "+err.Error())
	}
}
