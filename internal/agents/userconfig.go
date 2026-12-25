package agents

import "slices"

// The configuration of the user for an agent.
//
// A user has instructions, skills and commands for an agent in the home
// folder of the host. With the setting agent_config, or with --agent-config,
// a sandbox gets a copy of them (package agentconfig). UserConfig is the
// fixed list of these files for one agent. The list has only files that
// tell the agent what to do:
//
//   - Never a login, the history or the conversations of the agent.
//   - Never a settings file: it can hold hooks, environment variables with
//     keys, MCP servers and the permissions of the agent.
//   - Never a plug-in or a tool in a programming language that the agent
//     loads into its own process.
//
// The paths are true for the versions of the official templates. The table
// in docs/agents.md must have the same paths.

// UserConfig names the files of the user for one agent. The paths are
// relative to the home folder, with "/".
type UserConfig struct {
	// Instructions are the instruction files in the sequence in which the
	// agent looks for them: it reads the first one that exists.
	Instructions []string
	// Target is the instruction file in the sandbox, or "" with no
	// Instructions.
	Target string
	// Folders are the folders with skills, commands and the like. The agent
	// reads each of them.
	Folders []UserFolder
}

// UserFolder is one folder of UserConfig.
type UserFolder struct {
	Path string
	// Skills tells that each folder in Path is a skill: a folder with the
	// file SKILL.md and other files that it uses.
	Skills bool
	// NoDirLinks tells that the agent does not find a skill whose folder is
	// a link. The sandbox then has a folder with a link to each entry.
	NoDirLinks bool
	// Ext are the endings of the files of a folder that has no skills. The
	// agent reads no other files there.
	Ext []string
}

func (u *UserConfig) clone() *UserConfig {
	if u == nil {
		return nil
	}
	c := *u
	c.Instructions, c.Folders = slices.Clone(u.Instructions), slices.Clone(u.Folders)
	for i := range c.Folders {
		c.Folders[i].Ext = slices.Clone(c.Folders[i].Ext)
	}
	return &c
}

func skills(p string) UserFolder { return UserFolder{Path: p, Skills: true} }

func documents(p string, ext ...string) UserFolder { return UserFolder{Path: p, Ext: ext} }

// sharedSkills is the skill folder that more than one agent reads.
const sharedSkills = ".agents/skills"

