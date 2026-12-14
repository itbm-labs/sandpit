package tokens

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock is a clock that moves only when a test moves it.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 5, 4, 10, 20, 30, 400, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// newStore opens a store on a file in a new temporary folder.
func newStore(t *testing.T) (*Store, *fakeClock) {
	t.Helper()
	clk := newClock()
	s, err := Open(filepath.Join(t.TempDir(), "config", "tokens.json"), clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	return s, clk
}

// mustCreate makes a token and fails the test on an error.
func mustCreate(t *testing.T, s *Store, opts CreateOptions) (Token, string) {
	t.Helper()
	tok, value, err := s.Create(opts)
	if err != nil {
		t.Fatalf("Create(%q): %v", opts.Name, err)
	}
	return tok, value
}

// reopen opens the file of s again.
func reopen(t *testing.T, s *Store, clk *fakeClock) *Store {
	t.Helper()
	s2, err := Open(s.Path(), clk.Now)
	if err != nil {
		t.Fatalf("Open again: %v", err)
	}
	return s2
}

// readTokenFile reads the token file of s.
func readTokenFile(t *testing.T, s *Store) (tokenFile, []byte) {
	t.Helper()
	data, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	var tf tokenFile
	if err := json.Unmarshal(data, &tf); err != nil {
		t.Fatalf("the token file is not JSON: %v", err)
	}
	return tf, data
}

// countWrites counts the writes of the token file until the test ends.
func countWrites(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	old := writeFile
	writeFile = func(path string, data []byte, perm os.FileMode) error {
		n.Add(1)
		return old(path, data, perm)
	}
	t.Cleanup(func() { writeFile = old })
	return &n
}

func TestCreateVerify(t *testing.T) {
	s, clk := newStore(t)
	root := absPath(t, "work")
	tok, value := mustCreate(t, s, CreateOptions{
		Name:        "laptop-ci",
		Scope:       ScopeRun,
		Description: "CI on the laptop",
		Roots:       []string{root + string(filepath.Separator), root},
	})
	if !valueRE.MatchString(value) {
		t.Fatal("Create gave a value with a bad form")
	}
	if !strings.HasPrefix(value, Prefix+tok.ID+"_") {
		t.Fatal("the value does not contain the ID of the token")
	}
	now := clk.Now()
	want := Token{
		ID:          tok.ID,
		Name:        "laptop-ci",
		Scope:       ScopeRun,
		Description: "CI on the laptop",
		Roots:       []string{root},
		CreatedAt:   now.Truncate(time.Second),
		ExpiresAt:   now.Truncate(time.Second).Add(DefaultExpiry),
	}
	if !tokensEqual(tok, want) {
		t.Fatalf("Create = %+v, want %+v", tok, want)
	}

	clk.Advance(90 * time.Second)
	got, err := s.Verify(value)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	want.LastUsedAt = clk.Now().Truncate(time.Minute)
	if !tokensEqual(got, want) {
		t.Fatalf("Verify = %+v, want %+v", got, want)
	}
	for _, key := range []string{tok.ID, "laptop-ci"} {
		got, err := s.Get(key)
		if err != nil || !tokensEqual(got, want) {
			t.Fatalf("Get(%q) = %+v, %v; want %+v", key, got, err, want)
		}
	}
	if list := s.List(); len(list) != 1 || !tokensEqual(list[0], want) {
		t.Fatalf("List = %+v", list)
	}

	// The store keeps a copy: a change to a result changes nothing.
	got.Roots[0] = "/changed"
	if again, _ := s.Get(tok.ID); again.Roots[0] != root {
		t.Fatal("a change to the roots of a result changed the store")
	}
}

func TestCreatePersists(t *testing.T) {
	s, clk := newStore(t)
	admin, adminValue := mustCreate(t, s, CreateOptions{Name: "admin", Scope: ScopeAdmin, ExpiresIn: NoExpiry})
	read, readValue := mustCreate(t, s, CreateOptions{Name: "reader", Scope: ScopeRead, ExpiresIn: time.Hour})
	_, ephValue := mustCreate(t, s, CreateOptions{Name: "mcp-serve", Scope: ScopeRun, Ephemeral: true})

	tf, data := readTokenFile(t, s)
	if tf.Version != 1 || len(tf.Tokens) != 2 || tf.Tokens[0].Name != "admin" || tf.Tokens[1].Name != "reader" {
		t.Fatalf("the token file has %+v", tf)
	}
	for _, v := range []string{adminValue, readValue, ephValue} {
		secret := v[len(Prefix)+IDLength+1:]
		if strings.Contains(string(data), secret) {
			t.Fatal("the token file contains a secret")
		}
	}
	sum := sha256.Sum256([]byte(adminValue))
	if tf.Tokens[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatal("the token file does not have the SHA-256 hash of the value")
	}
	if strings.Contains(string(data), "mcp-serve") || strings.Contains(string(data), "ephemeral") {
		t.Fatal("the token file contains the ephemeral token")
	}

	s2 := reopen(t, s, clk)
	for _, tc := range []struct {
		value string
		want  Token
	}{{adminValue, admin}, {readValue, read}} {
		got, err := s2.Verify(tc.value)
		if err != nil {
			t.Fatalf("Verify after Open: %v", err)
		}
		tc.want.LastUsedAt = clk.Now().Truncate(time.Minute)
		if !tokensEqual(got, tc.want) {
			t.Fatalf("Verify after Open = %+v, want %+v", got, tc.want)
		}
	}
	if _, err := s2.Verify(ephValue); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the ephemeral token works after Open: %v", err)
	}
	if _, err := s2.Get("mcp-serve"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get of the ephemeral token after Open: %v", err)
	}
}

