package sniff

import "strings"

// TLS record and handshake constants (RFC 8446 and RFC 5246).
const (
	recordTypeHandshake = 0x16
	recordHeaderLen     = 5
	// maxRecordLen is the largest TLSPlaintext fragment. A ClientHello is
	// always plaintext.
	maxRecordLen        = 1 << 14
	handshakeHeaderLen  = 4
	handshakeClientHelo = 1
	// minClientHelloLen is the smallest ClientHello body: version, random,
	// an empty session ID, one cipher suite and one compression method.
	minClientHelloLen = 2 + 32 + 1 + 2 + 2 + 1 + 1
	extServerName     = 0
	sniHostName       = 0
	maxHostNameLen    = 253
)

// parseStatus is the state of a parse of incomplete data.
type parseStatus int

const (
	statusDone parseStatus = iota
	statusInvalid
	statusMore
)

func parseClientHello(b []byte) (string, bool) {
	host, st, _ := scanClientHello(b, MaxPeek)
	return host, st == statusDone
}

// scanClientHello reads a ClientHello that can span many TLS records. With
// statusMore, need is the total length of b that the next step needs. A
// ClientHello that does not fit in limit bytes is not valid.
func scanClientHello(b []byte, limit int) (host string, st parseStatus, need int) {
	// When the ClientHello is in the first record, as it nearly always is,
	// the handshake bytes are a slice of b.
	var hs []byte
	off := 0
	msgLen := -1
	for {
		if len(b)-off < recordHeaderLen {
			return "", statusMore, off + recordHeaderLen
		}
		h := b[off : off+recordHeaderLen]
		if h[0] != recordTypeHandshake || h[1] != 3 || h[2] > 4 {
			return "", statusInvalid, 0
		}
		rl := int(h[3])<<8 | int(h[4])
		if rl == 0 || rl > maxRecordLen {
			return "", statusInvalid, 0
		}
		end := off + recordHeaderLen + rl
		if end > limit {
			return "", statusInvalid, 0
		}
		if len(b) < end {
			return "", statusMore, end
		}
		// The full slice expression limits the capacity, so that an append
		// copies and never writes into b.
		frag := b[off+recordHeaderLen : end : end]
		if off == 0 {
			hs = frag
		} else {
			hs = append(hs, frag...)
		}
		off = end
		if msgLen < 0 && len(hs) >= handshakeHeaderLen {
			if hs[0] != handshakeClientHelo {
				return "", statusInvalid, 0
			}
			msgLen = int(hs[1])<<16 | int(hs[2])<<8 | int(hs[3])
			// Each record adds a header, so the wire size is larger
			// than the message.
			if msgLen < minClientHelloLen || recordHeaderLen+handshakeHeaderLen+msgLen > limit {
				return "", statusInvalid, 0
			}
		}
		if msgLen >= 0 && len(hs) >= handshakeHeaderLen+msgLen {
			break
		}
	}
	host, ok := parseHelloBody(hs[handshakeHeaderLen : handshakeHeaderLen+msgLen])
	if !ok {
		return "", statusInvalid, 0
	}
	return host, statusDone, 0
}

// reader reads big-endian fields. Each method returns false when the data
// is too short.
type reader struct{ b []byte }

func (r *reader) skip(n int) bool {
	if n < 0 || len(r.b) < n {
		return false
	}
	r.b = r.b[n:]
	return true
}

func (r *reader) u8() (int, bool) {
	if len(r.b) < 1 {
		return 0, false
	}
	v := int(r.b[0])
	r.b = r.b[1:]
	return v, true
}

func (r *reader) u16() (int, bool) {
	if len(r.b) < 2 {
		return 0, false
	}
	v := int(r.b[0])<<8 | int(r.b[1])
	r.b = r.b[2:]
	return v, true
}

func (r *reader) bytes(n int) ([]byte, bool) {
	if n < 0 || len(r.b) < n {
		return nil, false
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v, true
}

// parseHelloBody parses the body of a ClientHello message.
func parseHelloBody(body []byte) (string, bool) {
	r := &reader{b: body}
	// legacy_version: SSL 3.0 to TLS 1.2 (TLS 1.3 also sends 0x0303).
	v, ok := r.u16()
	if !ok || v>>8 != 3 || v&0xff > 4 {
		return "", false
	}
	if !r.skip(32) { // random
		return "", false
	}
	n, ok := r.u8() // legacy_session_id
	if !ok || n > 32 || !r.skip(n) {
		return "", false
	}
	n, ok = r.u16() // cipher_suites
	if !ok || n < 2 || n%2 != 0 || !r.skip(n) {
		return "", false
	}
	n, ok = r.u8() // legacy_compression_methods
	if !ok || n < 1 || !r.skip(n) {
		return "", false
	}
	if len(r.b) == 0 {
		return "", true // No extensions.
	}
	n, ok = r.u16()
	if !ok || n != len(r.b) {
		return "", false
	}
	var seen []int
	host := ""
	for len(r.b) > 0 {
		typ, ok1 := r.u16()
		l, ok2 := r.u16()
		data, ok3 := r.bytes(l)
		if !ok1 || !ok2 || !ok3 {
			return "", false
		}
		for _, s := range seen {
			if s == typ {
				return "", false // A duplicate extension.
			}
		}
		seen = append(seen, typ)
		if typ != extServerName {
			continue
		}
		h, ok := parseServerName(data)
		if !ok {
			return "", false
		}
		host = h
	}
	return host, true
}

// parseServerName parses the server_name extension (RFC 6066, section 3).
func parseServerName(data []byte) (string, bool) {
	r := &reader{b: data}
	n, ok := r.u16()
	if !ok || n != len(r.b) || n == 0 {
		return "", false
	}
	host := ""
	found := false
	for len(r.b) > 0 {
		typ, ok1 := r.u8()
		l, ok2 := r.u16()
		name, ok3 := r.bytes(l)
		if !ok1 || !ok2 || !ok3 {
			return "", false
		}
		if typ != sniHostName {
			continue // Unknown name types are ignored.
		}
		if found {
			return "", false // RFC 6066: one name of each type.
		}
		found = true
		h, ok := validHostName(name)
		if !ok {
			return "", false
		}
		host = h
	}
	return host, true
}

// validHostName checks a DNS host name and returns it in lower case with
// no trailing dot. It accepts letters, digits, hyphens and underscores in
// each label. It refuses empty labels, labels longer than 63 bytes and all
// other bytes.
func validHostName(b []byte) (string, bool) {
	if len(b) > 0 && b[len(b)-1] == '.' {
		b = b[:len(b)-1]
	}
	if len(b) == 0 || len(b) > maxHostNameLen {
		return "", false
	}
	label := 0
	for _, c := range b {
		switch {
		case c == '.':
			if label == 0 {
				return "", false
			}
			label = 0
			continue
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return "", false
		}
		label++
		if label > 63 {
			return "", false
		}
	}
	if label == 0 {
		return "", false
	}
	return strings.ToLower(string(b)), true
}
