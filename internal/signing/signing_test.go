package signing

import (
	"context"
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
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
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
			if got := verifySimple(sig.Payload, text, digest, []Key{wrong, k}); !slices.Equal(got, []string{k.ID}) {
				t.Errorf("%T: signed by %v, want %s", key, got, k.ID)
			}
			if got := verifySimple(sig.Payload, text, "sha256:02", []Key{k}); len(got) != 0 {
				t.Errorf("%T: a signature for another digest counts", key)
			}
			if got := verifySimple(append([]byte(" "), sig.Payload...), text, digest, []Key{k}); len(got) != 0 {
				t.Errorf("%T: a changed payload counts", key)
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

// pushBundle pushes a Sigstore bundle with a statement for the image d.
func pushBundle(t *testing.T, d name.Digest, key ed25519.PrivateKey, predicate string) {
	t.Helper()
	statement, err := json.Marshal(map[string]any{"_type": "https://in-toto.io/Statement/v1", "predicateType": predicate,
		"subject": []any{map[string]any{"digest": map[string]string{"sha256": strings.TrimPrefix(d.DigestStr(), "sha256:")}}}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{"mediaType": bundleType + ".v0.3+json", "dsseEnvelope": map[string]any{
		"payload": statement, "payloadType": inTotoType, "signatures": []any{map[string]any{"sig": ed25519.Sign(key, preAuth(inTotoType, statement))}}}})
	if err != nil {
		t.Fatal(err)
	}
	desc, err := remote.Head(d)
	if err != nil {
		t.Fatal(err)
	}
	const typ = types.MediaType(bundleType + ".v0.3+json")
	img, err := mutate.AppendLayers(mutate.ConfigMediaType(mutate.MediaType(empty.Image, types.OCIManifestSchema1), typ), static.NewLayer(b, typ))
	if err != nil {
		t.Fatal(err)
	}
	img = mutate.Subject(img, *desc).(v1.Image)
	h, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(d.Context().Digest(h.String()), img); err != nil {
		t.Fatal(err)
	}
}

// TestCheck checks the signatures of images in a registry.
func TestCheck(t *testing.T) {
	srv := httptest.NewServer(registry.New(registry.WithReferrersSupport(true)))
	defer srv.Close()
	ctx := context.Background()
	host := strings.TrimPrefix(srv.URL, "http://")
	good, bad := edKey(t), edKey(t)
	needs := Needs([]Rule{{Images: []string{"**"}, Keys: []string{sshKey(t, good)}}}, "x")

	push := func(tag string) (name.Tag, name.Digest) {
		t.Helper()
		ref, err := name.NewTag(host + "/acme/tools:" + tag)
		if err != nil {
			t.Fatal(err)
		}
		idx, err := random.Index(64, 1, 2)
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.WriteIndex(ref, idx); err != nil {
			t.Fatal(err)
		}
		h, err := idx.Digest()
		if err != nil {
			t.Fatal(err)
		}
		return ref, ref.Context().Digest(h.String())
	}
	sign := func(d name.Digest, key ed25519.PrivateKey, digest string) {
		t.Helper()
		s, err := Sign(key, d.Context().Name(), digest)
		if err != nil {
			t.Fatal(err)
		}
		if err := Push(ctx, d, *s); err != nil {
			t.Fatal(err)
		}
	}
	child := func(d name.Digest) string {
		t.Helper()
		idx, err := remote.Index(d)
		if err != nil {
			t.Fatal(err)
		}
		m, err := idx.IndexManifest()
		if err != nil {
			t.Fatal(err)
		}
		return m.Manifests[0].Digest.String()
	}

	ref, d := push("none")
	if _, err := Check(ctx, ref, d.DigestStr(), needs); !errors.Is(err, ErrUnsigned) {
		t.Errorf("no signature: %v", err)
	}
	sign(d, bad, d.DigestStr())
	if _, err := Check(ctx, ref, d.DigestStr(), needs); !errors.Is(err, ErrUnsigned) {
		t.Errorf("a signature of another key: %v", err)
	}
	sign(d, good, "sha256:"+strings.Repeat("0", 64))
	if _, err := Check(ctx, ref, d.DigestStr(), needs); !errors.Is(err, ErrUnsigned) {
		t.Errorf("a signature for another image: %v", err)
	}
	// The other signatures stay, and the image of the index counts.
	sign(d, good, d.DigestStr())
	for _, digest := range []string{d.DigestStr(), child(d)} {
		if ids, err := Check(ctx, ref, digest, needs); err != nil || len(ids) != 1 || !Met(needs, ids) {
			t.Errorf("a signed image: %v, %v", ids, err)
		}
	}
	// An image that the index does not have gets no signature from it.
	if _, err := Check(ctx, ref, "sha256:"+strings.Repeat("1", 64), needs); !errors.Is(err, ErrUnsigned) {
		t.Errorf("another image: %v", err)
	}

	ref, d = push("bundle")
	pushBundle(t, d, good, "https://slsa.dev/provenance/v1")
	pushBundle(t, d, bad, signPredicate)
	if _, err := Check(ctx, ref, d.DigestStr(), needs); !errors.Is(err, ErrUnsigned) {
		t.Errorf("an attestation and a bundle of another key: %v", err)
	}
	pushBundle(t, d, good, signPredicate)
	if ids, err := Check(ctx, ref, d.DigestStr(), needs); err != nil || len(ids) != 1 {
		t.Errorf("a bundle: %v, %v", ids, err)
	}

	// A registry that fails is not "no signature".
	srv.Close()
	if _, err := Check(ctx, ref, d.DigestStr(), needs); err == nil || errors.Is(err, ErrUnsigned) {
		t.Errorf("a registry with an error: %v", err)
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
		if dsse && len(verifyBundle(data, "sha256:00", []Key{k})) > 0 || !dsse && len(verifySimple(data, sig, "sha256:00", []Key{k})) > 0 {
			t.Fatalf("%q counts as a signature", data)
		}
	})
}
