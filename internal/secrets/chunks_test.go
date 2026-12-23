package secrets

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zalando/go-keyring"
)

// limitKeyring is a fake keychain with the size limit of a real one. It is
// safe for concurrent use.
type limitKeyring struct {
	mu    sync.Mutex
	items map[string]string
	// tooBig tells if a real keychain refuses the item.
	tooBig func(service, user, pass string) bool
	// failSet, when set, can refuse a write. Tests use it to stop a write
	// at a chosen item, as a crash or a power cut does.
	failSet func(user string) error
	// beforeGet, when set, runs before a read, with the lock held. It can
	// change items.
	beforeGet func(user string)
}

// windowsTooBig is the limit of go-keyring on Windows (keyring_windows.go):
// Credential Manager takes at most 2560 bytes.
func windowsTooBig(service, _, pass string) bool {
	return len(pass) > 2560 || len(service) >= 512
}

// macTooBig is the limit of go-keyring on macOS (keyring_darwin.go): the
// security command, with the value in base64, must not be over 4096 bytes.
func macTooBig(service, user, pass string) bool {
	pass = "go-keyring-base64:" + base64.StdEncoding.EncodeToString([]byte(pass))
	cmd := fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n", shellQuote(service), shellQuote(user), shellQuote(pass))
	return len(cmd) > 4096
}

var shellUnsafe = regexp.MustCompile(`[^\w@%+=:,./-]`)

// shellQuote quotes as github.com/alessio/shellescape does, which go-keyring
// uses on macOS.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if !shellUnsafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// installKeyring puts the fake keychain in place for the test.
func installKeyring(t *testing.T, tooBig func(service, user, pass string) bool) *limitKeyring {
	t.Helper()
	k := &limitKeyring{items: map[string]string{}, tooBig: tooBig}
	oldG, oldS, oldD := keyringGet, keyringSet, keyringDelete
	keyringGet = func(svc, user string) (string, error) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if svc != keychainService {
			t.Errorf("service = %q", svc)
		}
		if k.beforeGet != nil {
			k.beforeGet(user)
		}
		v, ok := k.items[user]
		if !ok {
			return "", keyring.ErrNotFound
		}
		return v, nil
	}
	keyringSet = func(svc, user, pass string) error {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.tooBig != nil && k.tooBig(svc, user, pass) {
			return keyring.ErrSetDataTooBig
		}
		if k.failSet != nil {
			if err := k.failSet(user); err != nil {
				return err
			}
		}
		k.items[user] = pass
		return nil
	}
	keyringDelete = func(svc, user string) error {
		k.mu.Lock()
		defer k.mu.Unlock()
		if _, ok := k.items[user]; !ok {
			return keyring.ErrNotFound
		}
		delete(k.items, user)
		return nil
	}
	t.Cleanup(func() { keyringGet, keyringSet, keyringDelete = oldG, oldS, oldD })
	return k
}

// usersOf returns the keychain users of a secret: the main item and the
// parts, sorted.
func (k *limitKeyring) usersOf(kk key) []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []string
	for u := range k.items {
		if u == kk.String() || strings.HasPrefix(u, kk.String()+"#") {
			out = append(out, u)
		}
	}
	sort.Strings(out)
	return out
}

func (k *limitKeyring) item(user string) (string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.items[user]
	return v, ok
}

func (k *limitKeyring) setItem(user, v string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.items[user] = v
}

func (k *limitKeyring) deleteItem(user string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.items, user)
}

func (k *limitKeyring) setFail(f func(user string) error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.failSet = f
}

// header returns the parsed header of a secret, or fails the test.
func (k *limitKeyring) header(t *testing.T, kk key) chunkHeader {
	t.Helper()
	s, ok := k.item(kk.String())
	if !ok {
		t.Fatalf("no main item for %s", kk)
	}
	h, err := parseChunkHeader(s)
	if err != nil {
		t.Fatalf("main item of %s: %v", kk, err)
	}
	return h
}

// wantItems checks that a secret has exactly n parts (0 for a single item)
// and no other items.
func (k *limitKeyring) wantItems(t *testing.T, kk key, n int) {
	t.Helper()
	users := k.usersOf(kk)
	if n == 0 {
		if len(users) != 1 || users[0] != kk.String() {
			t.Fatalf("items of %s = %v, want one single item", kk, users)
		}
		return
	}
	h := k.header(t, kk)
	want := []string{kk.String()}
	for i := range n {
		want = append(want, partUser(kk, h.gen, i))
	}
	sort.Strings(want)
	if strings.Join(users, ",") != strings.Join(want, ",") {
		t.Fatalf("items of %s = %v, want %v", kk, users, want)
	}
}

func randomText(r *rand.Rand, n int) []byte {
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789{}\":,._-"
	b := make([]byte, n)
	for i := range b {
		b[i] = letters[r.IntN(len(letters))]
	}
	return b
}

func randomBytes(r *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.UintN(256))
	}
	return b
}

