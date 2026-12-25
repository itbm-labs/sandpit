package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
)

// The parser of the conversations of Claude Code and Codex.
//
// Both agents write JSON Lines, and both change the format with their
// versions. The text is untrusted too. So the parser takes the parts that it
// knows and ignores all other lines, types and fields. A line that is not
// JSON, or that is too long, does not stop it.

const (
	// maxLine is the longest line that the parser reads. A longer line has
	// an image in most cases.
	maxLine = 16 << 20
	// maxText is the longest text of one message, and maxTool the longest
	// text of a tool call and of its result.
	maxText = 256 << 10
	maxTool = 4 << 10
	// maxPath is the longest working folder.
	maxPath = 4096
)

// Info is what a conversation tells about itself. All of it is untrusted.
type Info struct {
	// Title is the title that the agent gave, or the first line of the
	// first message of the user.
	Title string `json:"title,omitempty"`
	// Workdir is the working folder of the conversation, or "".
	Workdir string    `json:"workdir,omitempty"`
	Started time.Time `json:"started,omitzero"`
	// Messages is the number of messages of the user and of the agent.
	Messages int `json:"messages,omitempty"`
	// Headless tells that Claude Code made the conversation with no
	// terminal (claude -p). Its --continue does not open such a
	// conversation in a terminal.
	Headless bool `json:"headless,omitempty"`
}

// Kind is the kind of an Item.
type Kind int

// The kinds of the items.
const (
	// UserText is a message of the user.
	UserText Kind = iota + 1
	// AgentText is a message of the agent.
	AgentText
	// ToolCall is a call of a tool: Tool has its name, Text its input.
	ToolCall
	// ToolResult is the result of a tool.
	ToolResult
	// Note is a line about the conversation, for example that the agent
	// made a summary of the earlier messages.
	Note
)

// Item is one part of a conversation. Its texts have no control characters
// except new lines and tabs.
type Item struct {
	Kind Kind
	Time time.Time
	Tool string
	Text string
	// Failed tells that a tool gave an error.
	Failed bool
	// Cut is the number of bytes that are not in Text.
	Cut int
}

// HasTranscript tells if Parse and Markdown know the format of the agent.
func HasTranscript(agent string) bool { return agent == "claude" || agent == "codex" }

// ErrNoTranscript tells that Markdown does not know the format of the agent.
var ErrNoTranscript = errors.New("this version of Sandpit cannot show a conversation of this agent as text")

// Parse reads the main file of a conversation and calls emit for each item.
// emit can be nil. An error of emit stops Parse. Parse returns what it found
// until an error of r or emit.
func Parse(agent string, r io.Reader, emit func(Item) error) (Info, error) {
	p := &parser{emit: emit}
	var line func([]byte)
	switch agent {
	case "claude":
		line = p.claudeLine
	case "codex":
		line = p.codexLine
	default:
		return Info{}, ErrNoTranscript
	}
	br := bufio.NewReaderSize(r, 64<<10)
	for p.err == nil {
		b, err := readLine(br)
		if len(b) > 0 {
			line(b)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return p.result(), err
		}
	}
	return p.result(), p.err
}

