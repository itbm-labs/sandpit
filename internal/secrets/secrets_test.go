package secrets

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

func TestValidName(t *testing.T) {
	tests := []struct {
		in   string
		want bool
	}{
		{"a", true},
		{"global", true},
		{"my-sandbox.dev_1", true},
		{"0abc", true},
		{strings.Repeat("a", 128), true},
		{strings.Repeat("a", 129), false},
		{"", false},
		{"-abc", false},
		{".abc", false},
		{"_abc", false},
		{"a/b", false},
		{"a b", false},
		{"ä", false},
		{"a:b", false},
		{"a\x00", false},
	}
	for _, tt := range tests {
		if got := ValidName(tt.in); got != tt.want {
			t.Errorf("ValidName(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

// testStore runs the common behaviour checks on a store.
func testStore(t *testing.T, s Store) {
	t.Helper()
	if _, err := s.Get(ScopeGlobal, "anthropic"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get missing: err = %v, want ErrNotFound", err)
	}
	if err := s.Set(ScopeGlobal, "anthropic", []byte("sk-ant-real-1")); err != nil {
		t.Fatal(err)
	}
	v, err := s.Get(ScopeGlobal, "anthropic")
	if err != nil || string(v) != "sk-ant-real-1" {
		t.Fatalf("Get = %q, %v", v, err)
	}
	// The returned slice is a copy.
	v[0] = 'X'
	v, _ = s.Get(ScopeGlobal, "anthropic")
	if string(v) != "sk-ant-real-1" {
		t.Fatalf("Get after change of the returned slice = %q", v)
	}
	// A new value replaces the cached value at once.
	if err := s.Set(ScopeGlobal, "anthropic", []byte("sk-ant-real-2")); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.Get(ScopeGlobal, "anthropic"); string(v) != "sk-ant-real-2" {
		t.Fatalf("Get after Set = %q", v)
	}
	if err := s.Set("my-sandbox", "github", []byte("ghp_x")); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(ScopeSystem, "ca-key", []byte("pem")); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Scope+"/"+e.Name)
		if e.UpdatedAt.IsZero() {
			t.Errorf("entry %s/%s has no time", e.Scope, e.Name)
		}
	}
	if got, want := strings.Join(names, ","), "global/anthropic,my-sandbox/github"; got != want {
		t.Fatalf("List = %s, want %s", got, want)
	}
	if v, err := s.Get(ScopeSystem, "ca-key"); err != nil || string(v) != "pem" {
		t.Fatalf("Get system = %q, %v", v, err)
	}
	if err := s.Delete(ScopeGlobal, "anthropic"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ScopeGlobal, "anthropic"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete: err = %v", err)
	}
	if err := s.Delete(ScopeGlobal, "anthropic"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Delete: err = %v", err)
	}
	// Bad input.
	if err := s.Set("bad scope", "x", []byte("v")); err == nil {
		t.Error("Set with a bad scope: no error")
	}
	if err := s.Set(ScopeGlobal, "", []byte("v")); err == nil {
		t.Error("Set with an empty name: no error")
	}
	if err := s.Set(ScopeGlobal, "x", nil); err == nil {
		t.Error("Set with an empty value: no error")
	}
	if err := s.Set(ScopeGlobal, "x", make([]byte, MaxValueSize+1)); err == nil {
		t.Error("Set with a large value: no error")
	}
	if _, err := s.Get("../etc", "x"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("Get with a bad scope: err = %v", err)
	}
}

func TestMemoryStore(t *testing.T) {
	s := NewMemory()
	if s.Backend() != BackendMemory {
		t.Fatalf("Backend = %q", s.Backend())
	}
	testStore(t, s)
}

func TestFileStorePlain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "sandpit")
	path := filepath.Join(dir, "secrets.json")
	idxPath := filepath.Join(dir, "secrets-index.json")
	idx, err := loadIndex(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	s, err := openFileStore(path, idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Backend() != BackendFile {
		t.Fatalf("Backend = %q", s.Backend())
	}
	testStore(t, s)

	checkMode(t, path, 0o600)
	checkMode(t, idxPath, 0o600)
	checkMode(t, dir, 0o700)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("ghp_x")) {
		t.Error("the file has the plain value; want base64")
	}
	var f secretFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString([]byte("ghp_x")))) {
		t.Error("the file does not have the base64 value")
	}
	checkIndexHasNoValues(t, idxPath, "ghp_x", "pem")

	// Open again: the values are still there.
	idx2, err := loadIndex(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := openFileStore(path, idx2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := s2.Get("my-sandbox", "github"); err != nil || string(v) != "ghp_x" {
		t.Fatalf("Get after reopen = %q, %v", v, err)
	}
	list, _ := s2.List()
	if len(list) != 1 || list[0].Name != "github" {
		t.Fatalf("List after reopen = %+v", list)
	}
	// No temporary files stay in the folder.
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("temporary file %s stays", e.Name())
		}
	}
}

func checkMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Errorf("mode of %s = %o, want %o", path, got, want)
	}
}

func checkIndexHasNoValues(t *testing.T, idxPath string, values ...string) {
	t.Helper()
	raw, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range values {
		if bytes.Contains(raw, []byte(v)) || bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString([]byte(v)))) {
			t.Errorf("the index has the value %q", v)
		}
	}
	var f indexFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if f.Version != indexVersion {
		t.Errorf("index version = %d", f.Version)
	}
}

// fakeCrypter is a reversible transform, to test the encrypted file path
// with no systemd-creds.
type fakeCrypter struct {
	fail bool
	n    int
	mu   sync.Mutex
}

const fakePrefix = "FAKE-ENC:"

func (c *fakeCrypter) mode() string { return "fake" }

func (c *fakeCrypter) encrypt(p []byte) ([]byte, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	if c.fail {
		return nil, errors.New("fake failure")
	}
	return []byte(fakePrefix + base64.StdEncoding.EncodeToString(xor(p))), nil
}

func (c *fakeCrypter) decrypt(p []byte) ([]byte, error) {
	if c.fail {
		return nil, errors.New("fake failure")
	}
	rest, ok := bytes.CutPrefix(p, []byte(fakePrefix))
	if !ok {
		return nil, errors.New("not fake data")
	}
	b, err := base64.StdEncoding.DecodeString(string(rest))
	if err != nil {
		return nil, err
	}
	return xor(b), nil
}

func xor(p []byte) []byte {
	out := make([]byte, len(p))
	for i, c := range p {
		out[i] = c ^ 0x5a
	}
	return out
}

