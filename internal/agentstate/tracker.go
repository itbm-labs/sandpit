package agentstate

import (
	"fmt"
	"time"
)

// The times of the Tracker.
const (
	// silenceTime: an agent with no hooks that writes nothing for this
	// time is idle. This is a guess.
	silenceTime = 30 * time.Second
	// hookSilenceTime is silenceTime for an agent with hooks. The hooks
	// tell each normal end of a task, and an agent program with a full
	// screen writes the whole time while it works.
	hookSilenceTime = 3 * time.Minute
	// startSilenceTime: an agent with no hooks that wrote its first output
	// and then nothing for this time shows its prompt.
	startSilenceTime = 2 * time.Second
	// maxStartTime is the longest time of the state Starting.
	maxStartTime = 30 * time.Second
	// answerTime: when the agent does nothing for this time after an
	// answer of the user, it still waits, for example for the answer to
	// the next question.
	answerTime = 5 * time.Second
	// interruptTime: when the agent does nothing for this time after Esc
	// or Ctrl-C, the task stopped.
	interruptTime = 3 * time.Second
	// interruptMax is the longest time between Esc or Ctrl-C and the end
	// of the task.
	interruptMax = 30 * time.Second
	// queueTime: the user gave the agent another task while it worked, or a
	// hook of the user can send the agent back to work. When the agent does
	// nothing for this time after the end of a task, it has no more work.
	queueTime = 2500 * time.Millisecond
	// confirmTime: when the agent does nothing for this time after it asked
	// for a permission, no hook of the user answers, and it waits.
	confirmTime = 2 * time.Second
	// lateTime: a late report of a wait that comes in this time after the
	// answer of the user is for the same wait.
	lateTime = 30 * time.Second
	// activeTime: when the agent writes the whole time for this time, it
	// works, also when it told that it finished.
	activeTime = 5 * time.Second
	// activeChunks is the number of writes in one second of an agent that
	// works. A program that waits can write a clock each second.
	activeChunks = 3
	// echoTime: output that follows the input of the user in this time is
	// the echo of the input.
	echoTime = 500 * time.Millisecond
	// bellEchoTime: a BEL that follows the input of the user in this time
	// is an answer to a key, for example to a wrong key.
	bellEchoTime = 1500 * time.Millisecond
	// redrawTime: output that follows a new size of the terminal in this
	// time is a redraw.
	redrawTime = 2 * time.Second
	// noteDelay is the time that the hooks have to tell why the agent
	// wrote a notification or a new state.
	noteDelay = 2 * time.Second
	// longCommand is the shortest time of a shell command that is a task.
	longCommand = 10 * time.Second
	// promptTime: a question that follows the end of a task in this time
	// is only the prompt of the agent.
	promptTime = 2 * time.Second
	// quitTime: when the program ends in this time after Ctrl-C or
	// Ctrl-D, the user ended it.
	quitTime = 5 * time.Second
)

// Tracker finds the state of an agent session. It has no clock: each
// method gets the time now, which must not go back. Tick does the changes
// that the time causes, and Next tells when to call it. A Tracker is not
// safe for concurrent use.
type Tracker struct {
	// shell is set while the program is a shell that waits for commands:
	// the state comes from the commands that it runs (Process), not from
	// its output.
	shell bool
	// once is set for a program that runs one prompt and ends (OnePrompt).
	// last is then the end of the task that the program told, or nil.
	once bool
	last *Status

	st    Status
	seq   uint64
	start time.Time
	ended bool

	// hooks is set while an agent program with hooks runs.
	hooks bool
	// tells is set while a program runs that tells its state in the
	// terminal output (OSC 7501).
	tells bool
	// lastAt is the time of the last report in the clock of the guest.
	lastAt int64
	// waitKey is the tool call that the agent waits for.
	waitKey string
	// unsure is set while the type of the wait is not sure.
	unsure bool
	// single is set when the first answer ends the wait.
	single bool
	// queued is set when the agent got another task while it worked.
	queued bool

	// fallback is the state that comes back when the agent shows no
	// activity until fallbackAfter passed. The current state is then a
	// guess that turned out to be wrong.
	fallback      *Status
	fallbackFrom  time.Time
	fallbackAfter time.Duration
	// fallbackEnd ends the fallback of an interrupt.
	fallbackEnd time.Time
	// answered is set while the state comes from an answer of the user.
	answered bool
	// hidden is the wait that ended with a guess, for example because the
	// user pressed a key. It comes back when the agent tells that it still
	// waits.
	hidden *Status
	// silenced is the state before the output stopped. It comes back when
	// the output goes on.
	silenced *Status

	// note is a terminal notification that waits for a report of a hook.
	note    *Note
	noteDue time.Time

	busy      bool // the shell runs a command
	busySince time.Time

	lastTyped     time.Time
	lastInterrupt time.Time
	lastRedraw    time.Time
	lastOut       time.Time // the last output that is not an echo
	lastActive    time.Time // the last time with activeChunks writes in a second
	bucket        time.Time // the start of the current second of output
	bucketCount   int
	activeSince   time.Time // the start of the activity, or zero
}

