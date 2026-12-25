package agentstate

import (
	"testing"
	"time"
)

// sim runs a Tracker with a clock of its own.
type sim struct {
	t   *testing.T
	tr  *Tracker
	now time.Time
}

func newSim(t *testing.T, shell bool) *sim {
	now := time.Unix(1_700_000_000, 0)
	s := &sim{t: t, tr: NewTracker(now), now: now}
	if shell {
		s.tr.Process(true, false, now)
	}
	return s
}

// wait moves the clock with no output.
func (s *sim) wait(d time.Duration) *sim { return s.run(d, 0) }

// run moves the clock. The agent writes each time after the time every.
func (s *sim) run(d, every time.Duration) *sim {
	end := s.now.Add(d)
	var next time.Time
	if every > 0 {
		next = s.now
	}
	for {
		at := end
		if every > 0 && next.Before(at) {
			at = next
		}
		if tick, ok := s.tr.Next(); ok && tick.Before(at) {
			if tick.After(s.now) {
				s.now = tick
			}
			s.tr.Tick(s.now)
			if again, ok := s.tr.Next(); ok && !again.After(s.now) {
				s.t.Fatalf("Next gives %v again after Tick", again)
			}
			continue
		}
		s.now = at
		if !at.Before(end) {
			return s
		}
		s.tr.Output(s.now)
		next = next.Add(every)
	}
}

// works moves the clock while the agent shows an animation.
func (s *sim) works(d time.Duration) *sim { return s.run(d, 100*time.Millisecond) }

func (s *sim) report(r Report) *sim { s.tr.Report(r, s.now); return s }
func (s *sim) event(e Event) *sim   { return s.report(Report{Event: e}) }
func (s *sim) key(k string) *sim {
	var in InputScanner
	s.tr.Input(in.Scan([]byte(k)), s.now)
	return s
}
func (s *sim) note(text string) *sim { s.tr.Notify(Note{Body: text}, s.now); return s }
func (s *sim) bell() *sim            { s.tr.Notify(Note{Bell: true}, s.now); return s }

func (s *sim) want(state State, src Source, guess bool) *sim {
	s.t.Helper()
	st := s.tr.Status()
	if st.State != state || st.Source != src || st.Guess != guess {
		s.t.Fatalf("the state is %s from %s (guess %v), want %s from %s (guess %v)", st.State, st.Source, st.Guess, state, src, guess)
	}
	return s
}

func (s *sim) message(want string) *sim {
	s.t.Helper()
	if got := s.tr.Status().Message; got != want {
		s.t.Fatalf("the message is %q, want %q", got, want)
	}
	return s
}

func TestTrackerHooks(t *testing.T) {
	s := newSim(t, false).want(Starting, SourceProcess, false)
	s.works(time.Second).event(EventStart).want(Idle, SourceHook, false)
	s.wait(time.Hour).want(Idle, SourceHook, false)
	s.key("fix the bug\r").want(Idle, SourceHook, false)
	s.event(EventPrompt).want(Working, SourceHook, false)
	// A long tool call: the agent shows its animation.
	s.works(20*time.Minute).want(Working, SourceHook, false)
	s.report(Report{Event: EventPermission, Message: "Permission to use Bash", Key: "a1"})
	s.want(WaitingPermission, SourceHook, false).message("Permission to use Bash")
	s.wait(time.Hour).want(WaitingPermission, SourceHook, false)
	// The answer.
	s.key("1").want(Working, SourceOutput, true).message("")
	s.works(6*time.Second).want(Working, SourceHook, false)
	s.report(Report{Event: EventStop, Message: "Fixed."}).want(Finished, SourceHook, false).message("Fixed.")
	s.wait(time.Hour).want(Finished, SourceHook, false)
	s.event(EventPrompt).want(Working, SourceHook, false).message("")
	s.report(Report{Event: EventFail, Message: "Rate limit"}).want(Failed, SourceHook, false).message("Rate limit")
	s.event(EventEnd).want(Failed, SourceHook, false)
	s.tr.Exit(0, s.now)
	s.want(Failed, SourceHook, false)
}

