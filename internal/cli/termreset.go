package cli

import (
	"io"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/termmode"
)

// modeResetWait is the longest time that the end of an attach waits for an
// output that the terminal does not take, for example after Ctrl-S.
const modeResetWait = time.Second

// modeWriter writes the output of a TTY session to the terminal and follows
// the modes that it sets. At the end of the attach, reset sets back these
// modes. It is safe for concurrent use.
type modeWriter struct {
	w io.Writer
	// clip takes the clipboard sequences out of the output, or is nil.
	clip *sessionClipboard
	// pastes tells that the program wants bracketed pastes.
	pastes atomic.Bool

	// lock has a capacity of one. It guards the fields below.
	lock  chan struct{}
	modes termmode.Tracker
	// ended drops the output that comes after the reset. The attach can
	// end while the session still sends output.
	ended bool
	// pending is a text of the CLI that waits for the end of a sequence in
	// the output.
	pending []byte
}

func newModeWriter(w io.Writer) *modeWriter {
	return &modeWriter{w: w, lock: make(chan struct{}, 1)}
}

func (m *modeWriter) Write(p []byte) (int, error) {
	m.lock <- struct{}{}
	defer func() { <-m.lock }()
	if m.ended {
		return len(p), nil
	}
	n := len(p)
	if m.clip != nil {
		var add []byte
		p, add = m.clip.output(p)
		m.pending = append(m.pending, add...)
	}
	_, _ = m.modes.Write(p)
	m.pastes.Store(m.modes.BracketedPaste())
	if _, err := m.w.Write(p); err != nil {
		return 0, err
	}
	m.flush()
	return n, nil
}

// add writes a text of the CLI between two sequences of the output.
func (m *modeWriter) add(p []byte) {
	m.lock <- struct{}{}
	defer func() { <-m.lock }()
	if m.ended {
		return
	}
	m.pending = append(m.pending, p...)
	m.flush()
}

// flush writes pending when the output is not in a sequence. The caller
// holds the lock.
func (m *modeWriter) flush() {
	if len(m.pending) > 0 && m.modes.Ground() {
		_, _ = m.w.Write(m.pending)
		m.pending = nil
	}
}

// reset sets back the modes that the output set on the terminal, and only
// these. running tells that the program still runs: its text stays below
// the cursor then, and reset removes it, so that the next text of the CLI
// and of the shell does not mix with it. reset does nothing when the
// terminal does not take the last output in modeResetWait.
func (m *modeWriter) reset(running bool) {
	t := time.NewTimer(modeResetWait)
	defer t.Stop()
	select {
	case m.lock <- struct{}{}:
	case <-t.C:
		return
	}
	defer func() { <-m.lock }()
	if m.ended {
		return
	}
	m.ended = true
	undo := m.modes.Undo()
	if len(undo) == 0 {
		return
	}
	if running && !m.modes.Alternate() {
		// Go to the next line, remove the text there and below, and go
		// back up.
		undo = append(undo, "\r\n\x1b[J\x1b[A"...)
	}
	_, _ = m.w.Write(undo)
}

// restart makes the terminal ready for a new connection to the same session
// (reattach). The guest agent sends the modes and the last output of the
// session again, so the modes go back first: some of them, for example those
// of the keyboard, are a stack. The clear of the screen is for a program on
// the main screen. Another program goes back to its own screen.
func (m *modeWriter) restart() {
	m.lock <- struct{}{}
	defer func() { <-m.lock }()
	if m.ended {
		return
	}
	undo := m.modes.Undo()
	if !m.modes.Alternate() {
		undo = append(undo, clearScreen...)
	}
	m.modes, m.pending = termmode.Tracker{}, nil
	if m.clip != nil {
		m.clip.restart()
	}
	_, _ = m.w.Write(undo)
}

// end drops the output from now on, and writes nothing. It is for a
// terminal that is gone.
func (m *modeWriter) end() {
	select {
	case m.lock <- struct{}{}:
		m.ended = true
		<-m.lock
	default:
		// An output waits for the terminal, and fails.
	}
}
