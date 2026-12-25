package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/hostclip"
	"github.com/itbm-labs/sandpit/internal/osc52"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The clipboard of the user in a TTY session.
//
// A program in a sandbox copies text with the terminal sequence OSC 52. The
// CLI takes these sequences out of the output (package osc52), and the
// setting clipboard.copy tells what it does with the text: it writes it to
// the clipboard, drops it, or offers it to the user in the last line of the
// terminal. Ctrl-Y takes the offer. Each other key goes to the program, so a
// user who types does not take an offer by accident.
//
// A sandbox can never read the clipboard. An agent reads a pasted image with
// xclip or wl-paste, and there is no clipboard in a sandbox. So the CLI does
// the paste: when the user presses Ctrl-V in an agent session and the
// clipboard has an image, the CLI copies the image into the sandbox and
// pastes the path of the file. The agents take the path of an image as the
// image. Only these keys of the user start a read of the clipboard.

const (
	// clipOfferTime is the time that the user has to take an offer.
	clipOfferTime = 30 * time.Second
	// clipInputTime is the time after the last input of the user in which a
	// program can copy. The user of a program that copies works with it. The
	// limit stops a program that changes the clipboard later, and the old
	// output that a session sends again to a new client.
	clipInputTime = 15 * time.Second
	// clipPasteTime limits the paste of an image.
	clipPasteTime = 30 * time.Second
	// clipRedrawTime is the time between the two sizes of a redraw. The
	// guest agent needs a change of the size, and so do some programs.
	clipRedrawTime = 100 * time.Millisecond
	// clipFolder is the folder in the sandbox for the pasted images.
	clipFolder = "/tmp"
)

// hostClipboard is the clipboard of this computer (hostclip.Clipboard).
type hostClipboard interface {
	WriteText(ctx context.Context, text string) error
	ReadImage(ctx context.Context) ([]byte, error)
}

// sessionClipboard is the clipboard of one attach. A modeWriter gives it
// the output of the session, and input gives it the keys of the user.
type sessionClipboard struct {
	a       *app
	c       *client.Client
	ctx     context.Context
	sandbox string
	// mode is clipboard.copy of the settings, and images tells that Ctrl-V
	// pastes an image.
	mode   string
	images bool
	host   hostClipboard // nil when this computer has no clipboard
	out    *modeWriter
	// session is the current connection, for a redraw.
	session atomic.Pointer[client.Session]

	// filter is for output only, which the lock of out guards.
	filter osc52.Filter

	mu sync.Mutex
	// input is the time of the last input of the user.
	input time.Time
	// offer is the text that Ctrl-Y copies, and expire ends the offer.
	offer  string
	expire *time.Timer
	// next is the text that goes to the clipboard next. busy tells that
	// write runs. A text that comes before write takes the last one replaces
	// it, so a program cannot start many clipboard programs.
	next string
	busy bool
}

// newSessionClipboard returns the clipboard for an attach that writes its
// output to out.
func (a *app) newSessionClipboard(ctx context.Context, c *client.Client, sandbox string, o attachOpts, out *modeWriter) *sessionClipboard {
	var set config.Clipboard
	if p, err := a.d.Paths(); err == nil {
		// With settings that it cannot read, the CLI asks before each copy.
		if s, err := config.Load(p.SettingsFile()); err == nil {
			set = s.Clipboard
		}
	}
	s := &sessionClipboard{a: a, c: c, ctx: ctx, sandbox: sandbox, mode: set.CopyMode(), images: o.agent && set.PastesImages(), out: out}
	if a.probes.hostClipboard != nil {
		s.host = a.probes.hostClipboard()
	} else if h := hostclip.Find(a.d.Getenv, a.probes.lookPath, goruntime.GOOS); h != nil {
		s.host = h
	}
	return s
}

