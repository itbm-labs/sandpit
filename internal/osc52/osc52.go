// Package osc52 takes the clipboard sequences out of the output of a
// terminal session.
//
// A program can write to the clipboard of the user, and read it, with the
// sequence OSC 52 of xterm:
//
//	ESC ] 52 ; <selection> ; <base64 text, or ?> <BEL or ESC \>
//
// The output of a sandbox is untrusted. When it goes to the terminal as it
// is, the terminal decides, and some terminals let each program read the
// clipboard. A Filter lets none of these sequences through. It gives the
// texts of the writes to its caller, which decides about them, and it drops
// the reads. It also drops the clipboard sequences that only one terminal
// has: OSC 5522 of kitty, and OSC 1337 ; Copy and CopyToClipboard of iTerm2.
package osc52

import (
	"bytes"
	"encoding/base64"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// MaxText is the largest text of a write in bytes. The Filter drops a
	// larger one.
	MaxText = 1 << 20
	// maxNumber is the most digits of the number of an OSC. A terminal has
	// no such large numbers, and one that counts wrong could take one for
	// 52.
	maxNumber = 6
)

// Control characters.
const (
	bel = 0x07
	can = 0x18
	sub = 0x1a
	esc = 0x1b
)

// state is a state of a Filter.
type state byte

const (
	ground state = iota
	// escape is after ESC, which the Filter holds back.
	escape
	// c2 is after 0xC2, which can start the character U+009D: OSC in one
	// character. The Filter holds the byte back.
	c2
	// start is in an OSC that can be a clipboard sequence. The Filter holds
	// it back.
	start
	// clip is in a clipboard sequence.
	clip
	// clipC2 is after 0xC2 in a clipboard sequence, which can start U+009C:
	// the string terminator in one character.
	clipC2
)

// Filter reads the output of a session. The zero value is ready. It is not
// safe for concurrent use.
//
// It holds back at most the first bytes of a sequence, so its memory has a
// limit, whatever the output is.
type Filter struct {
	state state
	// held has the bytes that the Filter holds back: the start of a
	// sequence. head is the number of the bytes before the number of the
	// OSC.
	held []byte
	head int
	// cut is true when these bytes come directly after a sequence with no
	// end, which the Filter gave to the terminal: for example the second ESC
	// of ESC ESC. When the Filter then drops the sequence, it must end the
	// first one. Otherwise the terminal joins it to the text that comes next,
	// and the two can be a clipboard sequence.
	cut bool
	// text has the content of a write (OSC 52), after "52;". keep is false
	// for a sequence with no text of interest, and for one that is too
	// large.
	text []byte
	keep bool
}

// Write returns the bytes of p that can go to the terminal, and the texts
// that the output writes to the clipboard, the oldest first. A text is valid
// UTF-8 and is not empty. It has no control characters except the tab and
// the end of a line, because a paste of them could control the program that
// gets the text. The next call of Write can use the memory of out again.
func (f *Filter) Write(p []byte) (out []byte, texts []string) {
	if f.state == ground && bytes.IndexByte(p, esc) < 0 && bytes.IndexByte(p, 0xc2) < 0 {
		return p, nil // the usual case
	}
	out = make([]byte, 0, len(p))
	for i := 0; i < len(p); i++ {
		b := p[i]
		switch f.state {
		case ground:
			switch b {
			case esc:
				f.hold(escape, b)
			case 0xc2:
				f.hold(c2, b)
			default:
				out = append(out, b)
			}
		case escape:
			switch {
			case b == ']':
				f.hold(start, b)
				f.head = len(f.held)
			case b == esc:
				// A terminal starts the sequence again.
				out = append(out, esc)
				f.cut = true
			case b < 0x20 && b != can && b != sub || b == 0x7f:
				// A terminal does this control character at once, or
				// ignores it, and stays in the sequence.
				out = append(out, b)
			case b == 0xc2:
				// U+009D starts an OSC, also after ESC.
				out = f.release(out)
				f.cut = true
				i--
			default:
				out = f.release(out, b)
			}
		case c2:
			if b == 0x9d {
				f.hold(start, b)
				f.head = len(f.held)
				continue
			}
			out = f.release(out)
			f.cut = b == esc || b == 0xc2
			i-- // b can start a sequence
		case start:
			switch {
			case b == esc || b == 0xc2:
				// The end of the sequence, or a character of its text.
				out = f.release(out)
				f.cut = true
				i--
			case b == bel || b == can || b == sub:
				out = f.release(out, b)
			case b < 0x20 || b == 0x7f:
				// A terminal ignores these in an OSC.
			default:
				out = f.osc(out, b)
			}
		case clip, clipC2:
			if text := f.clip(b); text != "" {
				texts = append(texts, text)
			}
			if f.state == ground && (b == esc || b == can || b == sub) {
				// ESC \ ends the sequence. ESC with another character
				// starts a new one. The Filter gives ESC \ to the terminal,
				// which ignores it outside of a string.
				i--
			}
		}
	}
	return out, texts
}

