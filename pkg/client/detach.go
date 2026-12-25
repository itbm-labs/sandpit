package client

import (
	"bytes"
	"strconv"
	"strings"
	"time"
)

// The detach keys in the input of a session.
//
// A terminal normally sends Ctrl-P as the byte 0x10. A program can ask the
// terminal for another form, to see more keys: the kitty keyboard protocol
// (CSI 112 ; 5 u) or modifyOtherKeys of xterm (CSI 27 ; 5 ; 112 ~). Many
// agents do. The detacher knows a key in each of these forms.

const (
	// escapeWait is the time to wait for the rest of an encoded key. The
	// Escape key alone gives the first byte of one, and it must not wait for
	// the next key.
	escapeWait = 25 * time.Millisecond
	// maxEncodedKey is the longest encoded key in bytes.
	maxEncodedKey = 64
	// maxHeldKeys is the most keys that the detacher holds back. Only the
	// events that do not end a partial match can give so many.
	maxHeldKeys = 64
)

const escByte = 0x1b

// inputKey is one key of the input: a byte, or an encoded key.
type inputKey struct {
	// raw are the bytes of the key.
	raw []byte
	// encoded tells that the next fields have the key. Else the key is the
	// byte of raw.
	encoded bool
	// code and base are the characters of the key in the layout of the user
	// and in the PC-101 layout, or -1.
	code, base int
	// ctrl tells that Ctrl is down. code and base are -1 with another
	// modifier.
	ctrl bool
	// skip is an event that is no key press: a release, or a modifier key
	// alone. Some terminals send them between the detach keys.
	skip bool
}

// is tells if the key is k, a byte of the detach keys.
func (t inputKey) is(k byte) bool {
	if !t.encoded {
		return t.raw[0] == k
	}
	if k >= 0x20 {
		return !t.ctrl && t.code == int(k)
	}
	c := int(k) + 0x40
	if k >= 1 && k <= 26 {
		c += 0x20 // the terminals use the small letter
	}
	return t.ctrl && (t.code == c || t.base == c)
}

// detacher finds the detach key sequence in a byte stream. It holds back a
// partial match until the next bytes show if the sequence is complete.
type detacher struct {
	keys []byte
	// held is a partial match: the first keys of the sequence, with events
	// to skip between them.
	held []inputKey
	// esc is the start of a possible encoded key.
	esc []byte
	// feeds counts the calls of feed.
	feeds int
}

// feed returns the bytes to send, and true when the full sequence came. The
// sequence itself is never sent.
//
// After a feed, waits tells if the last bytes can be the start of an encoded
// key. When the rest does not come in escapeWait, call endEscape.
func (d *detacher) feed(p []byte) ([]byte, bool) {
	if len(d.keys) == 0 {
		return p, false
	}
	d.feeds++
	var out bytes.Buffer
	for _, b := range p {
		if len(d.esc) > 0 {
			switch encodedKeyByte(d.esc, b) {
			case keyMore:
				d.esc = append(d.esc, b)
				continue
			case keyEnd:
				t := parseEncodedKey(append(d.esc, b))
				d.esc = nil
				if d.add(t, &out) {
					return out.Bytes(), true
				}
				continue
			}
			// Another sequence, or the Escape key.
			if d.release(&out) {
				return out.Bytes(), true
			}
		}
		switch {
		case b == escByte:
			d.esc = []byte{b}
		case len(d.held) == 0 && b != d.keys[0]:
			out.WriteByte(b)
		default:
			if d.add(inputKey{raw: []byte{b}}, &out) {
				return out.Bytes(), true
			}
		}
	}
	return out.Bytes(), false
}

// waits tells that the detacher holds the start of a possible encoded key.
func (d *detacher) waits() bool { return len(d.esc) > 0 }

// endEscape is feed for the case that no more bytes of an encoded key come.
func (d *detacher) endEscape() ([]byte, bool) {
	var out bytes.Buffer
	detach := d.release(&out)
	return out.Bytes(), detach
}

