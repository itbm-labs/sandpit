package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/pkg/client"
)

// Error codes of the app. They are the stable codes of the daemon API,
// so that the front end handles daemon errors and app errors in the same
// way.
const (
	CodeInvalid        = client.CodeInvalid
	CodeNotFound       = client.CodeNotFound
	CodeConflict       = client.CodeConflict
	CodeForbidden      = client.CodeForbidden
	CodeNotImplemented = client.CodeNotImplemented
	CodeUnavailable    = client.CodeUnavailable
	CodeInternal       = client.CodeInternal
)

// maxErrorText is the longest message or hint in bytes that MarshalError
// sends.
const maxErrorText = 2000

// Error is an error of a bound method. MarshalError sends it to the front
// end as {"code","message","hint"}. The message and the hint never contain
// a secret value.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint"`
}

func (e *Error) Error() string {
	if e.Hint != "" {
		return e.Message + " (" + e.Hint + ")"
	}
	return e.Message
}

// errorf returns an *Error with code and a formatted message.
func errorf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// invalidf returns an *Error with the code invalid_argument.
func invalidf(format string, args ...any) *Error { return errorf(CodeInvalid, format, args...) }

// hintStartDaemon is the hint when the daemon does not answer.
const hintStartDaemon = "Start the daemon in Settings, or run: sandpit daemon start"

// AsError converts err to an *Error for the front end:
//
//   - an API error of the daemon keeps its code, message and hint;
//   - "daemon not reachable" gets the code unavailable and a hint;
//   - a daemon of another user gets the code forbidden;
//   - a cancelled call gets the code conflict;
//   - any other error gets the code internal.
//
// The texts are cleaned: control characters, bidi controls and bad UTF-8
// become spaces, and long texts are cut.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var out Error
	var e *Error
	var ce *client.Error
	var fe *client.ForeignDaemonError
	switch {
	case errors.As(err, &e):
		out = *e
	case errors.As(err, &ce):
		out = Error{Code: ce.Code, Message: ce.Message, Hint: ce.Hint}
		if out.Code == "" {
			out.Code = codeForStatus(ce.Status)
		}
	case errors.As(err, &fe):
		out = Error{Code: CodeForbidden, Message: err.Error()}
	case errors.Is(err, client.ErrUnreachable):
		out = Error{Code: CodeUnavailable, Message: err.Error(), Hint: hintStartDaemon}
	case errors.Is(err, context.Canceled):
		out = Error{Code: CodeConflict, Message: "the operation was cancelled"}
	case errors.Is(err, context.DeadlineExceeded):
		out = Error{Code: CodeUnavailable, Message: "the operation did not end in time"}
	default:
		out = Error{Code: CodeInternal, Message: err.Error()}
	}
	if out.Code == "" {
		out.Code = CodeInternal
	}
	out.Code = cleanText(out.Code, 64)
	out.Message = cleanText(out.Message, maxErrorText)
	out.Hint = cleanText(out.Hint, maxErrorText)
	if out.Message == "" {
		out.Message = "unknown error"
	}
	return &out
}

// MarshalError is the MarshalError function of the Wails application: it
// sends each error of a bound method as the JSON object
// {"code","message","hint"} (see AsError).
func MarshalError(err error) []byte {
	b, jerr := json.Marshal(AsError(err))
	if jerr != nil {
		return []byte(`{"code":"internal","message":"unknown error","hint":""}`)
	}
	return b
}

// codeForStatus returns the API code of an HTTP status.
func codeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return CodeInvalid
	case http.StatusNotFound:
		return CodeNotFound
	case http.StatusConflict:
		return CodeConflict
	case http.StatusForbidden:
		return CodeForbidden
	case http.StatusNotImplemented:
		return CodeNotImplemented
	case http.StatusServiceUnavailable:
		return CodeUnavailable
	}
	return CodeInternal
}

// cleanText makes text from the daemon, the CLI or a guest safe to show: it
// replaces control characters, bidi controls and bad UTF-8 with spaces. It
// cuts the text to at most max bytes and then adds "..." to show the cut.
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