// readLine returns the next line with no white space around it. A line that
// is longer than maxLine gives nil.
func readLine(r *bufio.Reader) ([]byte, error) {
	var out []byte
	long := false
	for {
		b, err := r.ReadSlice('\n')
		if long = long || len(out)+len(b) > maxLine; long {
			out = nil
		} else {
			out = append(out, b...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimSpace(out), err
	}
}

type parser struct {
	emit  func(Item) error
	err   error
	info  Info
	title string // of the agent
	first string // the first line of the first message of the user
	// terminal and script tell how Claude Code ran.
	terminal, script bool
}

func (p *parser) result() Info {
	p.info.Headless = p.script && !p.terminal
	p.info.Title = p.title
	if p.info.Title == "" {
		p.info.Title = p.first
	}
	return p.info
}

func (p *parser) add(it Item) {
	limit := maxText
	if it.Kind == ToolCall || it.Kind == ToolResult {
		limit = maxTool
	}
	it.Text = strings.TrimSpace(it.Text)
	if len(it.Text) > limit {
		n := len(it.Text)
		it.Text = strings.ToValidUTF8(it.Text[:limit], "")
		it.Cut = n - len(it.Text)
	}
	it.Text = cleanBlock(it.Text)
	it.Tool = agentstate.CleanMessage(it.Tool)
	if it.Text == "" && it.Tool == "" {
		return
	}
	switch it.Kind {
	case UserText:
		// A command of the agent, for example /model, is a bad title.
		if p.first == "" || strings.HasPrefix(p.first, "/") {
			p.first = agentstate.CleanMessage(it.Text)
		}
		p.info.Messages++
	case AgentText:
		p.info.Messages++
	}
	if p.info.Started.IsZero() {
		p.info.Started = it.Time
	}
	if p.emit != nil && p.err == nil {
		p.err = p.emit(it)
	}
}

func (p *parser) workdir(s string) {
	if p.info.Workdir == "" && len(s) <= maxPath && path.IsAbs(s) && path.Clean(s) == s && cleanBlock(s) == s && !strings.ContainsAny(s, "\n\t") {
		p.info.Workdir = s
	}
}

// parseTime reads a time of the agent. A time that is not valid is zero.
func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.Year() < 2000 || t.Year() > 9998 {
		return time.Time{}
	}
	return t.UTC()
}

// text reads a value that is a string, or a list of parts with a text.
func text(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var out []string
	for _, c := range parts {
		switch {
		case c.Text != "":
			out = append(out, c.Text)
		case strings.Contains(c.Type, "image"):
			out = append(out, "[image]")
		}
	}
	return strings.Join(out, "\n")
}

// The lines of Claude Code.

type claudeLine struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	Timestamp   string `json:"timestamp"`
	Cwd         string `json:"cwd"`
	Entrypoint  string `json:"entrypoint"`
	IsMeta      bool   `json:"isMeta"`
	IsSidechain bool   `json:"isSidechain"`
	IsSummary   bool   `json:"isCompactSummary"`
	CustomTitle string `json:"customTitle"`
	AITitle     string `json:"aiTitle"`
	Summary     string `json:"summary"`
	Message     struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type claudePart struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Name    string          `json:"name"`
	Input   json.RawMessage `json:"input"`
	Content json.RawMessage `json:"content"`
	IsError bool            `json:"is_error"`
}

func (p *parser) claudeLine(b []byte) {
	var l claudeLine
	if json.Unmarshal(b, &l) != nil {
		return
	}
	at := parseTime(l.Timestamp)
	p.workdir(l.Cwd)
	switch l.Entrypoint {
	case "":
	case "cli":
		p.terminal = true
	default:
		p.script = true
	}
	switch l.Type {
	case "custom-title":
		p.title = agentstate.CleanMessage(l.CustomTitle)
	case "ai-title":
		if p.title == "" {
			p.title = agentstate.CleanMessage(l.AITitle)
		}
	case "system":
		if l.Subtype == "compact_boundary" {
			p.add(Item{Kind: Note, Time: at, Text: "The agent replaced the earlier messages with a summary."})
		}
	case "user", "assistant":
		if l.IsMeta || l.IsSidechain || l.IsSummary {
			return
		}
		kind := AgentText
		if l.Type == "user" {
			kind = UserText
		}
		var parts []claudePart
		if json.Unmarshal(l.Message.Content, &parts) != nil {
			p.add(Item{Kind: kind, Time: at, Text: claudeCommand(text(l.Message.Content))})
			return
		}
		for _, c := range parts {
			switch c.Type {
			case "text":
				p.add(Item{Kind: kind, Time: at, Text: claudeCommand(c.Text)})
			case "image":
				p.add(Item{Kind: kind, Time: at, Text: "[image]"})
			case "tool_use":
				p.add(Item{Kind: ToolCall, Time: at, Tool: c.Name, Text: toolInput(c.Input)})
			case "tool_result":
				p.add(Item{Kind: ToolResult, Time: at, Text: text(c.Content), Failed: c.IsError})
			}
		}
	}
}

// claudeCommand returns the text of a slash command that Claude Code writes
// as tags, for example "/model opus". It returns "" for a text that Claude
// Code itself adds, and another text as it is.
func claudeCommand(s string) string {
	if t := strings.TrimSpace(s); strings.HasPrefix(t, "<local-command-") || strings.HasPrefix(t, "<system-reminder>") {
		return ""
	}
	name, ok := tag(s, "command-name")
	if !ok || !strings.HasPrefix(strings.TrimSpace(s), "<command-") {
		return s
	}
	args, _ := tag(s, "command-args")
	return strings.TrimSpace(name + " " + args)
}

