//go:build linux

package agent

import (
	"crypto/x509"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// newTrustAgent returns an agent in the test root that can run programs,
// and its log.
func newTrustAgent(t *testing.T, root string) (*agent, *testWriter) {
	t.Helper()
	w := &testWriter{}
	a := &agent{sys: sysRoot(root), log: newLogger(w), quit: make(chan struct{}), trustDone: make(chan struct{}),
		imageEnv: []string{"PATH=/usr/local/bin:/usr/bin:/bin", "JAVA_HOME=/opt/java"}}
	a.reaper = newReaper(a.log, false)
	a.reaper.start()
	t.Cleanup(a.reaper.close)
	return a, w
}

// makeRoot makes the folders and the files of a template. A name that ends
// with "/" is a folder. The value of a program starts with "#!".
func makeRoot(t *testing.T, a *agent, files map[string]string) {
	t.Helper()
	for p, data := range files {
		if strings.HasSuffix(p, "/") {
			if err := os.MkdirAll(a.sys.path(p), 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		mode := os.FileMode(0o644)
		if strings.HasPrefix(data, "#!") {
			mode = 0o755
		}
		writeTestFile(t, a.sys.path(p), data, mode)
	}
}

func readLink(t *testing.T, p string) string {
	t.Helper()
	to, err := os.Readlink(p)
	if err != nil {
		t.Fatal(err)
	}
	return to
}

// hashLinks returns the hash links of a folder of CA files as name=target.
func hashLinks(t *testing.T, dir string) []string {
	t.Helper()
	names, err := readDirNames(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range names {
		if hashLinkRE.MatchString(n) {
			out = append(out, n+"="+readLink(t, filepath.Join(dir, n)))
		}
	}
	slices.Sort(out)
	return out
}

// verifyCAPath checks that OpenSSL finds the CA by its hash link.
func verifyCAPath(t *testing.T, dir string, ca []byte) {
	t.Helper()
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Log("no openssl: the test does not check the folder with it")
		return
	}
	f := filepath.Join(t.TempDir(), "ca.pem")
	writeTestFile(t, f, string(ca), 0o644)
	out, err := exec.Command("openssl", "verify", "-no-CAfile", "-no-CAstore", "-CApath", dir, f).CombinedOutput()
	if err != nil {
		t.Errorf("openssl does not find the CA in %s: %v\n%s", dir, err, out)
	}
}

// refuseTool is an update tool that must not run.
const refuseTool = "#!/bin/sh\necho ran >> \"${0%/usr/sbin/*}/tool-ran\"\n"

// TestInstallCADebianTrust checks the files of the CA in a Debian or
// Ubuntu template: the same names as update-ca-certificates makes, with no
// run of this tool, and its hooks in the background job.
func TestInstallCADebianTrust(t *testing.T) {
	a, log := newTrustAgent(t, t.TempDir())
	ca := testCAPEM(t, "Sandpit test CA")
	const hook = "#!/bin/sh\nroot=\"${0%/etc/ca-certificates/*}\"\n{ cat; echo \"$JAVA_HOME $HOME $PATH\"; } >> \"$root/hook-out\"\n"
	makeRoot(t, a, map[string]string{
		guestproto.CACertPath:                 string(ca),
		"/etc/ssl/certs/ca-certificates.crt":  string(testCAPEM(t, "Public CA")),
		caLocalDir + "/":                      "",
		"/usr/sbin/update-ca-certificates":    refuseTool,
		caHooksDir + "/jks-keystore":          hook,
		caHooksDir + "/docs.txt":              hook, // run-parts skips a name with a dot
		caHooksDir + "/not-executable":        "text",
		"/etc/ssl/certs/ACCVRAIZ1.pem":        string(testCAPEM(t, "Other")),
		"/usr/share/ca-certificates/mozilla/": "",
	})
	certs := a.sys.path(caCertsDir)
	bundle, job, err := a.installCA()
	if err != nil {
		t.Fatal(err)
	}
	if bundle != "/etc/ssl/certs/ca-certificates.crt" {
		t.Errorf("bundle %q", bundle)
	}
	if got := readLink(t, filepath.Join(certs, "sandpit.pem")); got != caLocalFile {
		t.Errorf("sandpit.pem links to %q, want %q", got, caLocalFile)
	}
	links := hashLinks(t, certs)
	if len(links) != 1 || !strings.HasSuffix(links[0], ".0=sandpit.pem") {
		t.Fatalf("hash links %q", links)
	}
	// The link target is absolute, so OpenSSL can read it only with a copy
	// of the folder that has the file.
	flat := t.TempDir()
	writeTestFile(t, filepath.Join(flat, "sandpit.pem"), string(ca), 0o644)
	if err := os.Symlink("sandpit.pem", filepath.Join(flat, strings.TrimSuffix(links[0], "=sandpit.pem"))); err != nil {
		t.Fatal(err)
	}
	verifyCAPath(t, flat, ca)

	if job == nil || !slices.Equal(job.hooks, []string{caHooksDir + "/jks-keystore"}) || job.trustTool != "" {
		t.Fatalf("job %+v, want the hook jks-keystore", job)
	}
	before := readTestFile(t, a.sys.path(bundle))
	a.runTrustJob(job)
	if got, want := readTestFile(t, a.sys.path("/hook-out")), "+/etc/ssl/certs/sandpit.pem\n/opt/java /root /usr/local/bin:/usr/bin:/bin\n"; got != want {
		t.Errorf("the hook got %q, want %q\n%s", got, want, log)
	}
	if a.sys.exists("/tool-ran") {
		t.Error("sandpit-init ran update-ca-certificates")
	}
	if readTestFile(t, a.sys.path(bundle)) != before {
		t.Error("the background job changed the bundle")
	}

	// The next start has no work.
	if _, job, err = a.installCA(); err != nil || job != nil {
		t.Fatalf("second start: job %+v, err %v", job, err)
	}
	// A new hook, or a new CA, makes the hooks run again.
	makeRoot(t, a, map[string]string{caHooksDir + "/mono": hook})
	if _, job, err = a.installCA(); err != nil || job == nil {
		t.Fatalf("new hook: job %+v, err %v", job, err)
	}
	a.runTrustJob(job)
	ca2 := testCAPEM(t, "Sandpit test CA 2")
	writeTestFile(t, a.sys.path(guestproto.CACertPath), string(ca2), 0o644)
	if _, job, err = a.installCA(); err != nil || job == nil {
		t.Fatalf("new CA: job %+v, err %v", job, err)
	}
	// The hash link of the old CA is gone.
	if again := hashLinks(t, certs); len(again) != 1 || again[0] == links[0] {
		t.Errorf("hash links after the CA changed: %q, before %q", again, links)
	}
}

// TestTrustJobFails checks that a hook that fails runs again at the next
// start.
func TestTrustJobFails(t *testing.T) {
	a, log := newTrustAgent(t, t.TempDir())
	makeRoot(t, a, map[string]string{
		guestproto.CACertPath:                string(testCAPEM(t, "Sandpit test CA")),
		"/etc/ssl/certs/ca-certificates.crt": string(testCAPEM(t, "Public CA")),
		caLocalDir + "/":                     "",
		caHooksDir + "/a-bad":                "#!/bin/sh\necho no java\nexit 3\n",
		caHooksDir + "/b-good":               "#!/bin/sh\necho x > \"${0%/etc/ca-certificates/*}/good-ran\"\n",
	})
	_, job, err := a.installCA()
	if err != nil || job == nil {
		t.Fatalf("job %+v, err %v", job, err)
	}
	a.runTrustJob(job)
	if !strings.Contains(log.String(), "/a-bad exited with code 3: no java") {
		t.Errorf("log:\n%s", log)
	}
	if !a.sys.exists("/good-ran") {
		t.Error("the second hook did not run")
	}
	if _, job, err = a.installCA(); err != nil || job == nil {
		t.Errorf("next start: job %+v, err %v, want the job again", job, err)
	}
}

// TestInstallCAFedoraTrust checks a Fedora template: update-ca-trust runs
// only in the background, and the CA is in the bundle after it, also when
// the tool writes a bundle with no CA.
func TestInstallCAFedoraTrust(t *testing.T) {
	a, log := newTrustAgent(t, t.TempDir())
	ca := testCAPEM(t, "Sandpit test CA")
	const extracted = "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem"
	makeRoot(t, a, map[string]string{
		guestproto.CACertPath:             string(ca),
		extracted:                         string(testCAPEM(t, "Public CA")),
		caAnchorDirs[0] + "/":             "",
		"/etc/pki/tls/certs/":             "",
		"/etc/ssl/":                       "",
		"/usr/bin/update-ca-trust":        "#!/bin/sh\nroot=\"${0%/usr/bin/*}\"\necho \"$@\" > \"$root/tool-ran\"\necho new > \"$root" + extracted + "\"\nrm -f \"$root\"/etc/pki/tls/certs/*.0\n",
		"/usr/share/pki/ca-trust-source/": "",
	})
	for link, to := range map[string]string{
		"/etc/pki/tls/certs/ca-bundle.crt": "../../ca-trust/extracted/pem/tls-ca-bundle.pem",
		"/etc/ssl/certs":                   "../pki/tls/certs",
	} {
		if err := os.Symlink(to, a.sys.path(link)); err != nil {
			t.Fatal(err)
		}
	}
	bundle, job, err := a.installCA()
	if err != nil {
		t.Fatal(err)
	}
	if bundle != "/etc/pki/tls/certs/ca-bundle.crt" {
		t.Errorf("bundle %q", bundle)
	}
	if a.sys.exists("/tool-ran") {
		t.Error("installCA ran update-ca-trust")
	}
	if got := readLink(t, a.sys.path("/etc/pki/tls/certs/sandpit.pem")); got != caAnchorDirs[0]+"/sandpit.pem" {
		t.Errorf("sandpit.pem links to %q", got)
	}
	links := hashLinks(t, a.sys.path("/etc/pki/tls/certs"))
	if len(links) != 1 {
		t.Fatalf("hash links %q", links)
	}
	if job == nil || job.trustTool != "/usr/bin/update-ca-trust" {
		t.Fatalf("job %+v", job)
	}
	a.runTrustJob(job)
	if got := readTestFile(t, a.sys.path("/tool-ran")); got != "extract\n" {
		t.Errorf("arguments of the tool %q\n%s", got, log)
	}
	data := readTestFile(t, a.sys.path(extracted))
	if !strings.HasPrefix(data, "new\n") || !bundleHas([]byte(data), caCertBlocks(ca)) {
		t.Errorf("the bundle after the tool:\n%s", data)
	}
	if again := hashLinks(t, a.sys.path("/etc/pki/tls/certs")); !slices.Equal(again, links) {
		t.Errorf("hash links after the tool %q, want %q", again, links)
	}
	if _, job, err = a.installCA(); err != nil || job != nil {
		t.Errorf("second start: job %+v, err %v", job, err)
	}
}

// TestInstallCANoPackage checks a template that has a CA bundle but no
// ca-certificates package, as the Alpine image, and a template with no
// bundle.
func TestInstallCANoPackage(t *testing.T) {
	for _, withBundle := range []bool{true, false} {
		a, _ := newTrustAgent(t, t.TempDir())
		ca := testCAPEM(t, "Sandpit test CA")
		makeRoot(t, a, map[string]string{guestproto.CACertPath: string(ca)})
		if withBundle {
			makeRoot(t, a, map[string]string{"/etc/ssl/certs/ca-certificates.crt": string(testCAPEM(t, "Public CA"))})
		}
		bundle, job, err := a.installCA()
		if err != nil || job != nil || bundle != "/etc/ssl/certs/ca-certificates.crt" {
			t.Fatalf("bundle %v: %q, job %+v, err %v", withBundle, bundle, job, err)
		}
		if a.sys.exists(caLocalDir) {
			t.Errorf("bundle %v: installCA made %s", withBundle, caLocalDir)
		}
		verifyCAPath(t, a.sys.path(caCertsDir), ca)
		first := hashLinks(t, a.sys.path(caCertsDir))
		if _, _, err := a.installCA(); err != nil {
			t.Fatal(err)
		}
		if again := hashLinks(t, a.sys.path(caCertsDir)); len(first) != 1 || !slices.Equal(first, again) {
			t.Errorf("bundle %v: hash links %q, then %q", withBundle, first, again)
		}
	}
}

// TestHashLinkTaken checks a CA whose subject hash is in use: the link gets
// the next number, and a link that points to nothing is replaced.
func TestHashLinkTaken(t *testing.T) {
	a, _ := newTrustAgent(t, t.TempDir())
	ca, other := testCAPEM(t, "Sandpit test CA"), testCAPEM(t, "Sandpit test CA")
	makeRoot(t, a, map[string]string{
		guestproto.CACertPath:                string(ca),
		"/etc/ssl/certs/ca-certificates.crt": string(testCAPEM(t, "Public CA")),
	})
	dir := a.sys.path(caCertsDir)
	if _, _, err := a.installCA(); err != nil {
		t.Fatal(err)
	}
	link := strings.TrimSuffix(hashLinks(t, dir)[0], "=sandpit.pem")
	base := strings.TrimSuffix(link, "0")
	writeTestFile(t, filepath.Join(dir, "other.pem"), string(other), 0o644)
	for _, tc := range []struct {
		zero string
		want []string
	}{
		{"other.pem", []string{link + "=other.pem", base + "1=sandpit.pem"}},
		{"gone.pem", []string{link + "=sandpit.pem"}},
	} {
		for _, l := range hashLinks(t, dir) {
			n, _, _ := strings.Cut(l, "=")
			if err := os.Remove(filepath.Join(dir, n)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(tc.zero, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := a.installCA(); err != nil {
			t.Fatal(err)
		}
		if got := hashLinks(t, dir); !slices.Equal(got, tc.want) {
			t.Errorf("with %s: hash links %q, want %q", tc.zero, got, tc.want)
		}
	}
	verifyCAPath(t, dir, ca)
}

// TestHashLinksOfMoreCAs checks a CA file with more certificates, as the
// daemon makes it for a host with an upstream CA file: a certificate that
// the template has in its own file gets no second link.
func TestHashLinksOfMoreCAs(t *testing.T) {
	a, _ := newTrustAgent(t, t.TempDir())
	ca, public, proxy := testCAPEM(t, "Sandpit test CA"), testCAPEM(t, "Public CA"), testCAPEM(t, "Proxy CA")
	makeRoot(t, a, map[string]string{
		guestproto.CACertPath:           string(ca) + string(public) + string(proxy),
		"/etc/ssl/certs/public.pem":     string(public),
		"/etc/ssl/certs/not-a-link.txt": "x",
	})
	dir := a.sys.path(caCertsDir)
	hash := func(certPEM []byte) string {
		c, err := x509.ParseCertificate(caCertBlocks(certPEM)[0])
		if err != nil {
			t.Fatal(err)
		}
		h, err := subjectHash(c.RawSubject)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%08x.0", h)
	}
	if err := os.Symlink("public.pem", filepath.Join(dir, hash(public))); err != nil {
		t.Fatal(err)
	}
	want := []string{hash(ca) + "=sandpit.pem", hash(proxy) + "=sandpit.pem", hash(public) + "=public.pem"}
	slices.Sort(want)
	for range 2 {
		if _, _, err := a.installCA(); err != nil {
			t.Fatal(err)
		}
		if got := hashLinks(t, dir); !slices.Equal(got, want) {
			t.Fatalf("hash links %q, want %q", got, want)
		}
	}
	for _, c := range [][]byte{ca, public, proxy} {
		verifyCAPath(t, dir, c)
	}
}

// TestReadyBeforeTrustHooks checks that a slow hook of the trust store does
// not delay the first command, and that the install hooks of a kit wait for
// it.
func TestReadyBeforeTrustHooks(t *testing.T) {
	var root string
	g := startGuest(t, guestproto.Config{}, func(o *options) {
		root = string(o.root)
		a := &agent{sys: o.root}
		makeRoot(t, a, map[string]string{
			guestproto.CACertPath:                string(testCAPEM(t, "Sandpit test CA")),
			"/etc/ssl/certs/ca-certificates.crt": string(testCAPEM(t, "Public CA")),
			caLocalDir + "/":                     "",
			caHooksDir + "/slow":                 "#!/bin/sh\nroot=\"${0%/etc/ca-certificates/*}\"\nwhile ! test -e \"$root/go\"; do sleep 0.05; done\n",
		})
	})
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "e1", Argv: []string{"true"}, User: execUser()})
	if err != nil || !resp.OK {
		t.Fatalf("exec while the hook runs: %+v, %v", resp, err)
	}
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		g.agent.waitTrust(time.Minute)
	}()
	select {
	case <-waited:
		t.Fatal("waitTrust did not wait for the hook")
	case <-time.After(200 * time.Millisecond):
	}
	writeTestFile(t, filepath.Join(root, "go"), "", 0o644)
	select {
	case <-waited:
	case <-time.After(20 * time.Second):
		t.Fatalf("waitTrust did not end\n%s", g.log)
	}
	if !sysRoot(root).exists(caHooksDone) {
		t.Errorf("no %s\n%s", caHooksDone, g.log)
	}
}

// TestInstallCARemoved checks a CA that the user removed from
// network.upstream_ca_file: the sandbox must not trust it at its next start,
// also when update-ca-certificates wrote it into the bundle with no marker
// lines. The CAs of the distribution stay, also when the setting named them.
func TestInstallCARemoved(t *testing.T) {
	const bundlePath = "/etc/ssl/certs/ca-certificates.crt"
	old, oldUp := testCAPEM(t, "Sandpit old CA"), testCAPEM(t, "Upstream CA")
	public, off, local := testCAPEM(t, "Public CA"), testCAPEM(t, "Public CA that is off"), testCAPEM(t, "Local CA of the template")
	der := func(p []byte) []byte { return caCertBlocks(p)[0] }
	first := slices.Concat(old, oldUp, public, off, local)
	distro := map[string]string{
		"/usr/share/ca-certificates/mozilla/Public.crt": string(public),
		"/usr/share/ca-certificates/mozilla/Off.crt":    string(off),
		"/etc/ca-certificates.conf":                     "# list\nmozilla/Public.crt\n!mozilla/Off.crt\n",
		caLocalDir + "/template/local.crt":              string(der(local)), // the DER form
		"/usr/sbin/update-ca-certificates":              refuseTool,
	}
	for _, tt := range []struct {
		name string
		// tool is the bundle after a run of update-ca-certificates, or "".
		tool string
		// sameCA keeps the Sandpit CA.
		sameCA bool
		// noDistro is a template with no folder of the distribution.
		noDistro bool
		// stay tells that the old CAs stay.
		stay bool
	}{
		{name: "marker lines"},
		{name: "marker lines, same Sandpit CA", sameCA: true},
		{name: "after the tool", tool: string(public) + "\n# text\n" + string(local) + string(first)},
		{name: "after the tool, same Sandpit CA", tool: string(first) + string(public) + string(local), sameCA: true},
		{name: "after the tool, no folder of the distribution", tool: string(first), noDistro: true, stay: true},
		{name: "marker lines, no folder of the distribution", noDistro: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, _ := newTrustAgent(t, t.TempDir())
			makeRoot(t, a, distro)
			if tt.noDistro {
				if err := os.RemoveAll(a.sys.path("/usr/share/ca-certificates")); err != nil {
					t.Fatal(err)
				}
			}
			makeRoot(t, a, map[string]string{guestproto.CACertPath: string(first), bundlePath: string(public) + string(local)})
			if _, _, err := a.installCA(); err != nil {
				t.Fatal(err)
			}
			if tt.tool != "" {
				writeTestFile(t, a.sys.path(bundlePath), tt.tool, 0o644)
			}
			ca := testCAPEM(t, "Sandpit new CA")
			if tt.sameCA {
				ca = old
			}
			writeTestFile(t, a.sys.path(guestproto.CACertPath), string(ca), 0o644)
			if _, _, err := a.installCA(); err != nil {
				t.Fatal(err)
			}
			data := []byte(readTestFile(t, a.sys.path(bundlePath)))
			for _, c := range []struct {
				name string
				pem  []byte
				want bool
			}{
				{"the CA of the start", ca, true},
				{"the public CA", public, true},
				{"the local CA of the template", local, true},
				{"the old upstream CA", oldUp, tt.stay},
				{"the old Sandpit CA", old, tt.sameCA || tt.stay},
				{"the CA that is off", off, tt.stay},
			} {
				if got := bundleHas(data, [][]byte{der(c.pem)}); got != c.want {
					t.Errorf("%s in the bundle: %v, want %v", c.name, got, c.want)
				}
			}
			if strings.Contains(tt.tool, "# text\n") && !strings.Contains(string(data), "# text\n") {
				t.Error("the bundle lost the text between the certificates")
			}
			if _, _, err := a.installCA(); err != nil {
				t.Fatal(err)
			}
			if again := readTestFile(t, a.sys.path(bundlePath)); again != string(data) {
				t.Error("the next start changed the bundle again")
			}
			if _, err := os.Lstat(a.sys.path("/tool-ran")); err == nil {
				t.Error("the guest agent ran the tool")
			}
		})
	}
}

// FuzzBundle checks that no bundle of the guest stops the write of the CA, and
// that a second write changes nothing.
func FuzzBundle(f *testing.F) {
	const pemCert = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"
	const newCert = "-----BEGIN CERTIFICATE-----\nAAAB\n-----END CERTIFICATE-----\n"
	for _, s := range []string{"", "x", pemCert, caMarkBegin + pemCert + caMarkEnd, caMarkBegin + pemCert, pemCert + caMarkEnd + caMarkBegin,
		caMarkBegin + pemCert + caMarkEnd + "x" + caMarkBegin + newCert + caMarkEnd, "-----BEGIN CERTIFICATE-----\n" + pemCert, newCert + "text",
		strings.TrimSuffix(caMarkBegin, "\n"), "x" + strings.TrimSuffix(caMarkBegin, "\n")} {
		f.Add(s)
	}
	old, certs := certSet{string(caCertBlocks([]byte(pemCert))[0]): true}, caCertBlocks([]byte(newCert))
	f.Fuzz(func(t *testing.T, data string) {
		p := filepath.Join(t.TempDir(), "bundle")
		writeTestFile(t, p, data, 0o644)
		if _, err := addToBundle(p, []byte(newCert), certs, old, false); err != nil {
			t.Fatal(err)
		}
		out := []byte(readTestFile(t, p))
		if !bundleHas(out, certs) || bundleHas(out, caCertBlocks([]byte(pemCert))) {
			t.Fatalf("the bundle is %q", out)
		}
		if changed, err := addToBundle(p, []byte(newCert), certs, old, false); err != nil || changed {
			t.Fatalf("a second write: %v, %v", changed, err)
		}
	})
}
