package secrets

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zalando/go-keyring"
)

// serviceKeyring is a fake keychain that keeps the items of each service
// apart, as the real keychains do.
type serviceKeyring struct {
	mu    sync.Mutex
	items map[[2]string]string
}

func installServiceKeyring(t *testing.T) *serviceKeyring {
	t.Helper()
	k := &serviceKeyring{items: map[[2]string]string{}}
	oldG, oldS, oldD, oldP := keyringGet, keyringSet, keyringDelete, probeKeychainFn
	keyringGet = func(svc, user string) (string, error) {
		k.mu.Lock()
		defer k.mu.Unlock()
		v, ok := k.items[[2]string{svc, user}]
		if !ok {
			return "", keyring.ErrNotFound
		}
		return v, nil
	}
	keyringSet = func(svc, user, pass string) error {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.items[[2]string{svc, user}] = pass
		return nil
	}
	keyringDelete = func(svc, user string) error {
		k.mu.Lock()
		defer k.mu.Unlock()
		if _, ok := k.items[[2]string{svc, user}]; !ok {
			return keyring.ErrNotFound
		}
		delete(k.items, [2]string{svc, user})
		return nil
	}
	probeKeychainFn = func() error { return nil }
	t.Cleanup(func() { keyringGet, keyringSet, keyringDelete, probeKeychainFn = oldG, oldS, oldD, oldP })
	return k
}

// services returns the services that have an item.
func (k *serviceKeyring) services() map[string]int {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := map[string]int{}
	for key := range k.items {
		out[key[0]]++
	}
	return out
}

// A store with Options.Service keeps its keychain items under that
// service. The store of the daemon does not see them, and the other way
// round.
func TestOpenService(t *testing.T) {
	k := installServiceKeyring(t)
	dir := t.TempDir()
	daemon, err := Open(Options{FilePath: filepath.Join(dir, "secrets.json"), IndexPath: filepath.Join(dir, "index.json"), Backend: BackendKeychain})
	if err != nil {
		t.Fatal(err)
	}
	host, err := Open(Options{
		FilePath:  filepath.Join(dir, "host-secrets.json"),
		IndexPath: filepath.Join(dir, "host-index.json"),
		Backend:   BackendKeychain,
		Service:   "sandpit-host",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := daemon.Set("global", "openai", []byte("sk-daemon")); err != nil {
		t.Fatal(err)
	}
	// A large value goes in parts: the parts have the service too.
	big := bytes.Repeat([]byte("t"), 10<<10)
	if err := host.Set("host", "prod.tls", big); err != nil {
		t.Fatal(err)
	}
	if err := host.Set("host", "prod.token", []byte("sandpit_token")); err != nil {
		t.Fatal(err)
	}
	svcs := k.services()
	if svcs[DefaultService] != 1 || svcs["sandpit-host"] < 3 || len(svcs) != 2 {
		t.Errorf("keychain services = %v", svcs)
	}
	if _, err := daemon.Get("host", "prod.token"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the daemon store reads a host item: %v", err)
	}
	if _, err := host.Get("global", "openai"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the host store reads a daemon item: %v", err)
	}
	if got, err := host.Get("host", "prod.tls"); err != nil || !bytes.Equal(got, big) {
		t.Errorf("host Get = %d bytes, %v", len(got), err)
	}
	list, err := daemon.List()
	if err != nil || len(list) != 1 || list[0].Name != "openai" {
		t.Errorf("daemon List = %v, %v", list, err)
	}
	list, err = host.List()
	if err != nil || len(list) != 2 {
		t.Errorf("host List = %v, %v", list, err)
	}
	// A new store on the same files and service finds the items again.
	again, err := Open(Options{
		FilePath:  filepath.Join(dir, "host-secrets.json"),
		IndexPath: filepath.Join(dir, "host-index.json"),
		Service:   "sandpit-host",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := again.Get("host", "prod.token"); err != nil || string(got) != "sandpit_token" {
		t.Errorf("Get after a new Open = %q, %v", got, err)
	}
	if err := again.Delete("host", "prod.tls"); err != nil {
		t.Fatal(err)
	}
	if svcs := k.services(); svcs["sandpit-host"] != 1 {
		t.Errorf("after Delete, keychain services = %v", svcs)
	}
}

// Open refuses a service name that is not valid, with no secret in the
// error.
func TestOpenBadService(t *testing.T) {
	installServiceKeyring(t)
	dir := t.TempDir()
	for _, svc := range []string{"-x", "a b", "x/y", strings.Repeat("s", 65), "sandpit\n"} {
		_, err := Open(Options{FilePath: filepath.Join(dir, "f"), IndexPath: filepath.Join(dir, "i"), Service: svc})
		if err == nil || !strings.Contains(err.Error(), "keychain service") {
			t.Errorf("Open with service %q: %v", svc, err)
		}
	}
	for _, svc := range []string{"sandpit-host", "a", "x.y_z-1", strings.Repeat("s", 64)} {
		if !ValidService(svc) {
			t.Errorf("ValidService(%q) = false", svc)
		}
	}
}
