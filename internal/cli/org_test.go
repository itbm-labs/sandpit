package cli

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"aead.dev/minisign"
	"golang.org/x/crypto/blake2b"
	"golang.org/x/crypto/scrypt"

	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// orgTestDoc returns a valid organisation policy document that expires
// after the duration valid from now.
func orgTestDoc(name string, serial int, valid time.Duration) string {
	now := time.Now().UTC().Truncate(time.Second)
	return "apiVersion: sandpit.dev/v1\nkind: OrgPolicy\nmetadata:\n" +
		"  name: " + name + "\n" +
		"  serial: " + strconv.Itoa(serial) + "\n" +
		"  issued: " + now.Add(min(valid, 0)-time.Hour).Format(time.RFC3339) + "\n" +
		"  expires: " + now.Add(valid).Format(time.RFC3339) + "\n" +
		"network:\n  mode: closed\n  rules:\n    - allow: network\n      hosts: [\"api.example.com\"]\n"
}

// secretKeyLine returns the base64 line of a secret key file: the secret.
func secretKeyLine(t *testing.T, sec []byte) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(string(sec)), "\n")
	if len(lines) != 2 {
		t.Fatalf("secret key file has %d lines", len(lines))
	}
	return lines[1]
}

// noSecretOutput fails the test when the output of the last command holds
// one of the secrets.
func noSecretOutput(t *testing.T, h *harness, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if s == "" {
			continue
		}
		if strings.Contains(h.out(), s) || strings.Contains(h.errs(), s) {
			t.Errorf("a secret is in the output: stdout %q, stderr %q", h.out(), h.errs())
		}
	}
}

// cheapEncryptedKey returns a minisign key pair with a secret key that is
// encrypted with password, as "minisign -G" makes it, but with the lowest
// scrypt cost. The cost is in the key file, so decryption is fast too.
func cheapEncryptedKey(t *testing.T, password string) (pub, sec []byte) {
	t.Helper()
	pub, plain, err := orgpolicy.Keygen("")
	if err != nil {
		t.Fatal(err)
	}
	b, err := base64.StdEncoding.DecodeString(secretKeyLine(t, plain))
	if err != nil || len(b) != 158 {
		t.Fatalf("decode the secret key: %v (%d bytes)", err, len(b))
	}
	const (
		ops = 1 << 15 // the lowest ops limit of minisign
		mem = 1 << 24 // with ops < mem/32: N = 1024, r = 8, p = 1
	)
	binary.LittleEndian.PutUint16(b[2:], 0x6353) // "Sc": scrypt
	salt := b[6:38]
	if _, err := rand.Read(salt); err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint64(b[38:], ops)
	binary.LittleEndian.PutUint64(b[46:], mem)
	msg := append([]byte{0x45, 0x64}, b[54:126]...) // EdDSA, then the key ID and the key
	sum := blake2b.Sum256(msg)
	copy(b[126:], sum[:])
	ks, err := scrypt.Key([]byte(password), salt, 1024, 8, 1, 104)
	if err != nil {
		t.Fatal(err)
	}
	for i, k := range ks {
		b[54+i] ^= k
	}
	sec = []byte("untrusted comment: minisign encrypted secret key\n" + base64.StdEncoding.EncodeToString(b) + "\n")
	if !minisign.IsEncrypted(sec) {
		t.Fatal("the key is not encrypted")
	}
	if _, err := minisign.DecryptKey(password, sec); err != nil {
		t.Fatalf("decrypt the test key: %v", err)
	}
	return pub, sec
}