// flush returns the bytes that the detacher holds back.
func (d *detacher) flush() []byte {
	var b []byte
	for _, t := range d.held {
		b = append(b, t.raw...)
	}
	b = append(b, d.esc...)
	d.held, d.esc = nil, nil
	return b
}

// release takes the bytes of esc as keys of their own.
func (d *detacher) release(out *bytes.Buffer) bool {
	esc := d.esc
	d.esc = nil
	for _, b := range esc {
		if d.add(inputKey{raw: []byte{b}}, out) {
			return true
		}
	}
	return false
}

// add adds a key to the partial match, and writes the keys that are no part
// of a match to out. It returns true when the sequence is complete.
func (d *detacher) add(t inputKey, out *bytes.Buffer) bool {
	d.held = append(d.held, t)
	for len(d.held) > 0 {
		n, ok := d.matched()
		if ok && n == len(d.keys) {
			d.held = nil
			return true
		}
		if ok && len(d.held) <= maxHeldKeys {
			return false
		}
		out.Write(d.held[0].raw)
		d.held = d.held[1:]
	}
	d.held = nil
	return false
}

// matched counts the detach keys in held. ok is false when held is not the
// start of the sequence.
func (d *detacher) matched() (n int, ok bool) {
	for _, t := range d.held {
		switch {
		case t.skip && n > 0:
		case t.skip || !t.is(d.keys[n]):
			return 0, false
		default:
			if n++; n == len(d.keys) {
				return n, true
			}
		}
	}
	return n, true
}

// The answers of encodedKeyByte.
const (
	keyNone = iota // the bytes are no encoded key
	keyMore        // the start of one
	keyEnd         // a complete one
)

// encodedKeyByte tells what the bytes esc and then b are. An encoded key is
// ESC [, digits with ";" and ":" between them, and "u" or "~".
func encodedKeyByte(esc []byte, b byte) int {
	switch {
	case len(esc) >= maxEncodedKey:
		return keyNone
	case len(esc) == 1:
		if b == '[' {
			return keyMore
		}
		return keyNone
	case b >= '0' && b <= '9' || b == ';' || b == ':':
		return keyMore
	case b == 'u' || b == '~':
		return keyEnd
	}
	return keyNone
}

// The bits of the modifiers in an encoded key, which has their sum plus 1.
const (
	modCtrl  = 1 << 2
	modLocks = 1<<6 | 1<<7 // Caps Lock and Num Lock
)

// parseEncodedKey reads a complete encoded key:
//
//   - CSI code[:shifted[:base]] [; modifiers[:event] [; text]] u, the kitty
//     keyboard protocol. xterm has the form CSI code ; modifiers u too.
//   - CSI 27 ; modifiers ; code ~, modifyOtherKeys of xterm.
//
// Other sequences with this form, for example the start of a paste
// (CSI 200 ~), give a key that is no detach key.
func parseEncodedKey(raw []byte) inputKey {
	t := inputKey{raw: raw, encoded: true, code: -1, base: -1}
	fields := strings.Split(string(raw[2:len(raw)-1]), ";")
	mods, event := 1, 1
	if len(fields) > 1 {
		m, e, _ := strings.Cut(fields[1], ":")
		mods, event = keyNumber(m, 1), keyNumber(e, 1)
	}
	code, base := -1, -1
	switch {
	case raw[len(raw)-1] == 'u':
		c := strings.Split(fields[0], ":")
		code = keyNumber(c[0], -1)
		if len(c) > 2 {
			base = keyNumber(c[2], -1)
		}
	case len(fields) == 3 && fields[0] == "27":
		code = keyNumber(fields[2], -1)
	}
	// The codes of the lock keys and of the modifier keys.
	const release = 3
	t.skip = event == release || code >= 57358 && code <= 57360 || code >= 57441 && code <= 57454
	if code >= 'A' && code <= 'Z' {
		code += 'a' - 'A' // xterm with Caps Lock
	}
	switch m := (mods - 1) &^ modLocks; m {
	case 0, modCtrl:
		t.code, t.base, t.ctrl = code, base, m == modCtrl
	}
	return t
}

// keyNumber returns the number s, or def when s is empty, or -1 when s is no
// number.
func keyNumber(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return -1
	}
	return n
}
