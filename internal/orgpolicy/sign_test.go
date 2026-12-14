package orgpolicy

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"aead.dev/minisign"
)

func TestKeygenSignVerify(t *testing.T) {
	pub, sec, err := Keygen("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(pub), "untrusted comment: minisign public key: ") || !strings.HasSuffix(string(pub), "\n") {
		t.Errorf("public key file %q", pub)
	}
	if !strings.HasPrefix(string(sec), "untrusted comment: ") || !strings.HasSuffix(string(sec), "\n") || minisign.IsEncrypted(sec) {
		t.Error("the secret key file has a wrong form")
	}
	key, err := ParsePublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now().Unix()
	sig, err := Sign(sec, "", []byte(testDoc))
	if err != nil {
		t.Fatal(err)
	}
	s, err := parseSignature(sig)
	if err != nil {
		t.Fatal(err)
	}
	if s.sig.Algorithm != minisign.HashEdDSA {
		t.Errorf("algorithm %#x; want the prehashed algorithm", s.sig.Algorithm)
	}
	if !strings.HasPrefix(s.sig.TrustedComment, CommentPrefix+" name:acme-eng serial:7 timestamp:") {
		t.Errorf("trusted comment %q", s.sig.TrustedComment)
	}
	ts, err := strconv.ParseInt(strings.TrimPrefix(s.sig.TrustedComment, CommentPrefix+" name:acme-eng serial:7 timestamp:"), 10, 64)
	if err != nil || ts < before || ts > time.Now().Unix() {
		t.Errorf("timestamp %d (%v)", ts, err)
	}
	if first := strings.SplitN(string(sig), "\n", 2)[0]; first != "untrusted comment: sandpit organisation policy signature, key ID "+key.ID() {
		t.Errorf("untrusted comment %q", first)
	}
	if id, err := SignatureKeyID(sig); err != nil || id != key.ID() {
		t.Errorf("SignatureKeyID = %q, %v; want %s", id, err, key.ID())
	}
	b, err := VerifyBundle([]byte(testDoc), sig, []PublicKey{key}, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if b.KeyID != key.ID() || b.Comment != s.sig.TrustedComment {
		t.Errorf("bundle %+v", b)
	}
	// The minisign library verifies the signature too, as the minisign
	// tool does.
	var pk minisign.PublicKey
	if err := pk.UnmarshalText(pub); err != nil {
		t.Fatal(err)
	}
	if !minisign.Verify(pk, []byte(testDoc), sig) {
		t.Error("minisign.Verify refuses the signature")
	}
	if minisign.Verify(pk, []byte(testDoc+" "), sig) {
		t.Error("minisign.Verify accepts a changed document")
	}
}

func TestSignRefusesInvalidDocument(t *testing.T) {
	k := newTestKey(t)
	for name, doc := range map[string]string{
		"empty":      "",
		"no serial":  strings.Replace(minimalDoc, "  serial: 1\n", "", 1),
		"unknown":    minimalDoc + "extra: 1\n",
		"not yaml":   "{{{",
		"too large":  strings.Repeat("#", MaxDocument+1),
		"wrong kind": strings.Replace(minimalDoc, "OrgPolicy", "Policy", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if sig, err := Sign(k.sec, "", []byte(doc)); err == nil {
				t.Fatalf("Sign = %q; want an error", sig)
			}
		})
	}
}

func TestSignEncryptedKey(t *testing.T) {
	k := newTestKey(t)
	const password = "correct horse battery staple"
	enc := encryptTestKey(t, k.sec, password)
	if !minisign.IsEncrypted(enc) {
		t.Fatal("the test key is not encrypted")
	}
	sig, err := Sign(enc, password, []byte(minimalDoc))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBundle([]byte(minimalDoc), sig, []PublicKey{k.key}, testNow); err != nil {
		t.Fatal(err)
	}
	for name, pw := range map[string]string{"wrong password": "wrong horse", "no password": ""} {
		t.Run(name, func(t *testing.T) {
			_, err := Sign(enc, pw, []byte(minimalDoc))
			if err == nil {
				t.Fatal("no error")
			}
			msg := err.Error()
			if strings.Contains(msg, "horse") || strings.Contains(msg, strings.TrimSpace(strings.Split(string(enc), "\n")[1])[:20]) {
				t.Errorf("the error holds the password or the key: %q", msg)
			}
			if !strings.Contains(msg, "password") {
				t.Errorf("error %q does not name the password", msg)
			}
		})
	}
}