func writeTestFile(t *testing.T, path string, data []byte, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, perm); err != nil {
		t.Fatal(err)
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestPolicyOrgKeygenNoPassword(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "policy", "org", "keygen", "--no-password", "--public-key", "acme.pub", "--secret-key", "keys/../acme.key")
	pubFile, secFile := filepath.Join(h.wd, "acme.pub"), filepath.Join(h.wd, "acme.key")
	pub, err := os.ReadFile(pubFile)
	if err != nil {
		t.Fatal(err)
	}
	sec, err := os.ReadFile(secFile)
	if err != nil {
		t.Fatal(err)
	}
	if minisign.IsEncrypted(sec) {
		t.Error("the secret key is encrypted")
	}
	k, err := orgpolicy.ParsePublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if m := fileMode(t, secFile); m != 0o600 {
			t.Errorf("secret key mode %o, want 600", m)
		}
		if m := fileMode(t, pubFile); m != 0o644 {
			t.Errorf("public key mode %o, want 644", m)
		}
	}
	if !strings.Contains(h.out(), "Key ID:") || !strings.Contains(h.out(), k.ID()) || !strings.Contains(h.out(), secFile) {
		t.Errorf("output %q", h.out())
	}
	if !strings.Contains(h.errs(), "not encrypted") {
		t.Errorf("no warning for a key that is not encrypted: %q", h.errs())
	}
	noSecretOutput(t, h, secretKeyLine(t, sec))

	// Keygen never writes over a file.
	if code := h.run("policy", "org", "keygen", "--no-password", "--public-key", "other.pub", "--secret-key", "acme.key"); code != 125 || !strings.Contains(h.errs(), "exists") {
		t.Errorf("existing secret key: exit %d, %q", code, h.errs())
	}
	if code := h.run("policy", "org", "keygen", "--no-password", "--public-key", "acme.pub", "--secret-key", "other.key"); code != 125 || !strings.Contains(h.errs(), "exists") {
		t.Errorf("existing public key: exit %d, %q", code, h.errs())
	}
	if after, _ := os.ReadFile(secFile); string(after) != string(sec) {
		t.Error("keygen changed the secret key file")
	}
	for _, f := range []string{"other.pub", "other.key"} {
		if _, err := os.Stat(filepath.Join(h.wd, f)); err == nil {
			t.Errorf("keygen wrote %s after a refusal", f)
		}
	}

	// --format json holds no secret either.
	h.mustRun(0, "--format", "json", "policy", "org", "keygen", "--no-password", "--public-key", "j.pub", "--secret-key", "j.key")
	var res orgKeygenResult
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil {
		t.Fatalf("json: %v (%s)", err, h.out())
	}
	jsec, _ := os.ReadFile(filepath.Join(h.wd, "j.key"))
	if res.KeyID == "" || res.Encrypted || res.SecretKeyFile != filepath.Join(h.wd, "j.key") {
		t.Errorf("json %+v", res)
	}
	noSecretOutput(t, h, secretKeyLine(t, jsec))
}

func TestPolicyOrgKeygenErrors(t *testing.T) {
	h := newHarness(t)
	// No terminal and no password flag: keygen cannot ask.
	if code := h.run("policy", "org", "keygen"); code != 125 || !strings.Contains(h.errs(), "--password-file") || !strings.Contains(h.errs(), "--no-password") {
		t.Errorf("no password: exit %d, %q", code, h.errs())
	}
	if code := h.run("policy", "org", "keygen", "--no-password", "--password-file", "pw"); code != 125 {
		t.Errorf("both password flags: exit %d", code)
	}
	if code := h.run("policy", "org", "keygen", "--no-password", "--public-key", "k.key", "--secret-key", "k.key"); code != 125 {
		t.Errorf("same files: exit %d", code)
	}
	if code := h.run("policy", "org", "keygen", "--no-password", "--public-key", "k.txt"); code != 125 || !strings.Contains(h.errs(), ".pub") {
		t.Errorf("public key name: exit %d, %q", code, h.errs())
	}
	// A password file that is empty, or has two lines, is an error that
	// does not show the content.
	writeTestFile(t, filepath.Join(h.wd, "empty"), []byte("\n"), 0o600)
	if code := h.run("policy", "org", "keygen", "--password-file", "empty"); code != 125 || !strings.Contains(h.errs(), "is empty") {
		t.Errorf("empty password file: exit %d, %q", code, h.errs())
	}
	writeTestFile(t, filepath.Join(h.wd, "two"), []byte("pw-line-one\npw-line-two\n"), 0o600)
	if code := h.run("policy", "org", "keygen", "--password-file", "two"); code != 125 || !strings.Contains(h.errs(), "more than one line") {
		t.Errorf("two lines: exit %d, %q", code, h.errs())
	}
	noSecretOutput(t, h, "pw-line-one", "pw-line-two")
	if code := h.run("policy", "org", "keygen", "--password-file", "missing"); code != 125 || !strings.Contains(h.errs(), "missing") {
		t.Errorf("missing password file: exit %d, %q", code, h.errs())
	}
	entries, _ := os.ReadDir(h.wd)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".key") || strings.HasSuffix(e.Name(), ".pub") {
			t.Errorf("keygen wrote %s after an error", e.Name())
		}
	}
}