// TestTrackerNextQuestion: an answer that does not end the wait.
func TestTrackerNextQuestion(t *testing.T) {
	s := newSim(t, false).event(EventStart).event(EventPrompt)
	s.report(Report{Event: EventQuestion, Message: "Which one?"})
	first := s.tr.Status()
	s.key("\r").want(Working, SourceOutput, true)
	s.wait(4*time.Second).want(Working, SourceOutput, true)
	s.wait(2*time.Second).want(WaitingInput, SourceHook, false).message("Which one?")
	if got := s.tr.Status(); got.Seq != first.Seq || !got.Since.Equal(first.Since) {
		t.Errorf("the wait is a new one: %+v, want %+v", got, first)
	}
	// The report that the agent sends some seconds later is for the same
	// wait, also after another key.
	s.key("\r").report(Report{Event: EventPermission, Message: "Claude needs your permission", Late: true})
	s.want(WaitingInput, SourceHook, false).message("Which one?")
	if got := s.tr.Status(); got.Seq != first.Seq {
		t.Errorf("the late report made a new wait: %+v", got)
	}
}

// TestTrackerLastOutput: the agent shows its answer and its prompt after
// the report of the end.
func TestTrackerLastOutput(t *testing.T) {
	s := newSim(t, false).event(EventStart).event(EventPrompt).works(time.Minute)
	s.event(EventStop).works(4*time.Second).want(Finished, SourceHook, false)
	s.wait(time.Minute).works(6*time.Second).want(Working, SourceOutput, true)
	s.wait(6*time.Second).want(Finished, SourceHook, false)
}

// TestTrackerUnsureWait: Claude Code tells first only that it waits, and
// some seconds later that it waits for a permission.
func TestTrackerUnsureWait(t *testing.T) {
	s := newSim(t, false).event(EventStart).event(EventPrompt)
	s.report(Report{Event: EventPermission, Key: "a1"}).report(Report{Event: EventTool, Key: "a1"})
	s.report(Report{Event: EventQuestion, Message: "Needs your choice", Late: true, Unsure: true})
	s.want(WaitingInput, SourceHook, false).message("Needs your choice")
	first := s.tr.Status()
	s.wait(6 * time.Second).report(Report{Event: EventPermission, Message: "Claude needs your permission", Late: true})
	s.want(WaitingPermission, SourceHook, false).message("Needs your choice")
	if got := s.tr.Status(); got.Seq != first.Seq || !got.Since.Equal(first.Since) {
		t.Errorf("the correction made a new wait: %+v, want the number and the time of %+v", got, first)
	}
	// The report has no key, so the end of each tool call ends the wait.
	s.report(Report{Event: EventTool, Key: "c3"}).want(Working, SourceHook, false)
}

// TestTrackerProgram: a program that has no hooks and tells its state in
// the terminal output.
func TestTrackerProgram(t *testing.T) {
	s := newSim(t, false)
	tell := func(state State, body string) *sim { s.tr.Notify(Note{State: state, Body: body}, s.now); return s }
	tell(Idle, "").want(Idle, SourceTerminal, false)
	s.key("go\r").want(Idle, SourceTerminal, false)
	tell(Working, "Step 1").want(Working, SourceTerminal, false).message("")
	// A long step with no output is not a guess after 30 seconds.
	s.wait(2*time.Minute).want(Working, SourceTerminal, false)
	tell(WaitingPermission, "Apply?").want(WaitingPermission, SourceTerminal, false).message("Apply?")
	first := s.tr.Status()
	tell(WaitingPermission, "Apply?")
	if got := s.tr.Status(); got != first {
		t.Errorf("the same state again gives %+v, want %+v", got, first)
	}
	s.key("y").want(Working, SourceOutput, true)
	tell(Working, "").want(Working, SourceTerminal, false)
	tell(Finished, "Done").want(Finished, SourceTerminal, false).message("Done")
	first = s.tr.Status()
	s.wait(time.Minute)
	tell(Finished, "Done")
	tell(Idle, "").want(Finished, SourceTerminal, false).message("Done")
	if got := s.tr.Status(); got != first {
		t.Errorf("the same end again gives %+v, want %+v", got, first)
	}
	// The hooks know more.
	s.event(EventPrompt).want(Working, SourceHook, false)
	tell(Finished, "").want(Working, SourceHook, false)

	// A command in a shell.
	s = newSim(t, true).want(Idle, SourceProcess, false)
	tell(Finished, "").want(Idle, SourceProcess, false) // the prompt of the shell
	s.tr.Process(true, true, s.now)
	tell(WaitingInput, "Name?").want(WaitingInput, SourceTerminal, false).message("Name?")
	tell(Working, "")
	s.tr.Process(true, false, s.now)
	s.want(Idle, SourceProcess, false)
}