// TestKeygenEncrypted makes a real encrypted key. The key derivation of
// minisign needs about 1 GiB of memory, so the test does not run in short
// mode or with the race detector.
func TestKeygenEncrypted(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("the key derivation needs about 1 GiB of memory")
	}
	if runtime.GOARCH == "386" || runtime.GOARCH == "arm" {
		t.Skip("the key derivation needs a 64-bit system")
	}
	pub, sec, err := Keygen("pw-1")
	if err != nil {
		t.Fatal(err)
	}
	if !minisign.IsEncrypted(sec) {
		t.Fatal("the secret key is not encrypted")
	}
	key, err := ParsePublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := Sign(sec, "pw-1", []byte(minimalDoc))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBundle([]byte(minimalDoc), sig, []PublicKey{key}, testNow); err != nil {
		t.Fatal(err)
	}
}

func TestParseSecretKeyErrors(t *testing.T) {
	k := newTestKey(t)
	line := strings.Split(strings.TrimSpace(string(k.sec)), "\n")[1]
	cases := map[string]string{
		"empty":         "",
		"no comment":    line + "\n",
		"three lines":   string(k.sec) + "x\n",
		"public key":    string(k.pub),
		"bad base64":    "untrusted comment: x\n!!!!\n",
		"too large":     "untrusted comment: " + strings.Repeat("a", MaxSecretKey) + "\n" + line,
		"short base64":  "untrusted comment: x\n" + line[:40] + "\n",
		"comment typo":  "untrusted commment: x\n" + line + "\n",
		"only comments": "untrusted comment: x\nuntrusted comment: y\n",
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := parseSecretKey([]byte(in), "")
			if err == nil {
				t.Fatal("no error")
			}
			if len(line) > 20 && strings.Contains(err.Error(), line[10:30]) {
				t.Errorf("the error holds the key: %q", err)
			}
		})
	}
	if _, err := parseSecretKey(bytes.ReplaceAll(k.sec, []byte("\n"), []byte("\r\n")), ""); err != nil {
		t.Errorf("CRLF key file: %v", err)
	}
}

func TestSignatureKeyIDErrors(t *testing.T) {
	for _, in := range []string{"", "garbage", strings.Repeat("a\n", 4)} {
		if id, err := SignatureKeyID([]byte(in)); err == nil {
			t.Errorf("SignatureKeyID(%q) = %q; want an error", in, id)
		}
	}
}

func TestWriteKeyFiles(t *testing.T) {
	dir := t.TempDir()
	pubPath, secPath := filepath.Join(dir, "org.pub"), filepath.Join(dir, "org.key")
	k := newTestKey(t)
	if err := WriteKeyFiles(pubPath, secPath, k.pub, k.sec); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]struct {
		data []byte
		mode os.FileMode
	}{pubPath: {k.pub, 0o644}, secPath: {k.sec, 0o600}} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want.data) {
			t.Errorf("%s: content differs (%v)", path, err)
		}
		if runtime.GOOS != "windows" {
			fi, err := os.Stat(path)
			if err != nil || fi.Mode().Perm() != want.mode {
				t.Errorf("%s: mode %v (%v); want %v", path, fi.Mode().Perm(), err, want.mode)
			}
		}
	}

	t.Run("no overwrite", func(t *testing.T) {
		err := WriteKeyFiles(pubPath, filepath.Join(dir, "new.key"), k.pub, k.sec)
		if err == nil || !strings.Contains(err.Error(), "exists") {
			t.Fatalf("error %v", err)
		}
		// The secret key file of the failed call is removed.
		if _, err := os.Lstat(filepath.Join(dir, "new.key")); !os.IsNotExist(err) {
			t.Errorf("the secret key file stays: %v", err)
		}
		if err := WriteKeyFiles(filepath.Join(dir, "new.pub"), secPath, k.pub, k.sec); err == nil {
			t.Fatal("WriteKeyFiles writes over the secret key file")
		}
		if _, err := os.Lstat(filepath.Join(dir, "new.pub")); !os.IsNotExist(err) {
			t.Errorf("the public key file of a failed call exists: %v", err)
		}
		if got, _ := os.ReadFile(secPath); !bytes.Equal(got, k.sec) {
			t.Error("the secret key file changed")
		}
	})
	t.Run("same path", func(t *testing.T) {
		p := filepath.Join(dir, "same")
		if err := WriteKeyFiles(p, p, k.pub, k.sec); err == nil {
			t.Fatal("no error")
		}
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("a file exists: %v", err)
		}
	})
	t.Run("link at the path", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symbolic links need a privilege on Windows")
		}
		target := filepath.Join(dir, "target")
		link := filepath.Join(dir, "link.key")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if err := WriteKeyFiles(filepath.Join(dir, "l.pub"), link, k.pub, k.sec); err == nil {
			t.Fatal("WriteKeyFiles follows a link")
		}
		if _, err := os.Lstat(target); !os.IsNotExist(err) {
			t.Errorf("the target of the link exists: %v", err)
		}
	})
	t.Run("missing folder", func(t *testing.T) {
		err := WriteKeyFiles(filepath.Join(dir, "none", "a.pub"), filepath.Join(dir, "none", "a.key"), k.pub, k.sec)
		if err == nil {
			t.Fatal("no error")
		}
	})
}