// TestPolicyOrgKeygenEncrypted makes a real encrypted key. The key
// derivation of minisign needs about 1 GiB of memory, so the test does not
// run in short mode or with the race detector.
func TestPolicyOrgKeygenEncrypted(t *testing.T) {
	if testing.Short() || orgRaceEnabled {
		t.Skip("the key derivation needs about 1 GiB of memory")
	}
	if runtime.GOARCH == "386" || runtime.GOARCH == "arm" {
		t.Skip("the key derivation needs a 64-bit system")
	}
	const password = "keygen-pw-4711"
	h := newHarness(t)
	h.term.isTerm, h.term.password = true, password
	h.mustRun(0, "policy", "org", "keygen")
	sec, err := os.ReadFile(filepath.Join(h.wd, defaultOrgSecretKey))
	if err != nil {
		t.Fatal(err)
	}
	if !minisign.IsEncrypted(sec) {
		t.Fatal("the secret key is not encrypted")
	}
	if !strings.Contains(h.errs(), "(no echo)") || !strings.Contains(h.errs(), "again") {
		t.Errorf("keygen did not ask two times: %q", h.errs())
	}
	noSecretOutput(t, h, password, secretKeyLine(t, sec))
	writeTestFile(t, filepath.Join(h.wd, orgpolicy.PolicyFile), []byte(orgTestDoc("acme", 1, 24*time.Hour)), 0o644)
	h.mustRun(0, "policy", "org", "sign", orgpolicy.PolicyFile)
	noSecretOutput(t, h, password, secretKeyLine(t, sec))
}

