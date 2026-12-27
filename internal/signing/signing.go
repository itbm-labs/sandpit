// Package signing has the rules and the keys for the signatures of container
// images, for kits and for templates.
//
// A Rule of the settings or of the organisation policy names images and the
// public keys that can sign them. An image that a rule names must have a
// signature of one of these keys, else Sandpit does not use it. The package
// knows nothing about kits or templates: the caller gives the reference and the
// digest that it resolved.
//
// The package imagesig finds the signatures in a registry. It reads the two
// formats of the cosign program:
//
//   - The tag "sha256-DIGEST.sig" with "simple signing" payloads (cosign 1 and
//     2).
//   - A Sigstore bundle that refers to the image, with a DSSE envelope (cosign
//     3).
//
// A key is a PEM public key ("cosign.pub"), or a line of an SSH public key.
// Sign makes a signature of the first format with a private key, also with an
// SSH key, so "cosign verify --key" accepts it.
//
// The package does not check keyless signatures (a certificate for an
// identity). Such an image has no signature of an allowed key.
//
// The data of the registry is untrusted. A signature counts only for the
// digest that it names.
package signing

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
)

// Limits of the rules and of the data of a registry.
const (
	maxRules    = 64
	maxPatterns = 256
	maxPattern  = 512
	maxKeys     = 32
	maxKeyText  = 16 << 10
	// MaxPayload is the largest payload or bundle.
	MaxPayload = 1 << 20
	// MaxSignatures is the largest number of signatures that a check reads for
	// one digest.
	MaxSignatures = 50
)

// Rule says that the images need a signature.
type Rule struct {
	// Images are patterns of references (imageref.Match), for example
	// "ghcr.io/acme/**".
	Images []string `yaml:"images" json:"images"`
	// Keys are the public keys. A signature of one of them is enough.
	Keys []string `yaml:"keys" json:"keys"`
}

// Key is a public key.
type Key struct {
	// ID is the fingerprint in the form of ssh-keygen: "SHA256:...".
	ID  string
	pub crypto.PublicKey
}

// ParseKey reads a PEM public key, or a line of an SSH public key.
func ParseKey(text string) (Key, error) {
	text = strings.TrimSpace(text)
	if len(text) > maxKeyText {
		return Key{}, errors.New("the key is too long")
	}
	var pub crypto.PublicKey
	if b, _ := pem.Decode([]byte(text)); b != nil {
		p, err := x509.ParsePKIXPublicKey(b.Bytes)
		if err != nil {
			return Key{}, errors.New("the PEM text is not a public key; give the text of the .pub file")
		}
		pub = p
	} else {
		p, _, _, _, err := ssh.ParseAuthorizedKey([]byte(text))
		if err != nil {
			return Key{}, errors.New("the key must be a PEM public key or a line of an SSH public key")
		}
		ck, ok := p.(ssh.CryptoPublicKey)
		if !ok {
			return Key{}, fmt.Errorf("the key type %s cannot sign images", p.Type())
		}
		pub = ck.CryptoPublicKey()
	}
	return newKey(pub)
}

func newKey(pub crypto.PublicKey) (Key, error) {
	switch k := pub.(type) {
	case ed25519.PublicKey:
	case *ecdsa.PublicKey:
		if k.Curve != elliptic.P256() && k.Curve != elliptic.P384() && k.Curve != elliptic.P521() {
			return Key{}, errors.New("an ECDSA key must use the curve P-256, P-384 or P-521")
		}
	case *rsa.PublicKey:
		if k.N.BitLen() < 2048 || k.N.BitLen() > 8192 {
			return Key{}, errors.New("an RSA key must have 2048 to 8192 bits")
		}
	default:
		return Key{}, errors.New("the key must be an Ed25519, ECDSA or RSA key")
	}
	p, err := ssh.NewPublicKey(pub)
	if err != nil {
		return Key{}, errors.New("the key is not valid")
	}
	return Key{ID: ssh.FingerprintSHA256(p), pub: pub}, nil
}