// multibyteText returns n bytes of valid UTF-8 text with characters of 1 to
// 4 bytes.
func multibyteText(n int) []byte {
	runes := []string{"a", "é", "€", "😀"}
	var b []byte
	for i := 0; ; i++ {
		r := runes[i%len(runes)]
		if len(b)+len(r) > n {
			break
		}
		b = append(b, r...)
	}
	for len(b) < n {
		b = append(b, 'z')
	}
	return b
}

func TestChunkConstants(t *testing.T) {
	// A part fits in each keychain: Credential Manager takes 2560 bytes,
	// and the macOS command with the longest user is under 4096 bytes.
	long := key{strings.Repeat("s", maxNameLen), strings.Repeat("n", maxNameLen)}
	part := strings.Repeat("A", chunkSize)
	user := partUser(long, 1<<64-1, maxChunks-1)
	if windowsTooBig(keychainService, user, part) || macTooBig(keychainService, user, part) {
		t.Fatal("a full part is too large for a keychain")
	}
	// A header fits too.
	h := chunkHeader{gen: 1<<64 - 1, n: maxChunks}
	if len(h.String()) > maxHeaderLen {
		t.Fatalf("header %d bytes, maxHeaderLen %d", len(h.String()), maxHeaderLen)
	}
	// The largest value fits in maxChunks parts.
	if got := len(splitChunks(encodeKeychainValue(bytes.Repeat([]byte{0xff}, MaxValueSize)))); got > maxChunks {
		t.Fatalf("largest binary value has %d parts, maxChunks is %d", got, maxChunks)
	}
	if maxChunks != 49 {
		t.Fatalf("maxChunks = %d, want 49", maxChunks)
	}
}

func TestChunkHeaderParse(t *testing.T) {
	sum := sha256.Sum256([]byte("x"))
	hexSum := hex.EncodeToString(sum[:])
	good := []string{
		chunkPrefix + "1:1:2:" + hexSum,
		chunkPrefix + "1:18446744073709551615:49:" + hexSum,
		chunkPrefix + "1:7:1:" + hexSum,
	}
	for _, s := range good {
		h, err := parseChunkHeader(s)
		if err != nil {
			t.Errorf("parse %q: %v", s, err)
			continue
		}
		if h.String() != s {
			t.Errorf("String = %q, want %q", h.String(), s)
		}
	}
	bad := []string{
		"",
		chunkPrefix,
		"sandpit-chunk:1:1:2:" + hexSum,
		chunkPrefix + "2:1:2:" + hexSum,
		chunkPrefix + "01:1:2:" + hexSum,
		chunkPrefix + "1:0:2:" + hexSum,
		chunkPrefix + "1:01:2:" + hexSum,
		chunkPrefix + "1:+1:2:" + hexSum,
		chunkPrefix + "1:-1:2:" + hexSum,
		chunkPrefix + "1: 1:2:" + hexSum,
		chunkPrefix + "1:18446744073709551616:2:" + hexSum,
		chunkPrefix + "1:1:0:" + hexSum,
		chunkPrefix + "1:1:50:" + hexSum,
		chunkPrefix + "1:1:02:" + hexSum,
		chunkPrefix + "1:1:2:" + strings.ToUpper(hexSum),
		chunkPrefix + "1:1:2:" + hexSum[:63],
		chunkPrefix + "1:1:2:" + hexSum + "0",
		chunkPrefix + "1:1:2:" + hexSum[:63] + "g",
		chunkPrefix + "1:1:2:" + hexSum + ":",
		chunkPrefix + "1:1:2",
		chunkPrefix + "1:1:2:" + hexSum + "\n",
	}
	for _, s := range bad {
		if _, err := parseChunkHeader(s); !errors.Is(err, errChunkHeader) {
			t.Errorf("parse %q: err = %v, want errChunkHeader", s, err)
		}
	}
}

func TestSplitJoinChunks(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	cases := map[string][]byte{
		"one byte":       []byte("x"),
		"chunk size":     randomText(r, chunkSize),
		"chunk size + 1": randomText(r, chunkSize+1),
		"60 KiB text":    randomText(r, 60<<10),
		"60 KiB binary":  randomBytes(r, 60<<10),
		"largest binary": randomBytes(r, MaxValueSize),
		"multibyte":      multibyteText(MaxValueSize),
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			enc := encodeKeychainValue(v)
			parts := splitChunks(enc)
			if len(parts) > maxChunks {
				t.Fatalf("%d parts", len(parts))
			}
			for i, p := range parts {
				if p == "" || len(p) > chunkSize {
					t.Fatalf("part %d has %d bytes", i, len(p))
				}
				if !utf8.ValidString(p) {
					t.Fatalf("part %d is not valid UTF-8", i)
				}
				if i < len(parts)-1 && len(p) < chunkSize-(utf8.UTFMax-1) {
					t.Fatalf("part %d has only %d bytes", i, len(p))
				}
			}
			h := newChunkHeader(enc, 3, len(parts))
			got, err := joinChunks(h, parts)
			if err != nil || got != enc {
				t.Fatalf("joinChunks: %v", err)
			}
			dec, err := decodeKeychainValue(got)
			if err != nil || !bytes.Equal(dec, v) {
				t.Fatalf("decode: %v", err)
			}
		})
	}
	// Wrong parts are damaged.
	enc := encodeKeychainValue(randomText(r, 5000))
	parts := splitChunks(enc)
	h := newChunkHeader(enc, 1, len(parts))
	if _, err := joinChunks(h, parts[:len(parts)-1]); !errors.Is(err, errChunkDamaged) {
		t.Errorf("missing part: %v", err)
	}
	swapped := append([]string{parts[1], parts[0]}, parts[2:]...)
	if _, err := joinChunks(h, swapped); !errors.Is(err, errChunkDamaged) {
		t.Errorf("swapped parts: %v", err)
	}
	long := append([]string{parts[0] + "x"}, parts[1:]...)
	if _, err := joinChunks(h, long); !errors.Is(err, errChunkDamaged) {
		t.Errorf("long part: %v", err)
	}
	empty := append([]string{""}, parts[1:]...)
	if _, err := joinChunks(h, empty); !errors.Is(err, errChunkDamaged) {
		t.Errorf("empty part: %v", err)
	}
}