func TestPolicyOrgSign(t *testing.T) {
	h := newHarness(t)
	pub, sec, err := orgpolicy.Keygen("")
	if err != nil {
		t.Fatal(err)
	}
	k, _ := orgpolicy.ParsePublicKey(pub)
	if err := orgpolicy.WriteKeyFiles(filepath.Join(h.wd, defaultOrgPublicKey), filepath.Join(h.wd, defaultOrgSecretKey), pub, sec); err != nil {
		t.Fatal(err)
	}
	doc := []byte(orgTestDoc("acme-eng", 7, 30*24*time.Hour))
	writeTestFile(t, filepath.Join(h.wd, "policy.yaml"), doc, 0o644)
	h.mustRun(0, "policy", "org", "sign", "policy.yaml")
	sigFile := filepath.Join(h.wd, "policy.yaml.minisig")
	sig, err := os.ReadFile(sigFile)
	if err != nil {
		t.Fatal(err)
	}
	b, err := orgpolicy.VerifyBundle(doc, sig, []orgpolicy.PublicKey{k}, time.Now())
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if b.Doc.Metadata.Name != "acme-eng" || b.KeyID != k.ID() {
		t.Errorf("bundle %+v", b)
	}
	if runtime.GOOS != "windows" {
		if m := fileMode(t, sigFile); m != 0o644 {
			t.Errorf("signature mode %o", m)
		}
	}
	for _, want := range []string{"acme-eng", "Serial:", "7", k.ID(), sigFile} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("output has no %q: %q", want, h.out())
		}
	}
	if !strings.Contains(h.errs(), orgpolicy.PolicyFile) {
		t.Errorf("no hint about the file names: %q", h.errs())
	}
	noSecretOutput(t, h, secretKeyLine(t, sec))

	// Sign writes over an old signature, and --password-file has no use
	// for a key that is not encrypted.
	writeTestFile(t, filepath.Join(h.wd, "pw"), []byte("unused-pw-99\n"), 0o600)
	h.mustRun(0, "policy", "org", "sign", "policy.yaml", "--password-file", "pw", "-o", "out.minisig")
	if !strings.Contains(h.errs(), "not encrypted") {
		t.Errorf("no warning: %q", h.errs())
	}
	noSecretOutput(t, h, "unused-pw-99", secretKeyLine(t, sec))
	h.mustRun(0, "--format", "json", "policy", "org", "sign", "policy.yaml", "-o", "out.minisig")
	var res orgSignResult
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil || res.Serial != 7 || res.KeyID != k.ID() {
		t.Errorf("json %+v (%v)", res, err)
	}

	// A document that is not valid gets no signature.
	writeTestFile(t, filepath.Join(h.wd, "bad.yaml"), []byte("kind: OrgPolicy\nunknown: 1\n"), 0o644)
	if code := h.run("policy", "org", "sign", "bad.yaml"); code != 125 || !strings.Contains(h.errs(), "not a valid organisation policy") {
		t.Errorf("bad document: exit %d, %q", code, h.errs())
	}
	if _, err := os.Stat(filepath.Join(h.wd, "bad.yaml.minisig")); err == nil {
		t.Error("sign wrote a signature for a bad document")
	}
	// An expired document gets a warning.
	writeTestFile(t, filepath.Join(h.wd, "old.yaml"), []byte(orgTestDoc("old", 1, -time.Hour)), 0o644)
	h.mustRun(0, "policy", "org", "sign", "old.yaml")
	if !strings.Contains(h.errs(), "expired") {
		t.Errorf("no warning for an expired policy: %q", h.errs())
	}
	if code := h.run("policy", "org", "sign", "policy.yaml", "--secret-key", "missing.key"); code != 125 || !strings.Contains(h.errs(), "missing.key") {
		t.Errorf("missing key: exit %d, %q", code, h.errs())
	}
	if code := h.run("policy", "org", "sign", "policy.yaml", "-o", "policy.yaml"); code != 125 {
		t.Errorf("output on the policy: exit %d", code)
	}
}

