//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of the organisation policy. They need two things:
//
//   - SANDPIT_E2E_ORG=1. Without it, the tests skip.
//   - A test build of bin/ (GOFLAGS=-tags=e2e make build). Only a test
//     build reads SANDPIT_ORG_POLICY_DIR, so only a test build can use the
//     folders of the tests. A test fails when the daemon uses another
//     folder.
//
// Only root can own an organisation policy folder. As root, each test
// writes its bundles to a folder of its own, and changes the folder of the
// daemon while the daemon runs. A user without root needs
// SANDPIT_E2E_ORG_BUNDLES: a folder in which root wrote the bundles with
// TestOrgPrepareBundles (SANDPIT_E2E_ORG_PREPARE). scripts/e2e-rootless.sh
// does these steps. With SANDPIT_E2E_ORG_BUNDLES, a test starts the daemon
// again to give it another bundle.

// The scenarios: each one is a bundle folder in the folder of the bundles.
const (
	// orgActive is a valid bundle in the closed mode. Its rules allow
	// example.com and deny example.org (rule org-no-example-org). It
	// turns off SSH agent forwarding and the import of secrets from the
	// environment, allows only the credential helper vault, and allows
	// presets up to balanced.
	orgActive = "active"
	// orgInvalid is orgActive with a policy file that changed after the
	// signature.
	orgInvalid = "invalid"
	// orgExpired is orgActive with an expiry time in the past.
	orgExpired = "expired"
	// orgHook is a bundle in the open mode with an exec decision hook. The
	// hook denies example.net and gives no decision for other hosts. A
	// rule allows example.com.
	orgHook = "hook"
	// orgApprovalsOff is a bundle in the open mode that turns approvals
	// off.
	orgApprovalsOff = "approvals-off"
	// orgNone is a folder that does not exist: no organisation policy.
	orgNone = "none"
)

const (
	// orgDirEnv is the variable of a test build for the organisation
	// policy folder.
	orgDirEnv = "SANDPIT_ORG_POLICY_DIR="
	// orgHookScript is the file name of the decision hook. The rule ID of
	// a decision of the hook is org:hook: and this name.
	orgHookScript = "deny-example-net.sh"
	orgHookRule   = "org:hook:" + orgHookScript
	// orgDenyRule is the ID of the deny rule of orgActive.
	orgDenyRule = "org-no-example-org"
	// orgAdminHint is the hint of the CLI for a locked setting.
	orgAdminHint = "Ask your administrator. Run: sandpit policy org show"
	// orgWatchTimeout is the time for the watcher to see a new bundle.
	// The watcher also reads the folder every 30 seconds.
	orgWatchTimeout = 75 * time.Second
)

// orgHookText is the decision hook: a shell script that reads the request
// as JSON on stdin. The JSON has no spaces.
const orgHookText = `#!/bin/sh
in=$(cat)
case "$in" in
*'"host":"example.net"'*) printf '%s\n' '{"decision":"deny","reason":"the e2e hook denies example.net"}' ;;
*) printf '%s\n' '{}' ;;
esac
`

// orgActiveBody is the policy of orgActive, orgInvalid and orgExpired,
// after the metadata.
const orgActiveBody = `network:
  mode: closed
  max_preset: balanced
  rules:
    - allow: network
      hosts: [example.com]
    - deny: network
      id: no-example-org
      hosts: [example.org]
sandboxes:
  ssh_agent: off
secrets:
  helpers: [vault]
  import_env: off
`

// orgHookBody is the policy of orgHook. The argument is the path of the
// hook.
const orgHookBody = `network:
  mode: open
  rules:
    - allow: network
      hosts: [example.com]
  decision_hooks:
    - exec: %q
      timeout: 20s
`

// orgApprovalsOffBody is the policy of orgApprovalsOff.
const orgApprovalsOffBody = `network:
  mode: open
  approvals: off
`

// orgDoc returns an organisation policy document.
func orgDoc(name string, serial int, issued, expires time.Time, body string) string {
	return fmt.Sprintf(`apiVersion: sandpit.dev/v1
kind: OrgPolicy
metadata:
  name: %s
  serial: %d
  issued: %s
  expires: %s
%s`, name, serial, issued.UTC().Format(time.RFC3339), expires.UTC().Format(time.RFC3339), body)
}

// validOrgDoc returns a document that is valid from an hour ago for 30
// days.
func validOrgDoc(name string, serial int, body string) string {
	now := time.Now()
	return orgDoc(name, serial, now.Add(-time.Hour), now.Add(30*24*time.Hour), body)
}