// TestKeychainChunkLimits writes values up to MaxValueSize through fake
// keychains with the limits of Credential Manager (2560 bytes) and of the
// macOS security command (4096 bytes).
func TestKeychainChunkLimits(t *testing.T) {
	limits := map[string]func(string, string, string) bool{
		"windows 2560": windowsTooBig,
		"macos 4096":   macTooBig,
	}
	r := rand.New(rand.NewPCG(3, 4))
	values := []struct {
		name  string
		value []byte
	}{
		{"short", []byte("sk-short")},
		{"chunk size", randomText(r, chunkSize)},
		{"chunk size + 1", randomText(r, chunkSize+1)},
		{"60 KiB text", randomText(r, 60<<10)},
		{"60 KiB binary", randomBytes(r, 60<<10)},
		{"largest binary", randomBytes(r, MaxValueSize)},
		{"largest multibyte", multibyteText(MaxValueSize)},
		{"chunk prefix", []byte(chunkPrefix + "1:1:2:" + strings.Repeat("0", 64))},
	}
	for lname, limit := range limits {
		t.Run(lname, func(t *testing.T) {
			// The plain limits refuse a 60 KiB value as one item.
			if !limit(keychainService, "global/x", string(randomText(r, 60<<10))) {
				t.Fatal("the fake limit does not refuse a large item")
			}
			k := installKeyring(t, limit)
			idx := newIndex("")
			s := newKeychainStore(idx)
			scopes := []string{ScopeGlobal, strings.Repeat("s", maxNameLen)}
			for _, scope := range scopes {
				name := strings.Repeat("n", maxNameLen)
				kk := key{scope, name}
				for _, v := range values {
					if err := s.Set(scope, name, v.value); err != nil {
						t.Fatalf("Set %s: %v", v.name, err)
					}
					// A new store has no cache, so it reads the keychain.
					got, err := newKeychainStore(idx).Get(scope, name)
					if err != nil || !bytes.Equal(got, v.value) {
						t.Fatalf("Get %s: %d bytes, %v", v.name, len(got), err)
					}
					enc := encodeKeychainValue(v.value)
					n := 0
					if len(enc) > chunkSize {
						n = len(splitChunks(enc))
					}
					// The old parts are gone.
					k.wantItems(t, kk, n)
				}
				if err := s.Delete(scope, name); err != nil {
					t.Fatal(err)
				}
				if users := k.usersOf(kk); len(users) != 0 {
					t.Fatalf("items after Delete: %v", users)
				}
				if _, err := newKeychainStore(idx).Get(scope, name); !errors.Is(err, ErrNotFound) {
					t.Fatalf("Get after Delete: %v", err)
				}
			}
		})
	}
}

// TestKeychainChunkRoundTrip60K is the 60 KiB round trip of the plan,
// with the generation of each write.
func TestKeychainChunkRoundTrip60K(t *testing.T) {
	k := installKeyring(t, windowsTooBig)
	s := newKeychainStore(newIndex(""))
	kk := key{"my-sandbox", "openai-oauth"}
	r := rand.New(rand.NewPCG(5, 6))
	v1 := randomText(r, 60<<10)
	if err := s.Set(kk.scope, kk.name, v1); err != nil {
		t.Fatal(err)
	}
	h1 := k.header(t, kk)
	if h1.gen != 1 || h1.n != 35 {
		t.Fatalf("header = gen %d, %d parts", h1.gen, h1.n)
	}
	// The plain store and a new store agree.
	if got, err := s.Get(kk.scope, kk.name); err != nil || !bytes.Equal(got, v1) {
		t.Fatalf("Get: %v", err)
	}
	// A new value uses the next generation and removes the old parts.
	v2 := randomText(r, 5000)
	if err := s.Set(kk.scope, kk.name, v2); err != nil {
		t.Fatal(err)
	}
	if h := k.header(t, kk); h.gen != 2 || h.n != 3 {
		t.Fatalf("header = gen %d, %d parts", h.gen, h.n)
	}
	k.wantItems(t, kk, 3)
	if got, err := newKeychainStore(newIndex("")).Get(kk.scope, kk.name); err != nil || !bytes.Equal(got, v2) {
		t.Fatalf("Get: %v", err)
	}
	// A single value removes all parts.
	if err := s.Set(kk.scope, kk.name, []byte("small")); err != nil {
		t.Fatal(err)
	}
	k.wantItems(t, kk, 0)
	// A chunked value after a single value starts at generation 1.
	if err := s.Set(kk.scope, kk.name, v1); err != nil {
		t.Fatal(err)
	}
	if h := k.header(t, kk); h.gen != 1 {
		t.Fatalf("gen = %d", h.gen)
	}
	if got, err := newKeychainStore(newIndex("")).Get(kk.scope, kk.name); err != nil || !bytes.Equal(got, v1) {
		t.Fatalf("Get: %v", err)
	}
	// The largest generation wraps to 1, and prevGen is the inverse.
	if nextGen(1<<64-1) != 1 || nextGen(7) != 8 {
		t.Fatal("nextGen")
	}
	for _, g := range []uint64{1, 2, 1<<64 - 1} {
		if prevGen(nextGen(g)) != g || nextGen(prevGen(g)) != g {
			t.Fatalf("prevGen and nextGen of %d", g)
		}
	}
}