func TestPolicyOrgSignEncrypted(t *testing.T) {
	const password = "sign-pw-31337"
	h := newHarness(t)
	pub, sec := cheapEncryptedKey(t, password)
	k, _ := orgpolicy.ParsePublicKey(pub)
	writeTestFile(t, filepath.Join(h.wd, defaultOrgSecretKey), sec, 0o600)
	doc := []byte(orgTestDoc("acme", 3, 30*24*time.Hour))
	writeTestFile(t, filepath.Join(h.wd, orgpolicy.PolicyFile), doc, 0o644)
	check := func(what string) {
		t.Helper()
		sig, err := os.ReadFile(filepath.Join(h.wd, orgpolicy.SignatureFile))
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if _, err := orgpolicy.VerifyBundle(doc, sig, []orgpolicy.PublicKey{k}, time.Now()); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		os.Remove(filepath.Join(h.wd, orgpolicy.SignatureFile))
		noSecretOutput(t, h, password, secretKeyLine(t, sec))
	}

	// No terminal and no password file: sign cannot ask.
	if code := h.run("policy", "org", "sign", orgpolicy.PolicyFile); code != 125 || !strings.Contains(h.errs(), "--password-file") {
		t.Errorf("no password: exit %d, %q", code, h.errs())
	}
	writeTestFile(t, filepath.Join(h.wd, "pw"), []byte(password+"\r\n"), 0o600)
	h.mustRun(0, "policy", "org", "sign", orgpolicy.PolicyFile, "--password-file", "pw")
	check("password file")
	if runtime.GOOS == "linux" {
		// A pipe, as --password-file <(command) of a shell gives.
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if _, err := w.WriteString(password + "\n"); err != nil {
			t.Fatal(err)
		}
		w.Close()
		h.mustRun(0, "policy", "org", "sign", orgpolicy.PolicyFile, "--password-file", "/dev/fd/"+strconv.Itoa(int(r.Fd())))
		check("pipe")
	}
	h.term.isTerm, h.term.password = true, password
	h.mustRun(0, "policy", "org", "sign", orgpolicy.PolicyFile)
	if !strings.Contains(h.errs(), "(no echo)") {
		t.Errorf("no prompt: %q", h.errs())
	}
	check("prompt")
	if h.term.raw == 0 || h.term.raw != h.term.restored {
		t.Errorf("terminal mode: raw %d, restored %d", h.term.raw, h.term.restored)
	}
	h.term.password = "wrong-pw-2718"
	if code := h.run("policy", "org", "sign", orgpolicy.PolicyFile); code != 125 || !strings.Contains(h.errs(), "password is wrong") {
		t.Errorf("wrong password: exit %d, %q", code, h.errs())
	}
	noSecretOutput(t, h, "wrong-pw-2718", password, secretKeyLine(t, sec))
	if _, err := os.Stat(filepath.Join(h.wd, orgpolicy.SignatureFile)); err == nil {
		t.Error("sign wrote a signature with a wrong password")
	}
	if runtime.GOOS != "windows" {
		os.Chmod(filepath.Join(h.wd, defaultOrgSecretKey), 0o644)
		h.term.password = password
		h.mustRun(0, "policy", "org", "sign", orgpolicy.PolicyFile)
		if !strings.Contains(h.errs(), "chmod 600") {
			t.Errorf("no warning for a key that others can read: %q", h.errs())
		}
		check("wide mode")
	}
}

// writeTestBundle writes a signed bundle to dir and returns the public
// key.
func writeTestBundle(t *testing.T, dir, doc string) orgpolicy.PublicKey {
	t.Helper()
	pub, sec, err := orgpolicy.Keygen("")
	if err != nil {
		t.Fatal(err)
	}
	sig, err := orgpolicy.Sign(sec, "", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, orgpolicy.KeysDir), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, orgpolicy.KeysDir, "test.pub"), pub, 0o644)
	writeTestFile(t, filepath.Join(dir, orgpolicy.PolicyFile), []byte(doc), 0o644)
	writeTestFile(t, filepath.Join(dir, orgpolicy.SignatureFile), sig, 0o644)
	k, _ := orgpolicy.ParsePublicKey(pub)
	return k
}

