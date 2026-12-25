//go:build linux

package agent

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Bundle paths, in the order of preference for SSL_CERT_FILE.
var caBundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",                // Debian, Ubuntu, Alpine
	"/etc/pki/tls/certs/ca-bundle.crt",                  // RHEL, Fedora
	"/etc/ssl/cert.pem",                                 // Alpine, busybox
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", // RHEL, Fedora
	"/etc/ssl/ca-bundle.pem",                            // openSUSE
}

const (
	caMarkBegin = "# BEGIN Sandpit CA (written by sandpit-init)\n"
	caMarkEnd   = "# END Sandpit CA\n"
)

// The files of the Sandpit CA in the trust store of the distribution. A
// template save leaves them out (saveSystemPaths in internal/sandbox).
const (
	// caLocalDir is the folder of the local CAs of Debian, Ubuntu and
	// Alpine. update-ca-certificates reads it.
	caLocalDir  = "/usr/local/share/ca-certificates"
	caLocalFile = caLocalDir + "/sandpit.crt"
	// caCertsDir is the folder of CA files that OpenSSL reads (CApath).
	// Fedora links it to /etc/pki/tls/certs.
	caCertsDir = "/etc/ssl/certs"
	caCertsPEM = "sandpit.pem"
	// caHooksDir has the hooks of update-ca-certificates, for example the
	// hook that writes the key store of Java.
	caHooksDir = "/etc/ca-certificates/update.d"
	// caHooksDone names the CA and the hooks of the last run that ended
	// (trustJob.state).
	caHooksDone = "/var/lib/sandpit/ca-hooks"
)

// caAnchorDirs are the folders of the local CAs that update-ca-trust
// reads.
var caAnchorDirs = []string{
	"/etc/pki/ca-trust/source/anchors",          // RHEL, Fedora
	"/etc/ca-certificates/trust-source/anchors", // Arch Linux
}

const (
	// trustToolTimeout limits one hook or tool of the trust store. It runs
	// in the background, and a hook can start a Java VM on a busy host.
	trustToolTimeout = 10 * time.Minute
	// trustToolNice is the nice value of these tools, so that the agent
	// starts first.
	trustToolNice = 10
)

// caCertBlocks returns the DER bytes of each certificate in data.
func caCertBlocks(data []byte) [][]byte {
	var out [][]byte
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			return out
		}
		if b.Type == "CERTIFICATE" {
			out = append(out, b.Bytes)
		}
	}
}

// bundleHas reports whether the bundle data has all certificates.
func bundleHas(data []byte, certs [][]byte) bool {
	have := caCertBlocks(data)
	for _, c := range certs {
		found := false
		for _, h := range have {
			if bytes.Equal(h, c) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return len(certs) > 0
}

// addToBundle adds the CA PEM to the bundle file, between marker lines. If
// the bundle already has the certificates, it does nothing. If the markers
// exist with another CA (the CA changed), it replaces that part. It writes
// through a symbolic link, because some systems link the bundle names.
func addToBundle(path string, caPEM []byte, certs [][]byte, create bool) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return false, err
		}
		data = nil
	} else if err != nil {
		return false, err
	}
	if bundleHas(data, certs) {
		return false, nil
	}
	section := caMarkBegin + string(caPEM) + caMarkEnd
	var out []byte
	if i := bytes.Index(data, []byte(caMarkBegin)); i >= 0 {
		rest := data[i:]
		j := bytes.Index(rest, []byte(caMarkEnd))
		if j < 0 {
			out = append(append([]byte{}, data[:i]...), section...)
		} else {
			out = append(append(append([]byte{}, data[:i]...), section...), rest[j+len(caMarkEnd):]...)
		}
	} else {
		out = append([]byte{}, data...)
		if len(out) > 0 && out[len(out)-1] != '\n' {
			out = append(out, '\n')
		}
		out = append(out, section...)
	}
	return true, writeFileKeep(path, out, 0o644)
}

