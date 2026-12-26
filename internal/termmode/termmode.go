// Package termmode follows the modes that a program sets on a terminal, so
// that another program can undo them.
//
// A full-screen program changes many modes of its terminal: the alternate
// screen, the mouse, the bracketed paste, the keyboard protocol, the cursor
// and more. It sets them back when it exits. An attach to a sandbox can end
// before that, for example with a detach. Then the terminal of the user
// keeps the modes, and the shell of the user is hard to use.
//
// A Tracker reads the output of the program. Undo returns the control
// sequences that set back only the modes that the output changed, so an
// attach to a plain shell changes nothing. Restore returns the sequences
// that set the same modes on a new terminal: the guest agent uses it for an
// attach to a session whose old output is gone.
//
// The output comes from a guest and is untrusted. A Tracker keeps at most
// maxSeq bytes of a sequence and maxDepth entries of each stack, whatever
// the output is. Undo and Restore return only sequences that this package
// makes from numbers. The one exception is the part of a sequence at the end
// of the output, which Restore repeats.
package termmode

import (
	"bytes"
	"strconv"
)

const (
	// maxSeq is the largest sequence that a Tracker reads. A longer one
	// changes nothing.
	maxSeq = 128
	// maxParams is the largest number of parameters of a sequence.
	maxParams = 32
	// maxParam is the largest value of a parameter.
	maxParam = 65535
	// maxDepth is the largest number of entries of the keyboard stacks and
	// of the title stack.
	maxDepth = 32
)

// Control characters.
const (
	bel = 0x07
	so  = 0x0e
	si  = 0x0f
	can = 0x18
	sub = 0x1a
	esc = 0x1b
)

// The bits of Tracker.modes: a bit is set while the mode is not in its
// default state.
const (
	cursorKeys uint32 = 1 << iota
	reverseVideo
	origin
	noAutowrap
	mouseX10
	hiddenCursor
	keypadMode
	sideMargins
	mouseClicks
	mouseHighlight
	mouseDrag
	mouseMotion
	focusEvents
	mouseUTF8
	mouseSGR
	alternateScroll
	mouseURXVT
	mousePixels
	bracketedPaste
	syncOutput
	graphemes
	colourScheme
	resizeEvents
)

// privateModes are the DEC private modes that a Tracker follows, except the
// alternate screen. off is the default state of a mode. Undo writes them in
// this order.
var privateModes = []struct {
	num int
	bit uint32
	off bool
}{
	{2026, syncOutput, true},
	{1, cursorKeys, true},
	{5, reverseVideo, true},
	{9, mouseX10, true},
	{66, keypadMode, true},
	{69, sideMargins, true},
	{1000, mouseClicks, true},
	{1001, mouseHighlight, true},
	{1002, mouseDrag, true},
	{1003, mouseMotion, true},
	{1004, focusEvents, true},
	{1005, mouseUTF8, true},
	{1006, mouseSGR, true},
	{1007, alternateScroll, true},
	{1015, mouseURXVT, true},
	{1016, mousePixels, true},
	{2004, bracketedPaste, true},
	{2027, graphemes, true},
	{2031, colourScheme, true},
	{2048, resizeEvents, true},
	{6, origin, true},
	{7, noAutowrap, false},
	{25, hiddenCursor, false},
}

// lateModes are the modes that Undo sets back after it left the alternate
// screen.
const lateModes = noAutowrap | hiddenCursor

// state is a state of the parser.
type state byte

const (
	ground   state = iota
	escape         // after ESC, also with intermediate bytes
	csiState       // after ESC [
	str            // in an OSC, DCS, SOS, PM or APC string
	strEsc         // after ESC in a string
)