func TestPolicyOrgVerify(t *testing.T) {
	h := newHarness(t)
	dir := filepath.Join(h.wd, "bundle")
	k := writeTestBundle(t, dir, orgTestDoc("acme-eng", 9, 30*24*time.Hour))
	h.mustRun(0, "policy", "org", "verify", "--no-owner-check", "bundle")
	for _, want := range []string{"The bundle is valid.", "acme-eng", k.ID(), "sha256:"} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("output has no %q: %q", want, h.out())
		}
	}
	h.mustRun(0, "--format", "json", "policy", "org", "verify", "--no-owner-check", dir)
	var st orgpolicy.Status
	if err := json.Unmarshal([]byte(h.out()), &st); err != nil || st.State != orgpolicy.StateActive || st.Serial != 9 {
		t.Errorf("json %+v (%v)", st, err)
	}

	// The owner check: the daemon reads only a folder of root.
	code := h.run("policy", "org", "verify", dir)
	if os.Geteuid() == 0 {
		if code != 0 {
			t.Errorf("owner check as root: exit %d, %q", code, h.out())
		}
	} else if runtime.GOOS != "windows" && (code != 1 || !strings.Contains(h.out(), "not valid")) {
		t.Errorf("owner check: exit %d, %q", code, h.out())
	}

	// A bundle that expires soon gets a warning.
	soon := filepath.Join(h.wd, "soon")
	writeTestBundle(t, soon, orgTestDoc("soon", 1, 2*24*time.Hour))
	h.mustRun(0, "policy", "org", "verify", "--no-owner-check", soon)
	if !strings.Contains(h.errs(), "less than 7 days") {
		t.Errorf("no expiry warning: %q", h.errs())
	}

	// A changed document is not valid.
	writeTestFile(t, filepath.Join(dir, orgpolicy.PolicyFile), []byte(orgTestDoc("acme-eng", 10, 30*24*time.Hour)), 0o644)
	if code := h.run("policy", "org", "verify", "--no-owner-check", dir); code != 1 || !strings.Contains(h.out(), "not valid") || !strings.Contains(h.out(), "does not match") {
		t.Errorf("changed document: exit %d, %q", code, h.out())
	}
	// An expired bundle.
	old := filepath.Join(h.wd, "old")
	writeTestBundle(t, old, orgTestDoc("old", 1, -time.Hour))
	if code := h.run("policy", "org", "verify", "--no-owner-check", old); code != 1 || !strings.Contains(h.out(), "expired") {
		t.Errorf("expired: exit %d, %q", code, h.out())
	}
	// A missing part.
	part := filepath.Join(h.wd, "part")
	writeTestBundle(t, part, orgTestDoc("part", 1, time.Hour))
	os.Remove(filepath.Join(part, orgpolicy.SignatureFile))
	if code := h.run("policy", "org", "verify", "--no-owner-check", part); code != 1 || !strings.Contains(h.out(), "missing") {
		t.Errorf("missing part: exit %d, %q", code, h.out())
	}
	// A folder with no bundle.
	if err := os.Mkdir(filepath.Join(h.wd, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code := h.run("policy", "org", "verify", "--no-owner-check", "empty"); code != 1 || !strings.Contains(h.out(), "has no organisation policy bundle") {
		t.Errorf("empty folder: exit %d, %q", code, h.out())
	}
	// Too many keys.
	many := filepath.Join(h.wd, "many")
	writeTestBundle(t, many, orgTestDoc("many", 1, time.Hour))
	pub, _ := os.ReadFile(filepath.Join(many, orgpolicy.KeysDir, "test.pub"))
	for i := range orgpolicy.MaxKeys {
		writeTestFile(t, filepath.Join(many, orgpolicy.KeysDir, "k"+strconv.Itoa(i)+".pub"), pub, 0o644)
	}
	if code := h.run("policy", "org", "verify", "--no-owner-check", many); code != 1 || !strings.Contains(h.out(), "the limit is 16") {
		t.Errorf("too many keys: exit %d, %q", code, h.out())
	}
	// A document over the size limit.
	big := filepath.Join(h.wd, "big")
	writeTestBundle(t, big, orgTestDoc("big", 1, time.Hour))
	writeTestFile(t, filepath.Join(big, orgpolicy.PolicyFile), make([]byte, orgpolicy.MaxDocument+1), 0o644)
	if code := h.run("policy", "org", "verify", "--no-owner-check", big); code != 1 || !strings.Contains(h.out(), "more than") {
		t.Errorf("big document: exit %d, %q", code, h.out())
	}
	if code := h.run("policy", "org", "verify", "a", "b"); code != 125 {
		t.Errorf("two folders: exit %d", code)
	}
}

func orgActive() api.OrgPolicy {
	mode := api.OrgPolicyModeClosed
	off, allowed := api.OrgSwitchOff, api.OrgSwitchAllowed
	return api.OrgPolicy{
		State:         api.OrgPolicyStateActive,
		Name:          ptr("acme-\x1b[31meng"),
		Serial:        ptr(int64(7)),
		Issued:        ptr(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)),
		Expires:       ptr(time.Now().Add(60 * 24 * time.Hour)),
		KeyId:         ptr("0123456789ABCDEF"),
		Mode:          &mode,
		Approvals:     &allowed,
		DecisionHooks: ptr(1),
		Rules: &[]api.PolicyRule{
			{Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"api.anthropic.com"}},
			{Id: "org-deny-paste", Decision: api.RuleDecisionDeny, Kind: api.Network, Hosts: []string{"pastebin.com"}},
		},
		Constraints: &api.OrgConstraints{
			Backends:    &[]string{"gvisor"},
			SshAgent:    &off,
			Display:     &off,
			ImportEnv:   &off,
			KitsAllowed: &[]string{},
			Helpers:     &[]string{"vault"},
		},
	}
}

