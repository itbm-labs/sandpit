package secrets

import (
	"errors"
	"path/filepath"
	"testing"
)

// TestProbeKeychainWrite checks the write test of the keychain: a keychain
// that takes the test item passes and keeps no item, and a keychain that
// refuses the write fails.
func TestProbeKeychainWrite(t *testing.T) {
	old := probeWriteOS
	t.Cleanup(func() { probeWriteOS = old })
	k := installKeyring(t, nil)

	probeWriteOS = true
	if err := probeKeychainWrite(); err != nil {
		t.Errorf("a keychain that works: %v", err)
	}
	if len(k.items) != 0 {
		t.Errorf("the test item stays in the keychain: %v", k.items)
	}
	locked := errors.New("the keychain is locked")
	k.failSet = func(string) error { return locked }
	if err := probeKeychainWrite(); !errors.Is(err, locked) {
		t.Errorf("a locked keychain: %v, want %v", err, locked)
	}

	// The other systems do not write.
	probeWriteOS = false
	if err := probeKeychainWrite(); err != nil {
		t.Errorf("a system with no write test: %v", err)
	}
}

// TestOpenAutoKeychainRefusesWrite checks that the backend auto uses the
// secret file when the keychain answers a read but takes no write.
func TestOpenAutoKeychainRefusesWrite(t *testing.T) {
	fakeKeyring(t)
	withProbes(t, nil, nil)
	probeWriteFn = func() error { return errors.New("the keychain is locked") }
	dir := t.TempDir()
	s, err := Open(Options{FilePath: filepath.Join(dir, "s.json"), IndexPath: filepath.Join(dir, "i.json")})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Backend(); got == BackendKeychain {
		t.Errorf("the backend is %q", got)
	}
}