// CheckRules checks the signature rules of a settings file or of a policy.
func CheckRules(rules []Rule) error {
	if len(rules) > maxRules {
		return fmt.Errorf("signatures has %d rules; the limit is %d", len(rules), maxRules)
	}
	for i, r := range rules {
		at := fmt.Sprintf("signatures[%d]", i)
		switch {
		case len(r.Images) == 0 || len(r.Images) > maxPatterns:
			return fmt.Errorf("%s.images must have 1 to %d patterns of image references", at, maxPatterns)
		case len(r.Keys) == 0 || len(r.Keys) > maxKeys:
			return fmt.Errorf("%s.keys must have 1 to %d public keys", at, maxKeys)
		}
		for j, p := range r.Images {
			if p == "" || len(p) > maxPattern || strings.ContainsFunc(p, func(r rune) bool { return r <= ' ' || r > '~' }) {
				return fmt.Errorf("%s.images[%d] must be a pattern of 1 to %d printable characters with no spaces, for example ghcr.io/acme/**", at, j, maxPattern)
			}
		}
		for j, k := range r.Keys {
			if _, err := ParseKey(k); err != nil {
				return fmt.Errorf("%s.keys[%d]: %w", at, j, err)
			}
		}
	}
	return nil
}

// Need is the keys of one rule that an image matches.
type Need []Key

// Needs returns what the rules need for the image ref, one Need for each rule
// that matches. ref is in the form of the store, for example
// "ghcr.io/acme/tools:1". A key that ParseKey refuses stays out, so a rule with
// only such keys accepts no signature.
func Needs(rules []Rule, ref string) []Need {
	var out []Need
	for _, r := range rules {
		if !slices.ContainsFunc(r.Images, func(p string) bool { return imageref.Match(p, ref) }) {
			continue
		}
		n := Need{}
		for _, t := range r.Keys {
			if k, err := ParseKey(t); err == nil {
				n = append(n, k)
			}
		}
		out = append(out, n)
	}
	return out
}

// Met tells if the signatures of the keys signedBy (key IDs) are enough for all
// needs.
func Met(needs []Need, signedBy []string) bool {
	for _, n := range needs {
		if !slices.ContainsFunc(n, func(k Key) bool { return slices.Contains(signedBy, k.ID) }) {
			return false
		}
	}
	return true
}

// verify tells if sig is a signature of the key for data. cosign signs with
// SHA-256, and newer Sigstore clients take the hash of the size of the curve.
func (k Key) verify(data, sig []byte) bool {
	s256 := sha256.Sum256(data)
	switch p := k.pub.(type) {
	case ed25519.PublicKey:
		return ed25519.Verify(p, data, sig)
	case *rsa.PublicKey:
		return rsa.VerifyPKCS1v15(p, crypto.SHA256, s256[:], sig) == nil
	case *ecdsa.PublicKey:
		if ecdsa.VerifyASN1(p, s256[:], sig) {
			return true
		}
		switch p.Curve {
		case elliptic.P384():
			h := sha512.Sum384(data)
			return ecdsa.VerifyASN1(p, h[:], sig)
		case elliptic.P521():
			h := sha512.Sum512(data)
			return ecdsa.VerifyASN1(p, h[:], sig)
		}
	}
	return false
}

// simplePayload is the payload of a cosign signature.
type simplePayload struct {
	Critical struct {
		Identity struct {
			DockerReference string `json:"docker-reference"`
		} `json:"identity"`
		Image struct {
			DockerManifestDigest string `json:"docker-manifest-digest"`
		} `json:"image"`
		Type string `json:"type"`
	} `json:"critical"`
	Optional map[string]any `json:"optional"`
}

// payloadType is the type of a simplePayload.
const payloadType = "cosign container image signature"

// VerifySimple returns the IDs of the keys that made the signature sig
// (base64) of the simple signing payload for digest.
func VerifySimple(payload []byte, sig, digest string, keys []Key) []string {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sig))
	if err != nil || len(raw) == 0 {
		return nil
	}
	ids := signers(payload, raw, keys)
	if len(ids) == 0 {
		return nil
	}
	var p simplePayload
	if json.Unmarshal(payload, &p) != nil || p.Critical.Type != payloadType || p.Critical.Image.DockerManifestDigest != digest {
		return nil
	}
	return ids
}

func signers(data, sig []byte, keys []Key) []string {
	var ids []string
	for _, k := range keys {
		if k.verify(data, sig) {
			ids = append(ids, k.ID)
		}
	}
	return ids
}

// The types of a Sigstore bundle for an image signature.
const (
	BundleType    = "application/vnd.dev.sigstore.bundle"
	inTotoType    = "application/vnd.in-toto+json"
	signPredicate = "https://sigstore.dev/cosign/sign/v1"
)

// bundle is the part of a Sigstore bundle that VerifyBundle reads.
type bundle struct {
	MediaType    string `json:"mediaType"`
	DSSEEnvelope *struct {
		Payload     []byte `json:"payload"`
		PayloadType string `json:"payloadType"`
		Signatures  []struct {
			Sig []byte `json:"sig"`
		} `json:"signatures"`
	} `json:"dsseEnvelope"`
}