// output returns the part of the output p that goes to the terminal, and the
// text that the CLI adds after it. The caller holds the lock of out.
func (s *sessionClipboard) output(p []byte) (out, add []byte) {
	out, texts := s.filter.Write(p)
	if len(texts) == 0 || s.mode == config.ClipboardOff {
		return out, nil
	}
	text := texts[len(texts)-1]
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.input.IsZero() || time.Since(s.input) > clipInputTime {
		return out, nil
	}
	if s.mode == config.ClipboardOn {
		s.copyLocked(text)
		return out, nil
	}
	s.offer = text
	if s.expire != nil {
		s.expire.Stop()
	}
	s.expire = time.AfterFunc(clipOfferTime, func() {
		s.mu.Lock()
		gone := s.offer == text
		if gone {
			s.offer = ""
		}
		s.mu.Unlock()
		if gone {
			s.redraw()
		}
	})
	return out, s.line(fmt.Sprintf("Sandpit: press Ctrl-Y to copy %s to your clipboard: %s", plural(len([]rune(text)), "character"), strconv.Quote(oneLine(truncate(text, 200)))))
}

// line returns the sequences that show text in the last line of the
// terminal. The cursor stays where it is. The next redraw removes the line.
func (s *sessionClipboard) line(text string) []byte {
	cols, rows, err := s.a.term.Size()
	if err != nil || cols < 2 || rows < 2 {
		return nil
	}
	return fmt.Appendf(nil, "\x1b7\x1b[%d;1H\x1b[0;7m%s\x1b[0m\x1b[K\x1b8", rows, fitCells(text, cols-1))
}

// fitCells returns the start of s that needs at most n cells of a terminal.
// It counts two cells for each character that can be wide.
func fitCells(s string, n int) string {
	for i, r := range s {
		if n--; r >= 0x1100 {
			n--
		}
		if n < 0 {
			return s[:i]
		}
	}
	return s
}

// copyLocked writes text to the clipboard. The caller holds s.mu.
func (s *sessionClipboard) copyLocked(text string) {
	s.next = text
	if s.busy {
		return
	}
	s.busy = true
	go func() {
		for {
			s.mu.Lock()
			text := s.next
			s.next = ""
			if text == "" {
				s.busy = false
				s.mu.Unlock()
				return
			}
			s.mu.Unlock()
			if s.host == nil || s.host.WriteText(s.ctx, text) != nil {
				// The terminal can be on another computer, for example with
				// ssh, or know the clipboard better.
				s.out.add(osc52.Encode(text))
			}
		}
	}()
}

// redraw makes the program draw its screen again.
func (s *sessionClipboard) redraw() {
	cs := s.session.Load()
	cols, rows, err := s.a.term.Size()
	if cs == nil || err != nil || rows < 2 {
		return
	}
	_ = cs.Resize(cols, rows-1)
	time.AfterFunc(clipRedrawTime, func() {
		if cols, rows, err := s.a.term.Size(); err == nil {
			_ = cs.Resize(cols, rows)
		}
	})
}

// restart is for a new connection to the same session, which sends its old
// output again.
func (s *sessionClipboard) restart() {
	s.filter = osc52.Filter{}
	s.mu.Lock()
	s.input = time.Time{}
	s.mu.Unlock()
}

// close ends an offer.
func (s *sessionClipboard) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.offer = ""
	if s.expire != nil {
		s.expire.Stop()
	}
}

// emptyPaste is a paste with no text. Some terminals send it when the user
// pastes an image.
const emptyPaste = pasteStart + pasteEnd

// The sequences around a paste in the bracketed paste mode.
const (
	pasteStart = "\x1b[200~"
	pasteEnd   = "\x1b[201~"
)

// key gives the clipboard the input p of the user. It returns the input for
// the session.
func (s *sessionClipboard) key(p []byte) []byte {
	if terminalReport(p) {
		return p
	}
	s.mu.Lock()
	s.input = time.Now()
	if s.offer != "" && ctrlKey(p) == 'y' {
		s.copyLocked(s.offer)
		s.offer = ""
		s.expire.Stop()
		s.mu.Unlock()
		s.redraw()
		return nil
	}
	s.mu.Unlock()
	if s.images && s.host != nil && s.out.pastes.Load() && (ctrlKey(p) == 'v' || string(p) == emptyPaste) {
		file, err := s.pasteImage()
		switch {
		case err == nil:
			return []byte(pasteStart + file + pasteEnd)
		case !errors.Is(err, hostclip.ErrNoImage):
			s.out.add(s.line("Sandpit: cannot paste the image of your clipboard: " + oneLine(apiMessage(err))))
			time.AfterFunc(clipInputTime, s.redraw)
			return nil
		}
	}
	return p
}