// NewTracker returns the Tracker of an agent program that starts now.
func NewTracker(now time.Time) *Tracker {
	t := &Tracker{start: now, lastOut: now, lastActive: now}
	t.set(Starting, SourceProcess, false, "", now)
	return t
}

// OnePrompt tells that the program runs one prompt and then ends (see
// RunsOnePrompt). The program can work for a long time with no output, and
// after the end of a turn it can wait for a command in the background and
// start again. Thus only its end (Exit) ends the state Working. Call it
// before the first input.
func (t *Tracker) OnePrompt() { t.once = true }

// Status returns the state now.
func (t *Tracker) Status() Status { return t.st }

// Waiting tells if the agent waits for the user, or if only a guess tells
// that it does not wait any more. The report of the end of a tool call is
// then of use.
func (t *Tracker) Waiting() bool { return t.st.State.Waiting() || t.hidden != nil }

// set makes a new state. The same state again keeps its start and its
// number, but a better source and a new message replace the old ones.
func (t *Tracker) set(s State, src Source, guess bool, msg string, now time.Time) {
	t.fallback, t.silenced, t.note, t.answered, t.hidden = nil, nil, nil, false, nil
	if t.once && src != SourceProcess {
		switch s {
		case Finished, Failed:
			t.last = &Status{State: s, Message: msg}
			s, guess, msg = Working, false, ""
		case Idle:
			s = Working
		}
	}
	if t.st.State == s {
		if guess && !t.st.Guess {
			return
		}
		t.st.Source, t.st.Guess = src, guess
		if msg != "" {
			t.st.Message = msg
		}
		return
	}
	t.seq++
	t.st = Status{State: s, Source: src, Guess: guess, Message: msg, Since: now, Seq: t.seq}
}

// guessUntil makes a new state that is a guess. When the agent shows no
// activity for the time after, the state back comes back.
func (t *Tracker) guessUntil(s State, back Status, after time.Duration, now time.Time) {
	t.set(s, SourceOutput, true, "", now)
	t.fallTo(back, after, now)
}

// fallTo makes back the state when the agent shows no activity for the
// time after.
func (t *Tracker) fallTo(back Status, after time.Duration, now time.Time) {
	t.fallback, t.fallbackFrom, t.fallbackAfter, t.fallbackEnd = &back, now, after, time.Time{}
}

// hide makes the state Working, because the agent probably does not wait
// any more. When it shows no activity for the time after, the state back
// comes back.
func (t *Tracker) hide(back Status, after time.Duration, now time.Time) {
	wait := t.st
	t.guessUntil(Working, back, after, now)
	t.hidden = &wait
}

// waits brings the hidden wait back, and ends the doubt about a wait: the
// agent told that it waits.
func (t *Tracker) waits() {
	if t.hidden != nil {
		t.st = *t.hidden
		t.fallback, t.silenced, t.note, t.answered, t.hidden = nil, nil, nil, false, nil
	}
	if t.st.Pending() {
		t.st.Guess = false
	}
}