// Tracker follows the modes that the output of a program sets. The zero
// value is a terminal in its default state. A Tracker is not safe for
// concurrent use.
type Tracker struct {
	state state
	// seq has the bytes of the current sequence after ESC, or after the
	// introducer of a string. n is their number, also of the bytes that
	// seq has no room for. last is the last of them.
	seq  []byte
	n    int
	last byte
	// kind is the introducer of the current string: ']', 'P', 'X', '^' or
	// '_'.
	kind byte
	// params is the memory for the parameters of a CSI sequence.
	params [maxParams]parameter
	// c2 tells that the last byte was 0xC2, the first byte of a C1 control
	// character in UTF-8.
	c2 bool

	modes uint32
	// alt is the mode number of the alternate screen: 47, 1047 or 1049, or
	// 0 on the main screen.
	alt int
	// keys are the kitty keyboard flags of the main and the alternate
	// screen.
	keys [2]keyFlags
	// otherKeys is the value of modifyOtherKeys of xterm.
	otherKeys int
	// insert and newLine are the ANSI modes 4 and 20.
	insert, newLine bool
	// keypad tells that ESC = turned the application keypad on.
	keypad bool
	// margins are the scroll region, or 0, 0.
	margins [2]int
	// charsets are the final bytes of the G0 and G1 character sets, or 0
	// for the default. shift tells that G1 is in use.
	charsets [2]byte
	shift    bool
	// style tells that the text attributes are not the default.
	style bool
	// cursor is the cursor style (DECSCUSR).
	cursor int
	// titles are the entries that the program pushed on the title stack:
	// 0 for both titles, 1 for the icon title, 2 for the window title.
	titles []int
	// link tells that a hyperlink is open, and progress that the terminal
	// shows a progress bar. colours has a bit for each changed dynamic
	// colour (OSC 10 to 12).
	link, progress bool
	colours        byte
}

// keyFlags are the kitty keyboard flags of one screen: the current flags,
// and the flags that each push saved, the oldest first.
type keyFlags struct {
	saved []int
	flags int
}

// Write reads output of the program. It takes all of p and never fails.
func (t *Tracker) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if t.state == ground && !t.c2 {
			// The usual case: text with no control character of interest.
			i := 0
			for i < len(p) && p[i] != esc && p[i] != so && p[i] != si && p[i] != 0xc2 {
				i++
			}
			if i == len(p) {
				return n, nil
			}
			p = p[i:]
		}
		t.feed(p[0])
		p = p[1:]
	}
	return n, nil
}

func (t *Tracker) feed(b byte) {
	if t.c2 {
		t.c2 = false
		if b >= 0x80 && b < 0xa0 && (t.state == ground || b == 0x9c) {
			// A C1 control character is ESC and the byte minus 0x40.
			t.feedOne(esc)
			t.feedOne(b - 0x40)
			return
		}
		if b >= 0x80 && b < 0xc0 {
			t.feedOne(0xc2)
		} else {
			// The character has no second byte. 0xFF is also not valid, and
			// it cannot make a control character with a later byte when
			// Restore repeats the sequence without the bytes between them.
			t.feedOne(0xff)
		}
	}
	if b == 0xc2 {
		t.c2 = true
		return
	}
	t.feedOne(b)
}

func (t *Tracker) feedOne(b byte) {
	switch b {
	case can, sub:
		t.state = ground
		return
	case esc:
		if t.state == str {
			t.state = strEsc
			return
		}
		t.begin(escape)
		return
	}
	switch t.state {
	case ground:
		switch b {
		case so:
			t.shift = true
		case si:
			t.shift = false
		}
	case escape:
		t.escapeByte(b)
	case csiState:
		if b < 0x20 || b == 0x7f {
			return // the terminal acts on it, and the sequence goes on
		}
		if b >= 0x40 && b < 0x7f {
			t.state = ground
			if t.n <= maxSeq {
				t.control(b)
			}
			return
		}
		t.keep(b)
	case str:
		if b == bel && t.kind == ']' {
			t.state = ground
			t.command()
			return
		}
		t.keep(b)
	case strEsc:
		if b == '\\' {
			t.state = ground
			if t.kind == ']' {
				t.command()
			}
			return
		}
		// ESC ended the string, and this byte is a part of a new sequence.
		t.begin(escape)
		t.escapeByte(b)
	}
}

func (t *Tracker) begin(s state) {
	t.state, t.seq, t.n, t.last = s, t.seq[:0], 0, 0
}

// keep adds a byte to the current sequence.
func (t *Tracker) keep(b byte) {
	if len(t.seq) < maxSeq {
		t.seq = append(t.seq, b)
	}
	t.n = min(t.n+1, maxSeq+1)
	t.last = b
}

// escapeByte reads a byte after ESC.
func (t *Tracker) escapeByte(b byte) {
	switch {
	case b < 0x20 || b == 0x7f:
		return
	case b < 0x30:
		t.keep(b) // an intermediate byte
		return
	case t.n > 0:
		// ESC ( and ESC ) select a character set.
		if t.n == 1 && (t.seq[0] == '(' || t.seq[0] == ')') {
			var set byte
			if b == '0' || b == 'A' {
				set = b
			}
			t.charsets[t.seq[0]-'('] = set
		}
	case b == '[':
		t.begin(csiState)
		return
	case b == ']' || b == 'P' || b == 'X' || b == '^' || b == '_':
		t.begin(str)
		t.kind = b
		return
	case b == '=':
		t.keypad = true
	case b == '>':
		t.keypad = false
	case b == 'c': // a full reset
		*t = Tracker{seq: t.seq[:0]}
	}
	t.state = ground
}

