package signing

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func pemKey(t *testing.T, s crypto.Signer) string {
	t.Helper()
	b, err := x509.MarshalPKIXPublicKey(s.Public())
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: b}))
}

func sshKey(t *testing.T, s crypto.Signer) string {
	t.Helper()
	p, err := ssh.NewPublicKey(s.Public())
	if err != nil {
		t.Fatal(err)
	}
	return string(ssh.MarshalAuthorizedKey(p))
}

func ecKey(t *testing.T, c elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(c, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func edKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// TestSign signs with each kind of key, and reads the private key again from an
// OpenSSH file.
func TestSign(t *testing.T) {
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
	other := edKey(t)
	for _, key := range []crypto.Signer{edKey(t), ecKey(t, elliptic.P256()), ecKey(t, elliptic.P384()), rk} {
		b, err := ssh.MarshalPrivateKeyWithPassphrase(key, "", []byte("pw"))
		if err != nil {
			t.Fatal(err)
		}
		file := pem.EncodeToMemory(b)
		if _, _, err := ParseSigner(file, nil); err == nil {
			t.Errorf("%T: no passphrase, and no error", key)
		}
		s, pub, err := ParseSigner(file, func() ([]byte, error) { return []byte("pw"), nil })
		if err != nil {
			t.Fatal(err)
		}
		sig, err := Sign(s, "ghcr.io/acme/tools", digest)
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckSignature(*sig, digest); err != nil {
			t.Error(err)
		}
		if err := CheckSignature(*sig, strings.Replace(digest, "1", "2", 1)); err == nil {
			t.Errorf("%T: the signature is for each digest", key)
		}
		text := base64.StdEncoding.EncodeToString(sig.Sig)
		for _, line := range []string{pemKey(t, key), sshKey(t, key)} {
			k, err := ParseKey(line)
			if err != nil || k.ID != pub.ID {
				t.Fatalf("ParseKey: %+v, %v, want %s", k, err, pub.ID)
			}
			wrong, err := ParseKey(sshKey(t, other))
			if err != nil {
				t.Fatal(err)
			}
			if got := VerifySimple(sig.Payload, text, digest, []Key{wrong, k}); !slices.Equal(got, []string{k.ID}) {
				t.Errorf("%T: signed by %v, want %s", key, got, k.ID)
			}
			if got := VerifySimple(sig.Payload, text, "sha256:02", []Key{k}); len(got) != 0 {
				t.Errorf("%T: a signature for another digest counts", key)
			}
			if got := VerifySimple(append([]byte(" "), sig.Payload...), text, digest, []Key{k}); len(got) != 0 {
				t.Errorf("%T: a changed payload counts", key)
			}
		}
	}
}

// TestVerifyBundleSubject checks that a signed statement is only for an image
// with one of its SHA-256 digests. A statement with no such digest is for no
// image, also when the digest of the image is empty.
func TestVerifyBundleSubject(t *testing.T) {
	key := edKey(t)
	k, err := newKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("ab", 32)
	for _, tt := range []struct {
		name    string
		subject map[string]string
		digest  string
		want    int
	}{
		{"its digest", map[string]string{"sha256": digest}, "sha256:" + digest, 1},
		{"another digest", map[string]string{"sha256": digest}, "sha256:" + strings.Repeat("cd", 32), 0},
		{"no SHA-256 digest", map[string]string{"sha512": "aa"}, "sha256:" + digest, 0},
		{"no digests", map[string]string{"sha512": "aa"}, "sha256:", 0},
		{"no digest of the image", map[string]string{"sha256": digest}, "", 0},
	} {
		st, err := json.Marshal(map[string]any{"predicateType": signPredicate, "subject": []any{map[string]any{"digest": tt.subject}}})
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(map[string]any{"mediaType": BundleType + ".v0.3+json", "dsseEnvelope": map[string]any{
			"payload": st, "payloadType": inTotoType,
			"signatures": []any{map[string]any{"sig": ed25519.Sign(key, preAuth(inTotoType, st))}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if got := VerifyBundle(b, tt.digest, []Key{k}); len(got) != tt.want {
			t.Errorf("%s: %d keys, want %d", tt.name, len(got), tt.want)
		}
	}
}

// TestParseSignerClearsPassphrase checks that the passphrase does not stay in
// the buffer, with a right and a wrong passphrase, and that the key works.
func TestParseSignerClearsPassphrase(t *testing.T) {
	b, err := ssh.MarshalPrivateKeyWithPassphrase(edKey(t), "", []byte("right-pass"))
	if err != nil {
		t.Fatal(err)
	}
	for _, pass := range []string{"wrong-pass", "right-pass"} {
		buf := []byte(pass)
		s, _, err := ParseSigner(pem.EncodeToMemory(b), func() ([]byte, error) { return buf, nil })
		if (err == nil) != (pass == "right-pass") {
			t.Fatalf("%s: %v", pass, err)
		}
		if !bytes.Equal(buf, make([]byte, len(pass))) {
			t.Errorf("%s: the passphrase stays in the buffer", pass)
		}
		if err == nil {
			if _, err := Sign(s, "example.com/a", "sha256:"+strings.Repeat("ab", 32)); err != nil {
				t.Error(err)
			}
		}
	}
}

func TestRules(t *testing.T) {
	a, b := edKey(t), edKey(t)
	rules := []Rule{{Images: []string{"ghcr.io/acme/**"}, Keys: []string{sshKey(t, a), pemKey(t, b)}}, {Images: []string{"ghcr.io/acme/safe"}, Keys: []string{sshKey(t, b)}}}
	if err := CheckRules(rules); err != nil {
		t.Fatal(err)
	}
	ka, _ := ParseKey(sshKey(t, a))
	kb, _ := ParseKey(sshKey(t, b))
	for _, tc := range []struct {
		ref    string
		signed []string
		want   bool
	}{
		{"docker.io/library/alpine:3", nil, true}, {"ghcr.io/acme/tools:1", nil, false}, {"ghcr.io/acme/tools:1", []string{ka.ID}, true},
		{"ghcr.io/acme/safe:1", []string{ka.ID}, false}, {"ghcr.io/acme/safe:1", []string{kb.ID}, true},
	} {
		if got := Met(Needs(rules, tc.ref), tc.signed); got != tc.want {
			t.Errorf("%s signed by %v: %v", tc.ref, tc.signed, got)
		}
	}
	priv, err := ssh.MarshalPrivateKey(a, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Rule{{Keys: rules[0].Keys}, {Images: []string{"a"}}, {Images: []string{"a b"}, Keys: rules[0].Keys}, {Images: []string{"a"}, Keys: []string{"x"}},
		{Images: []string{"a"}, Keys: []string{string(pem.EncodeToMemory(priv))}}} {
		if err := CheckRules([]Rule{r}); err == nil {
			t.Errorf("%+v: no error", r)
		}
	}
	// A rule whose keys are of no use accepts nothing.
	if Met(Needs([]Rule{{Images: []string{"a"}, Keys: []string{"x"}}}, "a"), []string{ka.ID}) {
		t.Error("a rule with a bad key accepts a signature")
	}
}

func FuzzVerify(f *testing.F) {
	f.Add([]byte(`{"critical":{"type":"cosign container image signature"}}`), "AAAA", false)
	f.Add([]byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","dsseEnvelope":{"payload":"e30=","payloadType":"application/vnd.in-toto+json","signatures":[{"sig":"AA=="}]}}`), "", true)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		f.Fatal(err)
	}
	k, err := newKey(key.Public())
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, data []byte, sig string, dsse bool) {
		// No input is a signature of a key that it does not know.
		if dsse && len(VerifyBundle(data, "sha256:00", []Key{k})) > 0 || !dsse && len(VerifySimple(data, sig, "sha256:00", []Key{k})) > 0 {
			t.Fatalf("%q counts as a signature", data)
		}
	})
}