func TestRevoke(t *testing.T) {
	s, clk := newStore(t)
	a, aValue := mustCreate(t, s, CreateOptions{Name: "a", Scope: ScopeRun})
	b, bValue := mustCreate(t, s, CreateOptions{Name: "b", Scope: ScopeRead})
	_, cValue := mustCreate(t, s, CreateOptions{Name: "c", Scope: ScopeAdmin})

	// By name.
	got, err := s.Revoke("a")
	if err != nil || got.ID != a.ID {
		t.Fatalf("Revoke(a) = %+v, %v", got, err)
	}
	if _, err := s.Verify(aValue); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Verify after Revoke = %v, want ErrInvalid", err)
	}
	// By ID.
	if got, err := s.Revoke(b.ID); err != nil || got.Name != "b" {
		t.Fatalf("Revoke(ID of b) = %+v, %v", got, err)
	}
	if _, err := s.Verify(bValue); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Verify after Revoke = %v, want ErrInvalid", err)
	}
	for _, key := range []string{"a", a.ID, "b", b.ID} {
		if _, err := s.Get(key); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Get(%q) after Revoke = %v, want ErrNotFound", key, err)
		}
		if _, err := s.Revoke(key); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Revoke(%q) again = %v, want ErrNotFound", key, err)
		}
	}

	s2 := reopen(t, s, clk)
	if _, err := s2.Verify(aValue); !errors.Is(err, ErrInvalid) {
		t.Fatal("a revoked token works after Open")
	}
	if _, err := s2.Verify(cValue); err != nil {
		t.Fatalf("the other token does not work after Open: %v", err)
	}
	if names := tokenNames(s2.List()); !slices.Equal(names, []string{"c"}) {
		t.Fatalf("List after Open = %q", names)
	}

	// The name is free again.
	mustCreate(t, s, CreateOptions{Name: "a", Scope: ScopeRead})
}

func TestNotFoundText(t *testing.T) {
	s, _ := newStore(t)
	_, value := mustCreate(t, s, CreateOptions{Name: "x", Scope: ScopeRead})
	_, err := s.Get("ci-runner")
	if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), `"ci-runner"`) {
		t.Fatalf("Get(ci-runner) = %v", err)
	}
	// A token value given in place of a name does not go into the error.
	for _, key := range []string{value, value[:40], "Bad Name\n"} {
		_, err := s.Revoke(key)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("Revoke = %v, want ErrNotFound", err)
		}
		if strings.Contains(err.Error(), value[len(Prefix):len(Prefix)+IDLength]) || strings.Contains(err.Error(), "Bad") {
			t.Fatalf("the error shows the key: %v", err)
		}
	}
}

