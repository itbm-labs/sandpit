package portfwd

import (
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/neterr"
)

// The kinds of an Error. errors.Is(err, ErrConflict) is true for an Error of
// that kind. The API gives HTTP 400 for ErrInvalid, 409 for ErrConflict and
// 403 for ErrForbidden.
var (
	// ErrInvalid tells that a mapping or a host address is not correct.
	ErrInvalid = errors.New("invalid port mapping")
	// ErrConflict tells that the host address is in use: by another
	// mapping, by another program, or because a limit is full.
	ErrConflict = errors.New("port conflict")
	// ErrForbidden tells that the host does not let the daemon listen on
	// the address.
	ErrForbidden = errors.New("port not permitted")
)

// ErrClosed is the error of Forwarder.Open after Forwarder.CloseAll.
var ErrClosed = errors.New("the port forwarder is closed")

// Error is an error of a mapping or of a listener, with a hint for the
// user. Message and Hint contain addresses and ports only, never data of
// a connection.
type Error struct {
	// Kind is ErrInvalid, ErrConflict or ErrForbidden.
	Kind error
	// Message tells what is wrong.
	Message string
	// Hint tells the user what to do. It can be empty.
	Hint string
	// Err is the cause, for example syscall.EADDRINUSE. It can be nil.
	Err error
}

// Error returns the message.
func (e *Error) Error() string { return e.Message }

// Unwrap returns the kind and the cause, so that errors.Is finds both.
func (e *Error) Unwrap() []error {
	var out []error
	if e.Kind != nil {
		out = append(out, e.Kind)
	}
	if e.Err != nil {
		out = append(out, e.Err)
	}
	return out
}

func newError(kind, cause error, hint, format string, args ...any) *Error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...), Hint: hint, Err: cause}
}

func errInvalid(hint, format string, args ...any) *Error {
	return newError(ErrInvalid, nil, hint, format, args...)
}

func errConflict(hint, format string, args ...any) *Error {
	return newError(ErrConflict, nil, hint, format, args...)
}

// listenError converts an error of a listen call on addr to an Error, by
// the errno of the call. An error with another errno is wrapped with the
// address and has no kind. A Windows host has no privileged ports, so the
// error for a port below 1024 is not special there.
func listenError(addr netip.AddrPort, err error) error {
	switch {
	case neterr.Is(err, syscall.EADDRINUSE):
		return newError(ErrConflict, err,
			"Stop the program that uses the address, or use another host port.",
			"the host address %s is in use by another program", addr)
	case neterr.Is(err, syscall.EACCES, syscall.EPERM):
		if addr.Port() < 1024 && runtime.GOOS != "windows" {
			return newError(ErrForbidden, err,
				"Use a host port from 1024 to 65535. On Linux, you can also lower the sysctl net.ipv4.ip_unprivileged_port_start.",
				"the daemon cannot listen on %s: a port below 1024 needs privileges", addr)
		}
		return newError(ErrForbidden, err,
			"Make sure that the security policy of the host lets the daemon listen on the port, or use another host port.",
			"the host does not let the daemon listen on %s", addr)
	case neterr.Is(err, syscall.EADDRNOTAVAIL):
		return newError(ErrInvalid, err,
			"Use an address of this host, for example 127.0.0.1.",
			"the host has no address %s", addr.Addr())
	case neterr.Is(err, syscall.EAFNOSUPPORT):
		family := "IPv6"
		if addr.Addr().Is4() {
			family = "IPv4"
		}
		return newError(ErrInvalid, err,
			"Use an address of another family, for example 127.0.0.1 or ::1.",
			"the host does not support %s, so the daemon cannot listen on %s", family, addr)
	}
	return fmt.Errorf("cannot listen on %s: %w", addr, err)
}

// cleanText makes text from the guest or from another package safe for a
// log line: it replaces control characters, bidi controls and bad UTF-8
// with spaces. It cuts the text to at most max bytes and then adds "..." to
// show the cut.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
