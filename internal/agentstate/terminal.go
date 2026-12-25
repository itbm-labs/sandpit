package agentstate

import (
	"bytes"
	"encoding/base64"
	"strings"
	"unicode/utf8"
)

// Note is a notification in the terminal output of the agent.
type Note struct {
	// Bell is set for the BEL character. It has no text.
	Bell bool
	// State is set when the program told its state (OSC 7501). It is then
	// not a notification.
	State State
	Title string
	Body  string
}

// Text is the text of the notification in one clean line.
func (n Note) Text() string {
	title, body := CleanMessage(n.Title), CleanMessage(n.Body)
	switch {
	case body == "":
		return title
	case title == "":
		return body
	}
	return CleanMessage(title + ": " + body)
}

const (
	esc = 0x1b
	bel = 0x07
	can = 0x18
	sub = 0x1a

	// maxOSC is the largest notification sequence. A longer one gives no
	// notification.
	maxOSC = 8 << 10
	// maxNoteText is the largest title and the largest body of a
	// notification that comes in parts (OSC 99).
	maxNoteText = 4 << 10
	// maxNotes is the largest number of notifications of one Feed call.
	maxNotes = 16
)

// tmuxStart is the start of a DCS string with sequences that tmux gives to
// its terminal. Each ESC in it is there two times.
const tmuxStart = "tmux;"

type filterState uint8

const (
	stGround filterState = iota
	stEscape             // after ESC
	stInter              // after ESC and an intermediate byte
	stCSI                // in a control sequence
	stOSC                // in an operating system command
	stString             // in a DCS, SOS, PM or APC string
)

// Filter finds the notifications in the output of a terminal program and
// takes them out of the output. A BEL that does not end a sequence, and
// the state of the program (OSC 7501), stay in the output. The Filter knows
// these forms:
//
//   - OSC 9 ; TEXT (iTerm2). The codes OSC 9 ; 1 to OSC 9 ; 12 of ConEmu,
//     for example the progress bar, are not notifications.
//   - OSC 777 ; notify ; TITLE ; TEXT (rxvt).
//   - OSC 99 ; METADATA ; TEXT (kitty), also in parts. A query and a
//     request to close a notification are not notifications.
//   - OSC 7501 ; PAIRS (Program Status Protocol).
//   - BEL, when it does not end a sequence.
//
// All other output stays as it is, byte for byte. The zero value is ready
// for use. A Filter is not safe for concurrent use.
type Filter struct {
	state filterState
	// strEsc is set after ESC in a string: the next byte tells if the
	// string ends. This ESC is not in the output yet.
	strEsc bool
	// tmux is the number of bytes of tmuxStart at the start of a string.
	tmux int
	// hold has the bytes of a sequence that can still be a notification.
	// They are not in the output yet.
	hold    []byte
	holding bool
	// drop is set while the rest of a notification that is too long goes
	// away.
	drop bool
	// kitty is the notification of OSC 99 that comes in parts.
	kitty struct {
		id          string
		title, body string
	}
	tail [utf8.UTFMax]byte // the last bytes of the output
	n    int               // the number of bytes in tail
	out  []byte
}

// Feed gives the next part of the output to the filter. It returns the
// output with no notifications, and the notifications. The output is valid
// until the next call.
func (f *Filter) Feed(p []byte) ([]byte, []Note) {
	var notes []Note
	note := func(n Note) {
		switch {
		case len(notes) < maxNotes:
			notes = append(notes, n)
		case n.State != "":
			notes[maxNotes-1] = n // the last state is the one that counts
		}
	}
	f.out = f.out[:0]
	for i := 0; i < len(p); {
		if f.state == stGround {
			// Most of the output is text.
			j := i
			for j < len(p) && p[j] != esc && p[j] != bel {
				j++
			}
			f.out = append(f.out, p[i:j]...)
			if i = j; i == len(p) {
				break
			}
		}
		f.step(p[i], note)
		i++
	}
	f.keepTail()
	return f.out, notes
}

func (f *Filter) keepTail() {
	b := f.out
	if len(b) >= len(f.tail) {
		f.n = copy(f.tail[:], b[len(b)-len(f.tail):])
		return
	}
	all := append(append(make([]byte, 0, 2*len(f.tail)), f.tail[:f.n]...), b...)
	if len(all) > len(f.tail) {
		all = all[len(all)-len(f.tail):]
	}
	f.n = copy(f.tail[:], all)
}