func TestVerifyErrors(t *testing.T) {
	s, _ := newStore(t)
	tok, value := mustCreate(t, s, CreateOptions{Name: "x", Scope: ScopeAdmin})

	// A known ID with another secret.
	other := testValue(tok.ID, 0x11)
	unknown := testValue("zzzzzzzzzzzzzzzz", 0x11)
	for name, v := range map[string]string{
		"wrong secret":   other,
		"unknown ID":     unknown,
		"bad form":       value[:len(value)-1],
		"empty":          "",
		"upper-case ID":  Prefix + strings.ToUpper(tok.ID) + value[len(Prefix)+IDLength:],
		"trailing space": value + " ",
	} {
		got, err := s.Verify(v)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Verify = %v, want ErrInvalid", name, err)
		}
		if got.ID != "" || got.Name != "" || got.Scope != "" {
			t.Errorf("%s: Verify gave a token with an error: %+v", name, got)
		}
		if err != nil && len(v) > 30 && strings.Contains(err.Error(), v[len(v)-20:]) {
			t.Errorf("%s: the error shows a part of the value: %v", name, err)
		}
	}
	if got, err := s.Get(tok.ID); err != nil || !got.LastUsedAt.IsZero() {
		t.Fatalf("a failed Verify recorded a use: %+v, %v", got, err)
	}
}

func TestExpiry(t *testing.T) {
	s, clk := newStore(t)
	created := clk.Now().Truncate(time.Second)
	def, defValue := mustCreate(t, s, CreateOptions{Name: "default", Scope: ScopeRun})
	hour, hourValue := mustCreate(t, s, CreateOptions{Name: "hour", Scope: ScopeRun, ExpiresIn: time.Hour})
	never, neverValue := mustCreate(t, s, CreateOptions{Name: "never", Scope: ScopeRun, ExpiresIn: NoExpiry})
	if !def.ExpiresAt.Equal(created.Add(90 * 24 * time.Hour)) {
		t.Fatalf("the default expiry time is %v", def.ExpiresAt)
	}
	if !hour.ExpiresAt.Equal(created.Add(time.Hour)) {
		t.Fatalf("the expiry time is %v", hour.ExpiresAt)
	}
	if !never.ExpiresAt.IsZero() {
		t.Fatalf("a token with NoExpiry has the expiry time %v", never.ExpiresAt)
	}

	// Just before the expiry time, the token works.
	clk.Advance(hour.ExpiresAt.Sub(clk.Now()) - time.Nanosecond)
	if _, err := s.Verify(hourValue); err != nil {
		t.Fatalf("Verify before the expiry time: %v", err)
	}
	clk.Advance(time.Nanosecond)
	got, err := s.Verify(hourValue)
	if !errors.Is(err, ErrExpired) {
		t.Fatalf("Verify at the expiry time = %v, want ErrExpired", err)
	}
	if got.ID != hour.ID || got.Name != "hour" {
		t.Fatalf("Verify with ErrExpired gave %+v, want the token", got)
	}
	if strings.Contains(err.Error(), hourValue[len(Prefix)+IDLength:]) {
		t.Fatal("the error shows the secret")
	}

	clk.Advance(DefaultExpiry)
	if _, err := s.Verify(defValue); !errors.Is(err, ErrExpired) {
		t.Fatalf("Verify after the default expiry = %v, want ErrExpired", err)
	}
	if _, err := s.Verify(neverValue); err != nil {
		t.Fatalf("Verify of a token with no expiry: %v", err)
	}

	// An expired token stays in the list until it is revoked.
	if names := tokenNames(s.List()); !slices.Equal(names, []string{"default", "hour", "never"}) {
		t.Fatalf("List = %q", names)
	}
	// The expiry time survives a new Open.
	s2 := reopen(t, s, clk)
	if _, err := s2.Verify(hourValue); !errors.Is(err, ErrExpired) {
		t.Fatalf("Verify after Open = %v, want ErrExpired", err)
	}
}