// TestTrackerQueue: the user gives the agent more tasks while it works.
// Claude Code tells the start of a task when the user writes it, and not
// when it begins.
func TestTrackerQueue(t *testing.T) {
	s := newSim(t, false).event(EventStart).event(EventPrompt).works(time.Second).event(EventPrompt)
	working := s.tr.Status()
	s.works(time.Second).report(Report{Event: EventStop, Message: "One."}).want(Working, SourceHook, false)
	s.works(time.Minute).want(Working, SourceHook, false)
	if got := s.tr.Status(); got != working {
		t.Errorf("the state is %+v, want %+v", got, working)
	}
	s.report(Report{Event: EventStop, Message: "Two."}).want(Finished, SourceHook, false).message("Two.")

	// The agent did both tasks in one turn.
	s.event(EventPrompt).event(EventPrompt).works(time.Second)
	s.report(Report{Event: EventStop, Message: "Both."}).want(Working, SourceHook, false)
	s.wait(3*time.Second).want(Finished, SourceHook, false).message("Both.")
	s.wait(time.Hour).want(Finished, SourceHook, false)

	// The program ends directly after the turn.
	for _, end := range []func(){
		func() { s.event(EventEnd) },
		func() { s.event(EventIdle) },
		func() { s.tr.Exit(0, s.now) },
	} {
		s.event(EventPrompt).event(EventPrompt).report(Report{Event: EventStop, Message: "Last."})
		end()
		s.want(Finished, SourceHook, false).message("Last.")
	}

	// A question in the next task.
	s = newSim(t, false).event(EventStart).event(EventPrompt).event(EventPrompt).event(EventStop)
	s.report(Report{Event: EventQuestion, Message: "Which one?"}).want(WaitingInput, SourceHook, false)
	s.event(EventAnswer).event(EventStop).want(Finished, SourceHook, false)
}

// TestTrackerParallelTools: the end of another tool call does not end the
// wait.
func TestTrackerParallelTools(t *testing.T) {
	s := newSim(t, false).event(EventStart).event(EventPrompt)
	s.report(Report{Event: EventPermission, Key: "b0"})
	s.report(Report{Event: EventTool, Key: "a0"}).want(WaitingPermission, SourceHook, false)
	s.report(Report{Event: EventTool, Key: "b0"}).want(Working, SourceHook, false)
	s.event(EventStop)
	s.report(Report{Event: EventTool, Key: "b0"}).want(Finished, SourceHook, false)
}

// TestTrackerOldReport: two hooks can run at the same time, and the first
// one can end last.
func TestTrackerOldReport(t *testing.T) {
	s := newSim(t, false).report(Report{Event: EventStart, At: 5})
	s.report(Report{Event: EventStop, At: 9}).report(Report{Event: EventPrompt, At: 7})
	s.want(Finished, SourceHook, false)
	s.report(Report{Event: EventPrompt, At: 9}).want(Working, SourceHook, false)
}

func TestTrackerInterrupt(t *testing.T) {
	// Esc while the agent works, with no report of a hook.
	s := newSim(t, false).event(EventStart).event(EventPrompt).works(10 * time.Second)
	s.key("\x1b").want(Working, SourceHook, false)
	s.works(time.Second).wait(2*time.Second).want(Working, SourceHook, false)
	s.wait(2*time.Second).want(Idle, SourceOutput, true)
	// Esc that only closes a menu.
	s.event(EventPrompt).key("\x1b").works(time.Minute).want(Working, SourceHook, false)
	s.wait(time.Minute).want(Working, SourceHook, false)
	// Esc in a permission dialog.
	s.event(EventPermission).key("\x1b").want(Idle, SourceOutput, true)
	s.event(EventInterrupt).want(Idle, SourceHook, false)
}

func TestTrackerHookSilence(t *testing.T) {
	s := newSim(t, false).event(EventStart).event(EventPrompt).works(time.Second)
	working := s.tr.Status()
	s.wait(2*time.Minute).want(Working, SourceHook, false)
	s.wait(2*time.Minute).want(Idle, SourceOutput, true)
	// One redraw is not work.
	s.works(time.Second).wait(time.Second).want(Idle, SourceOutput, true)
	s.works(7*time.Second).want(Working, SourceHook, false)
	if got := s.tr.Status(); got != working {
		t.Errorf("the state is %+v, want %+v", got, working)
	}
}

