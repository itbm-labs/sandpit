package update

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
)

// This file checks the OpenSSH signature of checksums.txt, as "ssh-keygen
// -Y verify" does. The format is in PROTOCOL.sshsig of OpenSSH.

// Signer is the identity of the release key in allowed_signers, and the
// namespace of its signatures. scripts/install.sh and scripts/release-key.sh
// have the same name.
const Signer = "sandpit-release"

// sigMagic starts the signature and the signed data.
const sigMagic = "SSHSIG"

// maxSignature is the largest size of a signature file. A signature of an
// ed25519 key has about 300 bytes.
const maxSignature = 16 << 10

// ParseSigners reads the public keys of packaging/release/allowed_signers.
// It takes only the lines that scripts/release-key.sh writes: other options
// of the format could limit a key, and must not be lost.
func ParseSigners(text string) ([]ssh.PublicKey, error) {
	var keys []ssh.PublicKey
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 4 || f[0] != Signer || f[1] != `namespaces="`+Signer+`"` || f[2] != ssh.KeyAlgoED25519 {
			return nil, fmt.Errorf("the line %q is not from scripts/release-key.sh", line)
		}
		data, err := base64.StdEncoding.DecodeString(f[3])
		if err != nil {
			return nil, fmt.Errorf("the key of the line %q: %w", line, err)
		}
		k, err := ssh.ParsePublicKey(data)
		if err != nil {
			return nil, fmt.Errorf("the key of the line %q: %w", line, err)
		}
		if k.Type() != ssh.KeyAlgoED25519 {
			return nil, fmt.Errorf("the line %q has a key of the type %s", line, k.Type())
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// errSignature is the reason for a signature that is not good.
var errSignature = errors.New("the signature is not good")

// VerifySignature checks the armoured OpenSSH signature sig of message. One
// of the keys must have made it, in the namespace Signer.
func VerifySignature(keys []ssh.PublicKey, message, sig []byte) error {
	if len(sig) > maxSignature {
		return fmt.Errorf("%w: the file is too large", errSignature)
	}
	block, rest := pem.Decode(sig)
	if block == nil || block.Type != "SSH SIGNATURE" || len(block.Headers) > 0 || len(bytes.TrimSpace(rest)) > 0 {
		return fmt.Errorf("%w: the file is not an OpenSSH signature", errSignature)
	}
	blob, ok := bytes.CutPrefix(block.Bytes, []byte(sigMagic))
	if !ok {
		return fmt.Errorf("%w: the file is not an OpenSSH signature", errSignature)
	}
	var s struct {
		Version       uint32
		PublicKey     []byte
		Namespace     string
		Reserved      []byte
		HashAlgorithm string
		Signature     []byte
	}
	if err := ssh.Unmarshal(blob, &s); err != nil {
		return fmt.Errorf("%w: %w", errSignature, err)
	}
	if s.Version != 1 {
		return fmt.Errorf("%w: it has the version %d", errSignature, s.Version)
	}
	if s.Namespace != Signer {
		return fmt.Errorf("%w: it is for %.40q and not for a release", errSignature, s.Namespace)
	}
	var key ssh.PublicKey
	for _, k := range keys {
		if bytes.Equal(k.Marshal(), s.PublicKey) {
			key = k
		}
	}
	if key == nil {
		return fmt.Errorf("%w: another key made it", errSignature)
	}
	var hash []byte
	switch s.HashAlgorithm {
	case "sha512":
		h := sha512.Sum512(message)
		hash = h[:]
	case "sha256":
		h := sha256.Sum256(message)
		hash = h[:]
	default:
		return fmt.Errorf("%w: it has the hash algorithm %.40q", errSignature, s.HashAlgorithm)
	}
	var signature ssh.Signature
	if err := ssh.Unmarshal(s.Signature, &signature); err != nil {
		return fmt.Errorf("%w: %w", errSignature, err)
	}
	signed := append([]byte(sigMagic), ssh.Marshal(struct {
		Namespace     string
		Reserved      []byte
		HashAlgorithm string
		Hash          []byte
	}{s.Namespace, s.Reserved, s.HashAlgorithm, hash})...)
	if err := key.Verify(signed, &signature); err != nil {
		return fmt.Errorf("%w: %w", errSignature, err)
	}
	return nil
}
