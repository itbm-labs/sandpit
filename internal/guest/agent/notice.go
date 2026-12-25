//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/termmode"
)

// Notices in a terminal of the guest.
//
// A notice tells the user something that the program in the terminal does
// not show, for example why a login page did not open. The program draws its
// own display, so a notice must not break it:
//
//   - On the main screen, the notice goes below the cursor. First, the notice
//     makes room for its lines, so that the terminal scrolls before it saves
//     the cursor. Then the cursor goes back to its place.
//   - On the alternate screen, a scroll would break the display. The notice
//     covers the first lines of the screen, and after noticeCover the program
//     draws its screen again.
//
// The guest agent writes to the terminal device in one write, as another
// program in the terminal does, so a notice never comes in the middle of a
// control sequence that a program writes in one write.

// The times of a notice. Tests change them.
var (
	// noticeDelay is the wait before a notice. A program often changes its
	// display when a page does not open, for example to show the URL.
	noticeDelay = 4 * time.Second
	// noticeCover is the time that a notice covers the alternate screen.
	noticeCover = 30 * time.Second
)

const (
	// noticeName starts a notice that does not name Sandpit.
	noticeName = "Sandpit: "
	// minNoticeRows and minNoticeCols are the size of the smallest terminal
	// that gets a notice.
	minNoticeRows = 8
	minNoticeCols = 20
	// maxNoticeAncestors limits the search for the terminal of a process.
	maxNoticeAncestors = 16
	// ptsMajor and ptsMajors are the device numbers of the PTYs.
	ptsMajor  = 136
	ptsMajors = 8
)

// processTerminal is the terminal of a process. The zero value is no
// terminal.
type processTerminal struct {
	// tty is the device number of the PTY.
	tty int
	// leader is the PID of the session leader of the terminal.
	leader int
}

// terminalOf returns the controlling terminal of the process pid. A process
// with no terminal, for example after setsid, gives the terminal of its
// nearest ancestor that has one.
func terminalOf(procRoot string, pid int) processTerminal {
	for range maxNoticeAncestors {
		if pid <= 1 {
			break
		}
		st := procStat(procRoot, pid)
		if _, ok := ptsNumber(st.tty); ok && st.session > 1 {
			return processTerminal{tty: st.tty, leader: st.session}
		}
		pid = st.parent
	}
	return processTerminal{}
}

// ptsNumber returns the number N of the terminal /dev/pts/N with the device
// number dev. ok is false for another device.
func ptsNumber(dev int) (n int, ok bool) {
	if dev <= 0 {
		return 0, false
	}
	major, minor := int(unix.Major(uint64(dev))), int(unix.Minor(uint64(dev)))
	if major < ptsMajor || major >= ptsMajor+ptsMajors {
		return 0, false
	}
	return (major-ptsMajor)<<8 + minor, true
}

// stderrIsTerminal tells if the standard error of the process pid is a
// terminal.
func stderrIsTerminal(procRoot string, pid int) bool {
	p, err := os.Readlink(filepath.Join(procRoot, strconv.Itoa(pid), "fd", "2"))
	return err == nil && strings.HasPrefix(p, "/dev/pts/")
}

// notices writes the notices of the guest. Each terminal has at most one
// notice that waits.
type notices struct {
	a *agent

	mu      sync.Mutex
	waiting map[int]string
}

// send writes msg to the terminal t after noticeDelay. msg has no control
// characters. When a notice of the terminal waits already, msg replaces it.
func (n *notices) send(t processTerminal, msg string) {
	if _, ok := ptsNumber(t.tty); !ok || msg == "" {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	_, busy := n.waiting[t.tty]
	if n.waiting == nil {
		n.waiting = make(map[int]string)
	}
	n.waiting[t.tty] = msg
	if busy {
		return
	}
	time.AfterFunc(noticeDelay, func() {
		defer recoverLog(n.a.log, "terminal notice")
		n.mu.Lock()
		msg := n.waiting[t.tty]
		delete(n.waiting, t.tty)
		n.mu.Unlock()
		n.write(t, msg)
	})
}

// write writes msg to the terminal t. It does nothing when the session of
// the terminal ended, because another session can get the same terminal
// number.
func (n *notices) write(t processTerminal, msg string) {
	num, ok := ptsNumber(t.tty)
	if !ok || procStat(n.a.opts.procRoot, t.leader).tty != t.tty {
		return
	}
	f, err := openPTS("/dev/pts/"+strconv.Itoa(num), t.tty)
	if err != nil {
		n.a.log.printf("cannot open the terminal for a message: %v", err)
		return
	}
	defer f.Close()
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return
	}
	s := n.a.execs.withPTY(num)
	alt := s != nil && s.alternate()
	if !strings.HasPrefix(msg, "Sandpit ") {
		msg = noticeName + msg
	}
	b := noticeBytes(msg, int(ws.Row), int(ws.Col), alt)
	if len(b) == 0 {
		return
	}
	if _, err := f.Write(b); err != nil {
		n.a.log.printf("cannot write a message to the terminal: %v", err)
		return
	}
	if alt {
		time.AfterFunc(noticeCover, s.repaint)
	}
}

