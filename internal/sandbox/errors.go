package sandbox

import (
	"context"
	"errors"
	"fmt"
	goruntime "runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm/sandpit/internal/backend"
	"github.com/itbm/sandpit/internal/policy"
	"github.com/itbm/sandpit/internal/templates"
)

// maxErrText limits the length of an error text from another package or
// from the guest.
const maxErrText = 1024

func newError(code, hint, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Hint: hint}
}

func errInvalid(hint, format string, args ...any) *Error {
	return newError(CodeInvalid, hint, format, args...)
}

func errNotFound(key string) *Error {
	return newError(CodeNotFound, "List the sandboxes with: sandpit ls", "no sandbox %s", quoteKey(key))
}

func errNotRunning(name string) *Error {
	return newError(CodeConflict, "sandpit start "+name, "sandbox %s is not running", name)
}

func errClosed() *Error {
	return newError(CodeUnavailable, "Start the daemon again.", "the sandbox manager is stopping")
}

// errPhase is the error for a feature of a later phase of the roadmap.
func errPhase(feature string, phase int) *Error {
	return &Error{
		Code:    CodeNotImplemented,
		Message: fmt.Sprintf("%s comes in phase %d of the Sandpit roadmap.", feature, phase),
	}
}

// hostOS is the operating system of the host. Tests change it.
var hostOS = goruntime.GOOS

// NoBackendError returns the error for a host with no sandbox backend, by
// the operating system name (runtime.GOOS). This version has no backend
// for macOS and Windows: the Virtualization.framework backend (vz) is not
// in this version yet, and the OpenVMM backend comes in phase 3 of the
// roadmap. These systems get a not_implemented error. NoBackendError
// returns nil for Linux, which has the gVisor and libkrun backends.
func NoBackendError(goos string) *Error {
	switch goos {
	case "linux":
		return nil
	case "darwin":
		return errPhase("The Virtualization.framework backend", 2)
	case "windows":
		return errPhase("The OpenVMM backend", 3)
	}
	return newError(CodeUnavailable, "Use Linux, macOS or Windows.", "Sandpit has no sandbox backend for %s", cleanText(goos, 64))
}

// backendOSError returns the error for a backend that the operating
// system goos (runtime.GOOS) cannot run, or nil. The vz backend needs
// macOS. The gVisor and libkrun backends need Linux. The error has the
// code unavailable, as for a backend that does not work on the host.
func backendOSError(name, goos string) *Error {
	switch {
	case name == backendVZ && goos != "darwin":
		hint := "Use the backend auto."
		if goos == "linux" {
			hint = "On Linux, use the backend auto, libkrun or gvisor."
		}
		return newError(CodeUnavailable, hint, "the vz backend (Virtualization.framework) needs macOS")
	case (name == backendLibkrun || name == backendGVisor) && goos != "linux":
		hint := "Use the backend auto."
		if goos == "darwin" {
			hint = "On macOS, use the backend auto or vz."
		}
		return newError(CodeUnavailable, hint, "the %s backend needs Linux", name)
	}
	return nil
}

// asError converts err to an *Error. Known errors of other packages get
// their code. Other errors get the code fallback. The message never holds
// a secret, because the packages that the manager calls never put secret
// values in their errors.
func asError(err error, fallback string) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	msg := cleanText(err.Error(), maxErrText)
	switch {
	case errors.Is(err, context.Canceled):
		return newError(CodeUnavailable, "Try again.", "the operation was cancelled: %s", msg)
	case errors.Is(err, context.DeadlineExceeded):
		return newError(CodeUnavailable, "Try again.", "the operation timed out: %s", msg)
	case errors.Is(err, policy.ErrInvalid):
		return &Error{Code: CodeInvalid, Message: msg}
	case errors.Is(err, policy.ErrConflict):
		return &Error{Code: CodeConflict, Message: msg}
	case errors.Is(err, policy.ErrRuleNotFound):
		return &Error{Code: CodeNotFound, Message: msg}
	case errors.Is(err, templates.ErrNotFound):
		return &Error{Code: CodeNotFound, Message: msg, Hint: "List the templates with: sandpit template ls"}
	case errors.Is(err, templates.ErrInUse):
		return &Error{Code: CodeConflict, Message: msg}
	case errors.Is(err, backend.ErrNotRunning):
		return &Error{Code: CodeConflict, Message: msg}
	}
	return &Error{Code: fallback, Message: msg}
}

// cleanText makes text from another package or from the guest safe to show:
// it replaces control characters, bidi controls and bad UTF-8 with spaces.
// It cuts the text to at most max bytes and then adds "..." to show the cut.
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

// quoteKey quotes a sandbox key from a client for a message.
func quoteKey(key string) string {
	return fmt.Sprintf("%q", cleanText(key, 128))
}
