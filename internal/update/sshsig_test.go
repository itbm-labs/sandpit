package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha512"
	"encoding/base64"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/packaging/release"
)

func newSigner(t testing.TB) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromSigner(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// sshSign signs a message as "ssh-keygen -Y sign" does.
func sshSign(t testing.TB, key ssh.Signer, namespace string, message []byte) []byte {
	t.Helper()
	h := sha512.Sum512(message)
	sig, err := key.Sign(rand.Reader, append([]byte(sigMagic), ssh.Marshal(struct {
		Namespace, Reserved, Hash string
		Sum                       []byte
	}{namespace, "", "sha512", h[:]})...))
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: append([]byte(sigMagic), ssh.Marshal(struct {
		Version                   uint32
		Key                       []byte
		Namespace, Reserved, Hash string
		Signature                 []byte
	}{1, key.PublicKey().Marshal(), namespace, "", "sha512", ssh.Marshal(sig)})...)})
}

func TestVerifySignature(t *testing.T) {
	key, old, other := newSigner(t), newSigner(t), newSigner(t)
	keys := []ssh.PublicKey{old.PublicKey(), key.PublicKey()}
	msg := []byte("checksums\n")
	good := sshSign(t, key, Signer, msg)
	for _, sig := range [][]byte{good, sshSign(t, old, Signer, msg)} {
		if err := VerifySignature(keys, msg, sig); err != nil {
			t.Errorf("a good signature: %v", err)
		}
	}
	for _, c := range []struct {
		name string
		msg  string
		sig  []byte
		want string
	}{
		{"another message", "checksum\n", good, "ssh:"},
		{"another key", "checksums\n", sshSign(t, other, Signer, msg), "another key"},
		{"another namespace", "checksums\n", sshSign(t, key, "file", msg), `it is for "file"`},
		{"empty", "checksums\n", nil, "not an OpenSSH signature"},
		{"a page", "checksums\n", []byte("<html>"), "not an OpenSSH signature"},
		{"two signatures", "checksums\n", append(bytes.Clone(good), good...), "not an OpenSSH signature"},
		{"another PEM type", "checksums\n", bytes.ReplaceAll(good, []byte("SSH SIGNATURE"), []byte("PUBLIC KEY")), "not an OpenSSH signature"},
		{"cut", "checksums\n", pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: decode(good)[:90]}), "not good"},
		{"large", "checksums\n", bytes.Repeat([]byte("a"), maxSignature+1), "too large"},
	} {
		if err := VerifySignature(keys, []byte(c.msg), c.sig); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	if err := VerifySignature(nil, msg, good); err == nil {
		t.Error("a signature is good with no key")
	}
	// A changed byte at each place is never good.
	raw := decode(good)
	for i := range raw {
		b := bytes.Clone(raw)
		b[i] ^= 1
		if VerifySignature(keys, msg, pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: b})) == nil {
			t.Errorf("a signature with a changed byte %d is good", i)
		}
	}
}

func decode(sig []byte) []byte {
	b, _ := pem.Decode(sig)
	return b.Bytes
}

// TestSSHKeygen checks that ssh-keygen and this package agree. The release
// job signs with ssh-keygen.
func TestSSHKeygen(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("this computer has no ssh-keygen")
	}
	dir := t.TempDir()
	key, msg := filepath.Join(dir, "key"), filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(msg, []byte("checksums\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-q", "-t", "ed25519", "-N", "", "-f", key}, {"-q", "-Y", "sign", "-f", key, "-n", Signer, msg}} {
		if out, err := exec.Command("ssh-keygen", args...).CombinedOutput(); err != nil {
			t.Fatalf("ssh-keygen %q: %v\n%s", args, err, out)
		}
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	sig, err := os.ReadFile(msg + ".sig")
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(pub))
	keys, err := ParseSigners("# a comment\n\n" + Signer + ` namespaces="` + Signer + `" ` + f[0] + " " + f[1] + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifySignature(keys, []byte("checksums\n"), sig); err != nil {
		t.Error(err)
	}
}

// TestAllowedSigners checks the keys of this build.
func TestAllowedSigners(t *testing.T) {
	if _, err := ParseSigners(release.AllowedSigners); err != nil {
		t.Error(err)
	}
}

func TestParseSigners(t *testing.T) {
	line := func(k ssh.PublicKey) string { return k.Type() + " " + base64.StdEncoding.EncodeToString(k.Marshal()) }
	key := newSigner(t).PublicKey()
	good := Signer + ` namespaces="` + Signer + `" `
	keys, err := ParseSigners(good + line(key) + "\n" + good + line(newSigner(t).PublicKey()))
	if err != nil || len(keys) != 2 || !bytes.Equal(keys[0].Marshal(), key.Marshal()) {
		t.Fatalf("keys: %v, %v", keys, err)
	}
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(rsaKey.Marshal())
	for _, l := range []string{
		"* " + line(key),
		Signer + " " + line(key),
		Signer + ` namespaces="file" ` + line(key),
		Signer + ` cert-authority,namespaces="` + Signer + `" ` + line(key),
		good + line(rsaKey),
		good + "ssh-ed25519 " + b64,
		good + "ssh-ed25519 !!!",
		good + "ssh-ed25519 AAAA",
	} {
		if _, err := ParseSigners(l); err == nil {
			t.Errorf("ParseSigners takes %.60q", l)
		}
	}
}

func FuzzVerifySignature(f *testing.F) {
	key := newSigner(f)
	msg := []byte("checksums\n")
	f.Add(decode(sshSign(f, key, Signer, msg)))
	f.Add([]byte(sigMagic))
	good := decode(sshSign(f, key, Signer, msg))
	f.Fuzz(func(t *testing.T, blob []byte) {
		err := VerifySignature([]ssh.PublicKey{key.PublicKey()}, msg, pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: blob}))
		if err == nil && !bytes.Equal(blob, good) {
			t.Errorf("another signature is good: %x", blob)
		}
	})
}