// VerifyBundle returns the IDs of the keys that signed the bundle for digest.
// The statement in it must be an image signature: an attestation, for example of
// a build, is not one.
func VerifyBundle(data []byte, digest string, keys []Key) []string {
	var b bundle
	if json.Unmarshal(data, &b) != nil || !strings.HasPrefix(b.MediaType, BundleType) || b.DSSEEnvelope == nil {
		return nil
	}
	e := b.DSSEEnvelope
	if e.PayloadType != inTotoType || len(e.Signatures) == 0 || len(e.Signatures) > MaxSignatures {
		return nil
	}
	var ids []string
	pae := preAuth(e.PayloadType, e.Payload)
	for _, s := range e.Signatures {
		ids = append(ids, signers(pae, s.Sig, keys)...)
	}
	if len(ids) == 0 {
		return nil
	}
	var st struct {
		PredicateType string `json:"predicateType"`
		Subject       []struct {
			Digest map[string]string `json:"digest"`
		} `json:"subject"`
	}
	if json.Unmarshal(e.Payload, &st) != nil || st.PredicateType != signPredicate {
		return nil
	}
	hexDigest, ok := strings.CutPrefix(digest, "sha256:")
	for _, s := range st.Subject {
		if got := s.Digest["sha256"]; ok && got != "" && got == hexDigest {
			return ids
		}
	}
	return nil
}

// preAuth is the text that a DSSE signature signs.
func preAuth(typ string, payload []byte) []byte {
	return append(fmt.Appendf(nil, "DSSEv1 %d %s %d ", len(typ), typ, len(payload)), payload...)
}

// Signature is a signature that Push sends to a registry.
type Signature struct {
	// Payload is the simple signing payload, and Sig is its signature.
	Payload []byte
	Sig     []byte
}

// ParseSigner reads a private key: a PEM key with no passphrase, or an OpenSSH
// key. passphrase asks for the passphrase of an SSH key; it can be nil.
// ParseSigner clears the passphrase after its use.
func ParseSigner(data []byte, passphrase func() ([]byte, error)) (crypto.Signer, Key, error) {
	raw, err := ssh.ParseRawPrivateKey(data)
	var pe *ssh.PassphraseMissingError
	if errors.As(err, &pe) {
		if passphrase == nil {
			return nil, Key{}, errors.New("the private key needs a passphrase")
		}
		pw, perr := passphrase()
		if perr != nil {
			return nil, Key{}, perr
		}
		defer clear(pw)
		raw, err = ssh.ParseRawPrivateKeyWithPassphrase(data, pw)
	}
	if err != nil {
		if bytes.Contains(data, []byte("ENCRYPTED SIGSTORE PRIVATE KEY")) || bytes.Contains(data, []byte("ENCRYPTED COSIGN PRIVATE KEY")) {
			return nil, Key{}, errors.New("the file is an encrypted cosign key; sign with the cosign program, or use an SSH key")
		}
		return nil, Key{}, errors.New("cannot read the private key: it must be an OpenSSH key or a PEM key, and its passphrase must be correct")
	}
	if p, ok := raw.(*ed25519.PrivateKey); ok {
		raw = *p
	}
	s, ok := raw.(crypto.Signer)
	if !ok {
		return nil, Key{}, errors.New("the private key cannot sign")
	}
	k, err := newKey(s.Public())
	return s, k, err
}

// Sign signs the image with the digest for the repository repo.
func Sign(s crypto.Signer, repo, digest string) (*Signature, error) {
	var p simplePayload
	p.Critical.Identity.DockerReference = repo
	p.Critical.Image.DockerManifestDigest = digest
	p.Critical.Type = payloadType
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	data, opts := payload, crypto.SignerOpts(crypto.Hash(0))
	if _, ok := s.Public().(ed25519.PublicKey); !ok {
		h := sha256.Sum256(payload)
		data, opts = h[:], crypto.SHA256
	}
	sig, err := s.Sign(nil, data, opts)
	if err != nil {
		return nil, err
	}
	return &Signature{Payload: payload, Sig: sig}, nil
}

// CheckSignature checks a signature that a client sends for digest: it must be
// a simple signing payload for it, with a signature. The key is not known.
func CheckSignature(s Signature, digest string) error {
	var p simplePayload
	if len(s.Payload) > MaxPayload || len(s.Sig) == 0 || len(s.Sig) > 2048 || json.Unmarshal(s.Payload, &p) != nil ||
		p.Critical.Type != payloadType || p.Critical.Image.DockerManifestDigest != digest {
		return errors.New("the signature is not for this image")
	}
	return nil
}
