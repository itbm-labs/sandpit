package display

import (
	"crypto/des"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"strings"
	"unicode"
	"unicode/utf8"
)

// RFB security types (RFC 6143, section 7.2).
const (
	SecurityNone    = 1
	SecurityVNCAuth = 2
)

// PasswordLen is the length of a password of NewPassword. VNC
// authentication uses only the first 8 bytes of a password.
const PasswordLen = 8

// Limits of the handshake.
const (
	// challengeLen is the length of the challenge and of the response
	// of VNC authentication.
	challengeLen = 16
	// maxReason is the longest reason text that a handshake reads. A
	// longer reason fails the handshake.
	maxReason = 4 << 10
	// maxReasonText is the longest reason text in an error.
	maxReasonText = 200
)

// The protocol versions.
const (
	version33 = "RFB 003.003\n"
	version37 = "RFB 003.007\n"
	version38 = "RFB 003.008\n"
)

// Errors of the handshake. They never quote bytes of the peer or the
// password.
var (
	// ErrAuth is the error for a wrong password.
	ErrAuth = errors.New("the VNC password is not correct")
	// ErrProtocol is the error for bytes that do not follow the RFB
	// protocol.
	ErrProtocol = errors.New("the peer does not speak the RFB protocol")
	// ErrSecurity is the error when the two sides have no security type
	// in common.
	ErrSecurity = errors.New("the peer offers no security type that Sandpit supports")
)

// passwordChars are the characters of a password of NewPassword. They
// leave out characters that look alike (0, O, 1, l, I).
const passwordChars = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// NewPassword returns a random password of PasswordLen characters. r is
// the source of random bytes; nil means crypto/rand.
func NewPassword(r io.Reader) (string, error) {
	if r == nil {
		r = rand.Reader
	}
	out := make([]byte, 0, PasswordLen)
	buf := make([]byte, 1)
	// 256 - 256%n leaves out the bytes that would make some characters
	// more likely than others.
	limit := byte(256 - 256%len(passwordChars))
	for len(out) < PasswordLen {
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", fmt.Errorf("cannot make a password: %w", err)
		}
		if buf[0] >= limit {
			continue
		}
		out = append(out, passwordChars[int(buf[0])%len(passwordChars)])
	}
	return string(out), nil
}

// vncKey returns the DES key of a VNC password: the first 8 bytes,
// padded with zero bytes, each byte with its bits in reverse order.
func vncKey(password string) []byte {
	key := make([]byte, 8)
	copy(key, password)
	for i, b := range key {
		key[i] = bits.Reverse8(b)
	}
	return key
}

// VNCResponse returns the response of VNC authentication to a challenge:
// the challenge encrypted with DES and the key of the password.
func VNCResponse(password string, challenge [challengeLen]byte) [challengeLen]byte {
	var out [challengeLen]byte
	c, err := des.NewCipher(vncKey(password))
	if err != nil {
		// des.NewCipher fails only for a key that is not 8 bytes.
		panic(err)
	}
	c.Encrypt(out[:8], challenge[:8])
	c.Encrypt(out[8:], challenge[8:])
	return out
}

// parseVersion reads the minor version of a ProtocolVersion message. The
// major version must be 3. A minor version of 8 or more counts as 8 (for
// example 3.889 of some Apple viewers), 7 as 7, and each other as 3, as
// RFC 6143 tells.
func parseVersion(b []byte) (int, error) {
	if len(b) != 12 || string(b[:4]) != "RFB " || b[7] != '.' || b[11] != '\n' {
		return 0, ErrProtocol
	}
	for _, i := range []int{4, 5, 6, 8, 9, 10} {
		if b[i] < '0' || b[i] > '9' {
			return 0, ErrProtocol
		}
	}
	if string(b[4:7]) != "003" {
		return 0, fmt.Errorf("%w: the major version is not 3", ErrProtocol)
	}
	minor := int(b[8]-'0')*100 + int(b[9]-'0')*10 + int(b[10]-'0')
	switch {
	case minor >= 8:
		return 8, nil
	case minor == 7:
		return 7, nil
	}
	return 3, nil
}

// versionText returns the ProtocolVersion message of a minor version.
func versionText(minor int) string {
	switch minor {
	case 8:
		return version38
	case 7:
		return version37
	}
	return version33
}

// readReason reads a reason text: a 4-byte length and the text. The text
// is cleaned for an error.
func readReason(r io.Reader) (string, error) {
	var n uint32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return "", err
	}
	if n > maxReason {
		return "", fmt.Errorf("%w: the reason has %d bytes; the limit is %d", ErrProtocol, n, maxReason)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	return cleanReason(string(b)), nil
}

// writeReason writes a reason text.
func writeReason(w io.Writer, reason string) error {
	b := make([]byte, 4+len(reason))
	binary.BigEndian.PutUint32(b, uint32(len(reason)))
	copy(b[4:], reason)
	_, err := w.Write(b)
	return err
}

