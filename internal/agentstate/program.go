package agentstate

import (
	"encoding/base64"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The Program Status Protocol (OSC 7501) lets a program tell its terminal
// what it does. Codex uses it always, and Claude Code uses it when the
// terminal of the user knows it. The content of the sequence is a list of
// pairs, for example "state=blocked:kind=permission:app=codex". The
// specification is at
// https://www.superlogical.com/rex/docs/build/program-status.

const (
	// maxProgramStatus is the largest content of an OSC 7501. The program
	// must not send more, and the terminal ignores a longer sequence.
	maxProgramStatus = 4096
	// maxProgramText is the largest text of an OSC 7501 in base64.
	maxProgramText = 2732
)

// parseProgram parses the content of an OSC 7501. ok is false for a query,
// for a report that is not valid, and for the report of a part of the
// program (id): only the program itself tells the state of the agent.
func parseProgram(s string) (n Note, ok bool) {
	if len(s) > maxProgramStatus {
		return Note{}, false
	}
	pairs := map[string]string{}
	for pair := range strings.SplitSeq(s, ":") {
		if k, v, found := strings.Cut(pair, "="); found {
			pairs[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	if _, part := pairs["id"]; part {
		return Note{}, false
	}
	if n.Body, ok = programText(pairs["msg"]); !ok {
		return Note{}, false
	}
	switch pairs["state"] {
	case "idle", "clear":
		n.State = Idle
	case "working":
		n.State = Working
	case "done":
		n.State = Finished
	case "error":
		n.State = Failed
	case "blocked":
		n.State = WaitingInput
		if pairs["kind"] == "permission" {
			n.State = WaitingPermission
		}
	default:
		return Note{}, false
	}
	return n, true
}

// programText decodes a text of an OSC 7501. A text with a control
// character makes the full report invalid.
func programText(s string) (string, bool) {
	if len(s) > maxProgramText {
		return "", false
	}
	b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil || !utf8.Valid(b) || strings.ContainsFunc(string(b), unicode.IsControl) {
		return "", false
	}
	return string(b), true
}

// program handles the state that the program told in its terminal output.
// The hooks know more, so they come first (see programWithHooks).
func (t *Tracker) program(n Note, now time.Time) {
	if t.hooks {
		t.programWithHooks(n, now)
		return
	}
	t.tells = true
	if n.State == Idle {
		t.stop(now)
		if t.st.State == Finished || t.st.State == Failed {
			return
		}
	}
	msg := n.Text()
	if n.State == Working || n.State == Idle {
		msg = "" // for example the step of the task that runs now
	}
	t.set(n.State, SourceTerminal, false, msg, now)
}

// programWithHooks handles the state that a program with hooks told in its
// terminal output. It has no hook for some states: Codex tells an error, or
// the end of a turn with no answer, only in the output. The hooks get a
// short time to tell more.
func (t *Tracker) programWithHooks(n Note, now time.Time) {
	switch {
	case n.State == WaitingPermission && t.pending():
		t.waits()
	case t.st.State != Working:
	case n.State == Failed:
		t.set(Failed, SourceTerminal, false, n.Text(), now)
	case n.State == Working:
		if t.fallback != nil && t.fallback.Source == SourceTerminal {
			t.fallback = nil
		}
	case t.fallback != nil && t.fallback.Source == SourceHook && !t.answered:
		// A hook told the end already.
	default:
		msg := n.Text()
		if n.State == Idle {
			msg = ""
		}
		t.fallTo(Status{State: n.State, Source: SourceTerminal, Message: msg}, noteDelay, now)
		t.answered, t.hidden = false, nil
	}
}

// pending tells if the agent asked for a permission and it is not sure that
// it waits for the user, also when a guess hides this wait.
func (t *Tracker) pending() bool {
	return t.st.Pending() || t.hidden != nil && t.hidden.Pending()
}

// told tells if the program itself tells its states.
func (t *Tracker) told() bool { return t.hooks || t.tells }