// TestKeychainChunkCrash stops writes at chosen items, as a crash does. The
// old value stays until the header is written.
func TestKeychainChunkCrash(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))
	old := randomText(r, 10000)
	crash := errors.New("power cut")
	idx := newIndex("")

	t.Run("between the parts and the header", func(t *testing.T) {
		k := installKeyring(t, windowsTooBig)
		s := newKeychainStore(idx)
		kk := key{ScopeGlobal, "a"}
		if err := s.Set(kk.scope, kk.name, old); err != nil {
			t.Fatal(err)
		}
		h := k.header(t, kk)
		k.setFail(func(user string) error {
			if user == kk.String() {
				return crash
			}
			return nil
		})
		big := randomText(r, 30000)
		if err := s.Set(kk.scope, kk.name, big); !errors.Is(err, crash) {
			t.Fatalf("Set: %v", err)
		}
		// The new parts are there, but the header still names the old
		// ones.
		if _, ok := k.item(partUser(kk, h.gen+1, 0)); !ok {
			t.Fatal("no new parts")
		}
		for _, st := range []*store{s, newKeychainStore(idx)} {
			if got, err := st.Get(kk.scope, kk.name); err != nil || !bytes.Equal(got, old) {
				t.Fatalf("Get after the crash: %d bytes, %v", len(got), err)
			}
		}
		// The next write uses the same generation, and removes the
		// parts of the failed write.
		k.setFail(nil)
		small := randomText(r, 3000)
		if err := s.Set(kk.scope, kk.name, small); err != nil {
			t.Fatal(err)
		}
		k.wantItems(t, kk, 2)
		if got, err := newKeychainStore(idx).Get(kk.scope, kk.name); err != nil || !bytes.Equal(got, small) {
			t.Fatalf("Get: %v", err)
		}
	})

	t.Run("during the parts", func(t *testing.T) {
		k := installKeyring(t, macTooBig)
		s := newKeychainStore(idx)
		kk := key{ScopeGlobal, "b"}
		if err := s.Set(kk.scope, kk.name, old); err != nil {
			t.Fatal(err)
		}
		h := k.header(t, kk)
		k.setFail(func(user string) error {
			if user == partUser(kk, h.gen+1, 3) {
				return crash
			}
			return nil
		})
		if err := s.Set(kk.scope, kk.name, randomText(r, 20000)); !errors.Is(err, crash) {
			t.Fatalf("Set: %v", err)
		}
		if got, err := newKeychainStore(idx).Get(kk.scope, kk.name); err != nil || !bytes.Equal(got, old) {
			t.Fatalf("Get after the crash: %v", err)
		}
		// A delete removes the parts of the failed write too.
		k.setFail(nil)
		if err := s.Delete(kk.scope, kk.name); err != nil {
			t.Fatal(err)
		}
		if users := k.usersOf(kk); len(users) != 0 {
			t.Fatalf("items after Delete: %v", users)
		}
	})

	t.Run("over a single value", func(t *testing.T) {
		k := installKeyring(t, windowsTooBig)
		s := newKeychainStore(idx)
		kk := key{ScopeGlobal, "c"}
		if err := s.Set(kk.scope, kk.name, []byte("sk-old")); err != nil {
			t.Fatal(err)
		}
		k.setFail(func(user string) error {
			if user == kk.String() {
				return crash
			}
			return nil
		})
		if err := s.Set(kk.scope, kk.name, randomText(r, 9000)); !errors.Is(err, crash) {
			t.Fatalf("Set: %v", err)
		}
		if got, err := newKeychainStore(idx).Get(kk.scope, kk.name); err != nil || string(got) != "sk-old" {
			t.Fatalf("Get after the crash: %q, %v", got, err)
		}
		k.setFail(nil)
		// A single write removes the parts of the failed write.
		if err := s.Set(kk.scope, kk.name, []byte("sk-new")); err != nil {
			t.Fatal(err)
		}
		k.wantItems(t, kk, 0)
		if err := s.Delete(kk.scope, kk.name); err != nil {
			t.Fatal(err)
		}
		if users := k.usersOf(kk); len(users) != 0 {
			t.Fatalf("items after Delete: %v", users)
		}
	})

	t.Run("a clean-up that stops", func(t *testing.T) {
		for _, next := range []string{"write", "delete"} {
			k := installKeyring(t, windowsTooBig)
			s := newKeychainStore(idx)
			kk := key{ScopeGlobal, "e-" + next}
			if err := s.Set(kk.scope, kk.name, old); err != nil {
				t.Fatal(err)
			}
			h := k.header(t, kk)
			var once sync.Once
			oldD := keyringDelete
			keyringDelete = func(svc, user string) error {
				fail := false
				if user == partUser(kk, h.gen, 1) {
					once.Do(func() { fail = true })
				}
				if fail {
					return errors.New("bus gone")
				}
				return oldD(svc, user)
			}
			newValue := randomText(r, 4000)
			if err := s.Set(kk.scope, kk.name, newValue); err != nil {
				t.Fatalf("Set: %v", err)
			}
			keyringDelete = oldD
			if got, err := newKeychainStore(idx).Get(kk.scope, kk.name); err != nil || !bytes.Equal(got, newValue) {
				t.Fatalf("Get: %v", err)
			}
			// The first old parts stay.
			for i := range 2 {
				if _, ok := k.item(partUser(kk, h.gen, i)); !ok {
					t.Fatalf("old part %d is gone", i)
				}
			}
			// The next write or delete removes them.
			switch next {
			case "write":
				if err := s.Set(kk.scope, kk.name, old); err != nil {
					t.Fatal(err)
				}
				k.wantItems(t, kk, len(splitChunks(string(old))))
			case "delete":
				if err := s.Delete(kk.scope, kk.name); err != nil {
					t.Fatal(err)
				}
				if users := k.usersOf(kk); len(users) != 0 {
					t.Fatalf("items after Delete: %v", users)
				}
			}
		}
	})

	t.Run("a delete that stops keeps the header", func(t *testing.T) {
		k := installKeyring(t, windowsTooBig)
		s := newKeychainStore(idx)
		kk := key{ScopeGlobal, "d"}
		if err := s.Set(kk.scope, kk.name, old); err != nil {
			t.Fatal(err)
		}
		h := k.header(t, kk)
		gone := errors.New("bus gone")
		var once sync.Once
		oldD := keyringDelete
		keyringDelete = func(svc, user string) error {
			fail := false
			if user == partUser(kk, h.gen, 2) {
				once.Do(func() { fail = true })
			}
			if fail {
				return gone
			}
			return oldD(svc, user)
		}
		t.Cleanup(func() { keyringDelete = oldD })
		if err := s.Delete(kk.scope, kk.name); !errors.Is(err, gone) {
			t.Fatalf("Delete: %v", err)
		}
		if _, ok := k.item(kk.String()); !ok {
			t.Fatal("the header is gone after a failed delete")
		}
		// A new delete finds the other parts and removes all.
		if err := s.Delete(kk.scope, kk.name); err != nil {
			t.Fatal(err)
		}
		if users := k.usersOf(kk); len(users) != 0 {
			t.Fatalf("items after Delete: %v", users)
		}
	})

	t.Run("a sweep of extra parts that stops", func(t *testing.T) {
		k := installKeyring(t, windowsTooBig)
		s := newKeychainStore(idx)
		kk := key{ScopeGlobal, "f"}
		if err := s.Set(kk.scope, kk.name, old); err != nil {
			t.Fatal(err)
		}
		gen := nextGen(k.header(t, kk).gen)
		// A large write stops before its header and leaves 9 parts.
		k.setFail(func(user string) error {
			if user == kk.String() {
				return crash
			}
			return nil
		})
		big := randomText(r, 9*chunkSize)
		if err := s.Set(kk.scope, kk.name, big); !errors.Is(err, crash) {
			t.Fatalf("Set: %v", err)
		}
		k.setFail(nil)
		nBig := len(splitChunks(string(big)))
		// A smaller write uses the same generation and then removes the
		// extra parts after its last part. One delete fails.
		stop := nBig - 3
		gone := errors.New("bus gone")
		var once sync.Once
		oldD := keyringDelete
		keyringDelete = func(svc, user string) error {
			fail := false
			if user == partUser(kk, gen, stop) {
				once.Do(func() { fail = true })
			}
			if fail {
				return gone
			}
			return oldD(svc, user)
		}
		t.Cleanup(func() { keyringDelete = oldD })
		small := randomText(r, 2*chunkSize)
		if err := s.Set(kk.scope, kk.name, small); err != nil {
			t.Fatal(err)
		}
		if got, err := newKeychainStore(idx).Get(kk.scope, kk.name); err != nil || !bytes.Equal(got, small) {
			t.Fatalf("Get: %v", err)
		}
		// The extra parts that stay follow the last new part with no
		// gap, so a later drop finds them.
		for i := len(splitChunks(string(small))); i <= stop; i++ {
			if _, ok := k.item(partUser(kk, gen, i)); !ok {
				t.Fatalf("extra part %d is gone, but part %d stays", i, stop)
			}
		}
		if err := s.Delete(kk.scope, kk.name); err != nil {
			t.Fatal(err)
		}
		if users := k.usersOf(kk); len(users) != 0 {
			t.Fatalf("items after Delete: %v", users)
		}
	})

	t.Run("a first write that stops, then a delete", func(t *testing.T) {
		k := installKeyring(t, windowsTooBig)
		s := newKeychainStore(idx)
		kk := key{ScopeGlobal, "g"}
		k.setFail(func(user string) error {
			if user == partUser(kk, 1, 4) {
				return crash
			}
			return nil
		})
		if err := s.Set(kk.scope, kk.name, randomText(r, 20000)); !errors.Is(err, crash) {
			t.Fatalf("Set: %v", err)
		}
		k.setFail(nil)
		if users := k.usersOf(kk); len(users) != 4 {
			t.Fatalf("items after the crash: %v", users)
		}
		// The secret does not exist, but the delete removes the parts.
		if err := s.Delete(kk.scope, kk.name); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Delete: %v", err)
		}
		if users := k.usersOf(kk); len(users) != 0 {
			t.Fatalf("items after Delete: %v", users)
		}
	})
}

