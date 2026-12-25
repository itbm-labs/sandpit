package secrets

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zalando/go-keyring"
)

// keychainService is the service name of the keychain items of the daemon
// (DefaultService). A store with Options.Service uses that name instead.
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
	// keychainProbeWriteTimeout limits the write test at Open. `sandpit
	// daemon start` waits 30 seconds for the daemon: when macOS shows a
	// dialog that nobody answers, the daemon must use the secret file and
	// still start in time.
	keychainProbeWriteTimeout = 10 * time.Second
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

// keychainBackend keeps each secret in the keychain, with the service of
// the store ("sandpit" by default) and user "<scope>/<name>". A value with
// an encoded form of more than chunkSize bytes goes in parts (see
// chunks.go).
type keychainBackend struct {
	// service is the keychain service name. Empty means keychainService.
	service string
}

// svc returns the keychain service name of the backend.
func (b keychainBackend) svc() string {
	if b.service == "" {
		return keychainService
	}
	return b.service
}

func (keychainBackend) name() string { return BackendKeychain }

// Limits of the reads of a chunked value. A write can replace the parts
// during a read, and then get reads the value again.
const (
	// maxChunkReads is how many times get reads a chunked value.
	maxChunkReads = 25
	// maxSameHeaderReads is how many times in a row get reads the parts of
	// the same header before it says that they are damaged. One time is not
	// enough: the generation starts again at 1 after a single value, so
	// some fast writes can put the same header back.
	maxSameHeaderReads = 5
)

func (b keychainBackend) get(k key) ([]byte, error) {
	user := k.String()
	var last string
	var lastErr error
	same := 0
	for range maxChunkReads {
		s, err := b.read(user)
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("read secret %s from the keychain: %w", k, err)
		}
		if !isChunkHeader(s) {
			if len(s) > maxEncodedLen {
				return nil, fmt.Errorf("read secret %s from the keychain: the item is larger than %d bytes", k, maxEncodedLen)
			}
			return decodeKeychainValue(s)
		}
		if s != last {
			same = 0
		}
		if same == maxSameHeaderReads {
			// The header does not change, so no write replaces the
			// parts: they are damaged.
			break
		}
		same++
		h, err := parseChunkHeader(s)
		if err != nil {
			return nil, fmt.Errorf("read secret %s from the keychain: %w", k, err)
		}
		enc, err := b.readChunks(k, h)
		if err == nil {
			return decodeKeychainValue(enc)
		}
		if !errors.Is(err, errChunkDamaged) {
			return nil, fmt.Errorf("read secret %s from the keychain: %w", k, err)
		}
		// A write can replace the parts during the read. Read the
		// header again.
		last, lastErr = s, err
	}
	return nil, fmt.Errorf("read secret %s from the keychain: %w", k, lastErr)
}

// readChunks reads and joins the parts that h names. A missing part gives
// errChunkDamaged.
func (b keychainBackend) readChunks(k key, h chunkHeader) (string, error) {
	parts := make([]string, 0, h.n)
	for i := range h.n {
		p, err := b.read(partUser(k, h.gen, i))
		if errors.Is(err, ErrNotFound) {
			return "", errChunkDamaged
		}
		if err != nil {
			return "", err
		}
		if len(p) > chunkSize {
			return "", errChunkDamaged
		}
		parts = append(parts, p)
	}
	return joinChunks(h, parts)
}

// currentHeader reads the main item of k. ok is false when the item does
// not exist, holds a single value or has a bad header.
func (b keychainBackend) currentHeader(k key) (h chunkHeader, ok bool, err error) {
	s, err := b.read(k.String())
	if errors.Is(err, ErrNotFound) {
		return h, false, nil
	}
	if err != nil {
		return h, false, err
	}
	if !isChunkHeader(s) {
		return h, false, nil
	}
	h, err = parseChunkHeader(s)
	return h, err == nil, nil
}

// set writes the value. For a chunked value, it writes the parts, then the
// header, then deletes the parts of the old value. Until the header is
// written, a read gets the old value. The store serialises set and del.
func (b keychainBackend) set(k key, value []byte, _ time.Time) error {
	enc := encodeKeychainValue(value)
	// The current header tells which generation the new parts must not
	// use, and which old parts to delete after the write.
	old, hasOld, err := b.currentHeader(k)
	if err != nil {
		return fmt.Errorf("read the keychain before the write: %w", err)
	}
	if len(enc) <= chunkSize {
		if err := b.write(k.String(), enc); err != nil {
			return err
		}
		// The new value is in place. Errors of the clean-up do not
		// change it, so the clean-up ignores them.
		if hasOld {
			b.dropOldParts(k, old)
			_ = b.dropParts(k, nextGen(old.gen), 0, 0)
		} else {
			_ = b.dropParts(k, 1, 0, 0)
		}
		return nil
	}
	parts := splitChunks(enc)
	if len(parts) > maxChunks {
		return errors.New("the value is too large for the keychain")
	}
	gen := uint64(1)
	if hasOld {
		gen = nextGen(old.gen)
	}
	// After an error, the parts that are written stay. No header names
	// them, and the next write or delete of the secret removes them.
	for i, p := range parts {
		if err := b.write(partUser(k, gen, i), p); err != nil {
			return err
		}
	}
	if err := b.write(k.String(), newChunkHeader(enc, gen, len(parts)).String()); err != nil {
		return err
	}
	// The new value is in place. Remove the old parts, and the parts
	// after the last new part that an earlier write with the same
	// generation left. Errors do not change the value.
	if hasOld {
		b.dropOldParts(k, old)
	}
	_ = b.dropParts(k, gen, len(parts), len(parts))
	return nil
}

