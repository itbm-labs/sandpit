package secrets

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestRemoveAll(t *testing.T) {
	k := installServiceKeyring(t)
	dir := t.TempDir()
	open := func(name, service string) (Store, Options) {
		t.Helper()
		o := Options{FilePath: filepath.Join(dir, name+".json"), IndexPath: filepath.Join(dir, name+"-index.json"), Service: service}
		s, err := Open(o)
		if err != nil {
			t.Fatal(err)
		}
		return s, o
	}
	set := func(s Store, scope, name, value string) {
		t.Helper()
		if err := s.Set(scope, name, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	daemon, daemonOpts := open("secrets", "")
	set(daemon, ScopeGlobal, "anthropic", "a")
	set(daemon, ScopeSystem, "ca-key", "b")
	set(daemon, "box", "large", strings.Repeat("x", 3*chunkSize))
	host, _ := open("host", "sandpit-host")
	set(host, "host", "server.token", "c")
	other, otherOpts := open("other", "")
	set(other, ScopeSystem, "ca-key", "b")
	set(other, ScopeGlobal, "gemini", "d")

	list, err := Stored(daemonOpts.IndexPath)
	if err != nil || len(list) != 3 {
		t.Fatalf("Stored = %v, %v", list, err)
	}
	index, err := os.ReadFile(daemonOpts.IndexPath)
	if err != nil {
		t.Fatal(err)
	}

	// The CA key is also of the other store.
	n, err := RemoveAll(daemonOpts, otherOpts.IndexPath, daemonOpts.IndexPath, filepath.Join(dir, "missing.json"))
	if err != nil || n != 2 {
		t.Errorf("RemoveAll = %d, %v, want 2", n, err)
	}
	if got := k.services(); got[DefaultService] != 2 || got["sandpit-host"] != 1 {
		t.Errorf("items after the remove: %v, want the 2 of the other store and 1 of the hosts", got)
	}
	// A second call has nothing to do, and the index file stays.
	if n, err := RemoveAll(daemonOpts, otherOpts.IndexPath); n != 0 || err != nil {
		t.Errorf("second RemoveAll = %d, %v", n, err)
	}
	if b, err := os.ReadFile(daemonOpts.IndexPath); err != nil || !bytes.Equal(b, index) {
		t.Errorf("RemoveAll changed the index: %v", err)
	}
	if n, err := RemoveAll(Options{IndexPath: filepath.Join(dir, "missing.json")}); n != 0 || err != nil {
		t.Errorf("with no index: %d, %v", n, err)
	}
}

func TestRemoveAllErrors(t *testing.T) {
	k := installServiceKeyring(t)
	dir := t.TempDir()
	o := Options{FilePath: filepath.Join(dir, "secrets.json"), IndexPath: filepath.Join(dir, "index.json")}
	s, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two", "three"} {
		if err := s.Set(ScopeGlobal, name, []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	del := keyringDelete
	keyringDelete = func(svc, user string) error {
		if user == ScopeGlobal+"/three" {
			return errors.New("denied")
		}
		return del(svc, user)
	}
	n, err := RemoveAll(o)
	if n != 2 || err == nil || !strings.Contains(err.Error(), ScopeGlobal+"/three") || !strings.Contains(err.Error(), "denied") {
		t.Errorf("RemoveAll = %d, %v", n, err)
	}
	if got := k.services()[DefaultService]; got != 1 {
		t.Errorf("%d items stay, want 1", got)
	}

	// The keychain does not run.
	probeKeychainFn = func() error { return keyring.ErrUnsupportedPlatform }
	if _, err := RemoveAll(o); err == nil || !strings.Contains(err.Error(), "the OS keychain is not available") {
		t.Errorf("with no keychain: %v", err)
	}
	// A bad index must not look like an empty one.
	if err := os.WriteFile(o.IndexPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveAll(o); err == nil {
		t.Error("no error for a bad index")
	}
	if _, err := Stored(o.IndexPath); err == nil {
		t.Error("Stored: no error for a bad index")
	}
	if _, err := RemoveAll(Options{IndexPath: o.IndexPath, Service: "a b"}); err == nil {
		t.Error("no error for a bad service")
	}
}

// The secret file goes with the config folder, so RemoveAll does not need
// the keychain.
func TestRemoveAllFile(t *testing.T) {
	fakeKeyringErr(t, errors.New("the test used the keychain"))
	dir := t.TempDir()
	o := Options{FilePath: filepath.Join(dir, "secrets.json"), IndexPath: filepath.Join(dir, "index.json"), Backend: BackendFile}
	s, err := openFileStore(o.FilePath, newIndex(o.IndexPath), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set(ScopeGlobal, "one", []byte("v")); err != nil {
		t.Fatal(err)
	}
	if n, err := RemoveAll(o); n != 0 || err != nil {
		t.Errorf("RemoveAll = %d, %v", n, err)
	}
}
