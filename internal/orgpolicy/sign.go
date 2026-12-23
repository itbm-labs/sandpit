package orgpolicy

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"aead.dev/minisign"
)

// Keygen makes a new minisign key pair for the organisation policy. It
// returns the public key file and the secret key file, in the formats of
// the minisign tool, so that the minisign tool can use the keys too.
//
// With a password, the secret key file is encrypted with the password, as
// "minisign -G" does. The scrypt key derivation of minisign needs about
// 1 GiB of memory for some seconds. With an empty password, the secret key
// file is not encrypted, as "minisign -G -W" does.
//
// The caller must never log or show the secret key file. Write it with
// WriteKeyFiles.
func Keygen(password string) (pub, sec []byte, err error) {
	pk, sk, err := minisign.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("make a key: %w", err)
	}
	if pub, err = (PublicKey{key: pk}).MarshalText(); err != nil {
		return nil, nil, err
	}
	if password == "" {
		sec, err = sk.MarshalText()
	} else {
		sec, err = minisign.EncryptKey(password, sk)
	}
	if err != nil {
		return nil, nil, errors.New("encode the secret key")
	}
	return pub, append(sec, '\n'), nil
}

// WriteKeyFiles writes a key pair of Keygen: the public key file to
// pubPath with mode 0644, and the secret key file to secPath with mode
// 0600. It refuses to write over a file that exists. When it cannot write
// the second file, it removes the first.
func WriteKeyFiles(pubPath, secPath string, pub, sec []byte) error {
	if pubPath == secPath {
		return errors.New("the public key file and the secret key file must be different files")
	}
	if err := writeNew(secPath, sec, 0o600); err != nil {
		return fmt.Errorf("write the secret key file: %w", err)
	}
	if err := writeNew(pubPath, pub, 0o644); err != nil {
		os.Remove(secPath)
		return fmt.Errorf("write the public key file: %w", err)
	}
	return nil
}

// writeNew writes data to a new file with the mode perm. It refuses to
// write over a file or to follow a link at path.
func writeNew(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s exists; the command does not write over a file", path)
		}
		return err
	}
	// The umask can remove bits, but never add them. Set the mode, so
	// that a file is never wider than perm.
	if err := f.Chmod(perm); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// Sign signs an organisation policy document with a secret key file of
// Keygen or of the minisign tool, and returns the signature file
// (org-policy.yaml.minisig). It decrypts an encrypted secret key with
// password. It refuses a document that is not valid (ParseDocument), so
// that an administrator does not deploy a bundle that the daemon refuses.
// It does not compare the times of the document with the clock.
//
// The signature is a prehashed Ed25519 signature ("ED"), as the minisign
// tool makes by default. Its trusted comment starts with CommentPrefix,
// then the name and the serial of the policy, and the time of the
// signature.
//
// The error never holds the secret key or the password.
func Sign(sec []byte, password string, doc []byte) ([]byte, error) {
	return signAt(sec, password, doc, time.Now())
}

func signAt(sec []byte, password string, doc []byte, now time.Time) ([]byte, error) {
	d, err := ParseDocument(doc)
	if err != nil {
		return nil, err
	}
	sk, err := parseSecretKey(sec, password)
	if err != nil {
		return nil, err
	}
	trusted := fmt.Sprintf("%s name:%s serial:%d timestamp:%d", CommentPrefix, d.Metadata.Name, d.Metadata.Serial, now.Unix())
	untrusted := "sandpit organisation policy signature, key ID " + keyID(sk.ID())
	r := minisign.NewReader(bytes.NewReader(doc))
	if _, err := io.Copy(io.Discard, r); err != nil {
		return nil, err
	}
	return r.SignWithComments(sk, trusted, untrusted), nil
}

// MaxSecretKey is the largest secret key file in bytes.
const MaxSecretKey = 4 << 10

// parseSecretKey reads a minisign secret key file. The error never holds
// the key or the password.
func parseSecretKey(sec []byte, password string) (minisign.PrivateKey, error) {
	if len(sec) > MaxSecretKey {
		return minisign.PrivateKey{}, fmt.Errorf("the secret key file has more than %d bytes", MaxSecretKey)
	}
	if !bytes.HasPrefix(sec, []byte("untrusted comment: ")) || bytes.Count(bytes.TrimRight(sec, "\r\n"), []byte("\n")) != 1 {
		return minisign.PrivateKey{}, errors.New("the secret key file is not a minisign secret key: it must have an untrusted comment line and one line of base64")
	}
	if minisign.IsEncrypted(sec) {
		if password == "" {
			return minisign.PrivateKey{}, errors.New("the secret key is encrypted; give its password")
		}
		sk, err := minisign.DecryptKey(password, sec)
		if err != nil {
			return minisign.PrivateKey{}, errors.New("cannot decrypt the secret key: the password is wrong, or the file is not a minisign secret key")
		}
		return sk, nil
	}
	var sk minisign.PrivateKey
	if err := sk.UnmarshalText(sec); err != nil {
		return minisign.PrivateKey{}, errors.New("the secret key file is not a minisign secret key")
	}
	return sk, nil
}

// SignatureKeyID returns the ID of the key that made a signature file, as
// 16 hex digits. The CLI uses it to tell which key a bundle needs.
func SignatureKeyID(sig []byte) (string, error) {
	s, err := parseSignature(sig)
	if err != nil {
		return "", err
	}
	return keyID(s.sig.KeyID), nil
}