// dropOldParts removes the parts that the old header h names, and the
// parts of the generation before it that a clean-up that stopped left.
// It ignores errors, because the new value is already in place.
func (b keychainBackend) dropOldParts(k key, h chunkHeader) {
	_ = b.dropParts(k, h.gen, 0, h.n)
	_ = b.dropParts(k, prevGen(h.gen), 0, 0)
}

// del deletes the parts first and the main item last. If a part delete
// fails, the header stays, so a new delete finds the parts again.
func (b keychainBackend) del(k key) error {
	s, err := b.read(k.String())
	if errors.Is(err, ErrNotFound) {
		// A first write that stopped before its header can leave parts
		// of generation 1. Remove them too.
		if err := b.dropParts(k, 1, 0, 0); err != nil {
			return fmt.Errorf("delete from the keychain: %w", err)
		}
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete from the keychain: %w", err)
	}
	// With no header, a write that stopped before its header left parts
	// of generation 1.
	gens := []uint64{1}
	known := 0
	if isChunkHeader(s) {
		if h, err := parseChunkHeader(s); err == nil {
			// The parts of the header, then the parts of a write that
			// stopped before its header, then the parts of a clean-up
			// that stopped.
			gens = []uint64{h.gen, nextGen(h.gen), prevGen(h.gen)}
			known = h.n
		}
	}
	for i, gen := range gens {
		n := 0
		if i == 0 {
			n = known
		}
		if err := b.dropParts(k, gen, 0, n); err != nil {
			return fmt.Errorf("delete from the keychain: %w", err)
		}
	}
	if err := b.remove(k.String()); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrNotFound
		}
		return fmt.Errorf("delete from the keychain: %w", err)
	}
	return nil
}

// dropParts deletes the parts of generation gen of k, from part from on.
// known is the number of parts that a header names, or 0. A write puts the
// parts in order, so dropParts first reads the parts from part known on,
// up to the first missing part, to find the last part. Then it deletes the
// parts from the last one down to part from. A missing part is not an
// error. Because of this order, a drop that stops leaves parts from part
// from on with no gap, and a new drop finds all of them. dropParts stops
// at maxChunks and at the first other error.
func (b keychainBackend) dropParts(k key, gen uint64, from, known int) error {
	end := min(max(from, known), maxChunks)
	for end < maxChunks {
		_, err := b.read(partUser(k, gen, end))
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			return err
		}
		end++
	}
	for i := end - 1; i >= from; i-- {
		if err := b.remove(partUser(k, gen, i)); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

func (keychainBackend) entries() ([]Entry, bool, error) { return nil, false, nil }

// keychainRead reads one keychain item of the service of the daemon. It
// returns ErrNotFound when the item does not exist.
func keychainRead(user string) (string, error) { return keychainBackend{}.read(user) }

// read reads one keychain item of the service of b. It returns ErrNotFound
// when the item does not exist.
func (b keychainBackend) read(user string) (string, error) {
	var s string
	svc := b.svc()
	err := withTimeout(keychainReadTimeout, func() (err error) {
		s, err = keyringGet(svc, user)
		return err
	})
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrNotFound
	}
	if err != nil {
		// After a timeout, the call can still write s. Do not read it.
		return "", err
	}
	return s, nil
}

// write writes one keychain item of the service of b. The error never
// contains the value.
func (b keychainBackend) write(user, value string) error {
	svc := b.svc()
	err := withTimeout(keychainWriteTimeout, func() error {
		return keyringSet(svc, user, value)
	})
	if errors.Is(err, keyring.ErrSetDataTooBig) {
		return errors.New("the value is too large for the keychain")
	}
	if err != nil {
		return fmt.Errorf("write to the keychain: %w", err)
	}
	return nil
}

// remove deletes one keychain item of the service of b. It returns
// ErrNotFound when the item does not exist.
func (b keychainBackend) remove(user string) error {
	svc := b.svc()
	err := withTimeout(keychainWriteTimeout, func() error {
		return keyringDelete(svc, user)
	})
	if errors.Is(err, keyring.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

// encodeKeychainValue returns the text form of a value. Text that is not
// valid UTF-8, has a NUL or starts with a prefix of this package goes in
// base64, so that a read can tell the forms apart.
func encodeKeychainValue(v []byte) string {
	s := string(v)
	if utf8.ValidString(s) && !strings.ContainsRune(s, 0) && !strings.HasPrefix(s, b64Prefix) && !isChunkHeader(s) {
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

// probeWriteOS tells if probeKeychainWrite writes to the keychain on this
// OS. macOS answers a read with "not found" also when it has no login
// keychain or when the keychain is locked, for example in an SSH session.
// The keychains of the other systems fail at the read. Tests change it.
var probeWriteOS = runtime.GOOS == "darwin"

// probeKeychainWrite writes a test item to the keychain, reads it and
// deletes it. The item has a random name, so that two daemons that start
// at the same time do not use the same item.
func probeKeychainWrite() error {
	if !probeWriteOS {
		return nil
	}
	name := ScopeSystem + "/probe-" + rand.Text()
	const value = "sandpit"
	return withTimeout(keychainProbeWriteTimeout, func() error {
		if err := keyringSet(keychainService, name, value); err != nil {
			return err
		}
		got, err := keyringGet(keychainService, name)
		if derr := keyringDelete(keychainService, name); err == nil {
			err = derr
		}
		if err == nil && got != value {
			err = errors.New("the keychain gave back another value than the one that Sandpit wrote")
		}
		return err
	})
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