func TestFileStoreEncryptedFake(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.json")
	idxPath := filepath.Join(dir, "secrets-index.json")

	// Start with a plain file.
	s, err := openFileStore(path, newIndex(idxPath), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set(ScopeGlobal, "openai", []byte("sk-real-openai")); err != nil {
		t.Fatal(err)
	}

	// Open with a crypter: the plain file is encrypted at once.
	c := &fakeCrypter{}
	s2, err := openFileStore(path, newIndex(idxPath), []crypter{c})
	if err != nil {
		t.Fatal(err)
	}
	if s2.Backend() != BackendFileSDCreds {
		t.Fatalf("Backend = %q", s2.Backend())
	}
	raw, _ := os.ReadFile(path)
	if !bytes.HasPrefix(raw, []byte(fakePrefix)) {
		t.Fatal("the plain file was not encrypted")
	}
	if v, err := s2.Get(ScopeGlobal, "openai"); err != nil || string(v) != "sk-real-openai" {
		t.Fatalf("Get = %q, %v", v, err)
	}
	if err := s2.Delete(ScopeGlobal, "openai"); err != nil {
		t.Fatal(err)
	}
	testStore(t, s2)
	checkMode(t, path, 0o600)

	// With no crypter, an encrypted file is an error.
	_, err = openFileStore(path, newIndex(idxPath), nil)
	if !errors.Is(err, errNoCrypter) {
		t.Fatalf("open with no crypter: err = %v", err)
	}
	// A crypter that fails gives an error too, and the file stays.
	_, err = openFileStore(path, newIndex(idxPath), []crypter{&fakeCrypter{fail: true}})
	if !errors.Is(err, errNoCrypter) {
		t.Fatalf("open with a failing crypter: err = %v", err)
	}
	raw2, _ := os.ReadFile(path)
	if !bytes.Equal(raw, raw2) && !bytes.HasPrefix(raw2, []byte(fakePrefix)) {
		t.Fatal("the file changed after a failed open")
	}
}

func TestFileStoreSystemdCreds(t *testing.T) {
	crypters := findCrypters()
	if len(crypters) == 0 {
		t.Skip("systemd-creds is not available or does not work for this user")
	}
	t.Logf("systemd-creds mode: %s", crypters[0].mode())
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.json")
	idxPath := filepath.Join(dir, "secrets-index.json")
	s, err := openFileStore(path, newIndex(idxPath), crypters)
	if err != nil {
		t.Fatal(err)
	}
	if s.Backend() != BackendFileSDCreds {
		t.Fatalf("Backend = %q", s.Backend())
	}
	const value = "sk-ant-api03-very-secret-value"
	if err := s.Set(ScopeGlobal, "anthropic", []byte(value)); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(value)) || bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString([]byte(value)))) {
		t.Fatal("the encrypted file has the value")
	}
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		t.Fatal("the file is plain JSON")
	}
	checkMode(t, path, 0o600)
	checkIndexHasNoValues(t, idxPath, value)

	s2, err := openFileStore(path, newIndex(idxPath), findCrypters())
	if err != nil {
		t.Fatal(err)
	}
	if v, err := s2.Get(ScopeGlobal, "anthropic"); err != nil || string(v) != value {
		t.Fatalf("Get after reopen = %q, %v", v, err)
	}
}

