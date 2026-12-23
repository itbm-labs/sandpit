package guestproto

import (
	"errors"
	"fmt"

	"github.com/itbm-labs/sandpit/internal/display"
)

// The virtual display of the guest agent.
//
// Config.Display turns on the display of a sandbox. The guest agent then
// starts a virtual X server with a built-in VNC server on DisplayName,
// with the screen size of Config.Display and a depth of 24 bits. It looks
// for TigerVNC Xvnc first, and for Xvfb with x11vnc next, at fixed
// absolute paths. The VNC server listens only on DisplayAddr, a loopback
// address of the guest, and asks for no password. It does not exchange
// clipboard text with a viewer, and a viewer cannot change the screen
// size. The guest agent restarts the server when it stops, with a
// back-off. Each process of the guest gets DISPLAY=DisplayName from
// Config.Env.
//
// OpDisplayStatus: the guest answers with one Response frame with
// Response.Display.
//
// OpDisplayConnect: the guest agent connects to DisplayAddr. After an OK
// Response frame, the stream carries the raw bytes of one RFB connection
// in both directions. The guest answers OK false at once when the sandbox
// has no display, or when the VNC server is not ready in time.
//
// DisplayStatus comes from the guest, so it is untrusted: the daemon checks
// State and cleans Server and Error.

// Operations, feature and fixed values of the display.
const (
	// OpDisplayStatus returns the state of the display. Feature:
	// FeatureDisplay.
	OpDisplayStatus = "display.status"
	// OpDisplayConnect connects the stream to the VNC server of the
	// display. Feature: FeatureDisplay.
	OpDisplayConnect = "display.connect"
	// FeatureDisplay is the feature of the display operations.
	FeatureDisplay = "display"
	// DisplayName is the X display of the guest.
	DisplayName = ":99"
	// DisplayAddr is the address of the VNC server in the guest.
	DisplayAddr = "127.0.0.1:5999"
	// MaxDisplayText is the longest DisplayStatus.Server and
	// DisplayStatus.Error in bytes.
	MaxDisplayText = 512
)

// States of the display (DisplayStatus.State).
const (
	// DisplayOff: the sandbox has no display.
	DisplayOff = "off"
	// DisplayStarting: the server starts, or restarts after an exit.
	DisplayStarting = "starting"
	// DisplayReady: the VNC server accepts connections.
	DisplayReady = "ready"
	// DisplayFailed: the server cannot start, for example because the
	// template has no X server with VNC. The guest agent tries again.
	DisplayFailed = "failed"
)

// DisplayConfig is the display of Config.Display.
type DisplayConfig struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Validate checks that the size is in the limits of package display.
func (c *DisplayConfig) Validate() error {
	if c == nil {
		return errors.New("display: no config")
	}
	if err := (display.Size{Width: c.Width, Height: c.Height}).Validate(); err != nil {
		return fmt.Errorf("display: %w", err)
	}
	return nil
}

// DisplayStatus is the state of the display (Response.Display).
type DisplayStatus struct {
	// State is DisplayOff, DisplayStarting, DisplayReady or
	// DisplayFailed.
	State string `json:"state"`
	// Server names the programs of the display, for example "Xvnc".
	Server string `json:"server,omitempty"`
	// Restarts counts the restarts of the server since the boot.
	Restarts int `json:"restarts,omitempty"`
	// Error tells why the server is not ready, in plain words.
	Error string `json:"error,omitempty"`
}

// ValidDisplayState tells if s is one of the display states.
func ValidDisplayState(s string) bool {
	switch s {
	case DisplayOff, DisplayStarting, DisplayReady, DisplayFailed:
		return true
	}
	return false
}
