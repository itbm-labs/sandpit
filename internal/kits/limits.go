package kits

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/docker/sandbox-kit-spec/v3/fetch"
	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// SpecVersion is the version of the Kit Specification library that this
// package uses. SystemInfo.kit_spec_version shows it.
const SpecVersion = "3.0.0-m.14"

// Limits of kit data. A kit is untrusted, so each read has a limit.
const (
	// MaxDescriptorBytes is the largest descriptor annotation. It is the
	// hard limit of the Kit Specification (§9.4).
	MaxDescriptorBytes = spec.SizeErrorBytes
	// WarnDescriptorBytes is the descriptor size above which Compose
	// gives a warning (§9.4).
	WarnDescriptorBytes = spec.SizeWarnBytes
	// MaxManifestBytes is the largest image manifest or image index.
	MaxManifestBytes = 4 << 20
	// MaxConfigBytes is the largest image configuration.
	MaxConfigBytes = 4 << 20
	// MaxKits is the largest number of kits in one composition.
	MaxKits = 32
	// MaxArgs is the largest number of arguments of one kit.
	MaxArgs = 128
	// MaxArgName is the longest argument name in bytes.
	MaxArgName = 128
	// MaxArgValue is the longest argument value in bytes.
	MaxArgValue = 4096
	// MaxRefBytes is the longest kit reference in bytes.
	MaxRefBytes = 4096
	// MaxRejects is the largest number of capability types that a user
	// can turn off for one composition.
	MaxRejects = 128
	// MaxKitLayers is the largest number of layers of one kit.
	MaxKitLayers = 128
	// MaxLayers is the largest number of layers of a composition. It is
	// the layer limit of the template store.
	MaxLayers = 500
	// MaxKitBytes is the largest total size of the layers of one kit, as
	// the manifest gives the sizes (compressed).
	MaxKitBytes int64 = 16 << 30
	// MaxCompositionBytes is the largest total size of the layers of a
	// composition (compressed).
	MaxCompositionBytes int64 = 32 << 30
	// MaxFiles is the largest number of lifecycle files of a composition.
	MaxFiles = guestproto.MaxKitFiles
	// MaxFileBytes is the largest content of one lifecycle file.
	MaxFileBytes = guestproto.MaxKitFileBytes
	// MaxHooks is the largest number of install and startup hooks of a
	// composition.
	MaxHooks = guestproto.MaxKitHooks
	// MaxStateBytes is the largest KitState as JSON.
	MaxStateBytes = 1 << 20
	// maxErrText is the longest error message of this package in bytes.
	maxErrText = 2048
)

// Inventory is the limit of the layer check of Compose
// (ComposeOptions.VerifyLayers). It counts all layers of a composition.
// Components is larger than the default of the library: an agent image
// with Docker Engine, for example the base image of the workload kit of
// the conformance suite, has about 440000 path components, and a
// composition can have two such kits. PathBytes still limits the memory
// of the names.
var Inventory = fetch.InventoryLimits{
	Layers:     MaxLayers,
	Entries:    250_000,
	PathBytes:  32 << 20,
	Components: 1_000_000,
}

// Reasons of an Error. They have the values of the reasons of
// sandbox.Error, so that the daemon can copy them to the API.
const (
	// ReasonInvalid: a kit, a reference or an argument is not valid.
	ReasonInvalid = "kit_invalid"
	// ReasonTooLarge: a kit or a composition is larger than a limit.
	ReasonTooLarge = "kit_too_large"
	// ReasonCapabilityUnsupported: a kit needs a capability type that
	// Sandpit does not claim.
	ReasonCapabilityUnsupported = "kit_capability_unsupported"
)

// Error is an error of this package. Its message is safe to show: it has
// no control characters and no argument values.
type Error struct {
	// Reason is ReasonInvalid, ReasonTooLarge or
	// ReasonCapabilityUnsupported.
	Reason string
	// Message tells what is wrong.
	Message string
	// Types are the capability types that no handler claims, in short
	// form. Set only for ReasonCapabilityUnsupported.
	Types []string
	err   error
}

// Error returns the message.
func (e *Error) Error() string { return e.Message }

// ErrorReason returns the reason. The server copies it into the API
// error.
func (e *Error) ErrorReason() string { return e.Reason }

// Unwrap returns the cause, for errors.Is. Do not show the cause: only
// Message is clean.
func (e *Error) Unwrap() error { return e.err }

// errorf makes an Error with a clean message.
func errorf(reason, format string, args ...any) *Error {
	return &Error{Reason: reason, Message: cleanText(fmt.Sprintf(format, args...), maxErrText)}
}

// wrapError makes an Error from err. It keeps an Error of this package. It
// removes each of the values from the message of another error, because a
// library error can repeat an argument value.
func wrapError(reason string, err error, values []string) error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Reason: reason, Message: cleanText(redact(err.Error(), values), maxErrText), err: err}
}

// redact replaces each value in msg with "<value>": the value as it is and
// the value as Go quotes it (%q). It ignores values with fewer than 4
// bytes, because they would replace normal words.
func redact(msg string, values []string) string {
	for _, v := range values {
		if len(v) < 4 {
			continue
		}
		msg = strings.ReplaceAll(msg, v, "<value>")
		q := strconv.Quote(v)
		if inner := q[1 : len(q)-1]; inner != v {
			msg = strings.ReplaceAll(msg, inner, "<value>")
		}
	}
	return msg
}

// cleanText makes text from a kit or from the library safe to show: it
// replaces control characters, bidi controls and bad UTF-8 with spaces.
// It cuts the text to at most max bytes and then adds "..." to show the
// cut.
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