// TestFindCryptersFake checks the systemd-creds command lines with a fake
// program: the user mode fails and the host key mode works.
func TestFindCryptersFake(t *testing.T) {
	skipNoShell(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "systemd-creds")
	body := `#!/bin/sh
for a in "$@"; do
  case "$a" in
    --user) echo "unrecognized option '--user'" >&2; exit 1;;
  esac
done
case "$1" in
  encrypt) [ "$2" = "--name=sandpit-secrets" ] || exit 3; printf 'ENC:'; base64 -w0;;
  decrypt) [ "$2" = "--name=sandpit-secrets" ] || exit 3; [ "$3" = "--newline=no" ] || exit 4; cut -c5- | base64 -d;;
  *) exit 2;;
esac
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	old := sdCredsPath
	sdCredsPath = func() string { return script }
	t.Cleanup(func() { sdCredsPath = old })

	cs := findCrypters()
	if len(cs) != 1 || cs[0].mode() != "systemd-creds" {
		t.Fatalf("findCrypters = %v", cs)
	}
	path := filepath.Join(dir, "secrets.json")
	s, err := openFileStore(path, newIndex(""), cs)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set(ScopeGlobal, "groq", []byte("gsk_real")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !bytes.HasPrefix(raw, []byte("ENC:")) {
		t.Fatalf("file does not start with ENC:")
	}
	s2, err := openFileStore(path, newIndex(""), cs)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := s2.Get(ScopeGlobal, "groq"); err != nil || string(v) != "gsk_real" {
		t.Fatalf("Get = %q, %v", v, err)
	}
}

func TestFindCryptersTimeout(t *testing.T) {
	skipNoShell(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "systemd-creds")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldPath, oldTimeout := sdCredsPath, sdCredsTimeout
	sdCredsPath = func() string { return script }
	sdCredsTimeout = 200 * time.Millisecond
	t.Cleanup(func() { sdCredsPath, sdCredsTimeout = oldPath, oldTimeout })
	start := time.Now()
	if cs := findCrypters(); len(cs) != 0 {
		t.Fatalf("findCrypters = %v, want none", cs)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("findCrypters took %s", d)
	}
}

func TestFileStoreFixesMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix file modes")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"secrets":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openFileStore(path, newIndex(""), nil); err != nil {
		t.Fatal(err)
	}
	checkMode(t, path, 0o600)
}

// TestOpenKeepsIndex checks that an open with no change does not write the
// index: the daemon must start with a full disk.
func TestOpenKeepsIndex(t *testing.T) {
	dir := t.TempDir()
	path, idxPath := filepath.Join(dir, "secrets.json"), filepath.Join(dir, "secrets-index.json")
	open := func() *store {
		t.Helper()
		idx, err := loadIndex(idxPath)
		if err != nil {
			t.Fatal(err)
		}
		s, err := openFileStore(path, idx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if err := open().Set(ScopeGlobal, "a", []byte("v")); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	open()
	if after, err := os.ReadFile(idxPath); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the open changed the index from %s to %s (%v)", before, after, err)
	}
}

func TestFileStoreCorrupt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.json")
	secret := "sk-ant-should-not-show"
	if err := os.WriteFile(path, []byte(`{"version":1,"secrets":[{"scope":"global","name":"x","value":"`+secret+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := openFileStore(path, newIndex(""), nil)
	if err == nil {
		t.Fatal("no error for a corrupt file")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "sk-") {
		t.Fatalf("error shows file content: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"version":7,"secrets":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openFileStore(path, newIndex(""), nil); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("unknown version: err = %v", err)
	}
}

func TestIndexSync(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.json")
	idxPath := filepath.Join(dir, "secrets-index.json")
	s, err := openFileStore(path, newIndex(idxPath), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"b", "a", "c"} {
		if err := s.Set(ScopeGlobal, n, []byte("v-"+n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Delete(ScopeGlobal, "b"); err != nil {
		t.Fatal(err)
	}
	idx, err := loadIndex(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	if idx.recordedBackend() != BackendFile {
		t.Errorf("recorded backend = %q", idx.recordedBackend())
	}
	var got []string
	for _, e := range idx.list() {
		got = append(got, e.Name)
	}
	if strings.Join(got, ",") != "a,c" {
		t.Fatalf("index = %v", got)
	}

	// A stale index is fixed from the file at open.
	if err := os.WriteFile(idxPath, []byte(`{"version":1,"backend":"file","entries":[{"scope":"global","name":"zzz","updated_at":"2020-01-01T00:00:00Z"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	idx2, err := loadIndex(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := openFileStore(path, idx2, nil)
	if err != nil {
		t.Fatal(err)
	}
	list, _ := s2.List()
	got = got[:0]
	for _, e := range list {
		got = append(got, e.Name)
	}
	if strings.Join(got, ",") != "a,c" {
		t.Fatalf("List after stale index = %v", got)
	}
	checkMode(t, idxPath, 0o600)
}

func TestKeychainStoreMock(t *testing.T) {
	fakeKeyring(t)
	idxPath := filepath.Join(t.TempDir(), "secrets-index.json")
	s := newKeychainStore(newIndex(idxPath))
	if s.Backend() != BackendKeychain {
		t.Fatalf("Backend = %q", s.Backend())
	}
	testStore(t, s)
	// The keychain item has the right service and user.
	if v, err := keyringGet("sandpit", "my-sandbox/github"); err != nil || v != "ghp_x" {
		t.Fatalf("keyring item = %q, %v", v, err)
	}
	// Binary values go in as base64.
	bin := []byte{0xff, 0x00, 0x01, 'a'}
	if err := s.Set(ScopeGlobal, "bin", bin); err != nil {
		t.Fatal(err)
	}
	if raw, _ := keyringGet("sandpit", "global/bin"); !strings.HasPrefix(raw, b64Prefix) {
		t.Fatalf("binary item = %q", raw)
	}
	s2 := newKeychainStore(newIndex(idxPath))
	if v, err := s2.Get(ScopeGlobal, "bin"); err != nil || !bytes.Equal(v, bin) {
		t.Fatalf("binary Get = %v, %v", v, err)
	}
	// A text value that starts with the prefix keeps its form.
	tricky := []byte(b64Prefix + "abc")
	if err := s.Set(ScopeGlobal, "tricky", tricky); err != nil {
		t.Fatal(err)
	}
	if v, err := s2.Get(ScopeGlobal, "tricky"); err != nil || !bytes.Equal(v, tricky) {
		t.Fatalf("tricky Get = %q, %v", v, err)
	}
	idx, err := loadIndex(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	if idx.recordedBackend() != BackendKeychain {
		t.Errorf("recorded backend = %q", idx.recordedBackend())
	}
	checkIndexHasNoValues(t, idxPath, "ghp_x", "pem")

	// Errors from the keychain are not cached.
	fakeKeyringErr(t, errors.New("bus gone"))
	s3 := newKeychainStore(newIndex(""))
	if _, err := s3.Get(ScopeGlobal, "x"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Get with a failing keychain: err = %v", err)
	}
	fakeKeyring(t)
	if _, err := s3.Get(ScopeGlobal, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after recovery: err = %v", err)
	}
}

func TestKeychainNegativeCacheExpires(t *testing.T) {
	fakeKeyring(t)
	s := newKeychainStore(newIndex(""))
	now := time.Now()
	s.now = func() time.Time { return now }
	if _, err := s.Get(ScopeGlobal, "late"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	// Another program adds the item.
	if err := keyringSet("sandpit", "global/late", "v"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ScopeGlobal, "late"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("negative entry not used: %v", err)
	}
	now = now.Add(keychainNegativeTTL + time.Second)
	if v, err := s.Get(ScopeGlobal, "late"); err != nil || string(v) != "v" {
		t.Fatalf("Get after TTL = %q, %v", v, err)
	}
}

func withProbes(t *testing.T, keychainErr error, crypters []crypter) {
	t.Helper()
	oldP, oldF, oldW := probeKeychainFn, findCryptersFn, probeWriteFn
	probeKeychainFn = func() error { return keychainErr }
	probeWriteFn = func() error { return nil }
	findCryptersFn = func() []crypter { return crypters }
	t.Cleanup(func() { probeKeychainFn, findCryptersFn, probeWriteFn = oldP, oldF, oldW })
}

func TestOpenChoice(t *testing.T) {
	fakeKeyring(t)
	noKeychain := errors.New("no Secret Service")

	t.Run("no keychain gives file", func(t *testing.T) {
		withProbes(t, noKeychain, nil)
		dir := t.TempDir()
		s, err := Open(Options{FilePath: filepath.Join(dir, "s.json"), IndexPath: filepath.Join(dir, "i.json")})
		if err != nil {
			t.Fatal(err)
		}
		if s.Backend() != BackendFile {
			t.Fatalf("Backend = %q", s.Backend())
		}
	})
	t.Run("no keychain with systemd-creds", func(t *testing.T) {
		withProbes(t, noKeychain, []crypter{&fakeCrypter{}})
		dir := t.TempDir()
		s, err := Open(Options{FilePath: filepath.Join(dir, "s.json"), IndexPath: filepath.Join(dir, "i.json"), Backend: "auto"})
		if err != nil {
			t.Fatal(err)
		}
		if s.Backend() != BackendFileSDCreds {
			t.Fatalf("Backend = %q", s.Backend())
		}
	})
	t.Run("keychain", func(t *testing.T) {
		withProbes(t, nil, nil)
		dir := t.TempDir()
		s, err := Open(Options{FilePath: filepath.Join(dir, "s.json"), IndexPath: filepath.Join(dir, "i.json")})
		if err != nil {
			t.Fatal(err)
		}
		if s.Backend() != BackendKeychain {
			t.Fatalf("Backend = %q", s.Backend())
		}
	})
	t.Run("forced keychain not available", func(t *testing.T) {
		withProbes(t, noKeychain, nil)
		dir := t.TempDir()
		_, err := Open(Options{FilePath: filepath.Join(dir, "s.json"), IndexPath: filepath.Join(dir, "i.json"), Backend: BackendKeychain})
		if err == nil {
			t.Fatal("no error")
		}
	})
	t.Run("forced file", func(t *testing.T) {
		withProbes(t, nil, nil)
		dir := t.TempDir()
		s, err := Open(Options{FilePath: filepath.Join(dir, "s.json"), IndexPath: filepath.Join(dir, "i.json"), Backend: BackendFile})
		if err != nil {
			t.Fatal(err)
		}
		if s.Backend() != BackendFile {
			t.Fatalf("Backend = %q", s.Backend())
		}
	})
	t.Run("unknown backend", func(t *testing.T) {
		withProbes(t, nil, nil)
		if _, err := Open(Options{Backend: "vault"}); err == nil {
			t.Fatal("no error")
		}
	})
	t.Run("file stays file when the keychain comes back", func(t *testing.T) {
		dir := t.TempDir()
		opts := Options{FilePath: filepath.Join(dir, "s.json"), IndexPath: filepath.Join(dir, "i.json")}
		withProbes(t, noKeychain, nil)
		s, err := Open(opts)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Set(ScopeGlobal, "openai", []byte("sk-1")); err != nil {
			t.Fatal(err)
		}
		withProbes(t, nil, nil)
		s2, err := Open(opts)
		if err != nil {
			t.Fatal(err)
		}
		if s2.Backend() != BackendFile {
			t.Fatalf("Backend = %q", s2.Backend())
		}
		if v, err := s2.Get(ScopeGlobal, "openai"); err != nil || string(v) != "sk-1" {
			t.Fatalf("Get = %q, %v", v, err)
		}
	})
	t.Run("keychain secrets and no keychain is an error", func(t *testing.T) {
		dir := t.TempDir()
		opts := Options{FilePath: filepath.Join(dir, "s.json"), IndexPath: filepath.Join(dir, "i.json")}
		withProbes(t, nil, nil)
		s, err := Open(opts)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Set(ScopeGlobal, "openai", []byte("sk-1")); err != nil {
			t.Fatal(err)
		}
		withProbes(t, noKeychain, nil)
		if _, err := Open(opts); err == nil {
			t.Fatal("no error")
		}
		// With no keychain secrets, the file is used.
		if err := s.Delete(ScopeGlobal, "openai"); err != nil {
			t.Fatal(err)
		}
		s3, err := Open(opts)
		if err != nil {
			t.Fatal(err)
		}
		if s3.Backend() != BackendFile {
			t.Fatalf("Backend = %q", s3.Backend())
		}
	})
}

// TestRealKeychain uses the OS keychain. Set SANDPIT_TEST_KEYCHAIN=1 to run
// it.
func TestRealKeychain(t *testing.T) {
	if os.Getenv("SANDPIT_TEST_KEYCHAIN") != "1" {
		t.Skip("set SANDPIT_TEST_KEYCHAIN=1 to use the real keychain")
	}
	if err := probeKeychain(); err != nil {
		t.Skipf("no keychain: %v", err)
	}
	s := newKeychainStore(newIndex(""))
	name := fmt.Sprintf("test-%d", time.Now().UnixNano())
	if err := s.Set("sandpit-test", name, []byte("value")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Delete("sandpit-test", name) })
	s2 := newKeychainStore(newIndex(""))
	if v, err := s2.Get("sandpit-test", name); err != nil || string(v) != "value" {
		t.Fatalf("Get = %q, %v", v, err)
	}
}

func TestConcurrent(t *testing.T) {
	dir := t.TempDir()
	fileStore, err := openFileStore(filepath.Join(dir, "s.json"), newIndex(filepath.Join(dir, "i.json")), nil)
	if err != nil {
		t.Fatal(err)
	}
	fakeKeyring(t)
	stores := map[string]Store{
		"memory":   NewMemory(),
		"file":     fileStore,
		"keychain": newKeychainStore(newIndex("")),
	}
	for name, s := range stores {
		t.Run(name, func(t *testing.T) {
			const workers = 8
			const rounds = 40
			var wg sync.WaitGroup
			for w := range workers {
				wg.Go(func() {
					n := fmt.Sprintf("s%d", w%4)
					for i := range rounds {
						want := fmt.Sprintf("v-%d-%d", w, i)
						switch i % 4 {
						case 0, 1:
							if err := s.Set(ScopeGlobal, n, []byte(want)); err != nil {
								t.Error(err)
								return
							}
						case 2:
							if _, err := s.Get(ScopeGlobal, n); err != nil && !errors.Is(err, ErrNotFound) {
								t.Error(err)
								return
							}
						case 3:
							if err := s.Delete(ScopeGlobal, n); err != nil && !errors.Is(err, ErrNotFound) {
								t.Error(err)
								return
							}
						}
						if _, err := s.List(); err != nil {
							t.Error(err)
							return
						}
					}
				})
			}
			wg.Wait()
			// After the writers stop, a write and a read agree.
			for i := range 4 {
				n := fmt.Sprintf("s%d", i)
				if err := s.Set(ScopeGlobal, n, []byte("final")); err != nil {
					t.Fatal(err)
				}
				if v, err := s.Get(ScopeGlobal, n); err != nil || string(v) != "final" {
					t.Fatalf("Get = %q, %v", v, err)
				}
			}
			list, _ := s.List()
			if len(list) != 4 {
				t.Fatalf("List has %d entries, want 4", len(list))
			}
		})
	}
}

// TestTwoFileStores checks that two stores on one file do not lose writes.
func TestTwoFileStores(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.json")
	a, err := openFileStore(path, newIndex(""), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := openFileStore(path, newIndex(""), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Set(ScopeGlobal, "one", []byte("1")); err != nil {
		t.Fatal(err)
	}
	if err := b.Set(ScopeGlobal, "two", []byte("2")); err != nil {
		t.Fatal(err)
	}
	c, err := openFileStore(path, newIndex(""), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"one", "two"} {
		if _, err := c.Get(ScopeGlobal, n); err != nil {
			t.Errorf("Get %s: %v", n, err)
		}
	}
}

func TestKeychainTimeout(t *testing.T) {
	release := make(chan struct{})
	start := time.Now()
	err := withTimeout(100*time.Millisecond, func() error { <-release; return nil })
	if !errors.Is(err, errTimeout) {
		t.Fatalf("err = %v", err)
	}
	// The stuck call keeps its turn: the next call fails at its timeout
	// and starts no goroutine.
	ran := false
	err = withTimeout(100*time.Millisecond, func() error { ran = true; return nil })
	if !errors.Is(err, errTimeout) || ran {
		t.Fatalf("second call: err = %v, ran = %v", err, ran)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("calls took %s", d)
	}
	close(release)
	// After the stuck call returns, calls work again.
	deadline := time.Now().Add(2 * time.Second)
	for {
		err = withTimeout(100*time.Millisecond, func() error { return nil })
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("keychain calls do not recover: %v", err)
		}
	}
}

// memKeyring is a fake keychain that is safe for concurrent use.
type memKeyring struct {
	mu    sync.Mutex
	items map[string]string
	err   error
}

// fakeKeyring puts a new fake keychain in place for the test.
func fakeKeyring(t *testing.T) *memKeyring {
	t.Helper()
	k := &memKeyring{items: map[string]string{}}
	oldG, oldS, oldD := keyringGet, keyringSet, keyringDelete
	keyringGet = func(svc, user string) (string, error) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.err != nil {
			return "", k.err
		}
		v, ok := k.items[svc+"\x00"+user]
		if !ok {
			return "", keyring.ErrNotFound
		}
		return v, nil
	}
	keyringSet = func(svc, user, pass string) error {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.err != nil {
			return k.err
		}
		k.items[svc+"\x00"+user] = pass
		return nil
	}
	keyringDelete = func(svc, user string) error {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.err != nil {
			return k.err
		}
		if _, ok := k.items[svc+"\x00"+user]; !ok {
			return keyring.ErrNotFound
		}
		delete(k.items, svc+"\x00"+user)
		return nil
	}
	t.Cleanup(func() { keyringGet, keyringSet, keyringDelete = oldG, oldS, oldD })
	return k
}

func fakeKeyringErr(t *testing.T, err error) {
	t.Helper()
	k := fakeKeyring(t)
	k.err = err
}

func skipNoShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("needs /bin/sh")
	}
}

// slowBackend is a memBackend whose writes take some time, as with a
// keychain that asks the user.
type slowBackend struct {
	memBackend
	during func()
}

func (b *slowBackend) set(k key, value []byte, at time.Time) error {
	b.during()
	return b.memBackend.set(k, value, at)
}

// TestChangeTimeSteps checks the time of a change on a clock with long steps,
// as on Windows: it is later than a read just before the change, and not
// later than a read just after it.
func TestChangeTimeSteps(t *testing.T) {
	start := time.Now()
	now := func() time.Time { return start.Add(time.Since(start).Truncate(5 * time.Millisecond)) }
	s := newStore(&memBackend{data: make(map[key][]byte)}, newIndex(""), 0)
	s.now = now
	for range 5 {
		before := now()
		if err := s.Set(ScopeGlobal, "a", []byte("value")); err != nil {
			t.Fatal(err)
		}
		after := now()
		list, err := s.List()
		if err != nil || len(list) != 1 {
			t.Fatalf("List = %v, %v", list, err)
		}
		if at := list[0].UpdatedAt; !before.Before(at) || after.Before(at) {
			t.Errorf("the change is at %s, the read before it at %s, and the read after it at %s", at, before, after)
		}
	}
	// A clock that stands still does not stop the change.
	if got := changeTime(func() time.Time { return start }); got.After(start) {
		t.Errorf("changeTime = %s, want at most %s", got, start)
	}
}

// TestSetChangeTime checks that the time of a change is not before the end
// of the write: until then, the gateway can read the old value, and a
// refusal of it must not count for the new one (credentials.Rejections).
func TestSetChangeTime(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	be := &slowBackend{memBackend: memBackend{data: make(map[key][]byte)}, during: func() {}}
	s := newStore(be, newIndex(""), 0)
	s.now = func() time.Time { return now }
	if err := s.Set(ScopeGlobal, "a", []byte("old")); err != nil {
		t.Fatal(err)
	}
	var read time.Time
	be.during = func() {
		now = now.Add(20 * time.Second)
		read = now
		if v, err := s.Get(ScopeGlobal, "a"); err != nil || string(v) != "old" {
			t.Errorf("the value during the write is %q, %v", v, err)
		}
		now = now.Add(time.Second)
	}
	if err := s.Set(ScopeGlobal, "a", []byte("new")); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v", list, err)
	}
	if !read.Before(list[0].UpdatedAt) {
		t.Fatalf("the change is at %s, but the old value was read at %s", list[0].UpdatedAt, read)
	}
	if v, err := s.Get(ScopeGlobal, "a"); err != nil || string(v) != "new" {
		t.Fatalf("the value after the write is %q, %v", v, err)
	}
}