func tag(s, name string) (string, bool) {
	_, rest, ok := strings.Cut(s, "<"+name+">")
	if !ok {
		return "", false
	}
	text, _, ok := strings.Cut(rest, "</"+name+">")
	return text, ok
}

// toolInput returns the part of the input of a tool that a reader needs: the
// command of a shell, or the file with the other fields as JSON.
func toolInput(raw json.RawMessage) string {
	var in struct {
		Command json.RawMessage `json:"command"`
		Cmd     json.RawMessage `json:"cmd"`
	}
	if json.Unmarshal(raw, &in) == nil {
		for _, c := range []json.RawMessage{in.Command, in.Cmd} {
			if s := command(c); s != "" {
				return s
			}
		}
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return ""
	}
	if s := b.String(); s != "{}" && s != "null" {
		return s
	}
	return ""
}

// command reads a command that is a string or a list of arguments. For a
// shell with -c, it returns the script.
func command(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) == nil {
		return s
	}
	var argv []string
	if json.Unmarshal(raw, &argv) != nil {
		return ""
	}
	if len(argv) == 3 && (argv[1] == "-lc" || argv[1] == "-c") {
		return argv[2]
	}
	return strings.Join(argv, " ")
}

// The lines of Codex.

type codexLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Cwd       string          `json:"cwd"`
	Name      string          `json:"name"`
	Message   json.RawMessage `json:"message"`
	Content   json.RawMessage `json:"content"`
	Arguments json.RawMessage `json:"arguments"`
	Input     json.RawMessage `json:"input"`
	Action    json.RawMessage `json:"action"`
	Output    json.RawMessage `json:"output"`
}

func (p *parser) codexLine(b []byte) {
	var l codexLine
	var it codexItem
	if json.Unmarshal(b, &l) != nil || len(l.Payload) == 0 || json.Unmarshal(l.Payload, &it) != nil {
		return
	}
	at := parseTime(l.Timestamp)
	switch l.Type {
	case "session_meta":
		p.workdir(it.Cwd)
		if p.info.Started.IsZero() {
			p.info.Started = at
		}
	case "compacted":
		p.add(Item{Kind: Note, Time: at, Text: "The agent replaced the earlier messages with a summary."})
	case "event_msg":
		// The user message is also in a response_item, where it is not
		// possible to tell it from the instructions of Codex.
		if it.Type == "user_message" {
			p.add(Item{Kind: UserText, Time: at, Text: text(it.Message)})
		}
	case "response_item":
		switch it.Type {
		case "message":
			if it.Role == "assistant" {
				p.add(Item{Kind: AgentText, Time: at, Text: text(it.Content)})
			}
		case "function_call", "custom_tool_call", "local_shell_call":
			raw := it.Arguments
			if raw == nil {
				raw = it.Input
			}
			if raw == nil {
				raw = it.Action
			}
			// The arguments are JSON in a string.
			var s string
			if json.Unmarshal(raw, &s) == nil && json.Valid([]byte(s)) {
				raw = json.RawMessage(s)
			}
			name := it.Name
			if name == "" {
				name = "shell"
			}
			p.add(Item{Kind: ToolCall, Time: at, Tool: name, Text: toolInput(raw)})
		case "function_call_output", "custom_tool_call_output", "local_shell_call_output":
			s, failed := codexOutput(it.Output)
			p.add(Item{Kind: ToolResult, Time: at, Text: s, Failed: failed})
		}
	}
}

// codexOutput reads the output of a tool of Codex: a text, a list of parts,
// or an object with the output and the exit code, which can be JSON in a
// string.
func codexOutput(raw json.RawMessage) (string, bool) {
	s := text(raw)
	if s != "" && strings.HasPrefix(s, "{") {
		raw = json.RawMessage(s)
	}
	var o struct {
		Output   string          `json:"output"`
		Content  json.RawMessage `json:"content"`
		Success  *bool           `json:"success"`
		Metadata struct {
			ExitCode int `json:"exit_code"`
		} `json:"metadata"`
	}
	if json.Unmarshal(raw, &o) == nil {
		failed := o.Metadata.ExitCode != 0 || o.Success != nil && !*o.Success
		if o.Output != "" {
			return o.Output, failed
		}
		if t := text(o.Content); t != "" {
			return t, failed
		}
	}
	return s, false
}