func TestCreateInvalidOptions(t *testing.T) {
	s, _ := newStore(t)
	root := absPath(t, "w")
	mustCreate(t, s, CreateOptions{Name: "taken", Scope: ScopeRead})
	for name, opts := range map[string]CreateOptions{
		"no name":         {Scope: ScopeRead},
		"bad name":        {Name: "Bad", Scope: ScopeRead},
		"dot name":        {Name: "..", Scope: ScopeRead},
		"long name":       {Name: strings.Repeat("a", 65), Scope: ScopeRead},
		"no scope":        {Name: "x"},
		"bad scope":       {Name: "x", Scope: "root"},
		"roots on admin":  {Name: "x", Scope: ScopeAdmin, Roots: []string{root}},
		"relative root":   {Name: "x", Scope: ScopeRun, Roots: []string{"w"}},
		"long text":       {Name: "x", Scope: ScopeRead, Description: strings.Repeat("d", MaxDescription+1)},
		"control text":    {Name: "x", Scope: ScopeRead, Description: "a\x1bb"},
		"negative expiry": {Name: "x", Scope: ScopeRead, ExpiresIn: -2 * time.Second},
		"short expiry":    {Name: "x", Scope: ScopeRead, ExpiresIn: time.Second - 1},
		"long expiry":     {Name: "x", Scope: ScopeRead, ExpiresIn: MaxExpiry + time.Second},
	} {
		tok, value, err := s.Create(opts)
		if !errors.Is(err, ErrInvalidOptions) {
			t.Errorf("%s: Create = %v, want ErrInvalidOptions", name, err)
		}
		if tok.ID != "" || value != "" {
			t.Errorf("%s: Create gave a token with an error", name)
		}
	}
	if names := tokenNames(s.List()); !slices.Equal(names, []string{"taken"}) {
		t.Fatalf("a refused Create added a token: %q", names)
	}
	if _, _, err := s.Create(CreateOptions{Name: "x", Scope: ScopeRead, ExpiresIn: MaxExpiry}); err != nil {
		t.Fatalf("Create with MaxExpiry: %v", err)
	}
}

func TestNameTaken(t *testing.T) {
	s, _ := newStore(t)
	tok, _ := mustCreate(t, s, CreateOptions{Name: "ci", Scope: ScopeRun})
	mustCreate(t, s, CreateOptions{Name: "eph", Scope: ScopeRun, Ephemeral: true})
	for _, opts := range []CreateOptions{
		{Name: "ci", Scope: ScopeRead},
		{Name: "ci", Scope: ScopeRead, Ephemeral: true},
		{Name: "eph", Scope: ScopeRun},
		// A name cannot be the ID of another token.
		{Name: tok.ID, Scope: ScopeRead},
	} {
		_, _, err := s.Create(opts)
		if !errors.Is(err, ErrNameTaken) {
			t.Errorf("Create(%q, ephemeral %v) = %v, want ErrNameTaken", opts.Name, opts.Ephemeral, err)
		}
	}
	if n := len(s.List()); n != 2 {
		t.Fatalf("the store has %d tokens, want 2", n)
	}
}

func TestEphemeral(t *testing.T) {
	s, clk := newStore(t)
	writes := countWrites(t)
	tok, value := mustCreate(t, s, CreateOptions{Name: "mcp-serve-1", Scope: ScopeRun, Ephemeral: true})
	if !tok.Ephemeral {
		t.Fatal("the token is not ephemeral")
	}
	clk.Advance(5 * time.Minute)
	got, err := s.Verify(value)
	if err != nil || !got.Ephemeral || got.LastUsedAt.IsZero() {
		t.Fatalf("Verify = %+v, %v", got, err)
	}
	if _, err := os.Stat(s.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an ephemeral token made the token file: %v", err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Revoke("mcp-serve-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(value); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Verify after Revoke = %v", err)
	}
	if n := writes.Load(); n != 0 {
		t.Fatalf("the ephemeral token wrote the file %d times", n)
	}
}