// TestKeychainOldItems checks that the items of older versions still read.
// They hold the value as one item, also when it is large (Secret Service has
// no small limit).
func TestKeychainOldItems(t *testing.T) {
	k := installKeyring(t, nil)
	r := rand.New(rand.NewPCG(9, 10))
	big := randomText(r, 20000)
	bin := randomBytes(r, 3000)
	k.setItem("global/big", string(big))
	k.setItem("global/bin", b64Prefix+base64.StdEncoding.EncodeToString(bin))
	k.setItem("global/small", "sk-1")
	s := newKeychainStore(newIndex(""))
	for name, want := range map[string][]byte{"big": big, "bin": bin, "small": []byte("sk-1")} {
		if got, err := s.Get(ScopeGlobal, name); err != nil || !bytes.Equal(got, want) {
			t.Errorf("Get %s: %v", name, err)
		}
	}
	// A new write of a large old item goes in parts.
	if err := s.Set(ScopeGlobal, "big", big); err != nil {
		t.Fatal(err)
	}
	k.wantItems(t, key{ScopeGlobal, "big"}, len(splitChunks(string(big))))
	// An item that no version writes is refused.
	k.setItem("global/huge", strings.Repeat("x", maxEncodedLen+1))
	if _, err := s.Get(ScopeGlobal, "huge"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Get huge: %v", err)
	}
}