// TestTrackerGoesOn: the agent works again and no hook told it, for
// example because a hook of the user did not let it stop.
func TestTrackerGoesOn(t *testing.T) {
	s := newSim(t, false).event(EventStart).event(EventPrompt).report(Report{Event: EventStop, Message: "Done."})
	first := s.tr.Status()
	// The user types the next task: the output is an echo.
	for range 100 {
		s.key("x").run(100*time.Millisecond, 20*time.Millisecond)
	}
	s.want(Finished, SourceHook, false)
	// A clock in the status line.
	s.run(time.Minute, time.Second).want(Finished, SourceHook, false)
	s.works(7*time.Second).want(Working, SourceOutput, true)
	s.wait(6 * time.Second)
	if got := s.tr.Status(); got != first {
		t.Fatalf("the state is %+v, want the old state %+v", got, first)
	}
	s.works(7 * time.Second).report(Report{Event: EventStop, Message: "Now it is done."})
	s.want(Finished, SourceHook, false).message("Now it is done.")
	if got := s.tr.Status(); got.Seq == first.Seq {
		t.Errorf("the second end has the number of the first one")
	}
}

func TestTrackerBackground(t *testing.T) {
	s := newSim(t, false).event(EventStart).event(EventPrompt).event(EventBackground)
	s.want(Working, SourceHook, false)
}

// TestTrackerPromptQuestion: Docker Agent tells after each turn that it
// waits for the user.
func TestTrackerPromptQuestion(t *testing.T) {
	s := newSim(t, false).event(EventStart).event(EventPrompt).event(EventStop).event(EventQuestion)
	s.want(Finished, SourceHook, false)
	s.event(EventPrompt).event(EventPermission).event(EventQuestion).want(WaitingPermission, SourceHook, false)
	s.event(EventPrompt).event(EventQuestion).want(WaitingInput, SourceHook, false)
}

func TestTrackerUnknownAnswerKey(t *testing.T) {
	s := newSim(t, false).event(EventStart).event(EventPrompt).event(EventPermission)
	s.works(time.Minute).want(WaitingPermission, SourceHook, false)
	s.wait(time.Second).key("\x1b[Z").want(WaitingPermission, SourceHook, false)
	s.works(7*time.Second).want(Working, SourceOutput, true)
	s.wait(6*time.Second).want(WaitingPermission, SourceHook, false)
}

// TestTrackerOutput: an agent with no hooks and no notifications.
func TestTrackerOutput(t *testing.T) {
	s := newSim(t, false).works(time.Second).want(Starting, SourceProcess, false)
	s.wait(3*time.Second).want(Idle, SourceOutput, true)
	s.wait(time.Hour).key("hello").want(Idle, SourceOutput, true)
	s.key("\r").want(Working, SourceOutput, true)
	// A slow program that writes a line from time to time.
	s.run(5*time.Minute, 20*time.Second).want(Working, SourceOutput, true)
	s.wait(31*time.Second).want(Idle, SourceOutput, true)
	s.run(time.Second, 10*time.Second).want(Working, SourceOutput, true)
	s.wait(31*time.Second).want(Idle, SourceOutput, true)
	// A redraw for a new terminal is not work.
	s.tr.Redraw(s.now)
	s.works(time.Second).want(Idle, SourceOutput, true)
	// Enter with no task: only the echo.
	s.key("\r").run(100*time.Millisecond, 20*time.Millisecond).want(Working, SourceOutput, true)
	s.wait(6*time.Second).want(Idle, SourceOutput, true)
	// A program that starts its output later.
	s.key("\r").wait(20*time.Second).want(Idle, SourceOutput, true)
	s.run(time.Second, 10*time.Second).want(Working, SourceOutput, true)
}

// TestTrackerNoOutput: an agent that writes nothing.
func TestTrackerNoOutput(t *testing.T) {
	newSim(t, false).wait(29*time.Second).want(Starting, SourceProcess, false).wait(2*time.Second).want(Idle, SourceOutput, true)
}

