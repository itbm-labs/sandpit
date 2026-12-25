//go:build linux

package agent

import (
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/termmode"
)

// A new client of a TTY session gets the output of the ring first. The ring
// keeps only the last output, so for a program that runs for a long time,
// two things can be missing: the modes that the program set at its start,
// for example the alternate screen and the mouse, and a part of its screen.
// restoreModes gives the client the modes, and redraw makes the program
// draw its screen again.

// redrawTime is the time that redraw keeps another terminal size. A program
// that reads the size later than that sees no change.
const redrawTime = 100 * time.Millisecond

// followModes makes the session follow the terminal modes in the output that
// leaves the ring.
func (s *session) followModes() {
	s.modes = &termmode.Tracker{}
	s.ring.dropped = func(p []byte) { _, _ = s.modes.Write(p) }
}

// restoreModes returns the output that gives the terminal of a new client
// the modes that it has at the start of the ring. The caller holds s.mu.
func (s *session) restoreModes() []outChunk {
	if s.modes == nil {
		return nil
	}
	if b := s.modes.Restore(); len(b) > 0 {
		return []outChunk{{typ: guestproto.FrameStdout, data: b}}
	}
	return nil
}

// redraw makes the program of a TTY session draw its screen again for a new
// client with the terminal size rows and cols. It is necessary only when the
// ring lost output, and when the client has the same size as the last one: a
// new size makes each program draw.
func (s *session) redraw(rows, cols int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ring.lost || rows != s.rows || cols != s.cols {
		return
	}
	s.repaintLocked()
}

// repaint makes the program of a TTY session draw its screen again.
func (s *session) repaint() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repaintLocked()
}

// repaintLocked is repaint for a caller that holds s.mu. The kernel sends
// SIGWINCH only for a change, and some programs ignore a SIGWINCH with the
// same size. Thus, it makes the terminal one line smaller for a short time.
func (s *session) repaintLocked() {
	if !s.tty || !s.running || s.redrawing || s.rows < 2 {
		return
	}
	s.watch.resized()
	if setWinsize(s.ptmx, s.rows-1, s.cols) != nil {
		return
	}
	s.redrawing = true
	time.AfterFunc(redrawTime, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.redrawing = false
		s.watch.resized()
		_ = setWinsize(s.ptmx, s.rows, s.cols)
	})
}