// installCA adds the Sandpit CA to the system trust store, and returns the
// guest path of a bundle that has it. It writes the files itself and runs
// no program, because the update tools of the distributions start hundreds
// of processes, and no command can start before the end of this step. It
// is idempotent. The work that only a program can do is in the trustJob,
// which can be nil.
func (a *agent) installCA() (string, *trustJob, error) {
	s := a.sys
	caPEM, err := s.readFile(guestproto.CACertPath)
	if err != nil {
		return "", nil, fmt.Errorf("read the CA certificate: %w", err)
	}
	certs := caCertBlocks(caPEM)
	if len(certs) == 0 {
		return "", nil, errors.New("the CA file has no PEM certificate")
	}
	if !bytes.HasSuffix(caPEM, []byte("\n")) {
		caPEM = append(caPEM, '\n')
	}

	// The local CA of the distribution, so that a later run of its tool
	// (for example by a package manager) keeps the CA.
	source := ""
	write := func(dir, name string) {
		p := filepath.Join(dir, name)
		if _, err := writeIfChanged(s.path(p), caPEM); err != nil {
			a.log.printf("write %s: %v", p, err)
			return
		}
		source = p
	}
	// Debian, Ubuntu and Alpine with the ca-certificates package.
	if s.findExecutable("update-ca-certificates") != "" || s.isDir(caLocalDir) {
		write(caLocalDir, filepath.Base(caLocalFile))
	}
	// RHEL, Fedora and Arch Linux.
	trustTool := s.findExecutable("update-ca-trust")
	anchors := ""
	for _, d := range caAnchorDirs {
		if s.isDir(d) {
			anchors = d
			break
		}
	}
	if anchors == "" && trustTool != "" {
		anchors = caAnchorDirs[0]
	}
	if anchors != "" {
		write(anchors, caCertsPEM)
	}

	bundle, err := a.writeCABundles(caPEM, certs)
	if err != nil {
		return "", nil, err
	}
	if err := a.linkCA(caPEM, certs, source); err != nil {
		a.log.printf("add the CA to %s: %v", caCertsDir, err)
	}
	return bundle, a.newTrustJob(caPEM, certs, source, trustTool), nil
}

// writeCABundles adds the CA to each bundle that exists and does not have
// it yet, and returns the first bundle that has it.
func (a *agent) writeCABundles(caPEM []byte, certs [][]byte) (string, error) {
	s := a.sys
	found := false
	for _, b := range caBundles {
		p := s.path(b)
		if _, err := os.Stat(p); err != nil {
			continue
		}
		found = true
		if changed, err := addToBundle(p, caPEM, certs, false); err != nil {
			a.log.printf("add the CA to %s: %v", b, err)
		} else if changed {
			a.log.printf("added the Sandpit CA to %s", b)
		}
	}
	if !found {
		// No system bundle: public TLS does not verify in this template, but
		// TLS that the proxy does not intercept is end to end, so this is the
		// choice of the template.
		b := caBundles[0]
		if _, err := addToBundle(s.path(b), caPEM, certs, true); err != nil {
			return "", fmt.Errorf("make %s: %w", b, err)
		}
		a.log.printf("the template has no CA bundle; made %s with only the Sandpit CA", b)
	}
	for _, b := range caBundles {
		if a.bundleHasCA(b, certs) {
			return b, nil
		}
	}
	return "", errors.New("no CA bundle has the Sandpit CA")
}

// hashLinkRE matches the name of a hash link in a folder of CA files.
var hashLinkRE = regexp.MustCompile(`^[0-9a-f]{8}\.[0-9]{1,3}$`)

// maxHashLinks limits the CAs with the same subject hash.
const maxHashLinks = 16

// linkCA adds the CA to the folder of CA files as update-ca-certificates
// does: the file sandpit.pem, and the link "<subject hash>.<n>" to it. A
// program that uses OpenSSL with a CApath finds the CA by this link.
// source is the guest path of the CA that sandpit.pem links to, or "" for
// a copy of the CA.
func (a *agent) linkCA(caPEM []byte, certs [][]byte, source string) error {
	dir := a.sys.path(caCertsDir)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil // no OpenSSL folder in this template
	}
	pemPath := filepath.Join(dir, caCertsPEM)
	if source == "" {
		if fi, err := os.Lstat(pemPath); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			// An old link: write no file through it.
			if err := os.Remove(pemPath); err != nil {
				return err
			}
		}
		if _, err := writeIfChanged(pemPath, caPEM); err != nil {
			return err
		}
	} else if old, err := os.Readlink(pemPath); err != nil || old != source {
		if err := replaceLink(source, pemPath); err != nil {
			return err
		}
	}
	return linkHashes(dir, certs)
}