func TestTrackerNotifications(t *testing.T) {
	s := newSim(t, false).works(time.Second).wait(5 * time.Second).key("\r").works(3 * time.Second)
	s.note("Codex wants to edit main.go: approval requested").want(WaitingPermission, SourceTerminal, false)
	s.key("y").want(Working, SourceOutput, true).works(3 * time.Second)
	s.note("Agent turn complete").want(Finished, SourceTerminal, false)
	s.key("\r").works(3*time.Second).bell().want(WaitingInput, SourceTerminal, true)
	s.key("\r").works(3*time.Second).note("Hello").want(WaitingInput, SourceTerminal, true).message("Hello")
	// The bell for a wrong key.
	s.key("\r").works(time.Second).key("\t").bell().want(Working, SourceOutput, true)
}

// TestTrackerNotificationWithHooks: a hook tells more than a notification.
func TestTrackerNotificationWithHooks(t *testing.T) {
	s := newSim(t, false).event(EventStart).bell().wait(time.Minute).want(Idle, SourceHook, false)
	s.event(EventPrompt).works(time.Minute).note("Task complete").want(Working, SourceHook, false)
	s.wait(time.Second).report(Report{Event: EventStop, Message: "Done."}).wait(time.Minute)
	s.want(Finished, SourceHook, false).message("Done.")
	s.event(EventPrompt).works(time.Minute).note("Your login is not valid: attention").wait(3 * time.Second)
	s.want(WaitingInput, SourceTerminal, false)
}

func TestTrackerExit(t *testing.T) {
	for _, tt := range []struct {
		name  string
		shell bool
		code  int
		key   string
		want  State
	}{
		{"no error", false, 0, "", Finished},
		{"a crash", false, 139, "", Failed},
		{"an error", false, 1, "", Failed},
		{"Ctrl-C", false, 130, "\x03", Finished},
		{"the shell keeps the code of its last command", true, 127, "", Finished},
	} {
		s := newSim(t, tt.shell).event(EventStart).event(EventPrompt).works(time.Second)
		if tt.key != "" {
			s.key(tt.key)
		}
		s.tr.Exit(tt.code, s.now)
		if st := s.tr.Status(); st.State != tt.want || st.Source != SourceProcess || st.Guess {
			t.Errorf("%s: the state is %+v, want %s", tt.name, st, tt.want)
		}
		if _, ok := s.tr.Next(); ok {
			t.Errorf("%s: a time changes the state after the end", tt.name)
		}
		st := s.tr.Status()
		s.event(EventPrompt).key("\r").bell().works(10 * time.Second)
		if s.tr.Status() != st {
			t.Errorf("%s: the state changed after the end", tt.name)
		}
	}
	s := newSim(t, false).event(EventStart)
	s.tr.Exit(3, s.now)
	s.message("The agent program ended with exit code 3")
}

func TestTrackerShell(t *testing.T) {
	s := newSim(t, false).works(time.Second).want(Starting, SourceProcess, false)
	s.tr.Process(true, false, s.now)
	s.want(Idle, SourceProcess, false).bell().want(Idle, SourceProcess, false)
	s.key("make\r")
	s.tr.Process(true, true, s.now)
	// A quiet command still runs.
	s.want(Working, SourceProcess, false).wait(time.Hour).want(Working, SourceProcess, false)
	s.bell().want(WaitingInput, SourceTerminal, true).key("y").want(Working, SourceProcess, false)
	s.tr.Process(true, false, s.now)
	s.want(Finished, SourceProcess, false)
	s.tr.Process(true, true, s.now)
	s.wait(time.Second)
	s.tr.Process(true, false, s.now)
	s.want(Idle, SourceProcess, false)
	// An agent program with hooks in the shell.
	s.tr.Process(true, true, s.now)
	s.event(EventStart).want(Idle, SourceHook, false).event(EventPrompt).want(Working, SourceHook, false)
	s.report(Report{Event: EventStop, Message: "Done."}).want(Finished, SourceHook, false)
	s.event(EventEnd)
	s.tr.Process(true, false, s.now)
	s.want(Finished, SourceHook, false)
	// The kernel killed the program, so no hook ran.
	s.tr.Process(true, true, s.now)
	s.event(EventPrompt).works(time.Minute)
	s.tr.Process(true, false, s.now)
	s.want(Idle, SourceProcess, false)
	// The shell becomes another program.
	s.tr.Process(false, false, s.now)
	s.wait(5*time.Second).key("\r").works(time.Second).want(Working, SourceOutput, true)
}

