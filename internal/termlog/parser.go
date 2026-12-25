package termlog

import (
	"unicode"
	"unicode/utf8"
)

// parser splits the output of a terminal session into characters, control
// characters and escape sequences. It drops the sequences with a text, for
// example the title of the window, and the control characters that the
// Recorder does not use.
type parser struct {
	state byte
	// buf is the start of a character of more than one byte.
	buf  [utf8.UTFMax]byte
	nbuf int

	private, intermediate byte
	args                  [maxArgs]int
	nargs                 int
}

const (
	// maxArgs is the number of arguments of a control sequence that the
	// parser keeps.
	maxArgs = 16
	// maxArg is the largest argument.
	maxArg = 1 << 14
)

// The states of the parser.
const (
	stGround byte = iota
	stEscape
	stEscapeInter // an escape sequence with an intermediate, such as ESC ( B
	stCSI
	stCSIIgnore
	stString    // OSC, DCS, SOS, PM or APC: to BEL or ST
	stStringEsc // ESC in such a text
)

const (
	esc = 0x1b
	bel = 0x07
	can = 0x18
	sub = 0x1a
)

func (p *parser) feed(b []byte, r *Recorder) {
	for _, c := range b {
		p.next(c, r)
	}
}

func (p *parser) next(c byte, r *Recorder) {
	if c == can || c == sub {
		p.state, p.nbuf = stGround, 0
		return
	}
	switch p.state {
	case stGround:
		p.ground(c, r)
	case stEscape:
		p.escape(c, r)
	case stEscapeInter:
		switch {
		case c == esc:
			p.state = stEscape
		case c >= 0x30 && c < 0x7f:
			p.state = stGround
		case c < 0x20:
			r.control(c)
		}
	case stCSI, stCSIIgnore:
		p.csi(c, r)
	case stString:
		switch c {
		case bel:
			p.state = stGround
		case esc:
			p.state = stStringEsc
		}
	case stStringEsc:
		p.state = stGround
		if c != '\\' {
			// A new sequence ends the text.
			p.escape(c, r)
		}
	}
}

func (p *parser) ground(c byte, r *Recorder) {
	if p.nbuf > 0 || c >= utf8.RuneSelf {
		p.multiByte(c, r)
		return
	}
	p.char(rune(c), c, r)
}

// multiByte collects a character of more than one byte. A byte that is not
// UTF-8 is lost.
func (p *parser) multiByte(c byte, r *Recorder) {
	if p.nbuf > 0 && utf8.RuneStart(c) {
		// The character before is not complete.
		p.nbuf = 0
		p.ground(c, r)
		return
	}
	p.buf[p.nbuf] = c
	p.nbuf++
	if !utf8.FullRune(p.buf[:p.nbuf]) {
		return
	}
	v, n := utf8.DecodeRune(p.buf[:p.nbuf])
	p.nbuf = 0
	if (v != utf8.RuneError || n > 1) && printable(v) {
		r.print(v)
	}
}

func (p *parser) char(v rune, c byte, r *Recorder) {
	switch {
	case c == esc:
		p.state = stEscape
	case c < 0x20:
		r.control(c)
	case c < 0x7f:
		r.print(v)
	}
}

// printable tells if a character can be in the log. The direction controls and
// the separators of lines cannot: a reader of the log must see the text as it
// is. The joiner and the variation selectors are a part of emoji, and the
// private use characters are the icons of some fonts.
func printable(v rune) bool {
	switch {
	case v == 0x200d, v >= 0xfe00 && v <= 0xfe0f:
		return true
	case unicode.Is(unicode.Cf, v), unicode.Is(unicode.Zl, v), unicode.Is(unicode.Zp, v):
		return false
	case unicode.Is(unicode.Co, v):
		return true
	}
	return unicode.IsGraphic(v)
}

func (p *parser) escape(c byte, r *Recorder) {
	switch {
	case c == esc:
		p.state = stEscape
	case c < 0x20:
		r.control(c)
	case c < 0x30:
		p.state = stEscapeInter
	case c == '[':
		p.state = stCSI
		p.private, p.intermediate, p.nargs = 0, 0, 0
	case c == ']', c == 'P', c == 'X', c == '^', c == '_':
		p.state = stString
	default:
		p.state = stGround
		r.escape(c)
	}
}

func (p *parser) csi(c byte, r *Recorder) {
	switch {
	case c == esc:
		p.state = stEscape
	case c < 0x20:
		r.control(c)
	case c >= 0x40 && c < 0x7f:
		ignore := p.state == stCSIIgnore
		p.state = stGround
		if ignore {
			return
		}
		if p.nargs == 0 {
			p.args[0], p.nargs = -1, 1
		}
		r.csi(p.private, p.intermediate, c, p.args[:p.nargs])
	case p.state == stCSIIgnore:
	case c >= '0' && c <= '9':
		if p.nargs == 0 {
			p.args[0], p.nargs = -1, 1
		}
		a := &p.args[p.nargs-1]
		*a = min(max(*a, 0)*10+int(c-'0'), maxArg)
	case c == ';':
		if p.nargs == 0 {
			p.args[0], p.nargs = -1, 1
		}
		if p.nargs == maxArgs {
			p.state = stCSIIgnore
			return
		}
		p.args[p.nargs] = -1
		p.nargs++
	case c >= '<' && c <= '?' && p.nargs == 0 && p.private == 0:
		p.private = c
	case c >= 0x20 && c < 0x30:
		p.intermediate = c
	default:
		// A sub-argument (:) is only in the colours.
		p.state = stCSIIgnore
	}
}