func TestPolicyOrgShow(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "policy", "org", "show")
	if !strings.Contains(h.out(), "none") || !strings.Contains(h.out(), "no organisation policy") {
		t.Errorf("state none: %q", h.out())
	}
	h.srv.SetOrgPolicy(orgActive())
	h.mustRun(0, "policy", "org", "show")
	out := h.out()
	for _, want := range []string{"active", "Serial:", "7", "0123456789ABCDEF", "closed", "SSH agent:", "off", "Display:", "Kits:", "none", "Credential helpers:", "vault", "Backends:", "gvisor", "Locked rules (2):", "api.anthropic.com", "org-deny-paste", "Decision hooks:"} {
		if !strings.Contains(out, want) {
			t.Errorf("show has no %q: %q", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("show did not clean the bundle text: %q", out)
	}
	h.mustRun(0, "--format", "json", "policy", "org", "show")
	var got api.OrgPolicy
	if err := json.Unmarshal([]byte(h.out()), &got); err != nil || got.State != api.OrgPolicyStateActive || got.Rules == nil || len(*got.Rules) != 2 {
		t.Errorf("json %+v (%v)", got, err)
	}

	// Fail closed.
	h.srv.SetOrgPolicy(api.OrgPolicy{State: api.OrgPolicyStateInvalid, Error: ptr("the signature does not match")})
	h.mustRun(0, "policy", "org", "show")
	if !strings.Contains(h.out(), "invalid") || !strings.Contains(h.out(), "the signature does not match") || !strings.Contains(h.out(), "fails closed") {
		t.Errorf("invalid: %q", h.out())
	}

	// A bundle that expires soon gets a warning.
	soon := orgActive()
	soon.Expires = ptr(time.Now().Add(48 * time.Hour))
	h.srv.SetOrgPolicy(soon)
	h.mustRun(0, "policy", "org", "show")
	if !strings.Contains(h.errs(), "expires on") {
		t.Errorf("no expiry warning: %q", h.errs())
	}
}

func TestPolicyOrgReload(t *testing.T) {
	h := newHarness(t)
	h.srv.SetOrgPolicyOnReload(orgActive())
	h.mustRun(0, "policy", "org", "reload")
	if h.srv.OrgPolicyReloads() != 1 || !strings.Contains(h.out(), "active") {
		t.Errorf("reload: %d reloads, %q", h.srv.OrgPolicyReloads(), h.out())
	}
	h.srv.SetOrgPolicyOnReload(api.OrgPolicy{State: api.OrgPolicyStateExpired, Error: ptr("the organisation policy expired")})
	if code := h.run("policy", "org", "reload"); code != 1 || !strings.Contains(h.out(), "expired") {
		t.Errorf("expired: exit %d, %q", code, h.out())
	}
}

func TestPolicyOrgLocks(t *testing.T) {
	h := newHarness(t)
	h.srv.SetOrgPolicy(orgActive())
	h.mustRun(0, "policy", "ls")
	if !strings.Contains(h.out(), "Organisation policy: acme-") || !strings.Contains(h.out(), "closed mode") || !strings.Contains(h.out(), "org (locked)") {
		t.Errorf("ls: %q", h.out())
	}
	if code := h.run("policy", "rm", "org-deny-paste"); code != 125 || !strings.Contains(h.errs(), orgAdminHint) {
		t.Errorf("rm of a locked rule: exit %d, %q", code, h.errs())
	}
	h.mustRun(0, "policy", "check", "evil.example")
	if !strings.Contains(h.out(), "org:not-allowed") || !strings.Contains(h.out(), "the organisation policy") || !strings.Contains(h.errs(), orgAdminHint) {
		t.Errorf("check: %q %q", h.out(), h.errs())
	}
	// An allow rule of the organisation policy makes the decision too, but
	// an allow needs no hint.
	h.mustRun(0, "policy", "check", "api.anthropic.com")
	if !strings.HasPrefix(h.out(), "ALLOW") || !strings.Contains(h.out(), "Source:    the organisation policy") || strings.Contains(h.errs(), orgAdminHint) {
		t.Errorf("check of an allowed host: %q %q", h.out(), h.errs())
	}
	h.srv.SetOrgPolicy(api.OrgPolicy{})
	h.mustRun(0, "policy", "check", "api.anthropic.com")
	if strings.Contains(h.out(), "organisation") {
		t.Errorf("check with no organisation policy names it: %q", h.out())
	}
}

func TestPolicyResetOrgPreset(t *testing.T) {
	for _, tc := range []struct {
		name      string
		preset    *api.Preset
		maxPreset *api.Preset
		want      api.Preset
	}{
		{"none", nil, nil, api.Balanced},
		{"forced", ptr(api.AllowAll), nil, api.AllowAll},
		{"max deny-all", nil, ptr(api.DenyAll), api.DenyAll},
		{"max allow-all", nil, ptr(api.AllowAll), api.Balanced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if tc.preset != nil || tc.maxPreset != nil {
				p := api.OrgPolicy{State: api.OrgPolicyStateActive, Name: ptr("acme"), Preset: tc.preset, MaxPreset: tc.maxPreset, Rules: &[]api.PolicyRule{}}
				h.srv.SetOrgPolicy(p)
			}
			h.mustRun(0, "policy", "reset", "-f")
			if h.srv.Policy.Default != tc.want || !strings.Contains(h.errs(), "preset "+string(tc.want)) {
				t.Errorf("preset %s, output %q; want %s", h.srv.Policy.Default, h.errs(), tc.want)
			}
		})
	}
}

