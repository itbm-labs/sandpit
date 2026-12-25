package imagesig

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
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

	"github.com/itbm-labs/sandpit/internal/signing"
)

// The values of a bundle that cosign writes.
const (
	inTotoType    = "application/vnd.in-toto+json"
	signPredicate = "https://sigstore.dev/cosign/sign/v1"
)

func edKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func sshKey(t *testing.T, k ed25519.PrivateKey) string {
	t.Helper()
	p, err := ssh.NewPublicKey(k.Public())
	if err != nil {
		t.Fatal(err)
	}
	return string(ssh.MarshalAuthorizedKey(p))
}

// preAuth is the pre-authentication encoding of DSSE.
func preAuth(typ string, payload []byte) []byte {
	return fmt.Appendf(nil, "DSSEv1 %d %s %d %s", len(typ), typ, len(payload), payload)
}

// pushBundle pushes a Sigstore bundle with a statement for the image d.
func pushBundle(t *testing.T, d name.Digest, key ed25519.PrivateKey, predicate string) {
	t.Helper()
	statement, err := json.Marshal(map[string]any{"_type": "https://in-toto.io/Statement/v1", "predicateType": predicate,
		"subject": []any{map[string]any{"digest": map[string]string{"sha256": strings.TrimPrefix(d.DigestStr(), "sha256:")}}}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{"mediaType": signing.BundleType + ".v0.3+json", "dsseEnvelope": map[string]any{
		"payload": statement, "payloadType": inTotoType, "signatures": []any{map[string]any{"sig": ed25519.Sign(key, preAuth(inTotoType, statement))}}}})
	if err != nil {
		t.Fatal(err)
	}
	desc, err := remote.Head(d)
	if err != nil {
		t.Fatal(err)
	}
	const typ = types.MediaType(signing.BundleType + ".v0.3+json")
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
	needs := signing.Needs([]signing.Rule{{Images: []string{"**"}, Keys: []string{sshKey(t, good)}}}, "x")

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
		s, err := signing.Sign(key, d.Context().Name(), digest)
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
		if ids, err := Check(ctx, ref, digest, needs); err != nil || len(ids) != 1 || !signing.Met(needs, ids) {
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