// control acts on a CSI sequence with the final byte.
func (t *Tracker) control(final byte) {
	seq := t.seq
	var prefix, inter byte
	if len(seq) > 0 && seq[0] >= '<' && seq[0] <= '?' {
		prefix, seq = seq[0], seq[1:]
	}
	for i, c := range seq {
		if c < 0x30 {
			if i != len(seq)-1 {
				return // no sequence of interest has two intermediate bytes
			}
			inter, seq = c, seq[:i]
		}
	}
	ps, ok := parse(seq, t.params[:0])
	if !ok {
		return
	}
	switch {
	case inter == ' ' && prefix == 0 && final == 'q':
		if t.cursor = ps.get(0, 0); t.cursor > 6 {
			t.cursor = 0
		}
	case inter == '!' && prefix == 0 && final == 'p':
		t.softReset()
	case inter != 0:
	case prefix == '?' && (final == 'h' || final == 'l'):
		for _, p := range ps {
			t.setMode(p.v, final == 'h')
		}
	case prefix == 0 && (final == 'h' || final == 'l'):
		for _, p := range ps {
			switch p.v {
			case 4:
				t.insert = final == 'h'
			case 20:
				t.newLine = final == 'h'
			}
		}
	case final == 'u' && prefix != 0:
		t.keyboard(prefix, ps)
	case prefix == '>' && final == 'm':
		switch ps.get(0, 0) {
		case 0:
			t.otherKeys = 0
		case 4:
			if t.otherKeys = ps.get(1, 0); t.otherKeys > 3 {
				t.otherKeys = 0
			}
		}
	case prefix == '>' && final == 'n' && ps.get(0, 0) == 4:
		t.otherKeys = 0
	case prefix != 0:
	case final == 'm':
		t.attributes(ps)
	case final == 'r':
		t.margins = [2]int{max(ps.get(0, 1), 1), ps.get(1, 0)}
		if t.margins == [2]int{1, 0} {
			t.margins = [2]int{}
		}
	case final == 't':
		t.title(ps)
	}
}

// setMode sets a DEC private mode.
func (t *Tracker) setMode(num int, on bool) {
	switch num {
	case 47, 1047, 1049:
		switch {
		case !on:
			t.alt = 0
		case t.alt == 0:
			t.alt = num
		}
		return
	}
	for _, m := range privateModes {
		if m.num == num {
			if on == m.off {
				t.modes |= m.bit
			} else {
				t.modes &^= m.bit
			}
			return
		}
	}
}

// softReset is DECSTR (CSI ! p).
func (t *Tracker) softReset() {
	t.modes &^= cursorKeys | origin | noAutowrap | hiddenCursor | keypadMode
	t.insert, t.keypad, t.shift, t.style = false, false, false, false
	t.margins, t.charsets, t.cursor = [2]int{}, [2]byte{}, 0
}

func (t *Tracker) screen() int {
	if t.alt != 0 {
		return 1
	}
	return 0
}

// keyboard is a sequence of the kitty keyboard protocol.
func (t *Tracker) keyboard(prefix byte, ps parameters) {
	k := &t.keys[t.screen()]
	switch prefix {
	case '>':
		if len(k.saved) == maxDepth {
			copy(k.saved, k.saved[1:])
			k.saved = k.saved[:maxDepth-1]
		}
		k.saved = append(k.saved, k.flags)
		k.flags = ps.get(0, 0)
	case '<':
		n := max(ps.get(0, 1), 1)
		if n > len(k.saved) {
			// A pop of more than the stack has resets the flags.
			k.saved, k.flags = k.saved[:0], 0
			return
		}
		k.flags = k.saved[len(k.saved)-n]
		k.saved = k.saved[:len(k.saved)-n]
	case '=':
		f := ps.get(0, 0)
		switch ps.get(1, 1) {
		case 1:
			k.flags = f
		case 2:
			k.flags |= f
		case 3:
			k.flags &^= f
		}
	}
}

// attributes is an SGR sequence.
func (t *Tracker) attributes(ps parameters) {
	if len(ps) == 0 {
		t.style = false
	}
	for i := 0; i < len(ps); i++ {
		switch p := ps[i]; {
		case p.v == 0:
			t.style = false
		case (p.v == 38 || p.v == 48 || p.v == 58) && !p.sub:
			// The colour is in the next parameters.
			t.style = true
			switch ps.get(i+1, 0) {
			case 5:
				i += 2
			case 2:
				i += 4
			}
		default:
			t.style = true
		}
	}
}