// linkHashes makes a hash link to sandpit.pem in dir for each certificate
// that has none. The CA file has more than one certificate when the host
// uses an upstream proxy with its own CA (network.upstream_ca_file), and
// most of them can be public CAs that the template has too. It removes the
// links of an earlier CA to sandpit.pem.
func linkHashes(dir string, certs [][]byte) error {
	names, err := readDirNames(dir)
	if err != nil {
		return err
	}
	links := map[string]bool{}
	for _, n := range names {
		if hashLinkRE.MatchString(n) {
			links[n] = true
		}
	}
	want := map[string]bool{} // the names of the links to sandpit.pem
	for _, der := range certs {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			continue // OpenSSL finds it in the bundle
		}
		hash, err := subjectHash(c.RawSubject)
		if err != nil {
			continue
		}
		if err := linkHash(dir, fmt.Sprintf("%08x", hash), der, links, want); err != nil {
			return err
		}
	}
	for n := range links {
		if want[n] {
			continue
		}
		p := filepath.Join(dir, n)
		if to, err := os.Readlink(p); err == nil && to == caCertsPEM {
			if err := os.Remove(p); err != nil {
				return err
			}
		}
	}
	return nil
}

// linkHash makes the link "<hash>.<n>" to sandpit.pem for the certificate
// der, with the first free n. It makes no link when one of the links of the
// hash has the certificate. links are the names of the links in dir, and
// linkHash adds the links to sandpit.pem to want.
func linkHash(dir, hash string, der []byte, links, want map[string]bool) error {
	for i := range maxHashLinks {
		n := fmt.Sprintf("%s.%d", hash, i)
		p := filepath.Join(dir, n)
		if links[n] {
			if to, err := os.Readlink(p); err == nil && to == caCertsPEM {
				want[n] = true // sandpit.pem has all the certificates
				return nil
			}
			data, err := os.ReadFile(p)
			if err == nil && bundleHas(data, [][]byte{der}) {
				return nil
			}
			if !errors.Is(err, fs.ErrNotExist) {
				continue // the CA of another program
			}
			// The link points to a file that is gone: replace it.
		}
		want[n] = true
		links[n] = true
		return replaceLink(caCertsPEM, p)
	}
	return fmt.Errorf("more than %d CAs have the subject hash %s", maxHashLinks, hash)
}

func readDirNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}

// replaceLink makes the symbolic link path to target. It replaces a file
// or a link at path in one step.
func replaceLink(target, path string) error {
	tmp := path + ".sandpit-tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// trustJob is the work on the trust store that needs programs of the
// template. It runs in the background after the guest is ready, because it
// can take minutes on a busy host, and few programs need it: a Java VM has
// its own key store, for example.
//
// The job does not run update-ca-certificates. installCA already wrote what
// that tool writes, so the job runs only its hooks, with the CA as the
// input. Thus nothing else writes ca-certificates.crt while the agent
// runs.
type trustJob struct {
	caPEM  []byte
	certs  [][]byte
	source string
	// hooks are the guest paths of the hooks of update-ca-certificates.
	hooks []string
	// trustTool is the guest path of update-ca-trust, or "".
	trustTool string
	// state names the CA and the programs. The job writes it to
	// caHooksDone at its end, so that the next start does not run it
	// again.
	state string
}

// newTrustJob returns the background work for the CA, or nil when there is
// none, or when an earlier start did it.
func (a *agent) newTrustJob(caPEM []byte, certs [][]byte, source, trustTool string) *trustJob {
	j := &trustJob{caPEM: caPEM, certs: certs, source: source, trustTool: trustTool}
	if source == caLocalFile {
		j.hooks = a.trustHooks()
	}
	if len(j.hooks) == 0 && j.trustTool == "" {
		return nil
	}
	sum := sha256.Sum256(caPEM)
	j.state = strings.Join(append([]string{hex.EncodeToString(sum[:]), j.trustTool}, j.hooks...), "\n") + "\n"
	if old, err := a.sys.readFile(caHooksDone); err == nil && string(old) == j.state {
		return nil
	}
	return j
}

// trustHookRE matches the file names that run-parts runs.
var trustHookRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// trustHooks returns the guest paths of the hooks of
// update-ca-certificates, in the order of run-parts.
func (a *agent) trustHooks() []string {
	entries, err := os.ReadDir(a.sys.path(caHooksDir))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		p := filepath.Join(caHooksDir, e.Name())
		if trustHookRE.MatchString(e.Name()) && isExecutable(a.sys.path(p)) == nil {
			out = append(out, p)
		}
	}
	return out
}