func TestSecretImportEnvOrg(t *testing.T) {
	const value = "sk-org-env-424242"
	h := newHarness(t)
	h.env["ANTHROPIC_API_KEY"] = value
	h.srv.SetOrgPolicy(orgActive())
	if code := h.run("secret", "import-env", "ANTHROPIC_API_KEY"); code != 125 || !strings.Contains(h.errs(), "does not allow") || !strings.Contains(h.errs(), orgAdminHint) {
		t.Errorf("import_env off: exit %d, %q", code, h.errs())
	}
	if got := secretValue(h, "global/anthropic"); got != "" {
		t.Errorf("stored %q", got)
	}
	h.srv.SetOrgPolicy(api.OrgPolicy{State: api.OrgPolicyStateExpired})
	if code := h.run("secret", "import-env", "ANTHROPIC_API_KEY"); code != 125 || !strings.Contains(h.errs(), "not valid or expired") {
		t.Errorf("expired: exit %d, %q", code, h.errs())
	}
	noValue(t, h, value)
	allowed := orgActive()
	allowed.Constraints.ImportEnv = nil
	h.srv.SetOrgPolicy(allowed)
	h.mustRun(0, "secret", "import-env", "ANTHROPIC_API_KEY")
	if got := secretValue(h, "global/anthropic"); got != value {
		t.Errorf("stored %q", got)
	}
}
