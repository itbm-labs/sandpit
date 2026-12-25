package history

import (
	"path"
	"regexp"
	"strings"
	"unicode/utf16"
)

// layout tells where an agent keeps its conversations in its home folder,
// and which files of that folder belong to a conversation.
//
// The list of the names is fixed. A file of a sandbox with another name
// never comes to the host: a login, a settings file, a hook, a plug-in and
// a memory file of the agent do not match.
type layout struct {
	// root is the folder of the conversations, relative to the home folder
	// of the agent user.
	root string
	// files are the forms of the file names below root. The first group of
	// each form is the ID of the conversation. Exactly one form is the main
	// file.
	files []fileForm
	// restore changes the path of a file for a sandbox with another working
	// folder. Nil means that the path stays.
	restore func(rel, workdir string) (string, bool)
	// marker returns the path of the file with the working folder that the
	// agent needs to find the conversation rel.
	marker func(rel string) string
}

type fileForm struct {
	re   *regexp.Regexp
	main bool
}

const uuidForm = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

// layouts holds the layout of each agent with a history. The other agents
// keep all conversations in one database that they change while they run, so
// a copy of the file can be damaged.
var layouts = map[string]layout{
	// PROJECT/ID.jsonl, and the folder PROJECT/ID with the subagents and
	// the large results of tools.
	"claude": {
		root: ".claude/projects",
		files: []fileForm{
			{regexp.MustCompile(`^[A-Za-z0-9-]{1,255}/(` + uuidForm + `)\.jsonl$`), true},
			{regexp.MustCompile(`^[A-Za-z0-9-]{1,255}/(` + uuidForm + `)/subagents/agent-[A-Za-z0-9_-]{1,100}(?:\.jsonl|\.meta\.json)$`), false},
			{regexp.MustCompile(`^[A-Za-z0-9-]{1,255}/(` + uuidForm + `)/tool-results/[A-Za-z0-9_-]{1,100}\.(?:txt|json)$`), false},
		},
		restore: func(rel, workdir string) (string, bool) {
			_, rest, _ := strings.Cut(rel, "/")
			p := claudeProject(workdir)
			return p + "/" + rest, p != ""
		},
	},
	// YEAR/MONTH/DAY/rollout-TIME-ID.jsonl.
	"codex": {
		root: ".codex/sessions",
		files: []fileForm{
			{regexp.MustCompile(`^[0-9]{4}/[0-9]{2}/[0-9]{2}/rollout-[0-9T-]{10,30}-(` + uuidForm + `)\.jsonl$`), true},
		},
	},
	// PROJECT/chats/session-TIME-ID.json or .jsonl. The file .project_root
	// of PROJECT has the working folder.
	"gemini": {
		root: ".gemini/tmp",
		files: []fileForm{
			{regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}/chats/session-([0-9A-Za-z-]{8,80})\.jsonl?$`), true},
		},
		marker: func(rel string) string {
			project, _, _ := strings.Cut(rel, "/")
			return project + "/.project_root"
		},
	},
	// ID/events.jsonl, with the working folder and the plan next to it.
	"copilot": {
		root: ".copilot/session-state",
		files: []fileForm{
			{regexp.MustCompile(`^(` + uuidForm + `)/events\.jsonl$`), true},
			{regexp.MustCompile(`^(` + uuidForm + `)/(?:workspace\.yaml|plan\.md)$`), false},
			{regexp.MustCompile(`^(` + uuidForm + `)/checkpoints/[A-Za-z0-9_-]{1,100}\.md$`), false},
		},
	},
}

// Supported tells if Sandpit keeps the conversations of the agent.
func Supported(agent string) bool { _, ok := layouts[agent]; return ok }

// Root returns the folder of the conversations of the agent, relative to the
// home folder of the agent user, or "" for an agent with no history.
func Root(agent string) string { return layouts[agent].root }

// IsMain tells if name is the main file of a conversation of the agent. name
// is a path in the home folder of the agent user, as in the archive of
// Export.
func IsMain(agent, name string) bool {
	l, ok := layouts[agent]
	if !ok {
		return false
	}
	rel, ok := strings.CutPrefix(name, l.root+"/")
	if !ok {
		return false
	}
	_, main, ok := l.match(rel)
	return ok && main
}

// match returns the conversation of the file rel, which is a path below the
// root of the layout. main tells that it is the main file. ok is false for a
// file that does not belong to a conversation.
func (l layout) match(rel string) (session string, main, ok bool) {
	if len(rel) > maxName {
		return "", false, false
	}
	for _, f := range l.files {
		if m := f.re.FindStringSubmatch(rel); m != nil {
			return m[1], f.main, true
		}
	}
	return "", false, false
}

// claudeNameLen is the longest name of a project folder of Claude Code. A
// longer name is cut there and gets a hash, which Sandpit does not know.
const claudeNameLen = 200

// claudeProject returns the name of the folder that Claude Code uses for the
// conversations in workdir: each character that is not a letter or a digit
// of ASCII is "-". Claude Code counts UTF-16 units. It returns "" when the
// name is too long.
func claudeProject(workdir string) string {
	var b strings.Builder
	for _, u := range utf16.Encode([]rune(workdir)) {
		if u >= 'a' && u <= 'z' || u >= 'A' && u <= 'Z' || u >= '0' && u <= '9' {
			b.WriteByte(byte(u))
		} else {
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 || b.Len() > claudeNameLen {
		return ""
	}
	return b.String()
}

// isJSONLines tells if a file has one JSON value in each line, so that a cut
// at the end of a line keeps it valid.
func isJSONLines(rel string) bool { return path.Ext(rel) == ".jsonl" }
