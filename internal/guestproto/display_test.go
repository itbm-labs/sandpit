package guestproto

import (
	"encoding/json"
	"strings"
	"testing"
)

// The display values are part of the protocol: a change breaks the
// running sandboxes of an older daemon or guest agent.
func TestDisplayWireValues(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{OpDisplayStatus, "display.status"},
		{OpDisplayConnect, "display.connect"},
		{FeatureDisplay, "display"},
		{DisplayName, ":99"},
		{DisplayAddr, "127.0.0.1:5999"},
		{DisplayOff, "off"},
		{DisplayStarting, "starting"},
		{DisplayReady, "ready"},
		{DisplayFailed, "failed"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	for _, s := range []string{DisplayOff, DisplayStarting, DisplayReady, DisplayFailed} {
		if !ValidDisplayState(s) {
			t.Errorf("%q is not a valid state", s)
		}
	}
	for _, s := range []string{"", "READY", "ready\n", "stopped"} {
		if ValidDisplayState(s) {
			t.Errorf("%q is a valid state", s)
		}
	}
}

func TestDisplayConfigValidate(t *testing.T) {
	for _, c := range []*DisplayConfig{{Width: 1280, Height: 800}, {Width: 640, Height: 480}, {Width: 3840, Height: 2160}} {
		if err := c.Validate(); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	for _, c := range []*DisplayConfig{nil, {}, {Width: 639, Height: 480}, {Width: 640, Height: 2161}, {Width: -1, Height: 800}} {
		if err := c.Validate(); err == nil {
			t.Errorf("%+v: no error", c)
		} else if !strings.HasPrefix(err.Error(), "display: ") {
			t.Errorf("%+v: error %q", c, err)
		}
	}
}

// TestDisplayConfigJSON checks that an older config has no display, and
// that the display keys survive a round trip.
func TestDisplayConfigJSON(t *testing.T) {
	var old Config
	if err := json.Unmarshal([]byte(`{"sandbox_id":"s1"}`), &old); err != nil || old.Display != nil {
		t.Fatalf("older config: %+v, %v", old.Display, err)
	}
	b, err := json.Marshal(Config{Display: &DisplayConfig{Width: 800, Height: 600}})
	if err != nil || !strings.Contains(string(b), `"display":{"width":800,"height":600}`) {
		t.Fatalf("%s, %v", b, err)
	}
	b, err = json.Marshal(Response{OK: true, Display: &DisplayStatus{State: DisplayReady, Server: "Xvnc"}})
	if err != nil || !strings.Contains(string(b), `"display":{"state":"ready","server":"Xvnc"}`) {
		t.Fatalf("%s, %v", b, err)
	}
	b, _ = json.Marshal(Config{})
	if strings.Contains(string(b), "display") {
		t.Fatalf("a config with no display has the key: %s", b)
	}
}