// Ground tells if the output that Feed returned ends between two
// characters and not in a sequence, so that another sequence can follow
// it.
func (f *Filter) Ground() bool {
	if f.state != stGround && !f.holding && !f.drop {
		return false
	}
	// Look for a character that is not complete.
	t := f.tail[:f.n]
	for i := len(t) - 1; i >= 0 && i >= len(t)-utf8.UTFMax; i-- {
		if utf8.RuneStart(t[i]) {
			return utf8.FullRune(t[i:])
		}
	}
	return true
}

func (f *Filter) flush() {
	f.out = append(f.out, f.hold...)
	f.hold, f.holding = f.hold[:0], false
}

// put adds one byte to the held sequence or to the output.
func (f *Filter) put(b byte) {
	switch {
	case f.drop:
	case f.holding:
		f.hold = append(f.hold, b)
	default:
		f.out = append(f.out, b)
	}
}

func (f *Filter) step(b byte, note func(Note)) {
	switch f.state {
	case stGround:
		if b == bel {
			note(Note{Bell: true})
			f.out = append(f.out, b)
			return
		}
		f.startEscape(b)
	case stEscape:
		switch {
		case b == esc:
			f.flush()
			f.startEscape(b)
			return
		case b == ']':
			f.state = stOSC
			f.put(b)
			return
		case b == '[':
			f.state = stCSI
		case b == 'P' || b == 'X' || b == '^' || b == '_':
			f.state, f.tmux = stString, 0
		case b >= 0x20 && b <= 0x2f:
			f.state = stInter
		case b == bel:
			note(Note{Bell: true})
		case b < 0x20 && b != can && b != sub:
			// A control character in a sequence: the sequence goes on.
		default:
			f.state = stGround
		}
		f.flush()
		f.put(b)
	case stInter, stCSI:
		if b == esc {
			f.startEscape(b)
			return
		}
		f.put(b)
		switch {
		case b == bel:
			note(Note{Bell: true})
		case b == can || b == sub:
			f.state = stGround
		case f.state == stInter && b >= 0x30, b >= 0x40:
			f.state = stGround
		}
	case stOSC, stString:
		f.stepString(b, note)
	}
}

func (f *Filter) startEscape(b byte) {
	f.state = stEscape
	f.hold, f.holding = append(f.hold[:0], b), true
}

func (f *Filter) stepString(b byte, note func(Note)) {
	if f.strEsc {
		f.strEsc = false
		if b == '\\' {
			f.put(esc)
			f.put(b)
			f.endString(true, note)
			return
		}
		if b == esc && f.state == stString && f.tmux == len(tmuxStart) {
			f.put(esc)
			f.put(b)
			return
		}
		// Another sequence starts, so this string ends with no result.
		f.drop = false
		f.startEscape(esc)
		f.step(b, note)
		return
	}
	switch {
	case b == esc:
		f.strEsc = true
	case b == bel && f.state == stOSC:
		f.put(b)
		f.endString(true, note)
	case b == can || b == sub:
		f.put(b)
		f.endString(false, note)
	default:
		f.put(b)
		if f.state == stString && f.tmux >= 0 && f.tmux < len(tmuxStart) {
			if f.tmux++; b != tmuxStart[f.tmux-1] {
				f.tmux = -1
			}
		}
		if f.holding && f.state == stOSC {
			switch {
			case !noteCode(f.hold[2:]):
				f.flush()
			case len(f.hold) > maxOSC:
				f.hold, f.holding, f.drop = f.hold[:0], false, true
			}
		}
	}
}

// endString ends an OSC or another string. ok tells that it has a normal
// end.
func (f *Filter) endString(ok bool, note func(Note)) {
	f.state = stGround
	if f.drop {
		f.drop = false
		return
	}
	if !f.holding {
		return
	}
	if !ok {
		// The terminal ignores the sequence, so nobody needs it.
		f.hold, f.holding = f.hold[:0], false
		return
	}
	n, isNote, done := f.parseNote(trimString(f.hold))
	if !isNote {
		f.flush()
		if done {
			note(n)
		}
		return
	}
	f.hold, f.holding = f.hold[:0], false
	if done && (n.Title != "" || n.Body != "") {
		note(n)
	}
}