func TestMemoryStore(t *testing.T) {
	s, err := Open("", nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Path() != "" {
		t.Fatal("Path is not empty")
	}
	writes := countWrites(t)
	tok, value := mustCreate(t, s, CreateOptions{Name: "x", Scope: ScopeAdmin})
	if tok.Ephemeral {
		t.Fatal("the token is ephemeral without the option")
	}
	if _, err := s.Verify(value); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Revoke(tok.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 0 {
		t.Fatal("a store with no path wrote a file")
	}
}

func TestLimit(t *testing.T) {
	s, clk := newStore(t)
	// One token that expires in an hour, in the file.
	mustCreate(t, s, CreateOptions{Name: "short", Scope: ScopeRead, ExpiresIn: time.Hour})
	for i := 1; i < MaxTokens; i++ {
		mustCreate(t, s, CreateOptions{Name: fmt.Sprintf("t%04d", i), Scope: ScopeRead, ExpiresIn: NoExpiry, Ephemeral: true})
	}
	for _, eph := range []bool{false, true} {
		_, _, err := s.Create(CreateOptions{Name: "extra", Scope: ScopeRead, Ephemeral: eph})
		if !errors.Is(err, ErrLimit) {
			t.Fatalf("Create in a full store (ephemeral %v) = %v, want ErrLimit", eph, err)
		}
	}
	if _, err := s.Get("short"); err != nil {
		t.Fatalf("a refused Create removed a token that did not expire: %v", err)
	}

	// When a token expired, Create removes it to make space.
	clk.Advance(2 * time.Hour)
	if _, _, err := s.Create(CreateOptions{Name: "extra", Scope: ScopeRead, Ephemeral: true}); err != nil {
		t.Fatalf("Create after a token expired: %v", err)
	}
	if _, err := s.Get("short"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get of the expired token = %v, want ErrNotFound", err)
	}
	if n := len(s.List()); n != MaxTokens {
		t.Fatalf("the store has %d tokens, want %d", n, MaxTokens)
	}
	// The file does not have the expired token any more.
	if tf, _ := readTokenFile(t, s); len(tf.Tokens) != 0 {
		t.Fatalf("the token file has %d tokens, want 0", len(tf.Tokens))
	}
	if _, _, err := s.Create(CreateOptions{Name: "more", Scope: ScopeRead}); !errors.Is(err, ErrLimit) {
		t.Fatalf("Create in a full store = %v, want ErrLimit", err)
	}
}

func TestFileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix file modes")
	}
	s, _ := newStore(t)
	mustCreate(t, s, CreateOptions{Name: "x", Scope: ScopeRead})
	fi, err := os.Stat(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("the token file has mode %o, want 600", fi.Mode().Perm())
	}
	di, err := os.Stat(filepath.Dir(s.Path()))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("the new folder has mode %o, want 700", di.Mode().Perm())
	}

	// A file that other users can read gets mode 0600 at the next write.
	if err := os.Chmod(s.Path(), 0o644); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, s, CreateOptions{Name: "y", Scope: ScopeRead})
	if fi, _ := os.Stat(s.Path()); fi.Mode().Perm() != 0o600 {
		t.Fatalf("the token file has mode %o after a write, want 600", fi.Mode().Perm())
	}
}

func TestAtomicWrite(t *testing.T) {
	s, _ := newStore(t)
	mustCreate(t, s, CreateOptions{Name: "first", Scope: ScopeRead})
	before, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	// A second name for the old file. An atomic write replaces the
	// folder entry, so the old file keeps its content.
	link := filepath.Join(t.TempDir(), "old.json")
	if err := os.Link(s.Path(), link); err != nil {
		t.Skipf("no hard links here: %v", err)
	}
	mustCreate(t, s, CreateOptions{Name: "second", Scope: ScopeRead})
	old, err := os.ReadFile(link)
	if err != nil {
		t.Fatal(err)
	}
	if string(old) != string(before) {
		t.Fatal("the write changed the old file in place")
	}
	if tf, _ := readTokenFile(t, s); len(tf.Tokens) != 2 {
		t.Fatalf("the new file has %d tokens, want 2", len(tf.Tokens))
	}
	entries, err := os.ReadDir(filepath.Dir(s.Path()))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "tokens.json" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("the folder has %q, want only tokens.json", names)
	}
}

func TestAtomicWriteFailure(t *testing.T) {
	s, _ := newStore(t)
	_, value := mustCreate(t, s, CreateOptions{Name: "first", Scope: ScopeRead})
	// Put a folder that is not empty in place of the file, so that the
	// rename of the real write fails after the temporary file is full.
	if err := os.Remove(s.Path()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.Path(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Path(), "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Create(CreateOptions{Name: "second", Scope: ScopeRead}); err == nil {
		t.Fatal("Create gave no error when the rename failed")
	}
	if _, err := s.Get("second"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a Create that failed added the token: %v", err)
	}
	if _, err := s.Verify(value); err != nil {
		t.Fatalf("the old token after a failed write: %v", err)
	}
	// The failed write removed its temporary file.
	entries, err := os.ReadDir(filepath.Dir(s.Path()))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "tokens.json" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("the folder has %q after a failed write, want only tokens.json", names)
	}
}

