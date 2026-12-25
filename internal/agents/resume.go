package agents

import (
	"bytes"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"unicode/utf16"
)

// Resume is the resume adapter of an agent: how the agent goes on with its
// last conversation, for example after a stop and a start of the sandbox.
type Resume struct {
	// Args are the arguments after Agent.Command that open the last
	// conversation. The arguments of the user come after them.
	Args []string
	// Prompt is the form of Agent.Prompt that goes on with the last
	// conversation. Exactly one item is PromptPlaceholder.
	Prompt []string
	// Files returns the files that a conversation in the folder workdir
	// leaves in the home folder of the agent user. One file that matches
	// is enough. With prompt, the conversation is one that the Prompt
	// command can continue, else one that Args can open. Files is nil when
	// the storage of the agent is not known: the agent itself then starts
	// a new conversation when it has no old one.
	Files func(workdir string, prompt bool) []ConversationFile
}

// ConversationFile is one form of the files of a conversation. A regular
// file matches when its path matches Glob and when each other field that is
// set matches too. It has the fields of guestproto.ConversationFind, which
// this package does not import.
type ConversationFile struct {
	// Glob is the path of the file, relative to the home folder. "*" in a
	// name matches each text.
	Glob string
	// Equal is the text of the file, with no white space around it.
	Equal string
	// Contains is a text in the first Head bytes of the file, or in the
	// complete file when Head is zero.
	Contains string
	Head     int
	// After is a text in the bytes before Contains.
	After string
	// With is the path of a second file, relative to the folder of the
	// first one.
	With string
}

// ResumeArgs returns the arguments after command that open the last
// conversation of the agent, with the arguments args of the user at the
// end. command is the start command of the sandbox, which a template label
// can set. ok is false when the agent has no resume adapter, or when command
// starts another program than the adapter.
func (a Agent) ResumeArgs(command, args []string) (out []string, ok bool) {
	if a.Resume == nil || len(a.Resume.Args) == 0 || len(command) == 0 || len(a.Command) == 0 ||
		path.Base(command[0]) != path.Base(a.Command[0]) {
		return nil, false
	}
	if slices.Contains(args, a.Resume.Args[0]) {
		// The user gave the arguments of the resume too.
		return slices.Clone(args), true
	}
	return append(slices.Clone(a.Resume.Args), args...), true
}

// ResumePromptArgv returns the command that goes on with the last
// conversation of the agent with prompt, as PromptArgv does for a new
// conversation.
func (a Agent) ResumePromptArgv(prompt string) (argv []string, ok bool) {
	if a.Resume == nil {
		return nil, false
	}
	a.Prompt = a.Resume.Prompt
	return a.PromptArgv(prompt)
}

// Conversations returns the files that tell that the agent has a
// conversation in the folder workdir (see Resume.Files). It returns nil when
// that is not known.
func (a Agent) Conversations(workdir string, prompt bool) []ConversationFile {
	if a.Resume == nil || a.Resume.Files == nil || workdir == "" {
		return nil
	}
	return a.Resume.Files(workdir, prompt)
}