// trimString removes the start and the end of an OSC.
func trimString(seq []byte) []byte {
	seq = seq[2:]
	if n := len(seq); n > 0 && seq[n-1] == bel {
		return seq[:n-1]
	}
	return bytes.TrimSuffix(seq, []byte{esc, '\\'})
}

// noteCode tells if the start b of the content of an OSC can be the start
// of a notification.
func noteCode(b []byte) bool {
	code, _, complete := bytes.Cut(b, []byte{';'})
	for _, c := range []string{"9", "99", "777", "7501"} {
		if string(code) == c || !complete && strings.HasPrefix(c, string(code)) {
			return true
		}
	}
	return false
}

// parseNote parses the content of an OSC. isNote tells that the sequence
// is a notification or a part of one, so that it leaves the output. done
// tells that n is complete.
func (f *Filter) parseNote(seq []byte) (n Note, isNote, done bool) {
	code, rest, ok := strings.Cut(string(seq), ";")
	if !ok {
		return Note{}, false, false
	}
	switch code {
	case "9":
		if conEmuCode(rest) {
			return Note{}, false, false
		}
		return Note{Body: rest}, true, true
	case "777":
		kind, rest, _ := strings.Cut(rest, ";")
		if kind != "notify" {
			return Note{}, false, false
		}
		title, body, _ := strings.Cut(rest, ";")
		return Note{Title: title, Body: body}, true, true
	case "99":
		return f.parseKitty(rest)
	case "7501":
		n, ok := parseProgram(rest)
		return n, false, ok
	}
	return Note{}, false, false
}

// conEmuCode tells if the content of an OSC 9 is a code of ConEmu: a
// number from 1 to 12, alone or with arguments.
func conEmuCode(s string) bool {
	num, _, _ := strings.Cut(s, ";")
	switch len(num) {
	case 1:
		return num[0] >= '1' && num[0] <= '9'
	case 2:
		return num[0] == '1' && num[1] >= '0' && num[1] <= '2'
	}
	return false
}

// parseKitty parses the content of an OSC 99, "METADATA;PAYLOAD".
func (f *Filter) parseKitty(s string) (n Note, isNote, done bool) {
	meta, payload, ok := strings.Cut(s, ";")
	if !ok {
		return Note{}, false, false
	}
	id, part, last, b64 := "", "title", true, false
	for kv := range strings.SplitSeq(meta, ":") {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "i":
			id = v
		case "p":
			part = v
		case "d":
			last = v != "0"
		case "e":
			b64 = v == "1"
		}
	}
	switch part {
	case "title", "body":
	case "icon", "buttons":
		// A part of a notification that has no text.
		payload, b64 = "", false
	default:
		return Note{}, false, false
	}
	if b64 {
		// The parts can have padding or not.
		dec, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(payload, "="))
		if err != nil {
			dec = nil
		}
		payload = string(dec)
	}
	k := &f.kitty
	if k.id != id {
		k.id, k.title, k.body = id, "", ""
	}
	if part == "body" {
		k.body += payload[:min(len(payload), maxNoteText-len(k.body))]
	} else {
		k.title += payload[:min(len(payload), maxNoteText-len(k.title))]
	}
	if !last {
		return Note{}, true, false
	}
	n = Note{Title: k.title, Body: k.body}
	k.id, k.title, k.body = "", "", ""
	return n, true, true
}

// Input is what the user did in the terminal of the agent.
type Input struct {
	// Typed: the user pressed a key or pasted text.
	Typed bool
	// Submit: the user pressed Enter.
	Submit bool
	// Interrupt: the user pressed Esc, Ctrl-C or Ctrl-D.
	Interrupt bool
	// Choice: the user pressed one key that can answer a question: a
	// digit or a letter.
	Choice bool
	// FocusIn and FocusOut: the terminal got or lost the focus of the
	// user.
	FocusIn, FocusOut bool
}

// maxCSI is the longest control sequence that InputScanner reads.
const maxCSI = 64

// InputScanner reads the input of a terminal. The input holds not only the
// keys of the user: the terminal also sends the answers to queries of the
// program, the position of the mouse and the changes of the focus. The
// zero value is ready for use.
type InputScanner struct {
	state  filterState
	strEsc bool
	paste  bool
	seq    []byte
	// skip is the number of bytes of a mouse event that follow.
	skip int
}

