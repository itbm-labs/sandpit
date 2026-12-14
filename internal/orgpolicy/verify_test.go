package orgpolicy

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aead.dev/minisign"
)

func TestParsePublicKey(t *testing.T) {
	k := newTestKey(t)
	line := strings.Split(strings.TrimSpace(string(k.pub)), "\n")[1]
	good := map[string]string{
		"key file":            string(k.pub),
		"no last newline":     strings.TrimSuffix(string(k.pub), "\n"),
		"CRLF":                strings.ReplaceAll(string(k.pub), "\n", "\r\n"),
		"no comment":          line + "\n",
		"other comment":       "untrusted comment: acme key 2027\n" + line,
		"only the base64 key": line,
	}
	for name, in := range good {
		t.Run(name, func(t *testing.T) {
			got, err := ParsePublicKey([]byte(in))
			if err != nil {
				t.Fatal(err)
			}
			if got.ID() != k.key.ID() || got.String() != k.key.String() || len(got.ID()) != 16 {
				t.Fatalf("key %s %s; want %s", got.ID(), got.String(), k.key.ID())
			}
		})
	}
	raw, _ := base64.StdEncoding.DecodeString(line)
	edKey := bytes.Clone(raw)
	edKey[0], edKey[1] = 'E', 'D'
	bad := map[string]string{
		"empty":             "",
		"newline":           "\n",
		"three lines":       string(k.pub) + "untrusted comment: x\n",
		"bad comment":       "comment: x\n" + line,
		"empty line":        "untrusted comment: x\n\n" + line,
		"short key":         "untrusted comment: x\n" + line[:40],
		"bad base64":        "untrusted comment: x\n" + strings.Repeat("!", len(line)),
		"secret key":        string(k.sec),
		"wrong algorithm":   "untrusted comment: x\n" + base64.StdEncoding.EncodeToString(edKey),
		"control character": "untrusted comment: x\x01\n" + line,
		"too large":         strings.Repeat("a", MaxKey+1),
		"bad utf-8":         "untrusted comment: \xff\n" + line,
	}
	for name, in := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := ParsePublicKey([]byte(in)); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

func TestPublicKeyMarshalText(t *testing.T) {
	k := newTestKey(t)
	text, err := k.key.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(text, k.pub) {
		t.Errorf("MarshalText = %q; want %q", text, k.pub)
	}
	if !strings.HasPrefix(string(text), "untrusted comment: minisign public key: ") {
		t.Errorf("comment %q", text)
	}
}

func TestVerifyBundle(t *testing.T) {
	k := newTestKey(t)
	other := newTestKey(t)
	sig := k.sign(t, testDoc)
	signWith := func(sk testKey, doc, trusted string, hashed bool) []byte {
		priv := mustSecret(t, sk.sec)
		if hashed {
			r := minisign.NewReader(strings.NewReader(doc))
			if _, err := io.Copy(io.Discard, r); err != nil {
				t.Fatal(err)
			}
			return r.SignWithComments(priv, trusted, "test")
		}
		return minisign.SignWithComments(priv, []byte(doc), trusted, "test")
	}
	cases := []struct {
		name string
		doc  string
		sig  []byte
		keys []PublicKey
		now  time.Time
		want string // "" for success, "expired" for ErrExpired
	}{
		{"valid", testDoc, sig, []PublicKey{k.key}, testNow, ""},
		{"valid with two keys", testDoc, sig, []PublicKey{other.key, k.key}, testNow, ""},
		{"legacy signature", testDoc, signWith(k, testDoc, CommentPrefix, false), []PublicKey{k.key}, testNow, ""},
		{"comment with more text", testDoc, signWith(k, testDoc, CommentPrefix+" by the admin team", true), []PublicKey{k.key}, testNow, ""},
		{"unknown key", testDoc, sig, []PublicKey{other.key}, testNow, "is not a trusted key"},
		{"no keys", testDoc, sig, nil, testNow, "no trusted key"},
		{"too many keys", testDoc, sig, make([]PublicKey, MaxKeys+1), testNow, "the limit is 16"},
		{"changed document", strings.Replace(testDoc, "serial: 7", "serial: 8", 1), sig, []PublicKey{k.key}, testNow, "does not match"},
		{"document with one more byte", testDoc + "\n", sig, []PublicKey{k.key}, testNow, "does not match"},
		{"changed trusted comment", testDoc, bytes.Replace(sig, []byte("serial:7"), []byte("serial:9"), 1), []PublicKey{k.key}, testNow, "does not match"},
		{"other comment", testDoc, signWith(k, testDoc, "timestamp:1", true), []PublicKey{k.key}, testNow, "trusted comment"},
		{"comment with a longer word", testDoc, signWith(k, testDoc, CommentPrefix+"-v2", true), []PublicKey{k.key}, testNow, "trusted comment"},
		{"signature of another key", testDoc, other.sign(t, testDoc), []PublicKey{k.key}, testNow, "is not a trusted key"},
		{"signature is garbage", testDoc, []byte("garbage"), []PublicKey{k.key}, testNow, "4 lines"},
		{"signature with 5 lines", testDoc, append(bytes.Clone(sig), "extra\n"...), []PublicKey{k.key}, testNow, "too many lines"},
		{"signature too large", testDoc, bytes.Repeat([]byte("a"), MaxSignature+1), []PublicKey{k.key}, testNow, "more than"},
		{"signed document not valid", "kind: x\n", signWith(k, "kind: x\n", CommentPrefix, true), []PublicKey{k.key}, testNow, "the organisation policy is not valid"},
		{"issued in the future", testDoc, sig, []PublicKey{k.key}, time.Date(2026, 11, 30, 23, 54, 0, 0, time.UTC), "in the future"},
		{"issued within the clock skew", testDoc, sig, []PublicKey{k.key}, time.Date(2026, 11, 30, 23, 56, 0, 0, time.UTC), ""},
		{"expired within the clock skew", testDoc, sig, []PublicKey{k.key}, time.Date(2027, 3, 1, 0, 4, 0, 0, time.UTC), ""},
		{"expired", testDoc, sig, []PublicKey{k.key}, time.Date(2027, 3, 1, 0, 6, 0, 0, time.UTC), "expired"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, err := VerifyBundle([]byte(c.doc), c.sig, c.keys, c.now)
			switch c.want {
			case "":
				if err != nil {
					t.Fatal(err)
				}
				sum := sha256.Sum256([]byte(c.doc))
				if b.KeyID != k.key.ID() || b.Digest != "sha256:"+hex.EncodeToString(sum[:]) || b.Doc.Metadata.Name != "acme-eng" ||
					!strings.HasPrefix(b.Comment, CommentPrefix) {
					t.Fatalf("bundle %+v", b)
				}
			case "expired":
				if !errors.Is(err, ErrExpired) || errors.Is(err, ErrInvalid) || b == nil || b.Doc.Metadata.Serial != 7 {
					t.Fatalf("VerifyBundle = %v, %v; want ErrExpired and the bundle", b, err)
				}
			default:
				if !errors.Is(err, ErrInvalid) || b != nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("VerifyBundle = %v, %v; want ErrInvalid with %q", b, err, c.want)
				}
			}
		})
	}
}

