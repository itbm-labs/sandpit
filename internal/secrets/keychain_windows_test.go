package secrets

import (
	"errors"
	"fmt"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsKeychainError(t *testing.T) {
	if err := windowsKeychainError(windows.ERROR_NO_SUCH_LOGON_SESSION); !errors.Is(err, errNoLogonCredentials) {
		t.Fatalf("err = %v", err)
	}
	wrapped := fmt.Errorf("write: %w", windows.ERROR_NO_SUCH_LOGON_SESSION)
	if err := windowsKeychainError(wrapped); !errors.Is(err, errNoLogonCredentials) {
		t.Fatalf("wrapped err = %v", err)
	}
	other := errors.New("other")
	if err := windowsKeychainError(other); err != other {
		t.Fatalf("other err = %v", err)
	}
	if err := windowsKeychainError(nil); err != nil {
		t.Fatalf("nil err = %v", err)
	}
}

// TestProbeKeychainWindows checks the write probe with a fake Credential
// Manager.
func TestProbeKeychainWindows(t *testing.T) {
	k := installKeyring(t, windowsTooBig)
	if err := probeKeychain(); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if _, ok := k.item(ScopeSystem + "/probe"); ok {
		t.Fatal("the probe item stays")
	}
	// In an OpenSSH logon, a read answers "not found" but a write fails.
	k.setFail(func(string) error { return windows.ERROR_NO_SUCH_LOGON_SESSION })
	if err := probeKeychain(); !errors.Is(err, errNoLogonCredentials) {
		t.Fatalf("probe in a session with no credentials: %v", err)
	}
}