// TestKeychainChunkDamage checks the errors for damaged items. They never
// contain the value or the hash.
func TestKeychainChunkDamage(t *testing.T) {
	k := installKeyring(t, windowsTooBig)
	r := rand.New(rand.NewPCG(11, 12))
	value := randomText(r, 8000)
	s := newKeychainStore(newIndex(""))
	kk := key{ScopeGlobal, "damaged"}
	reset := func() chunkHeader {
		t.Helper()
		if err := s.Set(kk.scope, kk.name, value); err != nil {
			t.Fatal(err)
		}
		return k.header(t, kk)
	}
	check := func(what string, want error) {
		t.Helper()
		_, err := newKeychainStore(newIndex("")).Get(kk.scope, kk.name)
		if !errors.Is(err, want) {
			t.Fatalf("%s: err = %v, want %v", what, err, want)
		}
		h, _ := k.item(kk.String())
		for _, leak := range []string{string(value[:40]), h} {
			if leak != "" && strings.Contains(err.Error(), leak) {
				t.Fatalf("%s: the error has secret data: %v", what, err)
			}
		}
		if hdr, perr := parseChunkHeader(h); perr == nil && strings.Contains(err.Error(), hex.EncodeToString(hdr.sum[:])) {
			t.Fatalf("%s: the error has the hash: %v", what, err)
		}
	}

	h := reset()
	k.deleteItem(partUser(kk, h.gen, 1))
	check("missing part", errChunkDamaged)

	h = reset()
	p, _ := k.item(partUser(kk, h.gen, 0))
	k.setItem(partUser(kk, h.gen, 0), "X"+p[1:])
	check("changed part", errChunkDamaged)

	h = reset()
	k.setItem(partUser(kk, h.gen, 0), strings.Repeat("x", chunkSize+1))
	check("long part", errChunkDamaged)

	reset()
	k.setItem(kk.String(), chunkPrefix+"1:1:2:nothex")
	check("bad header", errChunkHeader)

	// A bad header does not stop a new write or a delete.
	reset()
	k.setItem(kk.String(), chunkPrefix+"garbage")
	if err := s.Set(kk.scope, kk.name, value); err != nil {
		t.Fatal(err)
	}
	if got, err := newKeychainStore(newIndex("")).Get(kk.scope, kk.name); err != nil || !bytes.Equal(got, value) {
		t.Fatalf("Get after a write over a bad header: %v", err)
	}
	k.setItem(kk.String(), chunkPrefix+"garbage")
	if err := s.Delete(kk.scope, kk.name); err != nil {
		t.Fatal(err)
	}
}

