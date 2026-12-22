package secrets

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestDPAPIRoundTrip(t *testing.T) {
	c := dpapi{}
	plain := []byte(`{"version":1,"secrets":[{"scope":"global","name":"x","value":"c2stc2VjcmV0"}]}`)
	enc, err := c.encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(enc, []byte("c2stc2VjcmV0")) {
		t.Fatal("the encrypted data has the plain text")
	}
	if len(enc) == 0 || enc[0] == '{' {
		t.Fatal("the file backend would read the encrypted data as plain JSON")
	}
	got, err := c.decrypt(enc)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("decrypt = %q, %v", got, err)
	}
	// Changed data does not decrypt.
	bad := bytes.Clone(enc)
	bad[len(bad)-1] ^= 0xff
	if _, err := c.decrypt(bad); err == nil {
		t.Fatal("changed data decrypted")
	}
	// Data with no entropy does not decrypt: another program needs the
	// entropy too.
	in, _ := dataBlob(enc)
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err == nil {
		takeDataBlob(&out, true)
		t.Fatal("data decrypted with no entropy")
	}
	if _, err := c.encrypt(nil); err == nil {
		t.Fatal("encrypt of no data worked")
	}
}

func TestDPAPICrypters(t *testing.T) {
	list := findCryptersFn()
	if len(list) != 1 || list[0].mode() != "DPAPI" {
		t.Fatalf("findCryptersFn = %v", list)
	}
}

func TestDPAPIFileStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.json")
	idxPath := filepath.Join(dir, "secrets-index.json")
	s, err := openFileStore(path, newIndex(idxPath), dpapiCrypters())
	if err != nil {
		t.Fatal(err)
	}
	if s.Backend() != BackendFileDPAPI {
		t.Fatalf("Backend = %q", s.Backend())
	}
	if err := s.Set(ScopeGlobal, "openai", []byte("sk-dpapi")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("sk-dpapi")) || bytes.Contains(raw, []byte("openai")) {
		t.Fatal("the secret file is not encrypted")
	}
	s2, err := openFileStore(path, newIndex(idxPath), dpapiCrypters())
	if err != nil {
		t.Fatal(err)
	}
	if v, err := s2.Get(ScopeGlobal, "openai"); err != nil || string(v) != "sk-dpapi" {
		t.Fatalf("Get = %q, %v", v, err)
	}
	// With no crypter, the file does not open, and the error names DPAPI,
	// not systemd-creds.
	_, err = openFileStore(path, newIndex(""), nil)
	if !errors.Is(err, errNoCrypter) {
		t.Fatalf("an encrypted file with no crypter: err = %v", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "DPAPI") || strings.Contains(msg, "systemd-creds") {
		t.Fatalf("error = %q", msg)
	}
}
