package orgpolicy

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/blake2b"
	"golang.org/x/crypto/scrypt"
)

// testNow is the clock of most tests. The document of testDoc is valid
// at this time.
var testNow = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

// testHookExec is the absolute path of the exec hook of testDoc on this
// system.
var testHookExec = func() string {
	if runtime.GOOS == "windows" {
		return `C:\acme\hook.exe`
	}
	return "/usr/local/bin/acme-hook"
}()

// testDoc is a valid document with each key.
var testDoc = strings.Replace(testDocText, "/usr/local/bin/acme-hook", testHookExec, 1)

const testDocText = `apiVersion: sandpit.dev/v1
kind: OrgPolicy
metadata:
  name: acme-eng
  serial: 7
  issued: 2026-12-01T00:00:00Z
  expires: 2027-03-01T00:00:00Z
network:
  mode: closed
  preset: ""
  max_preset: balanced
  approvals: off
  rules:
    - allow: network
      hosts: ["api.anthropic.com", "*.npmjs.org"]
    - deny: network
      id: no-paste
      hosts: ["*.pastebin.com"]
    - allow: http
      hosts: ["api.github.com"]
      methods: [GET]
      paths: ["/repos/**"]
  decision_hooks:
    - url: https://opa.acme.example/v1/sandpit
      timeout: 5s
    - exec: /usr/local/bin/acme-hook
sandboxes:
  backends: [libkrun, vz, openvmm]
  workspace_modes: [direct, review]
  ssh_agent: off
  browser_shim: allowed
  docker: on
  plugins: off
  display: off
secrets:
  helpers: [vault, 1password]
  import_env: off
kits:
  allowed: ["ghcr.io/acme/kits/**"]
  denied_capabilities: [docker-auth@1, com.docker.sandbox/privileged]
mirror:
  host_credentials: off
event_sinks:
  - name: acme-siem
    type: syslog
    network: tls
    address: siem.acme.example:6514
    format: ocsf
`

// minimalDoc is a valid document with the required keys only.
const minimalDoc = `apiVersion: sandpit.dev/v1
kind: OrgPolicy
metadata:
  name: small
  serial: 1
  issued: 2026-12-01T00:00:00Z
  expires: 2027-03-01T00:00:00Z
`

// docWithSerial returns minimalDoc with another serial.
func docWithSerial(serial string) string {
	return strings.Replace(minimalDoc, "serial: 1", "serial: "+serial, 1)
}

// testKey is a key pair with no password.
type testKey struct {
	pub, sec []byte
	key      PublicKey
}

func newTestKey(t testing.TB) testKey {
	t.Helper()
	pub, sec, err := Keygen("")
	if err != nil {
		t.Fatal(err)
	}
	k, err := ParsePublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return testKey{pub: pub, sec: sec, key: k}
}

// sign signs a document with the key.
func (k testKey) sign(t testing.TB, doc string) []byte {
	t.Helper()
	sig, err := signAt(k.sec, "", []byte(doc), testNow)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// writeFile writes a file with the mode perm.
func writeFile(t testing.TB, path string, data []byte, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

// bundleDir makes a folder with a signed bundle of doc and the key, and
// returns its path. Each folder has mode 0755 and each file mode 0644.
func bundleDir(t testing.TB, k testKey, doc string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "org-policy")
	writeBundle(t, dir, []byte(doc), k.sign(t, doc), k.pub)
	return dir
}

// writeBundle writes the parts of a bundle. A nil part is not written.
func writeBundle(t testing.TB, dir string, doc, sig []byte, keys ...[]byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, KeysDir), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{dir, filepath.Join(dir, KeysDir)} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if doc != nil {
		writeFile(t, filepath.Join(dir, PolicyFile), doc, 0o644)
	}
	if sig != nil {
		writeFile(t, filepath.Join(dir, SignatureFile), sig, 0o644)
	}
	for i, k := range keys {
		writeFile(t, filepath.Join(dir, KeysDir, "key"+string(rune('a'+i))+KeySuffix), k, 0o644)
	}
}

// needSafeTemp skips a test when the temporary folder of the test fails
// the owner check of the test user, for example because a folder above
// it can be changed by other users.
func needSafeTemp(t testing.TB) {
	t.Helper()
	dir := t.TempDir()
	if _, err := testRule().checkDir(dir); err != nil {
		t.Skipf("the temporary folder fails the owner check: %v", err)
	}
}

// loadTest loads a bundle with the owner rule of the test user.
func loadTest(dir string, now time.Time) (*Bundle, Status) { return load(dir, now, testRule()) }

// encryptTestKey encrypts an unencrypted minisign secret key file with a
// password, as minisign does, but with a small scrypt cost, so that tests
// run fast. The format: key type "Ed", KDF "Sc", hash "B2", 32 bytes of
// salt, the scrypt ops and memory limits, then the key ID and the key with
// a BLAKE2b checksum, XOR the scrypt key stream.
func encryptTestKey(t testing.TB, sec []byte, password string) []byte {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(string(sec)), "\n")
	raw, err := base64.StdEncoding.DecodeString(lines[len(lines)-1])
	if err != nil || len(raw) != 158 {
		t.Fatalf("not an unencrypted minisign secret key: %v", err)
	}
	plain := raw[54:126]
	var salt [32]byte
	if _, err := rand.Read(salt[:]); err != nil {
		t.Fatal(err)
	}
	// These limits give N = 1024, r = 8 and p = 1 in the conversion of
	// minisign: about 1 MiB of memory.
	const ops, mem = 1 << 15, 1 << 24
	stream, err := scrypt.Key([]byte(password), salt[:], 1024, 8, 1, 104)
	if err != nil {
		t.Fatal(err)
	}
	msg := append([]byte{0x45, 0x64}, plain...)
	sum := blake2b.Sum256(msg)
	ct := append(bytes.Clone(plain), sum[:]...)
	for i := range ct {
		ct[i] ^= stream[i]
	}
	out := make([]byte, 0, 158)
	out = binary.LittleEndian.AppendUint16(out, 0x6445)
	out = binary.LittleEndian.AppendUint16(out, 0x6353)
	out = binary.LittleEndian.AppendUint16(out, 0x3242)
	out = append(out, salt[:]...)
	out = binary.LittleEndian.AppendUint64(out, ops)
	out = binary.LittleEndian.AppendUint64(out, mem)
	out = append(out, ct...)
	return []byte("untrusted comment: minisign encrypted secret key\n" + base64.StdEncoding.EncodeToString(out) + "\n")
}