// TestKeychainChunkReadDuringWrite lets a write finish between the read of
// the header and the read of the parts. The read then reads the header
// again and gets the new value.
func TestKeychainChunkReadDuringWrite(t *testing.T) {
	k := installKeyring(t, windowsTooBig)
	r := rand.New(rand.NewPCG(13, 14))
	oldValue := randomText(r, 7000)
	newValue := randomText(r, 9000)
	s := newKeychainStore(newIndex(""))
	kk := key{ScopeGlobal, "race"}
	if err := s.Set(kk.scope, kk.name, oldValue); err != nil {
		t.Fatal(err)
	}
	h := k.header(t, kk)
	enc := encodeKeychainValue(newValue)
	parts := splitChunks(enc)
	done := false
	k.beforeGet = func(user string) {
		if done || user != partUser(kk, h.gen, 0) {
			return
		}
		done = true
		// A full write, as set does it: parts, header, old parts.
		gen := nextGen(h.gen)
		for i, p := range parts {
			k.items[partUser(kk, gen, i)] = p
		}
		k.items[kk.String()] = newChunkHeader(enc, gen, len(parts)).String()
		for i := range h.n {
			delete(k.items, partUser(kk, h.gen, i))
		}
	}
	got, err := keychainBackend{}.get(kk)
	if err != nil || !bytes.Equal(got, newValue) {
		t.Fatalf("get: %d bytes, %v", len(got), err)
	}
	if !done {
		t.Fatal("the write did not run")
	}
}

// TestKeychainChunkReadDuringManyWrites lets a write finish during each of
// many reads in a row. The read does not give up, and does not say that the
// value is damaged, also when the writes put the same header back.
func TestKeychainChunkReadDuringManyWrites(t *testing.T) {
	for _, tc := range []struct {
		name string
		// writes is the number of reads that a write interrupts.
		writes int
		// sameHeader makes each write put the same header back.
		sameHeader bool
	}{
		{"new headers", maxChunkReads - 1, false},
		{"same header", maxSameHeaderReads - 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := installKeyring(t, windowsTooBig)
			kk := key{ScopeGlobal, "race"}
			value := randomText(rand.New(rand.NewPCG(17, 18)), 7000)
			if err := (keychainBackend{}).set(kk, value, time.Now()); err != nil {
				t.Fatal(err)
			}
			h := k.header(t, kk)
			enc := encodeKeychainValue(value)
			parts := splitChunks(enc)
			last := len(parts) - 1
			put := func(gen uint64) {
				for i, p := range parts {
					k.items[partUser(kk, gen, i)] = p
				}
				k.items[kk.String()] = newChunkHeader(enc, gen, len(parts)).String()
			}
			writes, gen := 0, h.gen
			k.beforeGet = func(user string) {
				switch {
				case user == kk.String() && tc.sameHeader:
					// The writes ended with the header of the start.
					put(gen)
				case user == partUser(kk, gen, last) && writes < tc.writes:
					writes++
					for i := range parts {
						delete(k.items, partUser(kk, gen, i))
					}
					if !tc.sameHeader {
						gen = nextGen(gen)
						put(gen)
					}
				}
			}
			got, err := keychainBackend{}.get(kk)
			if err != nil || !bytes.Equal(got, value) {
				t.Fatalf("get: %d bytes, %v", len(got), err)
			}
			if writes != tc.writes {
				t.Fatalf("%d writes ran, want %d", writes, tc.writes)
			}
		})
	}
}

// TestKeychainChunkConcurrent reads while another goroutine writes. Each
// read gets one of the values, never a mix or an error.
func TestKeychainChunkConcurrent(t *testing.T) {
	installKeyring(t, windowsTooBig)
	r := rand.New(rand.NewPCG(15, 16))
	values := [][]byte{randomText(r, 6000), randomText(r, 11000), []byte("small")}
	kk := key{ScopeGlobal, "busy"}
	be := keychainBackend{}
	if err := be.set(kk, values[0], time.Now()); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				got, err := be.get(kk)
				if err != nil {
					t.Error(err)
					return
				}
				ok := false
				for _, v := range values {
					ok = ok || bytes.Equal(got, v)
				}
				if !ok {
					t.Errorf("get returned a value of %d bytes that no write wrote", len(got))
					return
				}
			}
		})
	}
	for i := range 12 {
		if err := be.set(kk, values[i%len(values)], time.Now()); err != nil {
			t.Error(err)
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(stop)
	wg.Wait()
}

// TestKeychainChunkReadTimeout checks that a part read that does not
// answer in time gives an error, and that the late answer is not used.
func TestKeychainChunkReadTimeout(t *testing.T) {
	k := installKeyring(t, windowsTooBig)
	s := newKeychainStore(newIndex(""))
	kk := key{ScopeGlobal, "slow"}
	if err := s.Set(kk.scope, kk.name, bytes.Repeat([]byte("v"), 4000)); err != nil {
		t.Fatal(err)
	}
	h := k.header(t, kk)
	release := make(chan struct{})
	oldG, oldT := keyringGet, keychainReadTimeout
	keyringGet = func(svc, user string) (string, error) {
		if user == partUser(kk, h.gen, 1) {
			<-release
		}
		return oldG(svc, user)
	}
	keychainReadTimeout = 50 * time.Millisecond
	t.Cleanup(func() { keyringGet, keychainReadTimeout = oldG, oldT })
	_, err := newKeychainStore(newIndex("")).Get(kk.scope, kk.name)
	if !errors.Is(err, errTimeout) {
		t.Fatalf("Get: %v", err)
	}
	close(release)
	// The late call ends, and the keychain works again.
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err := keychainRead(kk.String())
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("keychain calls do not recover: %v", err)
		}
	}
}

