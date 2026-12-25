package sandbox

import (
	"context"
	"errors"
	"fmt"
	goruntime "runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// maxErrText limits the length of an error text from another package or
// from the guest.
const maxErrText = 1024

// Reasons of an Error (Error.Reason). A client can act on a reason, so its
// value does not change.
const (
	// ReasonKitInvalid: a kit descriptor or a kit setting is not valid.
	ReasonKitInvalid = "kit_invalid"
	// ReasonKitTooLarge: a kit is larger than a limit.
	ReasonKitTooLarge = "kit_too_large"
	// ReasonKitCapabilityUnsupported: a kit asks for a capability that
	// this host or backend does not have.
	ReasonKitCapabilityUnsupported = "kit_capability_unsupported"
	// ReasonKitApprovalRequired: the user must approve the permissions of
	// a kit first.
	ReasonKitApprovalRequired = "kit_approval_required"
	// ReasonKitCredentialMissing: a kit needs a credential that is not
	// set.
	ReasonKitCredentialMissing = "kit_credential_missing"
	// ReasonOrgLocked: the organisation policy locks the setting or the
	// rule.
	ReasonOrgLocked = "org_locked"
	// ReasonOrgPolicyInvalid: the organisation policy is not valid or
	// expired, so the daemon makes no new sandbox.
	ReasonOrgPolicyInvalid = "org_policy_invalid"
	// ReasonDisplayOff: the sandbox has no display. A display is set at
	// create only.
	ReasonDisplayOff = "display_off"
	// ReasonPortClosed: no server listens on the port in the sandbox.
	ReasonPortClosed = "port_closed"
	// ReasonBuilderLost: the kept builder of the build cache did not start,
	// and the manager removed it. The next request makes a new builder.
	ReasonBuilderLost = "builder_lost"
	// ReasonSensitiveFolder: the workspace or a mount is the home folder
	// of the user, holds it, or has keys or logins
	// (CreateRequest.AllowSensitive).
	ReasonSensitiveFolder = "sensitive_folder"
	// ReasonAgentRunning: the agent session runs already, so a request
	// cannot start the agent with its own arguments.
	ReasonAgentRunning = "agent_running"
)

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

// errUnavailable is the error for a feature that this version of Sandpit
// does not have, for example a built-in agent that is not available. The
// code is not_implemented (HTTP 501).
func errUnavailable(feature string) *Error {
	return &Error{
		Code:    CodeNotImplemented,
		Message: fmt.Sprintf("%s is not available in this version of Sandpit.", feature),
	}
}

// hostOS is the operating system of the host. Tests change it.
var hostOS = goruntime.GOOS

// NoBackendError returns the error for a host with no sandbox backend, by
// the operating system name (runtime.GOOS). NoBackendError returns nil for
// Linux, which has the gVisor and libkrun backends, for macOS, which has
// the vz backend (Virtualization.framework), and for Windows, which has
// the openvmm backend (OpenVMM on the Windows Hypervisor Platform).
func NoBackendError(goos string) *Error {
	switch goos {
	case "linux", "darwin", "windows":
		return nil
	}
	return newError(CodeUnavailable, "Use Linux, macOS or Windows.", "Sandpit has no sandbox backend for %s", cleanText(goos, 64))
}

// backendOSError returns the error for a backend that the operating
// system goos (runtime.GOOS) cannot run, or nil. The vz backend needs
// macOS. The gVisor and libkrun backends need Linux. The openvmm backend
// needs Windows. The error has the code unavailable, as for a backend that
// does not work on the host. The hint names the backends of goos.
func backendOSError(name, goos string) *Error {
	switch {
	case name == backendVZ && goos != "darwin":
		return newError(CodeUnavailable, backendHint(goos), "the vz backend (Virtualization.framework) needs macOS")
	case (name == backendLibkrun || name == backendGVisor) && goos != "linux":
		return newError(CodeUnavailable, backendHint(goos), "the %s backend needs Linux", name)
	case name == backendOpenVMM && goos != "windows":
		return newError(CodeUnavailable, backendHint(goos), "the openvmm backend needs Windows")
	}
	return nil
}

// backendHint tells which backends to use on the operating system goos.
func backendHint(goos string) string {
	switch goos {
	case "linux":
		return "On Linux, use the backend auto, libkrun or gvisor."
	case "darwin":
		return "On macOS, use the backend auto or vz."
	case "windows":
		return "On Windows, use the backend auto or openvmm."
	}
	return "Use the backend auto."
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
	case errors.Is(err, policy.ErrLocked):
		return &Error{Code: CodeForbidden, Message: msg, Reason: ReasonOrgLocked}
	case errors.Is(err, templates.ErrNotFound):
		return &Error{Code: CodeNotFound, Message: msg, Hint: "List the templates with: sandpit template ls"}
	case errors.Is(err, templates.ErrBusy):
		return newError(CodeConflict, "Wait until the pull ends, then try again.", "a template pull or a template save runs")
	case errors.Is(err, templates.ErrInUse):
		return &Error{Code: CodeConflict, Message: msg}
	case errors.Is(err, backend.ErrNotRunning):
		return &Error{Code: CodeConflict, Message: msg}
	case isDiskFull(err):
		return errDiskFull(msg)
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
