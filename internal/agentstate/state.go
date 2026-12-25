// Package agentstate finds what the agent of a sandbox does now: it works,
// it waits for the user, or it finished.
//
// The guest agent runs a Tracker for the agent session of its sandbox. The
// Tracker is a state machine with no clock and no input or output, so that
// a test can give it each sequence of events. It gets these inputs, from
// the best source to the last way:
//
//   - SourceHook: the hooks of the agent program. A small command in the
//     sandbox reads the JSON of the hook (ParseHook) and sends a Report.
//   - SourceTerminal: the agent program tells its state in the terminal
//     output (OSC 7501), or it shows a notification there (OSC 9, OSC 777,
//     OSC 99 or BEL). A Filter finds them.
//   - SourceProcess: the process of the agent ended, or a shell runs a
//     command.
//   - SourceOutput: the terminal output goes on, or it stopped. This is
//     only a guess (Status.Guess).
//
// All the data comes from programs in the sandbox, so it is untrusted. A
// state is one of the values of this package, and CleanMessage makes a
// message safe and short. The daemon does these checks again, because it
// does not trust the guest agent.
package agentstate

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// State is what the agent of a sandbox does now.
type State string

// The states of an agent session.
const (
	// Starting: the agent program started and did not show its prompt.
	Starting State = "starting"
	// Working: the agent works on a task.
	Working State = "working"
	// WaitingInput: the agent asked a question and waits for the answer.
	WaitingInput State = "waiting-input"
	// WaitingPermission: the agent waits for the permission to use a tool.
	WaitingPermission State = "waiting-permission"
	// Finished: the agent completed its task, or its program ended with
	// no error.
	Finished State = "finished"
	// Failed: an error stopped the task, or the agent program ended with
	// an error.
	Failed State = "failed"
	// Idle: the agent has no task.
	Idle State = "idle"
)

// States returns each state.
func States() []State {
	return []State{Starting, Working, WaitingInput, WaitingPermission, Finished, Failed, Idle}
}

// Valid tells if s is a state of this package.
func (s State) Valid() bool { return slices.Contains(States(), s) }

// Waiting tells if the agent cannot go on without the user.
func (s State) Waiting() bool { return s == WaitingInput || s == WaitingPermission }

// Rank is the place of s in a list that shows first who needs the user: a
// smaller number needs the user more. An unknown state is last.
func (s State) Rank() int {
	switch s {
	case WaitingPermission:
		return 0
	case WaitingInput:
		return 1
	case Failed:
		return 2
	case Finished:
		return 3
	case Working:
		return 4
	case Starting:
		return 5
	case Idle:
		return 6
	}
	return 7
}

// Label is the text of s for a person, for example "waits for input". An
// unknown state gives "".
func (s State) Label() string {
	switch s {
	case Starting:
		return "starting"
	case Working:
		return "working"
	case WaitingInput:
		return "waits for input"
	case WaitingPermission:
		return "waits for permission"
	case Finished:
		return "finished"
	case Failed:
		return "failed"
	case Idle:
		return "idle"
	}
	return ""
}

// Source tells how Sandpit knows a state.
type Source string

// The sources of a state.
const (
	SourceHook     Source = "hook"
	SourceTerminal Source = "terminal"
	SourceProcess  Source = "process"
	SourceOutput   Source = "output"
)

// Valid tells if s is a source of this package.
func (s Source) Valid() bool {
	switch s {
	case SourceHook, SourceTerminal, SourceProcess, SourceOutput:
		return true
	}
	return false
}

// Status is the state of an agent session at one time.
type Status struct {
	State  State
	Source Source
	// Guess tells that the state can be wrong, for example because it
	// comes from the silence of the terminal output.
	Guess bool
	// Message is a short text of the agent, for example the first line of
	// its answer. It can be empty.
	Message string
	// Since is when the state started.
	Since time.Time
	// Seq is the number of the occurrence of the state in the session. A
	// new state has a new number. A state that comes back because a guess
	// was wrong has its old number, so that nobody hears of it again.
	Seq uint64
}

// Pending tells that the agent asked for a permission, but that it is not
// sure that it waits for the user: a hook of the user can allow the tool
// call. The status becomes sure, or it changes, after a few seconds.
func (s Status) Pending() bool { return s.State == WaitingPermission && s.Guess }

// MaxMessage is the largest number of characters of Status.Message.
const MaxMessage = 200

// maxMessageScan is the largest number of bytes of a text that
// CleanMessage reads.
const maxMessageScan = 8 << 10

// CleanMessage makes a text of the agent safe to show in one line, for
// example in a desktop notification: it takes the first line with text and
// replaces control characters, bidi controls, other invisible characters
// and bad UTF-8 with spaces. The result has no two spaces in sequence and
// at most MaxMessage characters. A cut text ends with "...". A clean text
// stays as it is.
func CleanMessage(s string) string {
	if len(s) > maxMessageScan {
		s = s[:maxMessageScan]
	}
	for line := range strings.Lines(s) {
		if out := cleanLine(line); out != "" {
			return out
		}
	}
	return ""
}

func cleanLine(s string) string {
	var b strings.Builder
	n := 0
	space := false
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || !unicode.IsPrint(r) || unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if r == ' ' {
			space = n > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			n++
			space = false
		}
		b.WriteRune(r)
		n++
		if n > MaxMessage {
			return cutLine(b.String())
		}
	}
	return b.String()
}

// cutLine cuts s to MaxMessage characters with "..." at the end.
func cutLine(s string) string {
	r := []rune(s)
	return strings.TrimRight(string(r[:MaxMessage-3]), " ") + "..."
}

// Markdown marks at the start of a line of an answer.
var markdownStart = strings.NewReplacer("**", "", "__", "", "`", "")

// answerMessage makes the message of a finished task from the answer of
// the agent. The answer is Markdown: the message has no heading marks and
// no marks for bold text and code.
func answerMessage(s string) string {
	if len(s) > maxMessageScan {
		s = s[:maxMessageScan]
	}
	for line := range strings.Lines(s) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.Trim(line, "-*_= ") == "" {
			continue
		}
		line = strings.TrimLeft(line, "#> ")
		if out := cleanLine(markdownStart.Replace(line)); out != "" {
			return out
		}
	}
	return ""
}
