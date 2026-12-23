package driverplugin

import (
	"context"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/overlay"
)

// Errors of the protocol. The plug-in returns them as gRPC status codes,
// and Client gives them back as errors that wrap these values.
var (
	// ErrNotRunning tells that the sandbox does not run (status
	// FAILED_PRECONDITION). It is the same value as the error of the
	// built-in drivers.
	ErrNotRunning = backend.ErrNotRunning
	// ErrLimit tells that the data is larger than a limit, for example
	// the changes of ExportChanges are larger than ExportOptions.MaxBytes
	// (status RESOURCE_EXHAUSTED). It is the same value as the limit error
	// of the built-in drivers. gRPC also gives RESOURCE_EXHAUSTED for a
	// message above the size limit.
	ErrLimit = overlay.ErrLimit
	// ErrUnsupported tells that the plug-in does not support the
	// operation (status UNIMPLEMENTED).
	ErrUnsupported = errors.New("the driver plug-in does not support this operation")
	// ErrInvalid tells that a request or a reply is not valid (status
	// INVALID_ARGUMENT for a request).
	ErrInvalid = errors.New("the driver plug-in message is not valid")
	// ErrUnavailable tells that the plug-in does not answer, for example
	// because its process stopped (status UNAVAILABLE).
	ErrUnavailable = errors.New("the driver plug-in does not answer")
)

// maxStatusText is the largest error message that a plug-in sends.
const maxStatusText = 4 << 10

// Is makes errInvalid match ErrInvalid.
func (e *errInvalid) Is(target error) bool { return target == ErrInvalid }

// toStatus turns an error of the driver into a gRPC status error. An
// error that wraps an error of this package gets the code of that error.
// The message is valid UTF-8 and at most maxStatusText bytes.
func toStatus(err error) error {
	if err == nil {
		return nil
	}
	msg := limitUTF8(err.Error(), maxStatusText)
	code := codes.Unknown
	switch {
	case errors.Is(err, ErrNotRunning):
		code = codes.FailedPrecondition
	case errors.Is(err, ErrUnsupported):
		code = codes.Unimplemented
	case errors.Is(err, ErrLimit):
		code = codes.ResourceExhausted
	case errors.Is(err, ErrInvalid):
		code = codes.InvalidArgument
	case errors.Is(err, ErrUnavailable):
		code = codes.Unavailable
	case errors.Is(err, context.Canceled):
		code = codes.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		code = codes.DeadlineExceeded
	}
	return status.Error(code, msg)
}

// RemoteError is an error that a plug-in sent, or an error of the gRPC
// call. Its message is clean text: Client replaces control characters
// and cuts it to MaxText bytes.
type RemoteError struct {
	// Code is the gRPC status code.
	Code codes.Code
	// Message is the cleaned message.
	Message string
}

func (e *RemoteError) Error() string {
	if e.Message == "" {
		return "the driver plug-in failed (" + e.Code.String() + ")"
	}
	return e.Message
}

// Is maps the status code to the errors of this package and to the errors
// of package context.
func (e *RemoteError) Is(target error) bool {
	switch e.Code {
	case codes.FailedPrecondition:
		return target == ErrNotRunning
	case codes.Unimplemented:
		return target == ErrUnsupported
	case codes.ResourceExhausted:
		return target == ErrLimit
	case codes.InvalidArgument:
		return target == ErrInvalid
	case codes.Unavailable:
		return target == ErrUnavailable
	case codes.Canceled:
		return target == context.Canceled
	case codes.DeadlineExceeded:
		return target == context.DeadlineExceeded
	}
	return false
}

// fromStatus turns the error of a gRPC call into a *RemoteError with a
// clean message. A context error of ctx stays as it is.
func fromStatus(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	st, ok := status.FromError(err)
	if !ok {
		return &RemoteError{Code: codes.Unknown, Message: cleanText(err.Error(), MaxText)}
	}
	if st.Code() == codes.OK {
		return &RemoteError{Code: codes.Unknown, Message: "the driver plug-in gave an error with no code"}
	}
	return &RemoteError{Code: st.Code(), Message: cleanText(st.Message(), MaxText)}
}

// cleanText makes a text from a plug-in safe to show: it replaces each
// control character, each line or paragraph separator, each bidirectional
// control and each byte that is not valid UTF-8 with a space. A text
// longer than max bytes is cut, and gets "..." at the end. The result has
// at most max bytes.
func cleanText(s string, max int) string {
	var b strings.Builder
	b.Grow(min(len(s), max))
	cut := false
	for _, r := range s {
		if unsafeRune(r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			cut = true
			break
		}
		b.WriteRune(r)
	}
	out := b.String()
	if cut {
		out = limitUTF8(out, max-len("...")) + "..."
	}
	return strings.TrimSpace(out)
}

// unsafeRune tells if cleanText replaces r: a control character, a line
// or paragraph separator, a bidirectional control, or utf8.RuneError,
// which is also the rune of a byte that is not valid UTF-8.
func unsafeRune(r rune) bool {
	return r == utf8.RuneError || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
		unicode.Is(unicode.Bidi_Control, r)
}

// limitUTF8 makes s valid UTF-8 and cuts it to at most max bytes at a rune
// boundary.
func limitUTF8(s string, max int) string {
	if max <= 0 {
		return ""
	}
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= max {
		return s
	}
	i := max
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}
