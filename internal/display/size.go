// Package display holds the parts of the sandbox display that the daemon,
// the guest agent and the CLI share: the screen size and its limits, and
// the RFB (VNC) protocol steps of the sandpit display command.
//
// A sandbox with a display has a virtual X server in the guest, with a
// built-in VNC server. The VNC server listens only on a loopback address
// of the guest and asks for no password. The daemon carries the RFB bytes
// of each viewer to it (GET /v1/sandboxes/{id}/display/connect).
//
// # Screen size
//
// A size has the form WIDTHxHEIGHT, for example 1280x800. The width is
// from MinWidth to MaxWidth and the height from MinHeight to MaxHeight.
// The zero Size means "no display".
//
// # RFB
//
// The RFB protocol is RFC 6143. rfb.go has the security handshake of
// the server side (for the viewer of sandpit display, with VNC
// authentication) and of the client side (for the guest VNC server, with
// security type None, or VNC authentication in tests). All bytes from a
// peer are untrusted: each read has a limit, and no error text quotes
// bytes of the peer or the password.
package display

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Limits and defaults of the screen size.
const (
	MinWidth      = 640
	MinHeight     = 480
	MaxWidth      = 3840
	MaxHeight     = 2160
	DefaultWidth  = 1280
	DefaultHeight = 800
)

// MaxViewers is the largest number of open viewer connections to the
// display of one sandbox.
const MaxViewers = 4

// maxSizeText is the longest size text that ParseSize reads.
const maxSizeText = 16

// Size is the screen size of a display in pixels. The zero value means no
// display.
type Size struct {
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
}

// Default returns the default screen size.
func Default() Size { return Size{Width: DefaultWidth, Height: DefaultHeight} }

// IsZero tells if s is the zero Size (no display).
func (s Size) IsZero() bool { return s.Width == 0 && s.Height == 0 }

// String returns the size as WIDTHxHEIGHT, or "off" for the zero Size.
func (s Size) String() string {
	if s.IsZero() {
		return "off"
	}
	return strconv.Itoa(s.Width) + "x" + strconv.Itoa(s.Height)
}

// Validate checks that the width and the height are in the limits. The
// zero Size is not valid: the caller checks IsZero first.
func (s Size) Validate() error {
	if s.Width < MinWidth || s.Width > MaxWidth {
		return fmt.Errorf("the display width %d is not from %d to %d", s.Width, MinWidth, MaxWidth)
	}
	if s.Height < MinHeight || s.Height > MaxHeight {
		return fmt.Errorf("the display height %d is not from %d to %d", s.Height, MinHeight, MaxHeight)
	}
	return nil
}

// ErrSize is the error of ParseSize for a text that is not a size of the
// form WIDTHxHEIGHT.
var ErrSize = errors.New("the display size must have the form WIDTHxHEIGHT, for example 1280x800")

// ParseSize reads a size of the form WIDTHxHEIGHT, for example 1280x800.
// The separator is "x" or "X". Each number has 1 to 4 decimal digits and
// no sign. The size must be in the limits (see Size.Validate). The error
// never quotes the text.
func ParseSize(text string) (Size, error) {
	if len(text) > maxSizeText {
		return Size{}, ErrSize
	}
	w, h, ok := strings.Cut(strings.ToLower(text), "x")
	if !ok {
		return Size{}, ErrSize
	}
	width, ok := parseDim(w)
	if !ok {
		return Size{}, ErrSize
	}
	height, ok := parseDim(h)
	if !ok {
		return Size{}, ErrSize
	}
	s := Size{Width: width, Height: height}
	if err := s.Validate(); err != nil {
		return Size{}, err
	}
	return s, nil
}

// parseDim reads 1 to 4 decimal digits.
func parseDim(s string) (int, bool) {
	if s == "" || len(s) > 4 {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}