// openPTS opens the terminal device at path. It refuses a file that is not
// the device dev. The terminal does not become the controlling terminal of
// the guest agent, and a terminal that nobody reads does not stop a write.
func openPTS(path string, dev int) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_WRONLY|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR || int(st.Rdev) != dev {
		_ = unix.Close(fd)
		return nil, &os.PathError{Op: "open", Path: path, Err: unix.ENODEV}
	}
	return os.NewFile(uintptr(fd), path), nil
}

// noticeBytes returns the output that shows msg in a terminal with the size
// rows and cols. alt tells that the terminal shows the alternate screen. The
// result is empty when the terminal is too small.
func noticeBytes(msg string, rows, cols int, alt bool) []byte {
	if rows < minNoticeRows || cols < minNoticeCols {
		return nil
	}
	lines := wrapText(msg, cols-1)
	// The program keeps at least half of the screen.
	if most := rows / 2; len(lines) > most {
		lines = lines[:most]
	}
	var b strings.Builder
	if alt {
		b.WriteString("\x1b7\x1b[0;7m")
		for i, l := range lines {
			b.WriteString("\x1b[" + strconv.Itoa(i+1) + ";1H" + l + "\x1b[K")
		}
		b.WriteString("\x1b8")
		return []byte(b.String())
	}
	// ESC D (index) goes down one line and keeps the column, with each
	// setting of the terminal line. On the last line, it scrolls.
	down := len(lines) + 1
	b.WriteString(strings.Repeat("\x1bD", down))
	b.WriteString("\x1b[" + strconv.Itoa(down) + "A\x1b7\x1b[0m\r\x1b[1B")
	for _, l := range lines {
		b.WriteString("\x1b[1B\x1b[2K" + l + "\r")
	}
	b.WriteString("\x1b8")
	return []byte(b.String())
}

// wrapText divides s into lines of at most width characters. It cuts a word
// that is longer than a line.
func wrapText(s string, width int) []string {
	var lines []string
	var line []rune
	for _, word := range strings.Fields(s) {
		w := []rune(word)
		if len(line) > 0 && len(line)+1+len(w) > width {
			lines = append(lines, string(line))
			line = nil
		}
		if len(line) > 0 {
			line = append(line, ' ')
		}
		line = append(line, w...)
		for len(line) > width {
			lines = append(lines, string(line[:width]))
			line = line[width:]
		}
	}
	if len(line) > 0 {
		lines = append(lines, string(line))
	}
	return lines
}

// withPTY returns the session whose terminal is /dev/pts/num, or nil.
func (m *execManager) withPTY(num int) *session {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.execs {
		if n, ok := s.ptyNumber(); ok && n == num {
			return s
		}
	}
	return nil
}

// ptyNumber returns the number of the terminal of a TTY session that runs.
func (s *session) ptyNumber() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.tty || !s.running || s.ptmx == nil {
		return 0, false
	}
	rc, err := s.ptmx.SyscallConn()
	if err != nil {
		return 0, false
	}
	var n int
	var ierr error
	if err := rc.Control(func(fd uintptr) { n, ierr = unix.IoctlGetInt(int(fd), unix.TIOCGPTN) }); err != nil || ierr != nil {
		return 0, false
	}
	return n, true
}

// alternate tells if the program of a TTY session shows the alternate
// screen now.
func (s *session) alternate() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.modes == nil {
		return false
	}
	var t termmode.Tracker
	_, _ = t.Write(s.modes.Restore())
	for _, c := range s.ring.snapshot() {
		_, _ = t.Write(c.data)
	}
	return t.Alternate()
}
