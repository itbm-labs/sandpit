package cli

import (
	"context"
	"encoding/base64"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Notifications in an attached terminal.
//
// Many agent programs write a notification sequence (OSC 9, OSC 777 or
// OSC 99) to their terminal when they need the user. The daemon tells the
// user the same thing on the desktop. agentNotes sits between the output
// of the agent and the terminal of the user, so that the user gets one
// notification and not two:
//
//   - It takes the sequences of the agent out of the output, and holds each
//     one for a short time. While the agent waits for the user, it holds the
//     sequence until the daemon tells the user: the daemon does this when
//     the user is not at the terminal any more.
//   - It drops a notification when the daemon told the user about the same
//     state of the agent, or when the agent goes on. Else it writes the
//     notification again, with clean text, a limit, and the name of the
//     sandbox. The text comes from the sandbox, so the user must see that.
//   - It drops the notifications at the start of an attach. The guest sends
//     the last output of the session again, with its old sequences.
//   - It writes the notifications that the daemon sends to the terminal
//     (field terminal of the notification event), in the form that the
//     terminal of the user knows.
//
// BEL and all other output pass as they are.

// The tests change these times.
var (
	// noteHold is how long a notification of the agent waits for the
	// notification event of the daemon. The guest agent can need 2.5
	// seconds to be sure of the end of a task, and the daemon waits one
	// more second before it tells the user.
	noteHold = 5 * time.Second
	// noteReplay is the time after the first output of an attach in which
	// a notification is an old one.
	noteReplay = 2 * time.Second
)

const (
	// maxAgentNotes is the largest number of notifications of the agent in
	// agentNotesWindow that go to the terminal.
	maxAgentNotes    = 6
	agentNotesWindow = time.Minute
)

// agentNotes is the output of an attached agent session. Use
// newAgentNotes, and call stop at the end.
type agentNotes struct {
	// out is the terminal, or the modeWriter of the attach.
	out    io.Writer
	getenv func(string) string
	name   string
	cancel context.CancelFunc

	mu     sync.Mutex
	filter agentstate.Filter
	// held is the text of a notification of the agent that waits for the
	// event of the daemon. timer ends the wait.
	held  string
	timer *time.Timer
	// tells are the states that the daemon tells the user about
	// (notifications.events in the settings).
	tells []string
	// state is the present state of the agent, or "", and since is when it
	// started on the clock of this host.
	state string
	since time.Time
	// told tells that the daemon told the user about the present state of
	// the agent. nowhere tells that no program showed its notification.
	told, nowhere bool
	// replay is set before the first output. The notifications before
	// replayEnd are old.
	replay    bool
	replayEnd time.Time
	// noEvents tells that no events come, so that a wait has no use.
	noEvents bool
	times    []time.Time
	// queue has the sequences that wait for a safe place in the output.
	queue   []byte
	stopped bool
}

// newAgentNotes returns the output for the agent session of the sandbox
// name, which it writes to out. It reads the events of the daemon in the
// background.
func (a *app) newAgentNotes(ctx context.Context, c *client.Client, name string, out io.Writer) *agentNotes {
	ctx, cancel := context.WithCancel(ctx)
	n := &agentNotes{out: out, getenv: a.d.Getenv, name: name, cancel: cancel, replay: true}
	go n.follow(ctx, c)
	return n
}

// Write filters the output of the agent.
func (n *agentNotes) Write(p []byte) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	out, notes := n.filter.Feed(p)
	if len(out) > 0 {
		if _, err := n.out.Write(out); err != nil {
			return 0, err
		}
	}
	if n.replay {
		n.replay, n.replayEnd = false, time.Now().Add(noteReplay)
	}
	for _, note := range notes {
		if text := note.Text(); text != "" && !note.Bell && note.State == "" && !time.Now().Before(n.replayEnd) {
			n.agentNote(text)
		}
	}
	return len(p), n.flush()
}

// restart makes the output ready for a new connection to the same session
// (reattach). The guest agent sends the last output of the session again, so
// its notifications are old, and a sequence that the old connection cut does
// not go on.
func (n *agentNotes) restart() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.filter, n.replay = agentstate.Filter{}, true
	if m, ok := n.out.(*modeWriter); ok {
		m.restart()
	}
}