// Report handles a report of a hook. The report must be checked.
func (t *Tracker) Report(r Report, now time.Time) {
	if t.ended {
		return
	}
	if r.At > 0 {
		if r.At < t.lastAt {
			return
		}
		t.lastAt = r.At
	}
	t.hooks = r.Event != EventEnd
	if t.once && r.Pending && r.Event == EventPermission {
		return // no user can answer
	}
	st := t.st.State
	// A guess can hide a wait.
	hidden := t.hidden != nil
	if hidden && (st == Working || r.Event == EventAnswer || r.Key != "" && r.Key == t.waitKey) {
		st = t.hidden.State
	}
	queued := t.queued
	switch r.Event {
	case EventTool, EventAnswer, EventPermission, EventQuestion:
	default:
		t.queued = r.Event == EventPrompt && (queued || st.Waiting() || st == Working && !t.st.Guess)
	}
	switch r.Event {
	case EventStart:
		t.set(Idle, SourceHook, false, "", now)
	case EventPrompt, EventBackground:
		t.st.Message = ""
		t.set(Working, SourceHook, false, "", now)
	case EventTool:
		if st.Waiting() && (r.Key == "" || t.waitKey == "" || r.Key == t.waitKey) {
			t.set(Working, SourceHook, false, "", now)
		}
	case EventAnswer:
		if st.Waiting() {
			t.set(Working, SourceHook, false, "", now)
		}
	case EventPermission, EventQuestion:
		s := WaitingPermission
		if r.Event == EventQuestion {
			s = WaitingInput
		}
		if hidden && t.st.State == Idle && now.Sub(t.st.Since) > lateTime {
			hidden, t.hidden = false, nil
		}
		if r.Late && (hidden || t.st.State.Waiting()) {
			// The answer of the user did not end the wait, or no hook of
			// the user answered.
			t.waits()
			if t.unsure && r.Event == EventPermission {
				// The same wait: the user needs no second notification.
				t.st.State, t.unsure = WaitingPermission, false
			}
			return
		}
		if t.st.State == WaitingPermission && s == WaitingInput && r.Message == "" {
			return // it tells only that the agent waits
		}
		if (t.st.State == Finished || t.st.State == Failed) && r.Message == "" && now.Sub(t.st.Since) < promptTime {
			return
		}
		t.waitKey, t.unsure = r.Key, r.Unsure
		t.single = r.Single || r.Event == EventPermission
		t.set(s, SourceHook, r.Pending && r.Event == EventPermission, r.Message, now)
	case EventStop:
		if queued && t.st.State == Working || r.Pending && t.st.State != Finished && t.st.State != Failed {
			// The agent can start the next task at once, with no report,
			// or a hook of the user did not let it stop.
			t.set(Working, SourceHook, false, "", now)
			t.fallTo(Status{State: Finished, Source: SourceHook, Message: r.Message}, queueTime, now)
			return
		}
		t.end(Finished, r.Message, now)
	case EventFail:
		t.end(Failed, r.Message, now)
	case EventInterrupt:
		t.set(Idle, SourceHook, false, "", now)
	case EventIdle:
		t.stop(now)
		if t.st.State != Finished && t.st.State != Failed {
			t.set(Idle, SourceHook, false, "", now)
		}
	case EventEnd:
		t.stop(now)
		if t.st.State != Finished && t.st.State != Failed {
			t.set(Idle, SourceHook, false, "", now)
		}
	}
}

// end handles the report of the end of a task.
func (t *Tracker) end(s State, msg string, now time.Time) {
	t.st.Message = ""
	if t.st.Source != SourceTerminal { // else a slow hook tells the same end
		t.again(s, now)
	}
	t.set(s, SourceHook, false, msg, now)
}

// ending tells if the agent told the end of its task and can have more work.
func (t *Tracker) ending() bool {
	return t.fallback != nil && (t.fallback.State == Finished || t.fallback.State == Failed)
}

// stop ends the wait for more work of an agent that told the end of its
// task.
func (t *Tracker) stop(now time.Time) {
	if t.ending() {
		t.goBack(now)
	}
}

// goBack makes the fallback the state.
func (t *Tracker) goBack(now time.Time) {
	back, wait := *t.fallback, t.hidden
	t.fallback, t.answered, t.hidden = nil, false, nil
	if back.Seq == 0 {
		t.set(back.State, back.Source, back.Guess, back.Message, now)
		if t.st.Guess {
			t.hidden = wait
		}
		return
	}
	t.st = back
	t.waits() // the agent was quiet for a longer time than confirmTime
}

// again makes a new occurrence of the state s when the agent finished a
// second task and no hook told the start of it. A report that comes at
// once after the first one is for the same task.
func (t *Tracker) again(s State, now time.Time) {
	if t.st.State == s && now.Sub(t.st.Since) >= promptTime {
		t.seq++
		t.st.Since, t.st.Seq = now, t.seq
	}
}