// writeOrgBundles writes the bundle of each scenario and the decision hook
// to dir, which must not exist. All bundles have the serial 1, because the
// daemon accepts a bundle with the same serial as the last valid bundle.
// The caller must be root.
func writeOrgBundles(t *testing.T, dir string) {
	t.Helper()
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(dir, "hooks")
	if err := os.Mkdir(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(hooks, orgHookScript)
	if err := os.WriteFile(hook, []byte(orgHookText), 0o755); err != nil {
		t.Fatal(err)
	}
	// The umask can remove bits.
	for _, p := range []string{dir, hooks, hook} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeOrgBundle(t, filepath.Join(dir, orgActive), validOrgDoc("e2e-active", 1, orgActiveBody))

	invalid := filepath.Join(dir, orgInvalid)
	doc := validOrgDoc("e2e-invalid", 1, orgActiveBody)
	writeOrgBundle(t, invalid, doc)
	changed := strings.Replace(doc, "hosts: [example.com]", "hosts: [example.net]", 1)
	if err := os.WriteFile(filepath.Join(invalid, orgpolicy.PolicyFile), []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	writeOrgBundle(t, filepath.Join(dir, orgExpired), orgDoc("e2e-expired", 1, now.Add(-48*time.Hour), now.Add(-time.Hour), orgActiveBody))
	writeOrgBundle(t, filepath.Join(dir, orgHook), validOrgDoc("e2e-hook", 1, fmt.Sprintf(orgHookBody, hook)))
	writeOrgBundle(t, filepath.Join(dir, orgApprovalsOff), validOrgDoc("e2e-approvals-off", 1, orgApprovalsOffBody))
}

// TestOrgPrepareBundles writes the bundles of the organisation policy tests
// to SANDPIT_E2E_ORG_PREPARE, for a run of the tests without root (see
// SANDPIT_E2E_ORG_BUNDLES). It skips when the variable is not set. Run it as
// root.
func TestOrgPrepareBundles(t *testing.T) {
	dir := os.Getenv("SANDPIT_E2E_ORG_PREPARE")
	if dir == "" {
		t.Skip("SANDPIT_E2E_ORG_PREPARE is not set; scripts/e2e-rootless.sh sets it to prepare the organisation policy bundles as root")
	}
	if !IsRoot() {
		t.Fatal("SANDPIT_E2E_ORG_PREPARE is set, but only root can own the organisation policy bundles")
	}
	if !filepath.IsAbs(dir) {
		t.Fatalf("SANDPIT_E2E_ORG_PREPARE must be an absolute path, not %q", dir)
	}
	writeOrgBundles(t, filepath.Clean(dir))
	t.Logf("the organisation policy bundles are in %s", dir)
}

// orgTest is the organisation policy set-up of one test.
type orgTest struct {
	// bundles is the folder with one bundle folder for each scenario.
	bundles string
	// live is the organisation policy folder of the daemon when the test
	// runs as root. The test replaces its content and tells the daemon to
	// read it again. It is "" for a user without root: the test then
	// starts the daemon again with another folder.
	live string
}

// newOrgTest skips the test without SANDPIT_E2E_ORG, and gets the bundles:
// the bundles of SANDPIT_E2E_ORG_BUNDLES when it is set, else new bundles
// in a folder of root.
func newOrgTest(t *testing.T) *orgTest {
	t.Helper()
	if os.Getenv("SANDPIT_E2E_ORG") == "" {
		t.Skip("set SANDPIT_E2E_ORG=1, and build bin/ with GOFLAGS=-tags=e2e, to test the organisation policy")
	}
	requireSuite(t)
	if dir := os.Getenv("SANDPIT_E2E_ORG_BUNDLES"); dir != "" {
		for _, s := range []string{orgActive, orgInvalid, orgExpired, orgHook, orgApprovalsOff} {
			if _, err := os.Stat(filepath.Join(dir, s, orgpolicy.PolicyFile)); err != nil {
				t.Fatalf("SANDPIT_E2E_ORG_BUNDLES: %v", err)
			}
		}
		return &orgTest{bundles: dir}
	}
	if !IsRoot() {
		t.Fatal("SANDPIT_E2E_ORG is set, but a user without root cannot own an organisation policy folder; " +
			"set SANDPIT_E2E_ORG_BUNDLES to a folder that root prepared with TestOrgPrepareBundles (scripts/e2e-rootless.sh does this)")
	}
	root := t.TempDir()
	bundles := filepath.Join(root, "bundles")
	writeOrgBundles(t, bundles)
	return &orgTest{bundles: bundles, live: filepath.Join(root, "live")}
}

// folder returns the bundle folder of a scenario.
func (o *orgTest) folder(scenario string) string {
	return filepath.Join(o.bundles, scenario)
}

// install makes the folder of the daemon for a scenario and returns its
// path. As root, it puts a copy of the bundle into the live folder.
func (o *orgTest) install(t *testing.T, scenario string) string {
	t.Helper()
	if o.live == "" {
		return o.folder(scenario)
	}
	replaceOrgFolder(t, o.live, o.folder(scenario))
	return o.live
}

// daemon starts a daemon with the bundle of the scenario, and checks that
// the daemon uses the folder of the test.
func (o *orgTest) daemon(t *testing.T, scenario string, opts ...DaemonOption) *Daemon {
	t.Helper()
	dir := o.install(t, scenario)
	d := NewDaemon(t, append(opts, WithEnv(orgDirEnv+dir))...)
	if pol := orgPolicy(t, d); pol.Dir != dir {
		t.Fatalf("the daemon uses the organisation policy folder %s, not %s: bin/ is not a test build; build it with GOFLAGS=-tags=e2e", pol.Dir, dir)
	}
	return d
}

// netDaemon is daemon with a new FakeNet, as netDaemon does.
func (o *orgTest) netDaemon(t *testing.T, scenario string, extra map[string]any) (*Daemon, *FakeNet) {
	t.Helper()
	f := NewFakeNet(t)
	return o.daemon(t, scenario, WithSettings(mergeMaps(f.Settings(), extra))), f
}

// switchTo gives the daemon the bundle of another scenario and returns the
// new organisation policy. As root, it replaces the live folder and runs
// "sandpit policy org reload". Else, it starts the daemon again with the
// folder of the scenario. The running sandboxes stay.
func (o *orgTest) switchTo(t *testing.T, d *Daemon, scenario string) *api.OrgPolicy {
	t.Helper()
	if o.live != "" {
		o.install(t, scenario)
		r := d.Run(t, "policy", "org", "reload")
		valid := scenario != orgInvalid && scenario != orgExpired
		if valid != (r.Code == 0) {
			t.Errorf("policy org reload for the bundle %s: %s", scenario, r)
		}
		return orgPolicy(t, d)
	}
	dir := o.folder(scenario)
	for i, kv := range d.extraEnv {
		if strings.HasPrefix(kv, orgDirEnv) {
			d.extraEnv[i] = orgDirEnv + dir
		}
	}
	d.Restart(t)
	pol := orgPolicy(t, d)
	if pol.Dir != dir {
		t.Fatalf("after the restart, the daemon uses the organisation policy folder %s, not %s", pol.Dir, dir)
	}
	return pol
}

// replaceOrgFolder replaces dst with a copy of src, as an administrator
// replaces a bundle: the new folder comes in with one rename. A src that
// does not exist removes dst.
func replaceOrgFolder(t *testing.T, dst, src string) {
	t.Helper()
	next := dst + ".next"
	old := dst + ".old"
	for _, p := range []string{next, old} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(src); err == nil {
		copyTree(t, src, next)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Rename(dst, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := os.Stat(next); err == nil {
		if err := os.Rename(next, dst); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(old); err != nil {
		t.Fatal(err)
	}
}

// copyTree copies the folders and the regular files of src to dst, with
// their modes.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		fi, err := e.Info()
		if err != nil {
			return err
		}
		switch {
		case e.IsDir():
			if err := os.Mkdir(target, 0o700); err != nil {
				return err
			}
			return os.Chmod(target, fi.Mode().Perm())
		case e.Type().IsRegular():
			in, err := os.Open(p)
			if err != nil {
				return err
			}
			defer in.Close()
			out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, in); err != nil {
				out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
			return os.Chmod(target, fi.Mode().Perm())
		}
		return fmt.Errorf("%s is not a folder or a regular file", p)
	})
	if err != nil {
		t.Fatalf("copy %s to %s: %v", src, dst, err)
	}
}

// orgPolicy returns the organisation policy of the daemon.
func orgPolicy(t testing.TB, d *Daemon) *api.OrgPolicy {
	t.Helper()
	pol, err := d.Client().OrgPolicy(Context(t))
	if err != nil {
		t.Fatalf("get the organisation policy: %v", err)
	}
	return pol
}

// wantOrgState fails the test when the organisation policy has another
// state, or another name when name is not empty.
func wantOrgState(t testing.TB, pol *api.OrgPolicy, state api.OrgPolicyState, name string) {
	t.Helper()
	if pol.State != state || name != "" && str(pol.Name) != name {
		t.Errorf("organisation policy: want the state %s with the name %q, got %s with %q (error %q)", state, name, pol.State, str(pol.Name), str(pol.Error))
	}
}

// wantCode fails the test when the command has another exit code or when
// its output does not have each of the texts.
func wantCode(t testing.TB, what string, r Result, code int, texts ...string) {
	t.Helper()
	if r.Code != code {
		t.Errorf("%s: want the exit code %d: %s", what, code, r)
		return
	}
	all := r.Stdout + r.Stderr
	for _, s := range texts {
		if !strings.Contains(all, s) {
			t.Errorf("%s: the output does not have %q: %s", what, s, r)
		}
	}
}

// TestOrg checks the commands of "sandpit policy org": keygen, sign, verify,
// show and reload. As root, it also checks that the daemon reads a new
// bundle after a reload, after SIGHUP and when the folder changes, and that
// it refuses a bundle with a lower serial.
func TestOrg(t *testing.T) {
	org := newOrgTest(t)
	d := org.daemon(t, orgNone)

	// No organisation policy.
	wantOrgState(t, orgPolicy(t, d), api.OrgPolicyStateNone, "")
	wantCode(t, "policy org show", d.Run(t, "policy", "org", "show"), 0, "This host has no organisation policy.")
	if out := d.MustRun(t, "policy", "ls").Stdout; strings.Contains(out, "Organisation policy") {
		t.Errorf("policy ls shows an organisation policy, but there is none:\n%s", out)
	}

	// keygen writes the key pair. The secret key file is only for the
	// user, and no output shows the secret key or the password.
	work := t.TempDir()
	password := "e2e-password-" + UniqueName("pw")
	pwFile := filepath.Join(work, "password")
	if err := os.WriteFile(pwFile, []byte(password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pub := filepath.Join(work, "acme.pub")
	sec := filepath.Join(work, "acme.key")
	r := d.MustRun(t, "policy", "org", "keygen", "--public-key", pub, "--secret-key", sec, "--password-file", pwFile)
	for path, want := range map[string]os.FileMode{pub: 0o644, sec: 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("keygen made %s with the mode %v, want %v", path, fi.Mode().Perm(), want)
		}
	}
	secData, err := os.ReadFile(sec)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(secData)), "\n")
	secretLine := lines[len(lines)-1]
	noOrgSecret := func(what string, r Result) {
		t.Helper()
		all := r.Stdout + r.Stderr
		if strings.Contains(all, secretLine) || strings.Contains(all, password) {
			t.Errorf("%s shows the secret key or its password", what)
		}
	}
	noOrgSecret("keygen", r)
	if !strings.Contains(r.Stdout, "Key ID") {
		t.Errorf("keygen does not show the key ID:\n%s", r)
	}
	// keygen does not write over a key.
	r = d.Run(t, "policy", "org", "keygen", "--public-key", pub, "--secret-key", sec, "--password-file", pwFile)
	wantCode(t, "keygen over a key", r, 125, "does not write over a file")
	if now, err := os.ReadFile(sec); err != nil || string(now) != string(secData) {
		t.Errorf("keygen changed the secret key file (%v)", err)
	}

	// sign makes the signature of a policy file.
	doc := validOrgDoc("e2e-cli", 2, orgActiveBody)
	docFile := filepath.Join(work, orgpolicy.PolicyFile)
	if err := os.WriteFile(docFile, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	r = d.MustRun(t, "policy", "org", "sign", docFile, "--secret-key", sec, "--password-file", pwFile)
	noOrgSecret("sign", r)
	if !strings.Contains(r.Stdout, "e2e-cli") {
		t.Errorf("sign does not show the name of the policy:\n%s", r)
	}
	sig, err := os.ReadFile(docFile + ".minisig")
	if err != nil {
		t.Fatalf("sign wrote no signature: %v", err)
	}
	// A wrong password does not decrypt the key.
	badPW := filepath.Join(work, "bad-password")
	if err := os.WriteFile(badPW, []byte("not-the-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = d.Run(t, "policy", "org", "sign", docFile, "--secret-key", sec, "--password-file", badPW, "-o", filepath.Join(work, "bad.minisig"))
	if r.Code == 0 {
		t.Errorf("sign with a wrong password: %s", r)
	}
	noOrgSecret("sign with a wrong password", r)

	// verify checks a bundle folder before the deploy.
	stage := filepath.Join(work, "bundle")
	if err := os.MkdirAll(filepath.Join(stage, orgpolicy.KeysDir), 0o755); err != nil {
		t.Fatal(err)
	}
	pubData, err := os.ReadFile(pub)
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string][]byte{
		filepath.Join(stage, orgpolicy.KeysDir, "acme"+orgpolicy.KeySuffix): pubData,
		filepath.Join(stage, orgpolicy.PolicyFile):                          []byte(doc),
		filepath.Join(stage, orgpolicy.SignatureFile):                       sig,
	} {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wantCode(t, "verify --no-owner-check", d.Run(t, "policy", "org", "verify", stage, "--no-owner-check"), 0, "The bundle is valid.", "e2e-cli")
	var st orgpolicy.Status
	r = d.MustRun(t, "--format", "json", "policy", "org", "verify", stage, "--no-owner-check")
	if err := json.Unmarshal([]byte(r.Stdout), &st); err != nil {
		t.Fatalf("read the output of verify: %v\n%s", err, r)
	}
	if st.State != orgpolicy.StateActive || st.Name != "e2e-cli" || st.Serial != 2 || st.KeyID == "" {
		t.Errorf("verify --format json: %+v", st)
	}
	// With the owner check, the folder must belong to root.
	if IsRoot() {
		wantCode(t, "verify with the owner check", d.Run(t, "policy", "org", "verify", stage), 0, "The bundle is valid.")
	} else {
		wantCode(t, "verify a folder of a user", d.Run(t, "policy", "org", "verify", stage), 1, "The bundle is not valid.")
	}
	// A change after the signature.
	if err := os.WriteFile(filepath.Join(stage, orgpolicy.PolicyFile), []byte(strings.Replace(doc, "example.org", "example.net", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "verify a changed policy", d.Run(t, "policy", "org", "verify", stage, "--no-owner-check"), 1, "The bundle is not valid.")
	if err := os.WriteFile(filepath.Join(stage, orgpolicy.PolicyFile), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}

	// verify with the bundles of the scenarios, which belong to root.
	wantCode(t, "verify active", d.Run(t, "policy", "org", "verify", org.folder(orgActive)), 0, "The bundle is valid.", "e2e-active")
	wantCode(t, "verify invalid", d.Run(t, "policy", "org", "verify", org.folder(orgInvalid)), 1, "The bundle is not valid.")
	wantCode(t, "verify expired", d.Run(t, "policy", "org", "verify", org.folder(orgExpired)), 1, "expired")
	wantCode(t, "verify a folder with no bundle", d.Run(t, "policy", "org", "verify", org.folder(orgNone)), 1, "has no organisation policy bundle")

	// The daemon gets a valid bundle.
	wantOrgState(t, org.switchTo(t, d, orgActive), api.OrgPolicyStateActive, "e2e-active")
	wantCode(t, "policy org show", d.Run(t, "policy", "org", "show"), 0, "e2e-active", "closed", orgDenyRule)
	wantCode(t, "policy org reload", d.Run(t, "policy", "org", "reload"), 0, "e2e-active")

	// The daemon gets a bundle that is not valid: it fails closed.
	pol := org.switchTo(t, d, orgInvalid)
	wantOrgState(t, pol, api.OrgPolicyStateInvalid, "")
	if str(pol.Error) == "" {
		t.Errorf("the organisation policy is not valid, but it has no error")
	}
	wantCode(t, "policy org show", d.Run(t, "policy", "org", "show"), 0, "fails closed")
	wantCode(t, "policy org reload", d.Run(t, "policy", "org", "reload"), 1, "fails closed")
	if !strings.Contains(d.MustRun(t, "policy", "ls").Stdout, "Sandpit denies all network traffic") {
		t.Errorf("policy ls does not tell that Sandpit denies all network traffic")
	}

	t.Run("live", func(t *testing.T) {
		if org.live == "" {
			t.Skip("the test uses the bundles of SANDPIT_E2E_ORG_BUNDLES; only a test with its own bundles, as root, changes the folder of the daemon")
		}
		// The bundle of the CLI, with the serial 2.
		replaceOrgFolder(t, org.live, stage)
		r := d.MustRun(t, "policy", "org", "reload")
		if !strings.Contains(r.Stdout, "e2e-cli") {
			t.Errorf("policy org reload does not show the new bundle:\n%s", r)
		}
		pol := orgPolicy(t, d)
		wantOrgState(t, pol, api.OrgPolicyStateActive, "e2e-cli")
		if pol.Serial == nil || *pol.Serial != 2 {
			t.Errorf("the serial of the bundle: %v", pol.Serial)
		}

		// A bundle with a lower serial is not valid.
		replaceOrgFolder(t, org.live, org.folder(orgActive))
		wantCode(t, "reload with a lower serial", d.Run(t, "policy", "org", "reload"), 1, "lower")
		wantOrgState(t, orgPolicy(t, d), api.OrgPolicyStateInvalid, "")

		// SIGHUP reads the folder again.
		next := filepath.Join(t.TempDir(), "serial3")
		writeOrgBundle(t, next, validOrgDoc("e2e-sighup", 3, orgActiveBody))
		replaceOrgFolder(t, org.live, next)
		d.Reload(t)
		Poll(t, orgWatchTimeout, "the bundle with the serial 3", func() error {
			if pol := orgPolicy(t, d); pol.State != api.OrgPolicyStateActive || str(pol.Name) != "e2e-sighup" {
				return fmt.Errorf("the organisation policy is %s %q", pol.State, str(pol.Name))
			}
			return nil
		})

		// The watcher sees a new bundle with no command.
		next = filepath.Join(t.TempDir(), "serial4")
		writeOrgBundle(t, next, validOrgDoc("e2e-watch", 4, orgActiveBody))
		replaceOrgFolder(t, org.live, next)
		Poll(t, orgWatchTimeout, "the bundle with the serial 4", func() error {
			if pol := orgPolicy(t, d); pol.State != api.OrgPolicyStateActive || str(pol.Name) != "e2e-watch" {
				return fmt.Errorf("the organisation policy is %s %q", pol.State, str(pol.Name))
			}
			return nil
		})

		// The daemon keeps the last serial after a restart.
		replaceOrgFolder(t, org.live, stage)
		d.Restart(t)
		wantOrgState(t, orgPolicy(t, d), api.OrgPolicyStateInvalid, "")
	})

	// The daemon log has no secret of the key.
	if log := d.Log(); strings.Contains(log, secretLine) || strings.Contains(log, password) {
		t.Errorf("the daemon log has the secret key or its password")
	}
}

// TestOrgPolicy checks the locks of a valid organisation policy in the
// closed mode: the locked rules, the preset, the network of a sandbox, SSH
// agent forwarding, the credential helpers and the import of secrets from
// the environment.
func TestOrgPolicy(t *testing.T) {
	org := newOrgTest(t)
	d, f := org.netDaemon(t, orgActive, nil)
	pol := orgPolicy(t, d)
	wantOrgState(t, pol, api.OrgPolicyStateActive, "e2e-active")
	if pol.Mode == nil || *pol.Mode != api.OrgPolicyModeClosed {
		t.Errorf("the mode of the organisation policy: %v", pol.Mode)
	}
	sb := d.CreateShell(t, NewWorkspace(t))

	// policy ls shows the organisation policy and its locked rules.
	out := d.MustRun(t, "policy", "ls").Stdout
	for _, want := range []string{"Organisation policy: e2e-active (serial 1, closed mode)", "org (locked)", orgDenyRule} {
		if !strings.Contains(out, want) {
			t.Errorf("policy ls does not have %q:\n%s", want, out)
		}
	}
	var rules []api.PolicyRule
	r := d.MustRun(t, "--format", "json", "policy", "ls")
	if err := json.Unmarshal([]byte(r.Stdout), &rules); err != nil {
		t.Fatalf("read policy ls: %v\n%s", err, r)
	}
	i := slices.IndexFunc(rules, func(r api.PolicyRule) bool { return r.Id == orgDenyRule })
	if i < 0 || rules[i].Source != api.PolicyRuleSourceOrg || rules[i].Locked == nil || !*rules[i].Locked {
		t.Errorf("policy ls --format json has no locked organisation rule %s: %s", orgDenyRule, r.Stdout)
	}

	// The user cannot change or widen the policy of the organisation.
	wantCode(t, "policy rm of a locked rule", d.Run(t, "policy", "rm", orgDenyRule), 125, orgAdminHint)
	wantCode(t, "policy allow example.org", d.Run(t, "policy", "allow", "network", "example.org"), 125)
	wantCode(t, "policy allow example.net", d.Run(t, "policy", "allow", "network", "example.net"), 125)
	wantCode(t, "policy init allow-all", d.Run(t, "policy", "init", "--preset", "allow-all"), 125)
	d.MustRun(t, "policy", "init", "--preset", "deny-all")
	wantCode(t, "policy reset", d.Run(t, "policy", "reset", "-f"), 0, "preset balanced")
	if out := d.MustRun(t, "policy", "ls").Stdout; !strings.Contains(out, orgDenyRule) {
		t.Errorf("policy reset removed the locked rule:\n%s", out)
	}

	// The network: the organisation allows example.com, denies
	// example.org with its rule, and allows nothing else.
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.com/org"}, http.StatusOK)
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.com", Decision: "allow", Status: 200})

	const orgURL = "https://example.org/org"
	d.wantStatus(t, sb.Name, fetch{URL: orgURL}, http.StatusForbidden)
	checkBlockedPage(t, "organisation deny rule", d.proxyGet(t, sb.Name, orgURL), orgDenyRule)
	if res := d.wantCheck(t, "deny", orgDenyRule, orgURL, "--sandbox", sb.Name); res.Org == nil || !*res.Org {
		t.Errorf("policy check of %s: the decision is not from the organisation policy: %+v", orgURL, res)
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.org", Decision: "deny", RuleID: orgDenyRule})

	const netURL = "https://example.net/org"
	d.wantStatus(t, sb.Name, fetch{URL: netURL}, http.StatusForbidden)
	checkBlockedPage(t, "closed mode", d.proxyGet(t, sb.Name, netURL), "org:not-allowed")
	if res := d.wantCheck(t, "deny", "org:not-allowed", netURL, "--sandbox", sb.Name); res.Org == nil || !*res.Org {
		t.Errorf("policy check of %s: the decision is not from the organisation policy: %+v", netURL, res)
	}
	wantCode(t, "policy check", d.Run(t, "policy", "check", netURL), 0, "the organisation policy", orgAdminHint)
	for _, host := range []string{"example.org", "example.net"} {
		if n := len(f.RequestsTo(host)); n != 0 {
			t.Errorf("the server %s got %d requests that the organisation policy denies", host, n)
		}
	}

	// The constraints.
	wantCode(t, "create with SSH agent forwarding",
		d.Run(t, "create", "shell", "--template", Template(), "--mode", "mountless", "--name", UniqueName("sh"), "--ssh-agent", "--ssh-key", "e2e-key"),
		125, "SSH agent forwarding")
	wantCode(t, "secret set with the helper aws",
		d.Run(t, "secret", "set", "anthropic", "--helper", "aws", "--key", "e2e/anthropic"),
		125, "does not allow this credential helper")
	value := "sk-ant-e2e-" + UniqueName("v")
	r = d.RunWith(t, RunOptions{Env: []string{"ANTHROPIC_API_KEY=" + value}}, "secret", "import-env", "ANTHROPIC_API_KEY")
	wantCode(t, "secret import-env", r, 125, "environment variables", orgAdminHint)
	if strings.Contains(r.Stdout+r.Stderr, value) {
		t.Errorf("secret import-env shows the value of the variable")
	}
	if slices.Contains(strings.Fields(d.MustRun(t, "-q", "secret", "ls").Stdout), "anthropic") {
		t.Errorf("the organisation policy refused the secret, but secret ls shows it")
	}
	wantCode(t, "policy org show", d.Run(t, "policy", "org", "show"), 0,
		"SSH agent", "vault", "Secrets from the environment", "up to balanced", "Locked rules (2)")
}

// TestOrgPolicyFailClosed checks that Sandpit fails closed when the bundle
// is not valid or expired: no network for the running sandboxes, and no new
// sandbox. A valid bundle opens the network again.
func TestOrgPolicyFailClosed(t *testing.T) {
	org := newOrgTest(t)
	d, f := org.netDaemon(t, orgActive, nil)
	sb := d.CreateShell(t, NewWorkspace(t))
	const url = "https://example.com/fail-closed"
	d.wantStatus(t, sb.Name, fetch{URL: url}, http.StatusOK)

	for _, c := range []struct {
		scenario string
		state    api.OrgPolicyState
	}{
		{orgInvalid, api.OrgPolicyStateInvalid},
		{orgExpired, api.OrgPolicyStateExpired},
	} {
		t.Run(c.scenario, func(t *testing.T) {
			pol := org.switchTo(t, d, c.scenario)
			if pol.State != c.state {
				t.Fatalf("organisation policy: want the state %s, got %s (%s)", c.state, pol.State, str(pol.Error))
			}
			wantCode(t, "policy org show", d.Run(t, "policy", "org", "show"), 0, string(c.state), "fails closed")
			before := len(f.RequestsTo("example.com"))
			check := func(when string) {
				t.Helper()
				// The sandbox runs, and its commands work.
				if got := d.Inspect(t, sb.Name).State; got != api.SandboxStateRunning {
					t.Errorf("%s: the sandbox is %s, want running", when, got)
				}
				if out := d.Sh(t, sb.Name, "echo alive"); !strings.Contains(out, "alive") {
					t.Errorf("%s: a command in the sandbox: %q", when, out)
				}
				// The network is closed.
				d.wantStatus(t, sb.Name, fetch{URL: url}, http.StatusForbidden)
				checkBlockedPage(t, when, d.proxyGet(t, sb.Name, url), "org:invalid")
				d.wantCheck(t, "deny", "org:invalid", url, "--sandbox", sb.Name)
				d.waitRecord(t, sb.Name, recordMatch{Host: "example.com", Decision: "deny", RuleID: "org:invalid"})
				// No new sandbox.
				r := d.Run(t, "create", "shell", "--template", Template(), "--mode", "mountless", "--name", UniqueName("sh"))
				wantCode(t, when+": create", r, 125, "not valid or expired", "sandpit policy org show")
			}
			check("after the change")
			// The same after a restart of the daemon.
			d.Restart(t)
			wantOrgState(t, orgPolicy(t, d), c.state, "")
			check("after a restart")
			if n := len(f.RequestsTo("example.com")); n != before {
				t.Errorf("the server got %d requests while the organisation policy was not valid", n-before)
			}
		})
	}

	// A valid bundle opens the network again.
	wantOrgState(t, org.switchTo(t, d, orgActive), api.OrgPolicyStateActive, "e2e-active")
	d.wantStatus(t, sb.Name, fetch{URL: url}, http.StatusOK)
	d.CreateShell(t, "")
}

// TestOrgDecisionHook checks an exec decision hook of the organisation: it
// runs before the rules of the user, and its deny wins.
func TestOrgDecisionHook(t *testing.T) {
	org := newOrgTest(t)
	d, f := org.netDaemon(t, orgHook, nil)
	pol := orgPolicy(t, d)
	wantOrgState(t, pol, api.OrgPolicyStateActive, "e2e-hook")
	if pol.DecisionHooks == nil || *pol.DecisionHooks != 1 {
		t.Errorf("the organisation policy has %v decision hooks, want 1", pol.DecisionHooks)
	}
	sb := d.CreateShell(t, NewWorkspace(t))

	// The user allows example.net and example.org. The open mode lets the
	// user add the rules.
	d.addRule(t, "allow", "network", "example.net")
	rule := d.addRule(t, "allow", "network", "example.org")

	// The hook denies example.net.
	const netURL = "https://example.net/hook"
	d.wantStatus(t, sb.Name, fetch{URL: netURL}, http.StatusForbidden)
	checkBlockedPage(t, "organisation decision hook", d.proxyGet(t, sb.Name, netURL), orgHookRule)
	res := d.wantCheck(t, "deny", orgHookRule, netURL, "--sandbox", sb.Name)
	if !strings.Contains(res.Reason, "the e2e hook denies example.net") {
		t.Errorf("policy check: the reason does not have the reason of the hook: %q", res.Reason)
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.net", Decision: "deny", RuleID: orgHookRule})
	if n := len(f.RequestsTo("example.net")); n != 0 {
		t.Errorf("the server example.net got %d requests that the hook denied", n)
	}

	// The hook gives no decision for example.org: the rule of the user
	// allows it.
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.org/hook"}, http.StatusOK)
	d.wantCheck(t, "allow", rule.Id, "https://example.org/hook", "--sandbox", sb.Name)

	// An allow rule of the organisation allows example.com.
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.com/hook"}, http.StatusOK)
}

// TestOrgApprovalsOff checks that an organisation policy can turn approvals
// off: a request that no rule allows is denied at once.
func TestOrgApprovalsOff(t *testing.T) {
	org := newOrgTest(t)
	d, f := org.netDaemon(t, orgApprovalsOff, map[string]any{"approvals": map[string]any{"enabled": true, "timeout": "90s"}})
	pol := orgPolicy(t, d)
	wantOrgState(t, pol, api.OrgPolicyStateActive, "e2e-approvals-off")
	if pol.Approvals == nil || *pol.Approvals != api.OrgSwitchOff {
		t.Errorf("the approvals of the organisation policy: %v", pol.Approvals)
	}
	wantCode(t, "policy org show", d.Run(t, "policy", "org", "show"), 0, "off (the organisation policy turns it off)")
	sb := d.CreateShell(t, NewWorkspace(t))

	const url = "https://example.net/approvals"
	start := time.Now()
	g := d.Get(t, sb.Name, fetch{URL: url})
	if g.Status != http.StatusForbidden || time.Since(start) > approvalTimeout/2 {
		t.Errorf("with approvals off: want HTTP status 403 at once (it took %v): %s", time.Since(start), g)
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.net", Decision: "deny"})
	var list []api.Approval
	r := d.MustRun(t, "--format", "json", "approvals")
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
		t.Fatalf("read the approvals: %v\n%s", err, r)
	}
	if len(list) != 0 {
		t.Errorf("with approvals off, approval requests wait: %s", r.Stdout)
	}

	// With no organisation policy, the same request waits for an answer.
	wantOrgState(t, org.switchTo(t, d, orgNone), api.OrgPolicyStateNone, "")
	ch := d.GetAsync(t, sb.Name, fetch{URL: url})
	ap := d.waitApproval(t, sb.Name, "example.net")
	d.MustRun(t, "deny", ap.Id)
	if g := result(t, ch); g.Status != http.StatusForbidden {
		t.Errorf("the denied request: want HTTP status 403: %s", g)
	}
	if n := len(f.RequestsTo("example.net")); n != 0 {
		t.Errorf("the server got %d requests that no rule allowed", n)
	}
}