// agentNote handles a notification of the agent.
func (n *agentNotes) agentNote(text string) {
	switch {
	case n.stopped:
	case n.noEvents:
		n.passAgentNote(text)
	default:
		// Some agents write more than one sequence for the same thing, so
		// the last one is enough.
		n.held = text
		if n.timer == nil {
			n.wait(noteHold)
		}
	}
}

// wait calls due after the time d.
func (n *agentNotes) wait(d time.Duration) {
	n.timer = time.AfterFunc(d, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.due()
	})
}

// due ends the wait of a notification of the agent, when the daemon does
// not tell the user the same thing later.
func (n *agentNotes) due() {
	n.timer = nil
	if n.held == "" {
		return
	}
	if n.daemonTells() {
		if agentstate.State(n.state).Waiting() {
			return // event ends the wait
		}
		// The daemon tells the end of a task at once, or not at all.
		if d := noteHold/2 - time.Since(n.since); d > 0 {
			n.wait(d)
			return
		}
	}
	n.release()
}

// daemonTells tells if the daemon can still tell the user about the present
// state of the agent.
func (n *agentNotes) daemonTells() bool {
	return !n.noEvents && !n.told && !n.nowhere && slices.Contains(n.tells, n.state)
}

// release writes the notification of the agent that waits, when the user
// does not know its state from the daemon.
func (n *agentNotes) release() {
	text := n.held
	n.drop()
	if text != "" && !n.told {
		n.passAgentNote(text)
		_ = n.flush()
	}
}

// drop forgets the notification of the agent that waits.
func (n *agentNotes) drop() {
	n.held = ""
	if n.timer != nil {
		n.timer.Stop()
		n.timer = nil
	}
}

func (n *agentNotes) passAgentNote(text string) {
	now := time.Now()
	for len(n.times) > 0 && now.Sub(n.times[0]) >= agentNotesWindow {
		n.times = n.times[1:]
	}
	if len(n.times) >= maxAgentNotes {
		return
	}
	n.times = append(n.times, now)
	n.queue = append(n.queue, noteSequence(n.getenv, n.name, text)...)
}

// flush writes the sequences that wait, when the output of the agent is
// not in the middle of a sequence or of a character.
func (n *agentNotes) flush() error {
	if len(n.queue) == 0 || !n.filter.Ground() {
		return nil
	}
	_, err := n.out.Write(n.queue)
	n.queue = nil
	return err
}

// stop ends the notifications. With release, it writes the one that waits
// first. After stop, only Write writes to the terminal. stop does nothing
// more when the terminal does not take the last output in modeResetWait.
func (n *agentNotes) stop(release bool) {
	n.cancel()
	for end := time.Now().Add(modeResetWait); !n.mu.TryLock(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			return
		}
	}
	defer n.mu.Unlock()
	if release && !n.stopped && !n.daemonTells() {
		n.release()
	}
	n.drop()
	n.stopped = true
}