func TestWriteFailure(t *testing.T) {
	s, clk := newStore(t)
	keep, keepValue := mustCreate(t, s, CreateOptions{Name: "keep", Scope: ScopeRead})
	_, goneValue := mustCreate(t, s, CreateOptions{Name: "gone", Scope: ScopeRun})
	before, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	old := writeFile
	t.Cleanup(func() { writeFile = old })
	writeFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }

	// A Create that cannot write makes no token.
	if _, _, err := s.Create(CreateOptions{Name: "new", Scope: ScopeRead}); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Create with a failed write = %v", err)
	}
	if _, err := s.Get("new"); !errors.Is(err, ErrNotFound) {
		t.Fatal("a Create that failed added the token")
	}

	// A Revoke that cannot write still stops the token at once.
	got, err := s.Revoke("gone")
	if err == nil || got.Name != "gone" {
		t.Fatalf("Revoke with a failed write = %+v, %v", got, err)
	}
	if _, err := s.Verify(goneValue); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Verify after a Revoke that failed to write = %v, want ErrInvalid", err)
	}
	if err := s.Flush(); err == nil {
		t.Fatal("Flush with a failed write gave no error")
	}
	if now, _ := os.ReadFile(s.Path()); string(now) != string(before) {
		t.Fatal("a failed write changed the token file")
	}

	// When the disk works again, the next write has the revocation.
	writeFile = old
	if _, err := s.Verify(keepValue); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	s2 := reopen(t, s, clk)
	if _, err := s2.Verify(goneValue); !errors.Is(err, ErrInvalid) {
		t.Fatal("the revoked token works after Flush and Open")
	}
	if got, err := s2.Verify(keepValue); err != nil || got.ID != keep.ID {
		t.Fatalf("the other token after Open: %+v, %v", got, err)
	}
	if _, _, err := s.Create(CreateOptions{Name: "new", Scope: ScopeRead}); err != nil {
		t.Fatalf("Create after the disk works again: %v", err)
	}
}