func mustSecret(t testing.TB, sec []byte) minisign.PrivateKey {
	t.Helper()
	sk, err := parseSecretKey(sec, "")
	if err != nil {
		t.Fatal(err)
	}
	return sk
}

func TestLoadStates(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	other := newTestKey(t)
	cases := []struct {
		name  string
		setup func(t *testing.T) string
		state State
		want  string // a part of the error
	}{
		{"missing folder", func(t *testing.T) string { return filepath.Join(t.TempDir(), "none") }, StateNone, ""},
		{"empty folder", func(t *testing.T) string { return t.TempDir() }, StateNone, ""},
		{"other files only", func(t *testing.T) string {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "README.txt"), []byte("x"), 0o644)
			if err := os.Mkdir(filepath.Join(dir, KeysDir), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, KeysDir, "notes.txt"), []byte("x"), 0o644)
			return dir
		}, StateNone, ""},
		{"active", func(t *testing.T) string { return bundleDir(t, k, testDoc) }, StateActive, ""},
		{"active with other files", func(t *testing.T) string {
			dir := bundleDir(t, k, testDoc)
			writeFile(t, filepath.Join(dir, "README.txt"), []byte("x"), 0o666)
			writeFile(t, filepath.Join(dir, KeysDir, "old.pub.bak"), []byte("x"), 0o666)
			return dir
		}, StateActive, ""},
		{"active with two keys", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "org")
			writeBundle(t, dir, []byte(testDoc), k.sign(t, testDoc), other.pub, k.pub)
			return dir
		}, StateActive, ""},
		{"expired", func(t *testing.T) string {
			doc := strings.Replace(strings.Replace(testDoc, "2027-03-01", "2026-12-20", 1), "2026-12-01", "2026-11-01", 1)
			return bundleDir(t, k, doc)
		}, StateExpired, "expired on 2026-12-20"},
		{"key file with an upper case extension", func(t *testing.T) string {
			dir := bundleDir(t, k, testDoc)
			if err := os.Rename(filepath.Join(dir, KeysDir, "keya.pub"), filepath.Join(dir, KeysDir, "ACME.PUB")); err != nil {
				t.Fatal(err)
			}
			return dir
		}, StateActive, ""},
		{"policy file with other letter case", func(t *testing.T) string {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "ORG-POLICY.YAML"), []byte(testDoc), 0o644)
			return dir
		}, StateInvalid, "folder keys of the trusted keys is missing"},
		{"key file with other letter case", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "org")
			if err := os.MkdirAll(filepath.Join(dir, "Keys"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "Keys", "ACME.PUB"), k.pub, 0o644)
			return dir
		}, StateInvalid, ""},
		{"only the policy file", func(t *testing.T) string {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, PolicyFile), []byte(testDoc), 0o644)
			return dir
		}, StateInvalid, "folder keys of the trusted keys is missing"},
		{"only a key", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "org")
			writeBundle(t, dir, nil, nil, k.pub)
			return dir
		}, StateInvalid, PolicyFile + " is missing"},
		{"no signature", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "org")
			writeBundle(t, dir, []byte(testDoc), nil, k.pub)
			return dir
		}, StateInvalid, SignatureFile + " is missing"},
		{"no key file", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "org")
			writeBundle(t, dir, []byte(testDoc), k.sign(t, testDoc))
			return dir
		}, StateInvalid, "has no key file"},
		{"bad key file", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "org")
			writeBundle(t, dir, []byte(testDoc), k.sign(t, testDoc), k.pub, []byte("not a key\n"))
			return dir
		}, StateInvalid, "keys/keyb.pub: the key file is not a minisign public key"},
		{"too many key files", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "org")
			keys := make([][]byte, MaxKeys+1)
			for i := range keys {
				keys[i] = k.pub
			}
			writeBundle(t, dir, []byte(testDoc), k.sign(t, testDoc), keys...)
			return dir
		}, StateInvalid, "17 key files; the limit is 16"},
		{"key of another signer", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "org")
			writeBundle(t, dir, []byte(testDoc), k.sign(t, testDoc), other.pub)
			return dir
		}, StateInvalid, "is not a trusted key"},
		{"policy file too large", func(t *testing.T) string {
			dir := bundleDir(t, k, testDoc)
			writeFile(t, filepath.Join(dir, PolicyFile), bytes.Repeat([]byte("#"), MaxDocument+1), 0o644)
			return dir
		}, StateInvalid, "more than 1048576 bytes"},
		{"changed policy file", func(t *testing.T) string {
			dir := bundleDir(t, k, testDoc)
			writeFile(t, filepath.Join(dir, PolicyFile), []byte(strings.Replace(testDoc, "off", "allowed", 1)), 0o644)
			return dir
		}, StateInvalid, "does not match"},
		{"policy file is a folder", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "org")
			writeBundle(t, dir, nil, k.sign(t, testDoc), k.pub)
			if err := os.Mkdir(filepath.Join(dir, PolicyFile), 0o755); err != nil {
				t.Fatal(err)
			}
			return dir
		}, StateInvalid, "is not a regular file"},
		{"relative folder", func(t *testing.T) string { return "org-policy" }, StateInvalid, "not an absolute path"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := c.setup(t)
			b, st := loadTest(dir, testNow)
			if st.State != c.state || !strings.Contains(st.Error, c.want) || st.Dir != dir {
				t.Fatalf("load = %+v; want state %s with %q", st, c.state, c.want)
			}
			switch c.state {
			case StateActive, StateExpired:
				if b == nil || st.Name != b.Doc.Metadata.Name || st.Serial != b.Doc.Metadata.Serial || st.KeyID != k.key.ID() ||
					st.Digest != b.Digest || !st.Expires.Equal(b.Doc.Metadata.Expires) || !st.Issued.Equal(b.Doc.Metadata.Issued) {
					t.Fatalf("bundle %+v, status %+v", b, st)
				}
			default:
				if b != nil || st.Name != "" {
					t.Fatalf("bundle %+v, status %+v", b, st)
				}
			}
			if st.State == StateActive && st.Error != "" {
				t.Fatalf("error of an active state: %q", st.Error)
			}
		})
	}
}