// follow reads the events of the sandbox until ctx ends.
func (n *agentNotes) follow(ctx context.Context, c *client.Client) {
	stream, err := c.Events(ctx, client.EventFilter{Types: []string{"agent.state", "notification"}, Sandbox: n.name})
	if err == nil {
		defer stream.Close()
		n.present(ctx, c)
		for {
			var ev api.Event
			if ev, err = stream.Next(); err != nil {
				break
			}
			n.event(ev)
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.noEvents = true
	if !n.stopped {
		n.release()
	}
}

// present gets the present state of the agent, and the states that the
// daemon tells the user about. With an older daemon, tells stays empty, and
// a notification of the agent waits only for the time noteHold.
func (n *agentNotes) present(ctx context.Context, c *client.Client) {
	var tells []string
	if info, err := c.SystemInfo(ctx); err == nil && info.Notifications != nil {
		tells = info.Notifications.Events
	}
	sb, err := c.GetSandbox(ctx, n.name)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.tells = tells
	if err != nil || sb.AgentStatus == nil {
		return
	}
	n.state, n.since = string(sb.AgentStatus.State), sb.AgentStatus.Since
	if now := time.Now(); n.since.After(now) {
		n.since = now // the clock of a remote daemon can be fast
	}
	// The user knows an older state from the daemon.
	n.told = n.daemonTells() && time.Since(n.since) > noteHold
}

// event handles an event of the daemon. The title and the message can hold
// text of the sandbox.
func (n *agentNotes) event(ev api.Event) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stopped {
		return
	}
	switch ev.Type {
	case "agent.state":
		// The agent goes on, so its next notification is a new one. An
		// agent that becomes idle after its task says nothing new. An
		// agent that tells the type of its wait later still waits.
		s, _ := ev.Data["state"].(string)
		previous, _ := ev.Data["previous"].(string)
		if s != string(agentstate.Idle) && s != previous && !(agentstate.State(s).Waiting() && agentstate.State(previous).Waiting()) {
			n.told, n.nowhere = false, false
		}
		if slices.Contains(n.tells, n.state) && !slices.Contains(n.tells, s) {
			n.drop() // the agent does not need the user any more
		}
		if s != n.state {
			n.state, n.since = s, time.Now()
		}
	case "notification":
		event, _ := ev.Data["event"].(string)
		title, _ := ev.Data["title"].(string)
		message, _ := ev.Data["message"].(string)
		shownBy, _ := ev.Data["shown_by"].(string)
		terminal, _ := ev.Data["terminal"].(bool)
		switch {
		case !agentstate.State(event).Valid():
		case terminal || shownBy != string(api.NotificationInfoShownByNone):
			n.told = true
			n.drop()
		default:
			n.nowhere = true
			if n.timer == nil {
				n.release()
			}
		}
		if terminal {
			n.queue = append(n.queue, noteSequence(n.getenv, title, message)...)
			_ = n.flush()
		}
	}
}

// noteSequence returns the sequence that shows a notification in the
// terminal of the user. title and body can hold untrusted text: the result
// has only clean text. No environment variable tells for sure what a
// terminal knows, so a terminal that is not in the lists gets the most
// common form (OSC 9) and BEL. A terminal ignores an OSC that it does not
// know.
func noteSequence(getenv func(string) string, title, body string) []byte {
	title, body = agentstate.CleanMessage(title), agentstate.CleanMessage(body)
	if title == "" {
		title, body = body, ""
	}
	if title == "" {
		return nil
	}
	term, program := getenv("TERM"), getenv("TERM_PROGRAM")
	line := agentstate.Note{Title: title, Body: body}.Text()
	if line[0] >= '0' && line[0] <= '9' {
		// ConEmu and other terminals use OSC 9 with a number for commands.
		line = "Sandpit: " + line
	}
	osc9 := "\x1b]9;" + line + "\x1b\\"
	// A semicolon ends the title.
	osc777 := "\x1b]777;notify;" + strings.ReplaceAll(title, ";", ",") + ";" + body + "\x1b\\"
	switch {
	case getenv("TMUX") != "" || strings.HasPrefix(term, "tmux"):
		// tmux gives the sequence to its terminal only when its option
		// allow-passthrough is on. The bell marks the window in tmux.
		return []byte("\x1bPtmux;" + strings.ReplaceAll(osc9, "\x1b", "\x1b\x1b") + "\x1b\\\a")
	case term == "" || term == "dumb" || term == "linux" || strings.HasPrefix(term, "screen"):
		// The Linux console writes the text of a sequence that it does not
		// know. GNU screen uses the string of some sequences as a title.
		return []byte("\a")
	case term == "xterm-kitty" || getenv("KITTY_WINDOW_ID") != "":
		// With o=unfocused, kitty shows nothing while the user looks at
		// the window. The parts with the same i are one notification, and
		// d=1 marks the last part.
		return []byte("\x1b]99;i=sandpit:d=0:o=unfocused:e=1;" + base64.StdEncoding.EncodeToString([]byte(title)) + "\x1b\\" +
			"\x1b]99;i=sandpit:d=1:p=body:e=1;" + base64.StdEncoding.EncodeToString([]byte(body)) + "\x1b\\")
	case strings.HasPrefix(term, "foot"):
		return []byte(osc777)
	case strings.HasPrefix(term, "rxvt") || getenv("VTE_VERSION") != "":
		// Some of these terminals do not have the extension for OSC 777.
		return []byte(osc777 + "\a")
	case program == "iTerm.app" || program == "WezTerm" || program == "ghostty" || term == "xterm-ghostty" || program == "WarpTerminal":
		return []byte(osc9)
	}
	return []byte(osc9 + "\a")
}