// pasteImage copies the image of the clipboard into the sandbox. It returns
// the path of the file in the sandbox, or hostclip.ErrNoImage.
func (s *sessionClipboard) pasteImage() (string, error) {
	ctx, cancel := context.WithTimeout(s.ctx, clipPasteTime)
	defer cancel()
	data, err := s.host.ReadImage(ctx)
	if err != nil {
		return "", err
	}
	name := "sandpit-paste-" + randomHex(4) + ".png"
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	err = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Now()})
	if err == nil {
		_, err = tw.Write(data)
	}
	if err == nil {
		err = tw.Close()
	}
	if err == nil {
		err = s.c.CopyTo(ctx, s.sandbox, clipFolder, &buf)
	}
	if err != nil {
		return "", err
	}
	return clipFolder + "/" + name, nil
}

// input returns the reader of the keys of the user for the session.
func (s *sessionClipboard) reader(r io.Reader) io.Reader { return &clipReader{r: r, s: s} }

// clipReader gives each input to the clipboard first.
type clipReader struct {
	r    io.Reader
	s    *sessionClipboard
	rest []byte
}

func (c *clipReader) Read(p []byte) (int, error) {
	for len(c.rest) == 0 {
		n, err := c.r.Read(p)
		if n == 0 || err != nil {
			return n, err
		}
		// The keys that the user presses come one by one. So a key in a
		// longer input, for example in a paste, is no key press.
		in := c.s.key(p[:n])
		if len(in) > 0 && &in[0] == &p[0] {
			return n, nil
		}
		c.rest = in
	}
	n := copy(p, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

var (
	// kittyKey is a key press in the kitty keyboard protocol: the code, and
	// the modifiers. xtermKey is one of modifyOtherKeys of xterm: the
	// modifiers, and the code.
	kittyKey = regexp.MustCompile(`^\x1b\[(\d{1,5})(?::[\d:]*)?;(\d{1,3})(?::1)?u$`)
	xtermKey = regexp.MustCompile(`^\x1b\[27;(\d{1,3});(\d{1,5})~$`)
)

// ctrlKey returns the small letter that p is with only Ctrl, or 0. See
// client.DetachKeys for the forms of a key.
func ctrlKey(p []byte) byte {
	if len(p) == 1 && p[0] >= 1 && p[0] <= 26 {
		return p[0] + 'a' - 1
	}
	var code, mods string
	if m := kittyKey.FindSubmatch(p); m != nil {
		code, mods = string(m[1]), string(m[2])
	} else if m := xtermKey.FindSubmatch(p); m != nil {
		mods, code = string(m[1]), string(m[2])
	}
	c, _ := strconv.Atoi(code)
	m, _ := strconv.Atoi(mods)
	const ctrl, locks = 1 << 2, 1<<6 | 1<<7 // Caps Lock and Num Lock
	if (m-1)&^locks != ctrl || c|0x20 < 'a' || c|0x20 > 'z' {
		return 0
	}
	return byte(c | 0x20)
}

// terminalReport tells that p is an answer of the terminal to the program,
// and no input of the user: a program can ask for one at any time.
func terminalReport(p []byte) bool {
	s := string(p)
	for _, start := range []string{"\x1b]", "\x1bP", "\x1b_", "\x1b[?", "\x1b[>"} {
		if strings.HasPrefix(s, start) {
			return true
		}
	}
	return strings.HasPrefix(s, "\x1b[") && strings.ContainsAny(s[len(s)-1:], "cRnxytIO")
}