// TestTrackerNoAnswer: with the answer No, Claude Code stops the task and
// tells nothing. The permission request must not come back.
func TestTrackerNoAnswer(t *testing.T) {
	permission := Report{Event: EventPermission, Message: "Permission to use Bash", Key: "a1", Pending: true}
	s := newSim(t, false).event(EventStart).event(EventPrompt).report(permission).wait(10 * time.Second)
	first := s.want(WaitingPermission, SourceHook, false).tr.Status()
	s.key("3").works(time.Second).wait(7*time.Second).want(Idle, SourceOutput, true)
	s.wait(time.Hour).want(Idle, SourceOutput, true)
	s.event(EventPrompt).want(Working, SourceHook, false)

	// The key was not an answer: some seconds later the agent tells that
	// it still waits. This is the same wait.
	s = newSim(t, false).event(EventStart).event(EventPrompt).report(permission).wait(3 * time.Second)
	first = s.tr.Status()
	s.key("x").wait(6*time.Second).want(Idle, SourceOutput, true)
	s.report(Report{Event: EventPermission, Message: "Claude needs your permission", Late: true})
	if got := s.tr.Status(); got != first {
		t.Errorf("the state is %+v, want the old wait %+v", got, first)
	}
	// Much later, such a report is for another dialog.
	s.key("n").wait(5 * time.Minute).report(Report{Event: EventPermission, Message: "Another one", Late: true})
	s.want(WaitingPermission, SourceHook, false).message("Another one")
	if got := s.tr.Status(); got.Seq == first.Seq {
		t.Errorf("the new wait has the number of the old one")
	}

	// The answer was Yes, and the tool ran with no output.
	s = newSim(t, false).event(EventStart).event(EventPrompt).report(permission).wait(3 * time.Second).key("1").wait(time.Minute)
	s.report(Report{Event: EventTool, Key: "b2"}).want(Idle, SourceOutput, true)
	s.report(Report{Event: EventTool, Key: "a1"}).want(Working, SourceHook, false)

	// No for a plan. The dialog has one question.
	s = newSim(t, false).event(EventStart).event(EventPrompt).report(Report{Event: EventQuestion, Message: "The plan", Single: true})
	s.wait(time.Minute).key("\r").wait(6*time.Second).want(Idle, SourceOutput, true)

	// Esc after an answer to a question.
	s = newSim(t, false).event(EventStart).event(EventPrompt).event(EventQuestion).key("1").key("\x1b")
	s.wait(6*time.Second).want(Idle, SourceOutput, true)

	// An agent with no hooks.
	s = newSim(t, false).works(time.Second).wait(5 * time.Second).key("\r").works(3 * time.Second)
	s.note("Approval requested").key("n").wait(6*time.Second).want(Idle, SourceOutput, true)
}

// TestTrackerPendingPermission: a hook of the user can allow the tool
// call, and the agent then does not wait for the user.
func TestTrackerPendingPermission(t *testing.T) {
	ask := Report{Event: EventPermission, Message: "Permission to use Bash", Key: "a1", Pending: true}
	s := newSim(t, false).event(EventStart).event(EventPrompt).works(time.Minute).report(ask)
	s.want(WaitingPermission, SourceHook, true)
	first := s.tr.Status()
	s.works(6*time.Second).want(Working, SourceOutput, true)
	s.works(10*time.Minute).want(Working, SourceOutput, true)
	s.report(Report{Event: EventTool, Key: "a1"}).want(Working, SourceHook, false)

	// The tool call was short.
	s.report(ask).works(time.Second).report(Report{Event: EventTool, Key: "a1"}).want(Working, SourceHook, false)

	// The agent shows its dialog: the output stops.
	s.report(ask).want(WaitingPermission, SourceHook, true)
	first = s.tr.Status()
	s.works(time.Second).want(WaitingPermission, SourceHook, true).wait(3*time.Second).want(WaitingPermission, SourceHook, false)
	if got := s.tr.Status(); got.Seq != first.Seq || !got.Since.Equal(first.Since) {
		t.Errorf("the wait is a new one: %+v, want %+v", got, first)
	}
	// A dialog with an animation is still a wait.
	s.works(time.Minute).want(WaitingPermission, SourceHook, false)

	// The dialog has an animation, and the agent tells later that it
	// waits.
	for _, confirm := range []func(s *sim){
		func(s *sim) { s.report(Report{Event: EventPermission, Message: "Claude needs you", Late: true}) },
		func(s *sim) { s.tr.Notify(Note{State: WaitingPermission}, s.now) },
		func(s *sim) { s.note("Approval requested: ls") },
	} {
		for _, after := range []time.Duration{time.Second, 7 * time.Second} {
			s = newSim(t, false).event(EventStart).event(EventPrompt).works(time.Minute).report(ask)
			first = s.tr.Status()
			s.works(after)
			confirm(s)
			s.want(WaitingPermission, SourceHook, false).message("Permission to use Bash")
			if got := s.tr.Status(); got.Seq != first.Seq || !got.Since.Equal(first.Since) {
				t.Errorf("after %v, the wait is a new one: %+v, want %+v", after, got, first)
			}
			s.works(time.Minute).want(WaitingPermission, SourceHook, false)
		}
	}
}