// The resume adapters. The commands and the files are those of the versions
// that the official templates pin (templates/*/Dockerfile). The agent smoke
// tests of test/e2e check them with the real agents.
var (
	// Claude Code keeps one JSON Lines file for each conversation, in a
	// folder with the name of the working folder. --continue opens the last
	// one of the working folder. In the terminal, it does not open a
	// conversation of a script (claude -p), and it stops with an error when
	// there is no other one. With -p, it opens each one.
	claudeResume = &Resume{
		Args:   []string{"--continue"},
		Prompt: []string{"claude", "--dangerously-skip-permissions", "--continue", "-p", PromptPlaceholder},
		Files: func(workdir string, prompt bool) []ConversationFile {
			f := ConversationFile{Glob: ".claude/projects/" + claudeProject(workdir) + "/*.jsonl"}
			if !prompt {
				f.Contains = `"entrypoint":"cli"`
			}
			return []ConversationFile{f}
		},
	}

	// Codex keeps one JSON Lines file for each conversation, in a folder
	// for each day. The first line has the working folder. "resume --last"
	// opens the last one of the working folder. With no
	// --include-non-interactive, it does not see a conversation of "codex
	// exec".
	codexResume = &Resume{
		Args:   []string{"resume", "--last", "--include-non-interactive"},
		Prompt: []string{"codex", "exec", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "resume", "--last", PromptPlaceholder},
		Files: func(workdir string, _ bool) []ConversationFile {
			return []ConversationFile{{
				Glob:     ".codex/sessions/*/*/*/rollout-*.jsonl",
				Contains: `"cwd":` + jsonText(workdir),
				Head:     64 << 10,
			}}
		},
	}

	// Gemini CLI keeps the conversations of a project in one folder. The
	// file .project_root of the folder has the working folder.
	geminiResume = &Resume{
		Args:   []string{"--resume", "latest"},
		Prompt: []string{"gemini", "--yolo", "--resume", "latest", "-p", PromptPlaceholder},
		Files: func(workdir string, _ bool) []ConversationFile {
			return []ConversationFile{{Glob: ".gemini/tmp/*/.project_root", Equal: workdir, With: "chats/session-*"}}
		},
	}

	// Copilot CLI opens the last conversation of all folders.
	copilotResume = &Resume{
		Args:   []string{"--continue"},
		Prompt: []string{"copilot", "--yolo", "--no-auto-update", "--disable-client-telemetry", "--continue", "-p", PromptPlaceholder},
		Files: func(string, bool) []ConversationFile {
			return []ConversationFile{{Glob: ".copilot/session-state/*/events.jsonl"}}
		},
	}

	// OpenCode keeps its sessions in an SQLite database. A row of the
	// session table has the ID (ses_...) and then the working folder. The
	// newest rows can be only in the write-ahead log (opencode.db-wal).
	opencodeResume = &Resume{
		Args:   []string{"--continue"},
		Prompt: []string{"opencode", "run", "--continue", PromptPlaceholder},
		Files: func(workdir string, _ bool) []ConversationFile {
			return []ConversationFile{{Glob: ".local/share/opencode/opencode.db*", Contains: workdir, After: "ses_"}}
		},
	}

	// Kiro CLI opens the last conversation of the working folder. Its
	// storage is not checked: Kiro CLI needs a login before it makes a
	// conversation.
	kiroResume = &Resume{
		Args:   []string{"--resume"},
		Prompt: []string{"kiro-cli", "chat", "--no-interactive", "--trust-all-tools", "--resume", PromptPlaceholder},
	}

	// Docker Agent keeps its sessions in an SQLite database. Session -1 is
	// the last one of all folders. Docker Agent stops with an error when
	// there is none.
	dockerAgentResume = &Resume{
		Args:   []string{"--session", "-1"},
		Prompt: []string{"docker-agent", "run", "--exec", "--yolo", "--last", "--session", "-1", DockerAgentFile, PromptPlaceholder},
		Files: func(workdir string, _ bool) []ConversationFile {
			return []ConversationFile{{Glob: ".cagent/session.db*", Contains: workdir}}
		},
	}

	// The storage of these agents is not checked, except for Goose. So
	// Sandpit cannot tell before the start if there is a conversation.

	antigravityResume = &Resume{
		Args:   []string{"--continue"},
		Prompt: []string{"agy", "--dangerously-skip-permissions", "--continue", "-p", PromptPlaceholder},
	}

	cursorResume = &Resume{
		Args:   []string{"--continue"},
		Prompt: []string{"cursor-agent", "--force", "--trust", "--approve-mcps", "--continue", "-p", PromptPlaceholder},
	}

	// droid exec continues only a session with a given ID, so there is no
	// Prompt.
	droidResume = &Resume{Args: []string{"--resume", "--last"}}

	// Goose keeps its sessions in an SQLite database. It opens the last one
	// of all folders, and it stops with an error when there is none.
	gooseResume = &Resume{
		Args:   []string{"--resume"},
		Prompt: []string{"goose", "run", "--resume", "-t", PromptPlaceholder},
		Files: func(workdir string, _ bool) []ConversationFile {
			return []ConversationFile{{Glob: ".local/share/goose/sessions/sessions.db*", Contains: workdir}}
		},
	}

	grokResume = &Resume{
		Args:   []string{"--continue"},
		Prompt: []string{"grok", "--always-approve", "--continue", "-p", PromptPlaceholder},
	}

	piResume = &Resume{
		Args:   []string{"--continue"},
		Prompt: []string{"pi", "--approve", "--continue", "-p", PromptPlaceholder},
	}
)

// claudeNameLen is the longest name of a project folder of Claude Code. A
// longer name is cut there, and it gets a hash at the end.
const claudeNameLen = 200

// claudeProject returns the name (a glob) of the folder that Claude Code
// uses for the conversations in workdir: each character that is not a letter
// or a digit of ASCII is "-". Claude Code counts UTF-16 units.
func claudeProject(workdir string) string {
	var b strings.Builder
	for _, u := range utf16.Encode([]rune(workdir)) {
		if u >= 'a' && u <= 'z' || u >= 'A' && u <= 'Z' || u >= '0' && u <= '9' {
			b.WriteByte(byte(u))
		} else {
			b.WriteByte('-')
		}
	}
	name := b.String()
	if len(name) > claudeNameLen {
		return name[:claudeNameLen] + "*"
	}
	return name
}

// jsonText returns s as a JSON string in the form of the agents, which do
// not escape "<", ">" and "&".
func jsonText(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return `""`
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func (r *Resume) clone() *Resume {
	if r == nil {
		return nil
	}
	c := *r
	c.Args = slices.Clone(r.Args)
	c.Prompt = slices.Clone(r.Prompt)
	return &c
}