// cleanReason makes a reason text from a peer safe for an error: no
// control characters, no invalid UTF-8, one line, at most maxReasonText
// bytes.
func cleanReason(s string) string {
	s = strings.ToValidUTF8(s, "?")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > maxReasonText {
		cut := maxReasonText
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}

// Server is the server side of the security handshake with a viewer. It
// offers only VNC authentication.
type Server struct {
	// Password is the VNC password. It must not be empty.
	Password string
	// Rand gives the bytes of the challenge. Nil means crypto/rand.
	Rand io.Reader
	// Ready runs after the viewer gave the right password and before the
	// security result. An error fails the handshake. A viewer of
	// version 3.8 gets the text of the error as the reason, so the text
	// must be safe to show.
	Ready func() error
}

// Handshake runs the handshake on rw, up to and with the security result.
// It returns the minor version of the viewer (3, 7 or 8). The next message
// is the ClientInit message of the viewer. A wrong password gives ErrAuth.
func (s Server) Handshake(rw io.ReadWriter) (int, error) {
	if s.Password == "" {
		return 0, errors.New("the VNC server has no password")
	}
	if _, err := io.WriteString(rw, version38); err != nil {
		return 0, err
	}
	var vb [12]byte
	if _, err := io.ReadFull(rw, vb[:]); err != nil {
		return 0, err
	}
	minor, err := parseVersion(vb[:])
	if err != nil {
		return 0, err
	}
	if minor >= 7 {
		if _, err := rw.Write([]byte{1, SecurityVNCAuth}); err != nil {
			return minor, err
		}
		var t [1]byte
		if _, err := io.ReadFull(rw, t[:]); err != nil {
			return minor, err
		}
		if t[0] != SecurityVNCAuth {
			_ = s.fail(rw, minor, "Sandpit asks for VNC authentication with a password")
			return minor, ErrSecurity
		}
	} else {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], SecurityVNCAuth)
		if _, err := rw.Write(b[:]); err != nil {
			return minor, err
		}
	}
	var challenge [challengeLen]byte
	r := s.Rand
	if r == nil {
		r = rand.Reader
	}
	if _, err := io.ReadFull(r, challenge[:]); err != nil {
		return minor, fmt.Errorf("cannot make a challenge: %w", err)
	}
	if _, err := rw.Write(challenge[:]); err != nil {
		return minor, err
	}
	var resp [challengeLen]byte
	if _, err := io.ReadFull(rw, resp[:]); err != nil {
		return minor, err
	}
	want := VNCResponse(s.Password, challenge)
	if subtle.ConstantTimeCompare(resp[:], want[:]) != 1 {
		_ = s.fail(rw, minor, "authentication failed")
		return minor, ErrAuth
	}
	if s.Ready != nil {
		if err := s.Ready(); err != nil {
			_ = s.fail(rw, minor, cleanReason(err.Error()))
			return minor, err
		}
	}
	_, err = rw.Write([]byte{0, 0, 0, 0})
	return minor, err
}

// fail writes a failed security result. Only version 3.8 has a reason.
func (s Server) fail(w io.Writer, minor int, reason string) error {
	if _, err := w.Write([]byte{0, 0, 0, 1}); err != nil {
		return err
	}
	if minor < 8 {
		return nil
	}
	return writeReason(w, reason)
}

// ClientHandshake runs the client side of the security handshake with a
// VNC server on rw, up to and with the security result. It chooses
// security type None when the server offers it. Else it chooses VNC
// authentication when password is not empty. It returns the minor version
// that it chose (3, 7 or 8). The next message is the ClientInit message.
// An error that has a reason of the server has the reason cleaned.
func ClientHandshake(rw io.ReadWriter, password string) (int, error) {
	var vb [12]byte
	if _, err := io.ReadFull(rw, vb[:]); err != nil {
		return 0, err
	}
	minor, err := parseVersion(vb[:])
	if err != nil {
		return 0, err
	}
	if _, err := io.WriteString(rw, versionText(minor)); err != nil {
		return minor, err
	}
	var sec uint32
	if minor >= 7 {
		var n [1]byte
		if _, err := io.ReadFull(rw, n[:]); err != nil {
			return minor, err
		}
		if n[0] == 0 {
			reason, err := readReason(rw)
			if err != nil {
				return minor, err
			}
			return minor, fmt.Errorf("the VNC server refused the connection: %s", reason)
		}
		types := make([]byte, n[0])
		if _, err := io.ReadFull(rw, types); err != nil {
			return minor, err
		}
		switch {
		case containsByte(types, SecurityNone):
			sec = SecurityNone
		case password != "" && containsByte(types, SecurityVNCAuth):
			sec = SecurityVNCAuth
		default:
			return minor, ErrSecurity
		}
		if _, err := rw.Write([]byte{byte(sec)}); err != nil {
			return minor, err
		}
	} else {
		if err := binary.Read(rw, binary.BigEndian, &sec); err != nil {
			return minor, err
		}
		switch {
		case sec == 0:
			reason, err := readReason(rw)
			if err != nil {
				return minor, err
			}
			return minor, fmt.Errorf("the VNC server refused the connection: %s", reason)
		case sec == SecurityNone:
		case sec == SecurityVNCAuth && password != "":
		default:
			return minor, ErrSecurity
		}
	}
	if sec == SecurityVNCAuth {
		var challenge [challengeLen]byte
		if _, err := io.ReadFull(rw, challenge[:]); err != nil {
			return minor, err
		}
		resp := VNCResponse(password, challenge)
		if _, err := rw.Write(resp[:]); err != nil {
			return minor, err
		}
	}
	// Version 3.8 sends a security result for each type. The older
	// versions send none for type None.
	if sec == SecurityNone && minor < 8 {
		return minor, nil
	}
	var result uint32
	if err := binary.Read(rw, binary.BigEndian, &result); err != nil {
		return minor, err
	}
	if result == 0 {
		return minor, nil
	}
	if minor >= 8 {
		reason, err := readReason(rw)
		if err == nil && reason != "" {
			if sec == SecurityVNCAuth {
				return minor, fmt.Errorf("%w: %s", ErrAuth, reason)
			}
			return minor, fmt.Errorf("the VNC server refused the connection: %s", reason)
		}
	}
	if sec == SecurityVNCAuth {
		return minor, ErrAuth
	}
	return minor, errors.New("the VNC server refused the connection")
}

func containsByte(b []byte, v byte) bool {
	for _, c := range b {
		if c == v {
			return true
		}
	}
	return false
}