// TestTrackerPendingStop: a Stop hook of the user can send the agent back
// to work, and no hook tells it.
func TestTrackerPendingStop(t *testing.T) {
	stop := Report{Event: EventStop, Message: "Done.", Pending: true}
	s := newSim(t, false).event(EventStart).event(EventPrompt).works(time.Minute)
	working := s.tr.Status()
	s.report(stop).want(Working, SourceHook, false).works(time.Minute)
	if got := s.tr.Status(); got != working {
		t.Errorf("the state is %+v, want %+v", got, working)
	}
	s.report(Report{Event: EventStop, Message: "Now it is done.", Pending: true}).wait(3 * time.Second)
	s.want(Finished, SourceHook, false).message("Now it is done.")
	if got := s.tr.Status(); got.Seq != working.Seq+1 {
		t.Errorf("the end has the number %d after %d", got.Seq, working.Seq)
	}
	// The notification of the same end tells less than the hook.
	s.event(EventPrompt).report(stop).note("Claude: ready").wait(3*time.Second).want(Finished, SourceHook, false).message("Done.")
	s.event(EventPrompt).note("Claude: ready").report(stop).wait(3*time.Second).want(Finished, SourceHook, false).message("Done.")
	// The user gives the next task at once.
	s.event(EventPrompt).report(stop).wait(time.Second).event(EventPrompt).works(time.Second).want(Working, SourceHook, false)
	s.wait(time.Minute).want(Working, SourceHook, false)
	// A stop after a state that was a guess.
	s.wait(3*time.Minute).want(Idle, SourceOutput, true).report(stop).wait(3*time.Second).want(Finished, SourceHook, false)
	// The program ends directly after the turn.
	s.event(EventPrompt).report(stop)
	s.tr.Exit(0, s.now)
	s.want(Finished, SourceHook, false).message("Done.")
	// The same in a shell, with no report of the end.
	s = newSim(t, true)
	s.tr.Process(true, true, s.now)
	s.event(EventStart).event(EventPrompt).report(stop)
	s.tr.Process(true, false, s.now)
	s.want(Finished, SourceHook, false).message("Done.")
}

// TestTrackerProgramWithHooks: Codex tells an error, and some other ends of
// a turn, only in its terminal output.
func TestTrackerProgramWithHooks(t *testing.T) {
	start := func() *sim { return newSim(t, false).event(EventStart).event(EventPrompt).works(time.Second) }
	tell := func(s *sim, state State, body string) *sim {
		s.tr.Notify(Note{State: state, Body: body}, s.now)
		return s
	}
	s := tell(start(), Failed, "Usage limit").want(Failed, SourceTerminal, false).message("Usage limit")
	s.wait(time.Hour).want(Failed, SourceTerminal, false)
	tell(s, Finished, "").wait(time.Minute).want(Failed, SourceTerminal, false)

	for _, state := range []State{Finished, Idle, WaitingInput, WaitingPermission} {
		s := tell(start(), state, "").want(Working, SourceHook, false).wait(3*time.Second).want(state, SourceTerminal, false)
		seq := s.tr.Status().Seq
		// The hook is late.
		if state == Finished {
			s.report(Report{Event: EventStop, Message: "Done.", Pending: true}).want(Finished, SourceHook, false).message("Done.")
			if got := s.tr.Status().Seq; got != seq {
				t.Errorf("the late hook made a new end with the number %d, want %d", got, seq)
			}
		}
		// The agent goes on.
		s = tell(start(), state, "").wait(time.Second)
		tell(s, Working, "").wait(time.Minute).want(Working, SourceHook, false)
		// A hook knows more, before and after it.
		s = tell(start(), state, "").report(Report{Event: EventStop, Message: "Done.", Pending: true})
		tell(s, state, "").wait(time.Minute).want(Finished, SourceHook, false).message("Done.")
	}
	// The user answered No, and Codex tells that the turn ended.
	s = start().report(Report{Event: EventPermission}).key("n")
	tell(s, Idle, "").wait(3*time.Second).want(Idle, SourceTerminal, false)
}

