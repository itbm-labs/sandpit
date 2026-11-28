package secrets

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zalando/go-keyring"
)

// keychainService is the service name of all Sandpit items in the keychain.
const keychainService = "sandpit"

// b64Prefix marks a keychain value that is stored in base64, because the
// value is not valid UTF-8 text. The keychain APIs store text.
const b64Prefix = "sandpit-base64:"

// Timeouts for keychain calls. A locked keychain can show an unlock prompt,
// so writes get more time than reads. The proxy calls Get for requests.
var (
	keychainReadTimeout  = 15 * time.Second
	keychainWriteTimeout = 60 * time.Second
	// keychainProbeTimeout limits the check at Open.
	keychainProbeTimeout = 3 * time.Second
)

// The keychain calls. Tests replace them with a fake, so that the real
// go-keyring provider stays in place for the other tests.
var (
	keyringGet    = keyring.Get
	keyringSet    = keyring.Set
	keyringDelete = keyring.Delete
)

// keychainNegativeTTL is how long the store remembers that a secret is not
// in the keychain. The proxy asks for missing secrets often.
const keychainNegativeTTL = time.Minute

// keychainBackend keeps each secret as one keychain item, with service
// "sandpit" and user "<scope>/<name>".
type keychainBackend struct{}

func (keychainBackend) name() string { return BackendKeychain }

func (keychainBackend) get(k key) ([]byte, error) {
	var s string
	err := withTimeout(keychainReadTimeout, func() (err error) {
		s, err = keyringGet(keychainService, k.String())
		return err
	})
	if errors.Is(err, keyring.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read secret %s from the keychain: %w", k, err)
	}
	return decodeKeychainValue(s)
}

func (keychainBackend) set(k key, value []byte, _ time.Time) error {
	s := encodeKeychainValue(value)
	err := withTimeout(keychainWriteTimeout, func() error {
		return keyringSet(keychainService, k.String(), s)
	})
	if errors.Is(err, keyring.ErrSetDataTooBig) {
		return errors.New("the value is too large for the keychain")
	}
	if err != nil {
		return fmt.Errorf("write to the keychain: %w", err)
	}
	return nil
}

func (keychainBackend) del(k key) error {
	err := withTimeout(keychainWriteTimeout, func() error {
		return keyringDelete(keychainService, k.String())
	})
	if errors.Is(err, keyring.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete from the keychain: %w", err)
	}
	return nil
}

func (keychainBackend) entries() ([]Entry, bool, error) { return nil, false, nil }

func encodeKeychainValue(v []byte) string {
	s := string(v)
	if utf8.ValidString(s) && !strings.ContainsRune(s, 0) && !strings.HasPrefix(s, b64Prefix) {
		return s
	}
	return b64Prefix + base64.StdEncoding.EncodeToString(v)
}

func decodeKeychainValue(s string) ([]byte, error) {
	if rest, ok := strings.CutPrefix(s, b64Prefix); ok {
		v, err := base64.StdEncoding.DecodeString(rest)
		if err != nil {
			return nil, errors.New("the keychain item has a bad base64 value")
		}
		return v, nil
	}
	return []byte(s), nil
}

// errTimeout is returned when the keychain does not answer in time.
var errTimeout = errors.New("the keychain did not answer in time")

// keychainSem lets one keychain call run at a time. Some keychains show a
// prompt for each call, and the mock keychain of go-keyring is not safe for
// concurrent use. A caller waits for its turn only until its timeout, so a
// keychain that does not answer cannot collect waiting goroutines.
var keychainSem = make(chan struct{}, 1)

// withTimeout runs fn and stops waiting after d. The keychain libraries
// have no cancellation, so after a timeout fn keeps running in its
// goroutine, and it keeps its turn until it returns.
func withTimeout(d time.Duration, fn func() error) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case keychainSem <- struct{}{}:
	case <-t.C:
		return errTimeout
	}
	done := make(chan error, 1)
	go func() {
		defer func() { <-keychainSem }()
		done <- fn()
	}()
	select {
	case err := <-done:
		return err
	case <-t.C:
		return errTimeout
	}
}

// probeKeychainItem tells if the keychain answers a read in time. A
// missing item is a good answer.
func probeKeychainItem() error {
	err := withTimeout(keychainProbeTimeout, func() error {
		_, err := keyringGet(keychainService, ScopeSystem+"/probe")
		return err
	})
	if err == nil || errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}
