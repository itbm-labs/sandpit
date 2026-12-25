//go:build unix

package installer

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const signer = "sandpit-release"

// newKey makes a key pair with ssh-keygen. It returns the file of the
// private key and the line for allowed_signers.
func newKey(t *testing.T) (file, line string) {
	t.Helper()
	file = filepath.Join(t.TempDir(), "key")
	keygen(t, nil, "-q", "-t", "ed25519", "-N", "", "-C", "somebody@computer", "-f", file)
	pub, err := os.ReadFile(file + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(pub))
	return file, signer + ` namespaces="` + signer + `" ` + f[0] + " " + f[1]
}

func keygen(t *testing.T, in []byte, args ...string) []byte {
	t.Helper()
	p, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("this computer has no ssh-keygen")
	}
	cmd := exec.Command(p, args...)
	cmd.Stdin = strings.NewReader(string(in))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ssh-keygen %q: %v\n%s", args, err, stderr.String())
	}
	return out
}

// sign signs the checksums.txt of a release.
func (s *server) sign(t *testing.T, version, key, namespace string) {
	t.Helper()
	s.set(version, "checksums.txt.sig", keygen(t, s.get(version, "checksums.txt"), "-Y", "sign", "-f", key, "-n", namespace))
}

// withKeys puts public keys into the function release_keys of the script.
func withKeys(t *testing.T, text string, lines ...string) string {
	t.Helper()
	const head = "release_keys() {\n\tcat <<'EOF'\n"
	before, after, ok := strings.Cut(text, head)
	if !ok {
		t.Fatal("the script has no release_keys")
	}
	_, after, ok = strings.Cut("\n"+after, "\nEOF\n")
	if !ok {
		t.Fatal("release_keys has no end")
	}
	return before + head + strings.Join(append(lines, "EOF"), "\n") + "\n" + after
}

func TestSignature(t *testing.T) {
	each(t, func(t *testing.T, sh []string) {
		key, line := newKey(t)
		old, oldLine := newKey(t)
		wrong, _ := newKey(t)
		s := newServer(t)
		s.release(t, "0.1.0")
		h := newHost(t, s, sh, "curl", "ssh-keygen")
		h.script = withKeys(t, h.script, oldLine, line)
		prefix := filepath.Join(h.home, "p")
		none := func() {
			t.Helper()
			if l := tree(t, h.home); len(l) > 0 {
				t.Fatalf("files: %q", l)
			}
		}

		h.mustRun(1, []string{"the release 0.1.0 has no signature", "Nothing is installed."}, "--prefix", prefix)
		// --skip-signature is only for a computer that cannot check it.
		h.mustRun(1, []string{"the release 0.1.0 has no signature"}, "--prefix", prefix, "--skip-signature")
		for _, c := range []struct{ name, key, namespace string }{{"another key", wrong, signer}, {"another namespace", key, "file"}} {
			s.sign(t, "0.1.0", c.key, c.namespace)
			if out, code := h.run("--prefix", prefix); code != 1 || !strings.Contains(out, "the signature of the release 0.1.0 is wrong") {
				t.Fatalf("%s: exit code %d:\n%s", c.name, code, out)
			}
		}
		s.sign(t, "0.1.0", key, signer)
		sums := s.get("0.1.0", "checksums.txt")
		s.set("0.1.0", "checksums.txt", append([]byte(strings.Repeat("0", 64)+"  other\n"), sums...))
		h.mustRun(1, []string{"the signature of the release 0.1.0 is wrong"}, "--prefix", prefix)
		s.set("0.1.0", "checksums.txt", []byte("made-up\n"))
		s.set("0.1.0", "checksums.txt.sig", []byte("made-up\n"))
		h.mustRun(1, nil, "--prefix", prefix)
		none()

		s.set("0.1.0", "checksums.txt", sums)
		s.sign(t, "0.1.0", key, signer)
		h.mustRun(0, []string{"The signature of the release 0.1.0 is good.", "Sandpit 0.1.0 is installed in"}, "--prefix", prefix)
		// The old key is still good.
		s.release(t, "0.2.0")
		s.sign(t, "0.2.0", old, signer)
		h.mustRun(0, []string{"The signature of the release 0.2.0 is good.", "Sandpit 0.2.0 is installed in"}, "--prefix", prefix)

		// An answer with the signed files of an old release.
		s.release(t, "0.3.0")
		for _, f := range []string{"checksums.txt", "checksums.txt.sig"} {
			s.set("0.3.0", f, s.get("0.1.0", f))
		}
		h.mustRun(1, []string{noFile("0.3.0")}, "--prefix", prefix, "--version", "0.3.0")
		s.status["download/v0.2.0/checksums.txt.sig"] = http.StatusForbidden
		h.mustRun(1, []string{"cannot download " + s.URL + "/releases/download/v0.2.0/checksums.txt.sig"}, "--prefix", prefix, "--version", "0.2.0")
	})
}

// TestNoSSHKeygen checks a computer that cannot check the OpenSSH signature.
func TestNoSSHKeygen(t *testing.T) {
	key, line := newKey(t)
	s := newServer(t)
	s.release(t, "0.1.0")
	s.sign(t, "0.1.0", key, signer)
	s.set("0.1.0", "checksums.txt.sigstore.json", []byte("bundle"))
	for _, old := range []bool{false, true} {
		h := newHost(t, s, []string{"sh"}, "curl")
		h.script = withKeys(t, h.script, line)
		if old {
			h.fake("ssh-keygen", "echo 'ssh-keygen: unknown option -- Y' >&2; echo 'usage: ssh-keygen ...' >&2; exit 1")
		}
		prefix := filepath.Join(h.home, "p")
		h.mustRun(1, []string{"cannot check the signature of the release", "--skip-signature"}, "--prefix", prefix)
		h.mustRun(0, []string{"Warning: the signature of the release is not checked", "Sandpit 0.1.0 is installed in"}, "--prefix", prefix, "--skip-signature")
	}

	// cosign can check the other signature.
	h := newHost(t, s, []string{"sh"}, "curl")
	h.script = withKeys(t, h.script, line)
	h.fake("cosign", `echo "cosign $*" >>"$FAKE_LOG"; [ ! -e "$FAKE_LOG.bad" ] || { echo made-up cosign error; exit 1; }`)
	prefix := filepath.Join(h.home, "p")
	if err := os.WriteFile(h.log()+".bad", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(1, []string{"made-up cosign error", "the cosign signature of the release 0.1.0 is wrong"}, "--prefix", prefix, "--skip-signature")
	if err := os.Remove(h.log() + ".bad"); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, []string{"The cosign signature of the release 0.1.0 is good."}, "--prefix", prefix)
	if want := "--certificate-identity https://github.com/itbm-labs/sandpit/.github/workflows/release.yml@refs/tags/v0.1.0 "; !strings.Contains(strings.Join(h.calls(), "\n"), want) {
		t.Errorf("cosign got %q", h.calls())
	}
}