// title is a push or a pop of the title stack.
func (t *Tracker) title(ps parameters) {
	kind := ps.get(1, 0)
	if kind > 2 {
		return
	}
	switch ps.get(0, 0) {
	case 22:
		if len(t.titles) < maxDepth {
			t.titles = append(t.titles, kind)
		}
	case 23:
		if len(t.titles) > 0 {
			t.titles = t.titles[:len(t.titles)-1]
		}
	}
}

// command is an OSC sequence that ended.
func (t *Tracker) command() {
	num, rest, _ := bytes.Cut(t.seq, []byte{';'})
	switch string(num) {
	case "8":
		// "8;;" closes the link. A link with a URI that ends with ";"
		// counts as closed: the only effect is a link that stays open.
		t.link = t.last != ';' && len(rest) > 0
	case "9":
		if r, ok := bytes.CutPrefix(rest, []byte("4;")); ok {
			t.progress = len(r) > 0 && r[0] != '0'
		}
	case "10", "11", "12":
		if len(rest) > 0 && rest[0] != '?' {
			t.colours |= 1 << (num[1] - '0')
		}
	case "110", "111", "112":
		t.colours &^= 1 << (num[2] - '0')
	}
}

// Ground tells that the output is not in the middle of a sequence, so that
// another output can come between.
func (t *Tracker) Ground() bool { return t.state == ground && !t.c2 }

// BracketedPaste tells that the program asked for bracketed pastes: it can
// tell a paste from the keys of the user.
func (t *Tracker) BracketedPaste() bool { return t.modes&bracketedPaste != 0 }

// Alternate tells if the program shows the alternate screen.
func (t *Tracker) Alternate() bool { return t.alt != 0 }

// Undo returns the control sequences that set the terminal back to its
// default state. It is empty when the output left no mode on. It does not
// change t.
func (t *Tracker) Undo() []byte {
	var b []byte
	csi := func(s string) { b = append(append(b, "\x1b["...), s...) }
	osc := func(s string) { b = append(append(append(b, "\x1b]"...), s...), "\x1b\\"...) }

	switch t.state {
	case escape, csiState:
		b = append(b, can)
	case str, strEsc:
		// Not each terminal ends a string at CAN.
		b = append(b, can, esc, '\\')
	}
	for _, m := range privateModes {
		if t.modes&m.bit != 0 && m.bit&(lateModes|origin) == 0 {
			csi("?" + strconv.Itoa(m.num) + onOff(!m.off))
		}
	}
	if t.link {
		osc("8;;")
	}
	if t.progress {
		osc("9;4;0")
	}
	for i := range 3 {
		if t.colours&(1<<i) != 0 {
			osc("11" + strconv.Itoa(i))
		}
	}
	if t.otherKeys != 0 {
		csi(">4m")
	}
	if t.insert {
		csi("4l")
	}
	if t.newLine {
		csi("20l")
	}
	if t.keypad {
		b = append(b, "\x1b>"...)
	}
	for i, set := range t.charsets {
		if set != 0 {
			b = append(b, esc, '('+byte(i), 'B')
		}
	}
	if t.shift {
		b = append(b, si)
	}
	if t.modes&origin != 0 {
		// This moves the cursor to the top. It is not possible to keep the
		// position, but programs use the mode only on the alternate screen.
		csi("?6l")
	}
	if t.margins != [2]int{} {
		// A new scroll region also moves the cursor to the top. The mode
		// 1049 has its own copy of the cursor of the main screen.
		if t.alt == 1049 {
			csi("r")
		} else {
			b = append(b, "\x1b7\x1b[r\x1b8"...)
		}
	}
	if t.alt != 0 {
		b = t.keys[1].undo(b)
		csi("?" + strconv.Itoa(t.alt) + "l")
	}
	b = t.keys[0].undo(b)
	if t.style {
		csi("0m")
	}
	if t.cursor != 0 {
		csi("0 q")
	}
	for i := len(t.titles) - 1; i >= 0; i-- {
		csi("23;" + strconv.Itoa(t.titles[i]) + "t")
	}
	for _, m := range privateModes {
		if t.modes&m.bit&lateModes != 0 {
			csi("?" + strconv.Itoa(m.num) + onOff(!m.off))
		}
	}
	return b
}