// Notify handles a notification in the terminal output.
func (t *Tracker) Notify(n Note, now time.Time) {
	if t.ended || t.shell && !t.busy {
		// A shell rings the bell for a wrong key.
		return
	}
	if n.State != "" {
		t.program(n, now)
		return
	}
	if n.Bell && (t.once || now.Sub(t.lastTyped) < bellEchoTime) {
		return
	}
	if t.told() {
		if s, sure := classify(n.Text()); sure && s == WaitingPermission && t.pending() {
			t.waits()
			return
		}
		if t.st.State == Working && t.note == nil && !t.ending() {
			t.note, t.noteDue = &n, now.Add(noteDelay)
		}
		return
	}
	t.setNote(n, now)
}

func (t *Tracker) setNote(n Note, now time.Time) {
	text := n.Text()
	s, sure := classify(text)
	if n.Bell && t.st.State.Waiting() {
		return
	}
	t.again(s, now)
	t.set(s, SourceTerminal, !sure, text, now)
}

// Output handles output of the agent program.
func (t *Tracker) Output(now time.Time) {
	if t.ended || now.Sub(t.lastTyped) < echoTime || now.Sub(t.lastRedraw) < redrawTime {
		return
	}
	t.lastOut = now
	if now.Sub(t.bucket) >= time.Second {
		if t.bucketCount < activeChunks || now.Sub(t.bucket) >= 2*time.Second {
			t.activeSince = time.Time{}
		}
		t.bucket, t.bucketCount = now, 0
	}
	t.bucketCount++
	if t.bucketCount >= activeChunks {
		t.lastActive = now
		if t.activeSince.IsZero() {
			t.activeSince = t.bucket
		}
	}
	if t.shell && !t.told() {
		return
	}
	if !t.told() {
		switch {
		case t.silenced != nil:
			t.st, t.silenced = *t.silenced, nil
			return
		case t.fallback != nil && t.fallbackEnd.IsZero():
			// The program did not only show the key of the user, so it
			// works. Now only the end of the output ends the guess.
			t.fallback, t.answered, t.hidden = nil, false, nil
			return
		}
	}
	if t.activeSince.IsZero() || now.Sub(t.activeSince) < activeTime {
		return
	}
	switch {
	case t.answered:
		// The user answered and the agent works: this is not a guess.
		src := t.hidden.Source
		t.set(Working, src, false, "", now)
	case t.silenced != nil:
		t.st, t.silenced = *t.silenced, nil
	case t.st.State == Working:
	case t.st.State.Waiting() && t.told():
		// A dialog can have an animation. But when the user pressed a
		// key, it was probably an answer that Input does not know. And
		// when it is not sure that the agent waits, a hook of the user
		// probably allowed the tool call.
		if t.lastTyped.After(t.st.Since) || t.st.Pending() && now.Sub(t.st.Since) >= activeTime {
			t.hide(t.st, answerTime, now)
		}
	case t.st.State == Starting && t.told():
	case now.Sub(t.st.Since) < activeTime:
		// The output can be the end of the last task.
	default:
		t.guessUntil(Working, t.st, activeTime, now)
	}
}

// Redraw tells that the terminal has a new size or a new user, so that
// the program writes its screen again.
func (t *Tracker) Redraw(now time.Time) { t.lastRedraw = now }

// Input handles input of the user.
func (t *Tracker) Input(in Input, now time.Time) {
	if t.ended || !in.Typed {
		return
	}
	t.lastTyped = now
	t.activeSince = time.Time{}
	if in.Interrupt {
		t.lastInterrupt = now
	}
	st := t.st.State
	switch {
	case t.shell && !t.told():
		if st.Waiting() && (in.Submit || in.Choice || in.Interrupt) {
			// The command goes on, or Process tells its end.
			t.set(Working, SourceProcess, false, "", now)
		}
	case st.Waiting() && in.Interrupt:
		t.set(Idle, SourceOutput, true, "", now)
	case st.Waiting() && (in.Submit || in.Choice):
		back := t.st
		if st == WaitingPermission || t.single {
			// After the answer No, an agent can stop and tell nothing.
			back = idleGuess
		}
		t.hide(back, answerTime, now)
		t.answered = true
	case st == Working && t.answered:
		t.fallbackFrom = now
		if in.Interrupt {
			t.fallback = &idleGuess
		}
	case st == Working && in.Interrupt:
		t.fallback = &idleGuess
		t.fallbackFrom, t.fallbackAfter, t.fallbackEnd = now, interruptTime, now.Add(interruptMax)
	case !st.Waiting() && st != Working && in.Submit && !t.told():
		t.guessUntil(Working, t.st, answerTime, now)
	}
}