// TestTrackerOnePrompt: a program that runs one prompt and ends, for
// example "claude -p". Only its end tells that the work is complete.
func TestTrackerOnePrompt(t *testing.T) {
	start := func() *sim {
		s := newSim(t, false)
		s.tr.OnePrompt()
		return s
	}
	s := start().want(Starting, SourceProcess, false).event(EventStart).want(Working, SourceHook, false).event(EventPrompt)
	// A tool call with no output.
	s.wait(time.Hour).want(Working, SourceHook, false)
	// Nobody can answer, so the agent does not wait.
	s.report(Report{Event: EventPermission, Pending: true}).wait(time.Minute).want(Working, SourceHook, false)
	// A shell of the agent still runs in the background.
	s.report(Report{Event: EventStop, Message: "One.", Pending: true}).wait(time.Hour).want(Working, SourceHook, false)
	s.report(Report{Event: EventStop, Message: "Two."}).wait(time.Hour).event(EventEnd).want(Working, SourceHook, false)
	s.tr.Exit(0, s.now)
	s.want(Finished, SourceProcess, false).message("Two.")

	s = start().event(EventPrompt).report(Report{Event: EventStop, Message: "One."})
	s.tr.Exit(2, s.now)
	s.want(Failed, SourceProcess, false).message("The agent program ended with exit code 2")

	for _, code := range []int{0, 1} {
		s = start().event(EventPrompt).report(Report{Event: EventFail, Message: "Rate limit"}).want(Working, SourceHook, false)
		s.tr.Exit(code, s.now)
		s.want(Failed, SourceProcess, false).message("Rate limit")
	}

	// No hooks.
	s = start().works(time.Second).wait(time.Hour).want(Working, SourceOutput, true)
	s.note("Task complete").tr.Notify(Note{State: Finished, Body: "Done"}, s.now)
	s.key("\x03").bell().wait(time.Hour).want(Working, SourceTerminal, false)
	s.tr.Exit(0, s.now)
	s.want(Finished, SourceProcess, false).message("Done")
}

// FuzzTracker gives a Tracker a sequence of inputs. No sequence makes a
// state that is not valid, or a time that causes no change.
func FuzzTracker(f *testing.F) {
	f.Add(false, []byte("abcdefghijklmnopqrstuvwxyz"))
	f.Add(true, []byte{1, 5, 40, 4, 33, 60, 21, 9})
	events := []Event{
		EventStart, EventPrompt, EventTool, EventAnswer, EventPermission, EventQuestion, EventStop,
		EventBackground, EventFail, EventInterrupt, EventIdle, EventEnd,
	}
	f.Fuzz(func(t *testing.T, once bool, ops []byte) {
		s := newSim(t, false)
		if once {
			s.tr.OnePrompt()
		}
		for _, op := range ops[:min(len(ops), 200)] {
			n := int(op >> 4)
			switch op & 0xf {
			case 0, 1, 2, 3:
				s.report(Report{Event: events[n%len(events)], Pending: op&1 != 0, Late: op&2 != 0, Key: []string{"", "a"}[n%2]})
			case 4, 5:
				s.key([]string{"\r", "1", "\x1b", "\x1b[Z"}[n%4])
			case 6, 7:
				told := []State{Working, WaitingInput, WaitingPermission, Finished, Failed, Idle}
				s.tr.Notify(Note{State: told[n%len(told)]}, s.now)
			case 8:
				s.note([]string{"approval", "done", "hello", "error"}[n%4])
			case 9:
				s.bell()
			case 10, 11:
				s.works(time.Duration(n) * time.Second)
			case 12, 13:
				s.wait(time.Duration(n*n) * time.Second)
			case 14:
				s.tr.Process(n&1 != 0, n&2 != 0, s.now)
			case 15:
				if n == 15 {
					s.tr.Exit(int(op>>7), s.now)
				}
			}
			st := s.tr.Status()
			if !st.State.Valid() || !st.Source.Valid() || st.Seq == 0 || st.Since.After(s.now) {
				t.Fatalf("the state is %+v", st)
			}
		}
	})
}