// Scan reads the next part of the input. A part is what the terminal sent
// at one time, so an ESC at the end of a part is the Esc key.
func (s *InputScanner) Scan(p []byte) Input {
	var in Input
	keys := 0
	key := func(b byte) {
		in.Typed = true
		keys++
		switch {
		case s.paste:
		case b == '\r' || b == '\n':
			in.Submit = true
		case b == 0x03 || b == 0x04 || b == esc:
			in.Interrupt = true
		case '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z':
			in.Choice = true
		}
	}
	for _, b := range p {
		if s.skip > 0 {
			s.skip--
			continue
		}
		switch s.state {
		case stGround:
			if b == esc {
				s.state = stEscape
				continue
			}
			key(b)
		case stEscape:
			switch b {
			case '[':
				s.state, s.seq = stCSI, s.seq[:0]
			case ']', 'P', '_', '^', 'X':
				s.state = stString
			case 'O':
				s.state = stInter
			case esc:
				key(esc)
			default:
				// Alt and a key.
				in.Typed = true
				keys++
				s.state = stGround
			}
		case stInter: // a function key (SS3)
			s.state = stGround
			if b == 'M' {
				key('\r')
			} else {
				in.Typed = true
				keys++
			}
		case stCSI:
			if b >= 0x40 && b <= 0x7e {
				s.state = stGround
				s.control(b, &in, key)
				continue
			}
			if len(s.seq) < maxCSI {
				s.seq = append(s.seq, b)
			}
		case stString:
			switch {
			case s.strEsc:
				s.strEsc = false
				s.state = stGround
				if b != '\\' {
					s.state = stEscape
				}
			case b == esc:
				s.strEsc = true
			case b == bel:
				s.state = stGround
			}
		}
	}
	if s.state == stEscape {
		s.state = stGround
		key(esc)
	}
	// A word is not an answer key.
	in.Choice = in.Choice && keys == 1
	return in
}

// control handles a control sequence of the input. end is its last byte.
func (s *InputScanner) control(end byte, in *Input, key func(byte)) {
	seq := string(s.seq)
	switch {
	case end == 'M' && seq == "":
		s.skip = 3 // the button and the position of the mouse
	case end == 'I' && seq == "":
		in.FocusIn, in.FocusOut = true, false
	case end == 'O' && seq == "":
		in.FocusIn, in.FocusOut = false, true
	case end == '~' && seq == "200":
		s.paste = true
		in.Typed = true
	case end == '~' && seq == "201":
		s.paste = false
	case end == 'u' && !strings.HasPrefix(seq, "?"), end == '~' && strings.HasPrefix(seq, "27;"):
		s.encodedKey(end, seq, in, key)
	case end == 'A' || end == 'B' || end == 'C' || end == 'D' || end == 'H' || end == 'F' || end == 'Z' || end == '~':
		in.Typed = true // a cursor key or a function key
	}
	// The other sequences are answers of the terminal and mouse events.
}

// encodedKey handles a key in the form of the kitty keyboard protocol,
// "CODE[:ALTERNATES][;MODIFIERS[:EVENT][;TEXT]] u", and in the form of
// modifyOtherKeys of xterm, "27;MODIFIERS;CODE ~".
func (s *InputScanner) encodedKey(end byte, seq string, in *Input, key func(byte)) {
	f := strings.Split(seq, ";")
	code, mods := f[0], ""
	if end == '~' {
		if len(f) < 3 {
			return
		}
		code, mods = f[2], f[1]
	} else if len(f) > 1 {
		var event string
		mods, event, _ = strings.Cut(f[1], ":")
		if event == "3" {
			return // the user released the key
		}
	}
	code, _, _ = strings.Cut(code, ":")
	n := 0
	for i := range len(code) {
		if code[i] < '0' || code[i] > '9' || n > 0xffff {
			return
		}
		n = n*10 + int(code[i]-'0')
	}
	plain := mods == "" || mods == "1"
	switch {
	case plain && n > 0 && n < 0x7f:
		key(byte(n))
	case mods == "5" && (n == 'c' || n == 'd'):
		key(byte(n - 'a' + 1))
	case n >= 57441 && n <= 57454:
		// Only a modifier key.
	default:
		in.Typed = true
	}
}