// idleGuess is the state of an agent that probably stopped its task.
var idleGuess = Status{State: Idle, Source: SourceOutput, Guess: true}

// Process tells what the program is now. shell tells that it is a shell
// that waits for commands, and busy tells that a command runs. A shell can
// replace itself with another program.
func (t *Tracker) Process(shell, busy bool, now time.Time) {
	if t.ended {
		return
	}
	if !shell {
		t.shell, t.busy = false, false
		return
	}
	if t.shell && busy == t.busy && t.st.State != Starting {
		return
	}
	t.shell = true
	was := t.busy
	t.busy = busy
	if busy {
		t.busySince = now
		if !t.told() {
			t.set(Working, SourceProcess, false, "", now)
		}
		return
	}
	// The agent program in the shell can end with no report.
	t.stop(now)
	t.hooks, t.tells = false, false
	switch {
	case was && (t.st.State == Finished || t.st.State == Failed):
	case was && t.st.Source != SourceHook && now.Sub(t.busySince) >= longCommand:
		t.set(Finished, SourceProcess, false, "", now)
	default:
		t.set(Idle, SourceProcess, false, "", now)
	}
}

// Exit handles the end of the agent program. No other input changes the
// state after it.
func (t *Tracker) Exit(code int, now time.Time) {
	if t.ended {
		return
	}
	t.stop(now)
	t.ended = true
	quit := !t.lastInterrupt.IsZero() && now.Sub(t.lastInterrupt) < quitTime
	failed := t.last != nil && t.last.State == Failed
	if (code == 0 || t.shell || quit) && !failed {
		// The exit code of a shell is the code of its last command.
		if t.st.State != Finished && t.st.State != Failed {
			msg := ""
			if t.last != nil {
				msg = t.last.Message
			}
			t.set(Finished, SourceProcess, false, msg, now)
		}
		t.st.Guess = false
		t.fallback, t.silenced, t.note = nil, nil, nil
		return
	}
	t.st.Message = ""
	t.again(Failed, now)
	msg := fmt.Sprintf("The agent program ended with exit code %d", code)
	if failed && t.last.Message != "" {
		msg = t.last.Message
	}
	t.set(Failed, SourceProcess, false, msg, now)
}

// deadline returns the time of the next change that Tick makes, or zero.
func (t *Tracker) deadline() time.Time {
	if t.ended {
		return time.Time{}
	}
	if t.note != nil {
		return t.noteDue
	}
	if t.fallback != nil {
		return later(t.fallbackFrom, t.lastActive).Add(t.fallbackAfter)
	}
	if t.st.Pending() {
		return later(t.st.Since, t.lastActive).Add(confirmTime)
	}
	if t.shell && !t.told() {
		return time.Time{}
	}
	switch t.st.State {
	case Starting:
		end := t.start.Add(maxStartTime)
		if t.lastOut.After(t.start) {
			if d := t.lastOut.Add(startSilenceTime); d.Before(end) {
				return d
			}
		}
		return end
	case Working:
		if t.once {
			return time.Time{}
		}
		if t.told() {
			return later(t.st.Since, t.lastOut).Add(hookSilenceTime)
		}
		return later(t.st.Since, t.lastOut).Add(silenceTime)
	}
	return time.Time{}
}

// Next returns the time of the next call of Tick. ok is false when no time
// causes a change.
func (t *Tracker) Next() (at time.Time, ok bool) {
	at = t.deadline()
	return at, !at.IsZero()
}

// Tick does the changes that the time now causes.
func (t *Tracker) Tick(now time.Time) {
	d := t.deadline()
	if d.IsZero() || now.Before(d) {
		return
	}
	switch {
	case t.note != nil:
		n := *t.note
		t.note = nil
		t.setNote(n, now)
	case t.fallback != nil:
		was, back := t.st, *t.fallback
		if !t.fallbackEnd.IsZero() && now.After(t.fallbackEnd) {
			t.fallback, t.answered, t.hidden = nil, false, nil
			return
		}
		t.goBack(now)
		if back.Seq != 0 && !t.told() && !back.State.Waiting() {
			// A slow program can start its output later.
			t.silenced = &was
		}
		// The state that came back can be over already.
		t.Tick(now)
	case t.st.Pending():
		t.waits()
	case t.st.State == Starting:
		t.set(Idle, SourceOutput, true, "", now)
	case t.st.State == Working:
		was := t.st
		t.set(Idle, SourceOutput, true, "", now)
		t.silenced = &was
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