var (
	// Claude Code 2.1.332.
	claudeConfig = &UserConfig{
		Instructions: []string{".claude/CLAUDE.md"},
		Target:       ".claude/CLAUDE.md",
		Folders: []UserFolder{
			documents(".claude/rules", ".md"),
			skills(".claude/skills"),
			documents(".claude/commands", ".md"),
			documents(".claude/agents", ".md"),
		},
	}
	// Codex CLI 0.172.0. Its documentation gives the shared folder for the
	// skills. Earlier versions also read the prompts.
	codexConfig = &UserConfig{
		Instructions: []string{".codex/AGENTS.override.md", ".codex/AGENTS.md"},
		Target:       ".codex/AGENTS.md",
		Folders: []UserFolder{
			documents(".codex/prompts", ".md"),
			skills(sharedSkills),
			skills(".codex/skills"),
		},
	}
	// Gemini CLI 0.71.1.
	geminiConfig = &UserConfig{
		Instructions: []string{".gemini/GEMINI.md"},
		Target:       ".gemini/GEMINI.md",
		Folders: []UserFolder{
			documents(".gemini/commands", ".toml"),
			skills(".gemini/skills"),
			skills(sharedSkills),
		},
	}
	// Copilot CLI 1.0.117.
	copilotConfig = &UserConfig{
		Instructions: []string{".copilot/copilot-instructions.md"},
		Target:       ".copilot/copilot-instructions.md",
		Folders: []UserFolder{
			documents(".copilot/instructions", ".md"),
			skills(".copilot/skills"),
			documents(".copilot/agents", ".md"),
			skills(sharedSkills),
		},
	}
	// OpenCode 1.19.6. It also reads the skills of Claude Code, and its
	// instructions when it has none of its own. The folders have a name for
	// one and a name for many.
	opencodeConfig = &UserConfig{
		Instructions: []string{".config/opencode/AGENTS.md", ".claude/CLAUDE.md"},
		Target:       ".config/opencode/AGENTS.md",
		Folders: []UserFolder{
			skills(".config/opencode/skills"),
			skills(".config/opencode/skill"),
			documents(".config/opencode/commands", ".md"),
			documents(".config/opencode/command", ".md"),
			documents(".config/opencode/agents", ".md"),
			documents(".config/opencode/agent", ".md"),
			skills(sharedSkills),
			skills(".claude/skills"),
		},
	}
	// Kiro CLI 3.7.1. The agents of Kiro are not in the list, because their
	// files hold hooks and MCP servers.
	kiroConfig = &UserConfig{
		Folders: []UserFolder{
			documents(".kiro/steering", ".md"),
			skills(".kiro/skills"),
			documents(".kiro/prompts", ".md"),
		},
	}
	// Docker Agent 1.170.1: the agent file of the template turns on the
	// skills and reads AGENTS.md of the home folder. The search for skills
	// follows no link to a folder.
	dockerAgentConfig = &UserConfig{
		Instructions: []string{"AGENTS.md"},
		Target:       "AGENTS.md",
		Folders:      []UserFolder{{Path: sharedSkills, Skills: true, NoDirLinks: true}},
	}
	// Antigravity CLI. It reads the same global instructions as Gemini CLI.
	antigravityConfig = &UserConfig{
		Instructions: []string{".gemini/GEMINI.md"},
		Target:       ".gemini/GEMINI.md",
		Folders: []UserFolder{
			skills(".gemini/antigravity-cli/skills"),
			skills(".gemini/skills"),
			skills(".gemini/config/skills"),
			skills(sharedSkills),
		},
	}
	// Cursor CLI has no instruction file in the home folder: the rules of
	// the user are in the settings of the account.
	cursorConfig = &UserConfig{
		Folders: []UserFolder{
			skills(".cursor/skills"),
			skills(sharedSkills),
		},
	}
	// Factory Droid. A command can also be a script; the list has only the
	// Markdown files.
	droidConfig = &UserConfig{
		Instructions: []string{".factory/AGENTS.md"},
		Target:       ".factory/AGENTS.md",
		Folders: []UserFolder{
			skills(".factory/skills"),
			documents(".factory/commands", ".md"),
			documents(".factory/droids", ".md"),
			skills(sharedSkills),
		},
	}
	// Goose also reads .goosehints in the same folder, where Sandpit writes
	// its own text (Agent.ContextFile).
	gooseConfig = &UserConfig{
		Instructions: []string{".config/goose/AGENTS.md"},
		Target:       ".config/goose/AGENTS.md",
		Folders: []UserFolder{
			skills(".config/goose/skills"),
			skills(sharedSkills),
			skills(".claude/skills"),
		},
	}
	// Grok Build.
	grokConfig = &UserConfig{
		Instructions: []string{".grok/AGENTS.md"},
		Target:       ".grok/AGENTS.md",
		Folders: []UserFolder{
			skills(".grok/skills"),
			skills(sharedSkills),
		},
	}
	// Pi. Its extensions are programs, so they are not in the list.
	piConfig = &UserConfig{
		Instructions: []string{".pi/agent/AGENTS.md"},
		Target:       ".pi/agent/AGENTS.md",
		Folders: []UserFolder{
			skills(".pi/agent/skills"),
			documents(".pi/agent/prompts", ".md"),
			skills(sharedSkills),
		},
	}
)

// SkillFolder returns the skills folder that a sandbox of the agent gets for
// the skills of Sandpit: the first one that the agent reads. ok is false for an
// agent that reads no skills.
func SkillFolder(ag Agent) (d UserFolder, ok bool) {
	if ag.UserConfig == nil {
		return UserFolder{}, false
	}
	i := slices.IndexFunc(ag.UserConfig.Folders, func(d UserFolder) bool { return d.Skills })
	if i < 0 {
		return UserFolder{}, false
	}
	return ag.UserConfig.Folders[i], true
}