// TestFileBackendCrypterName checks that a crypter with its own backend
// name (DPAPI on Windows) names the file store, and that Open stays on that
// file.
func TestFileBackendCrypterName(t *testing.T) {
	dir := t.TempDir()
	opts := Options{FilePath: filepath.Join(dir, "s.json"), IndexPath: filepath.Join(dir, "i.json")}
	c := &namedCrypter{}
	s, err := openFileStore(opts.FilePath, newIndex(opts.IndexPath), []crypter{c})
	if err != nil {
		t.Fatal(err)
	}
	if s.Backend() != BackendFileDPAPI {
		t.Fatalf("Backend = %q", s.Backend())
	}
	if err := s.Set(ScopeGlobal, "openai", []byte("sk-1")); err != nil {
		t.Fatal(err)
	}
	idx, err := loadIndex(opts.IndexPath)
	if err != nil {
		t.Fatal(err)
	}
	if idx.recordedBackend() != BackendFileDPAPI {
		t.Fatalf("recorded backend = %q", idx.recordedBackend())
	}
	raw, err := os.ReadFile(opts.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("sk-1")) {
		t.Fatal("the file is not encrypted")
	}
	// The keychain works now, but the store stays on the file.
	withProbes(t, nil, []crypter{c})
	s2, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Backend() != BackendFileDPAPI {
		t.Fatalf("Backend after Open = %q", s2.Backend())
	}
	if v, err := s2.Get(ScopeGlobal, "openai"); err != nil || string(v) != "sk-1" {
		t.Fatalf("Get = %q, %v", v, err)
	}
}

// namedCrypter is a fake crypter with the backend name of DPAPI.
type namedCrypter struct{ fakeCrypter }

func (c *namedCrypter) backendName() string { return BackendFileDPAPI }

// TestRealKeychainChunks writes a 60 KiB value to the OS keychain. Set
// SANDPIT_TEST_KEYCHAIN=1 to run it, for example on macOS or Windows.
func TestRealKeychainChunks(t *testing.T) {
	if os.Getenv("SANDPIT_TEST_KEYCHAIN") != "1" {
		t.Skip("set SANDPIT_TEST_KEYCHAIN=1 to use the real keychain")
	}
	if err := probeKeychain(); err != nil {
		t.Skipf("no keychain: %v", err)
	}
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 17))
	s := newKeychainStore(newIndex(""))
	name := fmt.Sprintf("chunks-%d", time.Now().UnixNano())
	t.Cleanup(func() { _ = s.Delete("sandpit-test", name) })
	for _, v := range [][]byte{randomText(r, 60<<10), randomBytes(r, MaxValueSize), []byte("small")} {
		if err := s.Set("sandpit-test", name, v); err != nil {
			t.Fatal(err)
		}
		if got, err := newKeychainStore(newIndex("")).Get("sandpit-test", name); err != nil || !bytes.Equal(got, v) {
			t.Fatalf("Get: %d bytes, %v", len(got), err)
		}
	}
}

// FuzzChunkHeader checks that the header parser never panics, accepts only
// the canonical form and keeps its limits.
func FuzzChunkHeader(f *testing.F) {
	sum := sha256.Sum256([]byte("seed"))
	f.Add(chunkHeader{gen: 1, n: 2, sum: sum}.String())
	f.Add(chunkHeader{gen: 1<<64 - 1, n: maxChunks, sum: sum}.String())
	f.Add(chunkPrefix + "1:1:2:")
	f.Add(chunkPrefix + "1:00:2:" + hex.EncodeToString(sum[:]))
	f.Add("sandpit-base64:AAAA")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		h, err := parseChunkHeader(s)
		if err != nil {
			if !errors.Is(err, errChunkHeader) {
				t.Fatalf("err = %v", err)
			}
			return
		}
		if !isChunkHeader(s) {
			t.Fatal("a header with no prefix parsed")
		}
		if h.String() != s {
			t.Fatalf("not canonical: %q gives %q", s, h.String())
		}
		if h.gen == 0 || h.n < 1 || h.n > maxChunks || len(s) > maxHeaderLen {
			t.Fatalf("out of limits: gen %d, n %d, len %d", h.gen, h.n, len(s))
		}
		// Join never panics on parts of any size.
		parts := make([]string, h.n)
		for i := range parts {
			parts[i] = s[:min(len(s), i)]
		}
		if _, err := joinChunks(h, parts); err == nil {
			// Only the right parts can match the hash.
			enc := strings.Join(parts, "")
			if sha256.Sum256([]byte(enc)) != h.sum {
				t.Fatal("joinChunks accepted parts with a wrong hash")
			}
		}
	})
}