// Restore returns the control sequences that set the modes of the program
// on a terminal in its default state. After them, the terminal is ready for
// the next output of the program: when the output ended in a sequence,
// Restore ends with the same part of it. It does not restore the content of
// the screen, the text attributes, an open link, the colours and the
// progress bar: a program writes them again. It does not change t.
func (t *Tracker) Restore() []byte {
	var b []byte
	csi := func(s string) { b = append(append(b, "\x1b["...), s...) }

	for _, kind := range t.titles {
		csi("22;" + strconv.Itoa(kind) + "t")
	}
	b = t.keys[0].restore(b)
	if t.alt != 0 {
		csi("?" + strconv.Itoa(t.alt) + "h")
		b = t.keys[1].restore(b)
	}
	if t.margins != [2]int{} {
		s := strconv.Itoa(t.margins[0]) + ";"
		if t.margins[1] != 0 {
			s += strconv.Itoa(t.margins[1])
		}
		csi(s + "r")
	}
	for _, m := range privateModes {
		if t.modes&m.bit != 0 {
			csi("?" + strconv.Itoa(m.num) + onOff(m.off))
		}
	}
	if t.otherKeys != 0 {
		csi(">4;" + strconv.Itoa(t.otherKeys) + "m")
	}
	if t.insert {
		csi("4h")
	}
	if t.newLine {
		csi("20h")
	}
	if t.keypad {
		b = append(b, "\x1b="...)
	}
	for i, set := range t.charsets {
		if set != 0 {
			b = append(b, esc, '('+byte(i), set)
		}
	}
	if t.shift {
		b = append(b, so)
	}
	if t.cursor != 0 {
		csi(strconv.Itoa(t.cursor) + " q")
	}
	return append(b, t.pending()...)
}

// pending returns the part of a sequence at the end of the output.
func (t *Tracker) pending() []byte {
	var b []byte
	switch t.state {
	case escape:
		b = append([]byte{esc}, t.seq...)
	case csiState:
		b = append([]byte{esc, '['}, t.seq...)
	case str, strEsc:
		// The terminal must read the rest of the string and do nothing
		// with it: an OSC with a number that no terminal uses, or a
		// privacy message.
		if t.kind == ']' {
			b = []byte("\x1b]7777;")
		} else {
			b = []byte{esc, '^'}
		}
		if t.state == strEsc {
			b = append(b, esc)
		}
	}
	if t.c2 {
		b = append(b, 0xc2)
	}
	return b
}

func (k *keyFlags) undo(b []byte) []byte {
	flags := k.flags
	if len(k.saved) > 0 {
		b = append(strconv.AppendInt(append(b, "\x1b[<"...), int64(len(k.saved)), 10), 'u')
		flags = k.saved[0]
	}
	if flags != 0 {
		b = append(b, "\x1b[=0;1u"...)
	}
	return b
}

func (k *keyFlags) restore(b []byte) []byte {
	set := func(prefix string, flags int, end string) {
		b = append(strconv.AppendInt(append(b, prefix...), int64(flags), 10), end...)
	}
	if len(k.saved) == 0 {
		if k.flags != 0 {
			set("\x1b[=", k.flags, ";1u")
		}
		return b
	}
	if k.saved[0] != 0 {
		set("\x1b[=", k.saved[0], ";1u")
	}
	for _, f := range k.saved[1:] {
		set("\x1b[>", f, "u")
	}
	set("\x1b[>", k.flags, "u")
	return b
}

func onOff(on bool) string {
	if on {
		return "h"
	}
	return "l"
}

// parameter is a parameter of a CSI sequence. sub tells that it has
// sub-parameters, for example 4:3.
type parameter struct {
	v   int
	set bool
	sub bool
}

type parameters []parameter

// get returns the parameter i, or def when the sequence does not give it.
func (ps parameters) get(i, def int) int {
	if i >= len(ps) || !ps[i].set {
		return def
	}
	return ps[i].v
}

// parse parses the parameters of a CSI sequence into ps. It returns false
// when the sequence is not valid or has too many parameters.
func parse(seq []byte, ps parameters) (parameters, bool) {
	if len(seq) == 0 {
		return nil, true
	}
	ps = append(ps, parameter{})
	for _, c := range seq {
		p := &ps[len(ps)-1]
		switch {
		case c >= '0' && c <= '9':
			if !p.sub {
				p.v, p.set = min(p.v*10+int(c-'0'), maxParam), true
			}
		case c == ':':
			p.sub = true
		case c == ';':
			if len(ps) == maxParams {
				return nil, false
			}
			ps = append(ps, parameter{})
		default:
			return nil, false
		}
	}
	return ps, true
}