func TestLastUsedWrites(t *testing.T) {
	s, clk := newStore(t)
	_, value := mustCreate(t, s, CreateOptions{Name: "x", Scope: ScopeRun})
	writes := countWrites(t)

	// Uses in the minute of the Create change only the memory.
	for range 10 {
		if _, err := s.Verify(value); err != nil {
			t.Fatal(err)
		}
	}
	if n := writes.Load(); n != 0 {
		t.Fatalf("Verify wrote the file %d times in the first minute", n)
	}
	// After a minute, the next use writes the file once.
	clk.Advance(time.Minute)
	for range 10 {
		if _, err := s.Verify(value); err != nil {
			t.Fatal(err)
		}
	}
	if n := writes.Load(); n != 1 {
		t.Fatalf("Verify wrote the file %d times, want 1", n)
	}
	tf, _ := readTokenFile(t, s)
	if want := clk.Now().Truncate(time.Minute); !tf.Tokens[0].LastUsedAt.Equal(want) {
		t.Fatalf("the file has the last use %v, want %v", tf.Tokens[0].LastUsedAt, want)
	}
	// Uses in the same minute do not write again.
	clk.Advance(20 * time.Second)
	if _, err := s.Verify(value); err != nil {
		t.Fatal(err)
	}
	if n := writes.Load(); n != 1 {
		t.Fatalf("Verify wrote the file %d times, want 1", n)
	}
	// A use in a new minute that is less than a minute after the last
	// write waits for Flush.
	clk.Advance(30 * time.Second)
	got, err := s.Verify(value)
	if err != nil {
		t.Fatal(err)
	}
	if n := writes.Load(); n != 1 {
		t.Fatalf("Verify wrote the file %d times less than a minute after the last write", n)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if n := writes.Load(); n != 2 {
		t.Fatalf("Flush did not write the file: %d writes", n)
	}
	tf, _ = readTokenFile(t, s)
	if !tf.Tokens[0].LastUsedAt.Equal(got.LastUsedAt) {
		t.Fatalf("the file has the last use %v, want %v", tf.Tokens[0].LastUsedAt, got.LastUsedAt)
	}
	// Flush with no change does not write.
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if n := writes.Load(); n != 2 {
		t.Fatalf("Flush with no change wrote the file: %d writes", n)
	}
}

func TestConcurrentVerify(t *testing.T) {
	s, clk := newStore(t)
	stable, stableValue := mustCreate(t, s, CreateOptions{Name: "stable", Scope: ScopeRun})
	_, ephValue := mustCreate(t, s, CreateOptions{Name: "eph", Scope: ScopeRead, Ephemeral: true})

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 300 {
				v := stableValue
				if i%2 == 1 {
					v = ephValue
				}
				if _, err := s.Verify(v); err != nil {
					t.Errorf("goroutine %d: Verify: %v", g, err)
					return
				}
				if i%25 == 0 {
					clk.Advance(20 * time.Second)
					_ = s.List()
					if _, err := s.Get("stable"); err != nil {
						t.Errorf("goroutine %d: Get: %v", g, err)
						return
					}
				}
				if _, err := s.Verify(testValue(stable.ID, byte(i))); !errors.Is(err, ErrInvalid) {
					t.Errorf("goroutine %d: Verify of a wrong secret = %v", g, err)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 20 {
			name := fmt.Sprintf("tmp-%d", i)
			_, v, err := s.Create(CreateOptions{Name: name, Scope: ScopeRead, Ephemeral: i%2 == 0})
			if err != nil {
				t.Errorf("Create: %v", err)
				return
			}
			if _, err := s.Verify(v); err != nil {
				t.Errorf("Verify of a new token: %v", err)
				return
			}
			if _, err := s.Revoke(name); err != nil {
				t.Errorf("Revoke: %v", err)
				return
			}
			// The revocation works at once.
			if _, err := s.Verify(v); !errors.Is(err, ErrInvalid) {
				t.Errorf("Verify after Revoke = %v, want ErrInvalid", err)
				return
			}
		}
	}()
	wg.Wait()

	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	s2 := reopen(t, s, clk)
	if names := tokenNames(s2.List()); !slices.Equal(names, []string{"stable"}) {
		t.Fatalf("List after Open = %q", names)
	}
	got, err := s2.Get("stable")
	if err != nil || got.LastUsedAt.IsZero() {
		t.Fatalf("the last use is not in the file: %+v, %v", got, err)
	}
}

func TestOpenEmptyFiles(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"empty":       "",
		"spaces":      " \n\t\n",
		"no tokens":   `{"version":1,"tokens":[]}`,
		"null tokens": `{"version":1,"tokens":null}`,
	} {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Open(path, nil)
		if err != nil {
			t.Errorf("%s: Open: %v", name, err)
			continue
		}
		if n := len(s.List()); n != 0 {
			t.Errorf("%s: the store has %d tokens", name, n)
		}
	}
}

func TestOpenRefusesBadFiles(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	rec := func(fields string) string {
		return `{"version":1,"tokens":[{"id":"abcdefghijklmnop","name":"ci","scope":"run","created_at":"2026-01-02T03:04:05Z","sha256":"` + hash + `"` + fields + `}]}`
	}
	two := func(a, b string) string {
		return `{"version":1,"tokens":[` +
			`{"id":"abcdefghijklmnop","name":"` + a + `","scope":"run","created_at":"2026-01-02T03:04:05Z","sha256":"` + hash + `"},` +
			`{"id":"` + b + `","name":"b","scope":"run","created_at":"2026-01-02T03:04:05Z","sha256":"` + hash + `"}]}`
	}
	// The record with no change is valid.
	dir := t.TempDir()
	good := filepath.Join(dir, "good.json")
	if err := os.WriteFile(good, []byte(rec("")), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(good, nil); err != nil || len(s.List()) != 1 {
		t.Fatalf("Open of a good file: %v", err)
	}

	root := absPath(t, "w")
	rootJSON, _ := json.Marshal(root)
	notClean, _ := json.Marshal(root + string(filepath.Separator) + ".")
	bad := map[string]string{
		"not JSON":        "{",
		"array":           "[]",
		"trailing data":   rec("") + " {}",
		"version 2":       `{"version":2,"tokens":[]}`,
		"no version":      `{"tokens":[]}`,
		"unknown field":   `{"version":1,"tokens":[],"extra":1}`,
		"unknown in rec":  rec(`,"ephemeral":true`),
		"value in record": rec(`,"value":"sandpit_x"`),
		"bad ID":          strings.Replace(rec(""), "abcdefghijklmnop", "ABCDEFGHIJKLMNOP", 1),
		"short ID":        strings.Replace(rec(""), "abcdefghijklmnop", "abcdefghijklmno", 1),
		"bad name":        strings.Replace(rec(""), `"ci"`, `"CI"`, 1),
		"bad scope":       strings.Replace(rec(""), `"run"`, `"root"`, 1),
		"no created_at":   strings.Replace(rec(""), `"created_at":"2026-01-02T03:04:05Z",`, "", 1),
		"bad time":        strings.Replace(rec(""), "2026-01-02T03:04:05Z", "yesterday", 1),
		"upper hash":      strings.Replace(rec(""), hash, strings.ToUpper(hash), 1),
		"short hash":      strings.Replace(rec(""), hash, hash[:62], 1),
		"no hash":         strings.Replace(rec(""), hash, "", 1),
		"bad description": rec(`,"description":"a\u001bb"`),
		"roots on admin":  strings.Replace(rec(`,"roots":[`+string(rootJSON)+`]`), `"run"`, `"admin"`, 1),
		"relative root":   rec(`,"roots":["w"]`),
		"root not clean":  rec(`,"roots":[` + string(notClean) + `]`),
		"root two times":  rec(`,"roots":[` + string(rootJSON) + `,` + string(rootJSON) + `]`),
		"same ID":         two("a", "abcdefghijklmnop"),
		"same name":       two("b", "qrstuvwxyz234567"),
		"name is an ID":   two("qrstuvwxyz234567", "qrstuvwxyz234567"),
	}
	for name, content := range bad {
		path := filepath.Join(dir, "bad.json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Open(path, nil)
		if err == nil {
			t.Errorf("%s: Open accepted the file", name)
			continue
		}
		if !strings.Contains(err.Error(), path) {
			t.Errorf("%s: the error does not name the file: %v", name, err)
		}
	}
}

func TestOpenRefusesNameThatIsAnotherID(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	content := `{"version":1,"tokens":[` +
		`{"id":"abcdefghijklmnop","name":"qrstuvwxyz234567","scope":"run","created_at":"2026-01-02T03:04:05Z","sha256":"` + hash + `"},` +
		`{"id":"qrstuvwxyz234567","name":"other","scope":"run","created_at":"2026-01-02T03:04:05Z","sha256":"` + hash + `"}]}`
	path := filepath.Join(t.TempDir(), "tokens.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, nil); err == nil || !strings.Contains(err.Error(), "ID of another token") {
		t.Fatalf("Open = %v, want an error about a name that is an ID", err)
	}
	// A name that is its own ID is not ambiguous.
	content = strings.Replace(content, `"name":"other"`, `"name":"qrstuvwxyz234568"`, 1)
	content = strings.Replace(content, `"name":"qrstuvwxyz234567"`, `"name":"abcdefghijklmnop"`, 1)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, nil); err != nil {
		t.Fatalf("Open of a file with a name that is its own ID: %v", err)
	}
}

func TestOpenRefusesUnsafeFiles(t *testing.T) {
	dir := t.TempDir()
	// A folder in place of the file.
	folder := filepath.Join(dir, "folder.json")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(folder, nil); err == nil {
		t.Error("Open accepted a folder")
	}
	// A file that is too large.
	large := filepath.Join(dir, "large.json")
	if err := os.WriteFile(large, []byte(strings.Repeat(" ", MaxFileSize+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(large, nil); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("Open of a large file = %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	// A file that other users can change.
	for _, mode := range []os.FileMode{0o620, 0o602, 0o666} {
		path := filepath.Join(dir, fmt.Sprintf("mode-%o.json", mode))
		if err := os.WriteFile(path, []byte(`{"version":1,"tokens":[]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(path, nil); err == nil || !strings.Contains(err.Error(), "0600") {
			t.Errorf("Open of a file with mode %o = %v", mode, err)
		}
	}
}

func TestFileRoundTrip(t *testing.T) {
	s, clk := newStore(t)
	root := absPath(t, "w")
	mustCreate(t, s, CreateOptions{Name: "a", Scope: ScopeRun, Description: "Größe", Roots: []string{root}})
	mustCreate(t, s, CreateOptions{Name: "b", Scope: ScopeAdmin, ExpiresIn: NoExpiry})
	_, v := mustCreate(t, s, CreateOptions{Name: "c", Scope: ScopeRead, ExpiresIn: 10 * time.Minute})
	clk.Advance(2 * time.Minute)
	if _, err := s.Verify(v); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	s2 := reopen(t, s, clk)
	a, b := s.List(), s2.List()
	if len(a) != len(b) {
		t.Fatalf("List after Open has %d tokens, want %d", len(b), len(a))
	}
	for i := range a {
		if !tokensEqual(a[i], b[i]) {
			t.Errorf("token %d after Open = %+v, want %+v", i, b[i], a[i])
		}
	}
}

// tokensEqual tells if a and b have the same fields.
func tokensEqual(a, b Token) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Scope == b.Scope && a.Description == b.Description &&
		slices.Equal(a.Roots, b.Roots) && a.Ephemeral == b.Ephemeral && a.CreatedAt.Equal(b.CreatedAt) &&
		a.ExpiresAt.Equal(b.ExpiresAt) && a.LastUsedAt.Equal(b.LastUsedAt)
}

// tokenNames returns the names of list.
func tokenNames(list []Token) []string {
	var out []string
	for _, t := range list {
		out = append(out, t.Name)
	}
	return out
}
