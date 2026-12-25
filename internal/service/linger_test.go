package service

import (
	"errors"
	"strings"
	"testing"
)

func TestSystemdLinger(t *testing.T) {
	asUser(t, 1000)
	linger, refuse := "", false
	r := &fakeRunner{fn: func(line string) (string, error) {
		switch line {
		case "loginctl show-user 1000 --property=Linger":
			if linger == "" {
				return "Failed to get user: User ID 1000 is not logged in or lingering\n", errors.New("exit status 1")
			}
			return "Linger=" + linger + "\n", nil
		case "loginctl --no-ask-password enable-linger 1000":
			if refuse {
				return "Could not enable linger: Interactive authentication required.\n", errors.New("exit status 1")
			}
			linger = "yes"
			return "", nil
		}
		return "unknown command", errors.New("exit status 1")
	}}
	var m Lingerer = &systemdManager{o: testOptions(t, r)}
	check := func(wantOn, wantKnown bool) {
		t.Helper()
		if on, known := m.Linger(t.Context()); on != wantOn || known != wantKnown {
			t.Errorf("Linger = %v, %v, want %v, %v", on, known, wantOn, wantKnown)
		}
	}
	check(false, false)
	linger = "no"
	check(false, true)

	refuse = true
	if err := m.EnableLinger(t.Context()); err == nil || !strings.Contains(err.Error(), "Interactive authentication required") {
		t.Errorf("EnableLinger with no rights: %v", err)
	}
	refuse = false
	if err := m.EnableLinger(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(true, true)
}

// TestLingerers checks that only the Manager of systemd is a Lingerer.
func TestLingerers(t *testing.T) {
	for _, m := range []Manager{&launchdManager{}, &startupManager{}, &processManager{}} {
		if _, ok := m.(Lingerer); ok {
			t.Errorf("%T is a Lingerer", m)
		}
	}
}