func TestStatusExpiresSoon(t *testing.T) {
	exp := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		st   Status
		now  time.Time
		want bool
	}{
		{Status{State: StateActive, Expires: exp}, exp.Add(-8 * 24 * time.Hour), false},
		{Status{State: StateActive, Expires: exp}, exp.Add(-7 * 24 * time.Hour), false},
		{Status{State: StateActive, Expires: exp}, exp.Add(-7*24*time.Hour + time.Second), true},
		{Status{State: StateActive, Expires: exp}, exp.Add(time.Minute), true},
		{Status{State: StateExpired, Expires: exp}, exp.Add(time.Hour), false},
		{Status{State: StateNone}, exp, false},
	}
	for i, c := range cases {
		if got := c.st.ExpiresSoon(c.now); got != c.want {
			t.Errorf("%d: ExpiresSoon = %v", i, got)
		}
	}
	for s, want := range map[State]bool{StateNone: false, StateActive: false, StateInvalid: true, StateExpired: true} {
		if got := (Status{State: s}).FailClosed(); got != want {
			t.Errorf("FailClosed(%s) = %v", s, got)
		}
	}
}

func TestCleanText(t *testing.T) {
	const max = 13
	cases := []struct{ in, want string }{
		{"plain", "plain"},
		{"a\nb\tc", "a b c"},
		{"bidi\u202ehidden", "bidi hidden"},
		{"line\u2028end", "line end"},
		{"bad \xff utf-8", "bad   utf-8"},
		{"  trim \n", "trim"},
		{strings.Repeat("x", 13), strings.Repeat("x", 13)},
		{strings.Repeat("x", 20), strings.Repeat("x", 13) + "..."},
	}
	for _, c := range cases {
		if got := cleanText(c.in, max); got != c.want {
			t.Errorf("cleanText(%q) = %q; want %q", c.in, got, c.want)
		}
	}
}