// hold holds b back in the state s.
func (f *Filter) hold(s state, b byte) {
	f.state = s
	f.held = append(f.held, b)
}

// release adds the bytes that the Filter holds back and then b to out.
func (f *Filter) release(out []byte, b ...byte) []byte {
	out = append(append(out, f.held...), b...)
	f.held = f.held[:0]
	f.state = ground
	f.cut = false
	return out
}

// osc reads the next byte of an OSC that the Filter holds back.
func (f *Filter) osc(out []byte, b byte) []byte {
	num, rest, ok := bytes.Cut(f.held[f.head:], []byte{';'})
	switch {
	case !ok && b >= '0' && b <= '9':
		if len(num) == 1 && num[0] == '0' {
			f.held = f.held[:f.head] // 052 is 52
		}
		f.held = append(f.held, b)
		if len(f.held)-f.head > maxNumber {
			return f.drop(out, false)
		}
		return out
	case !ok && b == ';':
		switch n, _ := strconv.Atoi(string(num)); n {
		case 52:
			return f.drop(out, true)
		case 5522:
			return f.drop(out, false)
		case 1337:
			f.held = append(f.held, b)
			return out
		}
	case ok:
		// OSC 1337: Copy=, CopyToClipboard=.
		const name = "copy"
		if n := len(rest); name[n] == b|0x20 {
			if n+1 == len(name) {
				return f.drop(out, false)
			}
			f.held = append(f.held, b)
			return out
		}
	}
	return f.release(out, b)
}

// drop starts a clipboard sequence. keep tells that its text is of interest.
func (f *Filter) drop(out []byte, keep bool) []byte {
	if f.cut {
		out = append(out, esc, '\\')
		f.cut = false
	}
	f.held = f.held[:0]
	f.text = nil
	f.keep = keep
	f.state = clip
	return out
}

// clip reads a byte of a clipboard sequence. It returns the text of a write
// that ends with b.
func (f *Filter) clip(b byte) string {
	if f.state == clipC2 {
		f.state = clip
		if b == 0x9c {
			return f.end()
		}
		f.keep = false // not base64
	}
	switch {
	case b == bel || b == esc:
		return f.end()
	case b == can || b == sub:
		f.keep = false // a terminal drops the sequence
		return f.end()
	case b == 0xc2:
		f.state = clipC2
	case b < 0x20 || b == 0x7f || !f.keep:
	case len(f.text) >= base64.StdEncoding.EncodedLen(MaxText)+16:
		f.keep, f.text = false, nil
	default:
		f.text = append(f.text, b)
	}
	return ""
}

// end ends a clipboard sequence and returns its text, or "" when the
// sequence is a read, or has no valid text.
func (f *Filter) end() string {
	data, keep := f.text, f.keep
	f.text, f.keep, f.state = nil, false, ground
	_, enc, ok := bytes.Cut(data, []byte{';'})
	if !keep || !ok || len(enc) == 0 || enc[0] == '?' {
		return ""
	}
	enc = bytes.TrimRight(enc, "=")
	text := make([]byte, base64.RawStdEncoding.DecodedLen(len(enc)))
	n, err := base64.RawStdEncoding.Decode(text, enc)
	if err != nil || n > MaxText {
		return ""
	}
	return cleanText(text[:n])
}

// cleanText returns b with no control characters except the tab and the end
// of a line, and with no bytes that are not UTF-8.
func cleanText(b []byte) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return r
		case r < 0x20 || r >= 0x7f && r < 0xa0 || r == utf8.RuneError:
			return -1
		}
		return r
	}, string(b))
}

// Encode returns the sequence that writes text to the clipboard of the
// terminal.
func Encode(text string) []byte {
	return []byte("\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07")
}