// runTrustJob runs the background work on the trust store. A program that
// fails goes to the log, and the next start tries again.
func (a *agent) runTrustJob(j *trustJob) {
	start := time.Now()
	ok := true
	// The input of a hook is the list of the files that
	// update-ca-certificates added ("+") or removed ("-").
	added := []byte("+" + filepath.Join(caCertsDir, caCertsPEM) + "\n")
	for _, h := range j.hooks {
		ok = a.runTrustTool(added, h) && ok
	}
	if j.trustTool != "" {
		ok = a.runTrustTool(nil, j.trustTool, "extract") && ok
		// The tool writes the bundles and the folder of CA files again. It
		// ended, so there is only one writer: make sure that the CA is
		// still there.
		if _, err := a.writeCABundles(j.caPEM, j.certs); err != nil {
			a.log.printf("add the CA after %s: %v", j.trustTool, err)
			ok = false
		}
		if err := a.linkCA(j.caPEM, j.certs, j.source); err != nil {
			a.log.printf("add the CA to %s: %v", caCertsDir, err)
		}
	}
	if !ok {
		return
	}
	if _, err := writeIfChanged(a.sys.path(caHooksDone), []byte(j.state)); err != nil {
		a.log.printf("write %s: %v", caHooksDone, err)
	}
	a.log.printf("updated the other trust stores in %v", time.Since(start).Round(time.Millisecond))
}

func (a *agent) bundleHasCA(guestPath string, certs [][]byte) bool {
	data, err := a.sys.readFile(guestPath)
	return err == nil && bundleHas(data, certs)
}

// runTrustTool runs a program of the trust store as root, with the
// environment of the image, because a hook can need a variable such as
// JAVA_HOME. It logs the result, and tells if the program worked.
func (a *agent) runTrustTool(stdin []byte, tool string, args ...string) bool {
	env := buildEnv(envSpec{Image: a.imageEnv, User: userInfo{Name: "root", Home: "/root", Shell: "/bin/sh"}})
	out, code, err := a.runProgram(program{
		timeout: trustToolTimeout, env: env, stdin: stdin, nice: trustToolNice,
		path: a.sys.path(tool), args: args,
	})
	if err != nil {
		a.log.printf("run %s: %v", tool, err)
		return false
	}
	if code != 0 {
		a.log.printf("%s exited with code %d: %s", tool, code, lastLine(out))
		return false
	}
	a.log.printf("ran %s", tool)
	return true
}

func lastLine(b []byte) string {
	b = bytes.TrimSpace(b)
	if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
		b = b[i+1:]
	}
	if len(b) > 200 {
		b = b[:200]
	}
	return string(b)
}

// writeIfChanged writes data to path if the file does not have it yet.
func writeIfChanged(path string, data []byte) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	return true, writeFileKeep(path, data, 0o644)
}

// caEnv returns the CA variables for the bundle path.
func caEnv(bundle string) map[string]string {
	m := map[string]string{"NODE_EXTRA_CA_CERTS": guestproto.CACertPath}
	if bundle != "" {
		for _, k := range []string{"SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO"} {
			m[k] = bundle
		}
	}
	return m
}
