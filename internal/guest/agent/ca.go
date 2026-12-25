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
	"slices"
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
	// caDistroDir is the folder of the CAs of the distribution, and
	// caDistroConf is the list of them. update-ca-certificates reads both.
	caDistroDir  = "/usr/share/ca-certificates"
	caDistroConf = "/etc/ca-certificates.conf"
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

// addToBundle adds the CA PEM to the bundle file, between marker lines. The
// markers go away when the rest of the bundle has the certificates, for
// example after a run of update-ca-certificates. old are certificates of an
// earlier CA that the rest of the bundle must not have any more (oldCAs). It
// writes through a symbolic link, because some systems link the bundle names.
func addToBundle(path string, caPEM []byte, certs [][]byte, old certSet, create bool) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return false, err
		}
		data = nil
	} else if err != nil {
		return false, err
	}
	before, after := cutSection(data)
	before, after = dropCerts(before, old), dropCerts(after, old)
	out := slices.Concat(before, after)
	if !bundleHas(out, certs) {
		// The new line can complete a begin marker at the end of the text:
		// then the marker goes too, else the next call finds a section.
		for len(before) > 0 && before[len(before)-1] != '\n' {
			before, _ = cutSection(append(slices.Clip(before), '\n'))
		}
		out = slices.Concat(before, []byte(caMarkBegin), caPEM, []byte(caMarkEnd), after)
	}
	if bytes.Equal(out, data) {
		return false, nil
	}
	return true, writeFileKeep(path, out, 0o644)
}

// cutSection returns the text before and after the section of the Sandpit CA.
// With no section, all text is before it. A section with no end marker goes
// to the end of the data.
func cutSection(data []byte) (before, after []byte) {
	before, rest, ok := bytes.Cut(data, []byte(caMarkBegin))
	if !ok {
		return data, nil
	}
	_, after, _ = bytes.Cut(rest, []byte(caMarkEnd))
	// An earlier version can have made more than one section.
	more, last := cutSection(after)
	return before, slices.Concat(more, last)
}

// certSet is a set of certificates: the keys are the DER bytes.
type certSet map[string]bool

// dropCerts returns the bundle data with no certificate of old. The other
// text stays.
func dropCerts(data []byte, old certSet) []byte {
	if len(old) == 0 {
		return data
	}
	var out []byte
	for rest := data; ; {
		b, next := pem.Decode(rest)
		if b == nil {
			return append(out, rest...)
		}
		text := rest[:len(rest)-len(next)]
		if b.Type == "CERTIFICATE" && old[string(b.Bytes)] {
			text = text[:bytes.LastIndex(text, []byte("-----BEGIN "))]
		}
		out, rest = append(out, text...), next
	}
}

// Limits for the search in the folders of the distribution (oldCAs).
const (
	maxDistroCAs    = 5000
	maxDistroCAFile = 4 << 20
)

// oldCAs returns the certificates that the sandbox must not trust any more:
// those that sandpit.crt of the last start has and certs do not have.
//
// When a program in the sandbox runs update-ca-certificates, for example at a
// package update, that tool writes sandpit.crt into the bundle with no marker
// lines. An earlier version of the guest agent ran the tool too. So a CA that
// the user removed from network.upstream_ca_file, or a replaced Sandpit CA,
// would stay in the bundle.
//
// That setting can also name a file with public CAs. A certificate that
// update-ca-certificates finds in its other folders belongs to the
// distribution, so it stays. With no folder of the distribution, nobody can
// tell them apart, and all stay.
func (a *agent) oldCAs(certs [][]byte) certSet {
	data, err := a.sys.readFile(caLocalFile)
	if err != nil {
		return nil // no earlier start
	}
	old := certSet{}
	for _, c := range caCertBlocks(data) {
		old[string(c)] = true
	}
	for _, c := range certs {
		delete(old, string(c))
	}
	if len(old) == 0 {
		return nil
	}
	if !a.sys.isDir(caDistroDir) {
		a.log.printf("the CA changed, but there is no %s: an earlier CA can stay in the bundle of the distribution", caDistroDir)
		return nil
	}
	off := a.distroCAsOff()
	n := 0
	for _, dir := range []string{caDistroDir, caLocalDir} {
		root := a.sys.path(dir)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".crt") {
				return nil // a folder that nobody can read has no CA
			}
			rel, err := filepath.Rel(root, p)
			if err != nil || dir == caDistroDir && off[filepath.ToSlash(rel)] || filepath.Join(dir, rel) == caLocalFile {
				return nil
			}
			if n++; n > maxDistroCAs {
				return fs.SkipAll
			}
			for _, c := range readCAFile(p) {
				delete(old, string(c))
			}
			return nil
		})
		if err != nil {
			a.log.printf("read the CAs in %s: %v", dir, err)
		}
	}
	return old
}

// distroCAsOff returns the CAs that the user of the sandbox turned off: the
// lines with "!" in the configuration of update-ca-certificates.
func (a *agent) distroCAsOff() map[string]bool {
	off := map[string]bool{}
	data, err := a.sys.readFile(caDistroConf)
	if err != nil {
		return off
	}
	for line := range strings.Lines(string(data)) {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "!"); ok {
			off[name] = true
		}
	}
	return off
}

// readCAFile returns the certificates of a CA file in the PEM form, or in the
// DER form.
func readCAFile(p string) [][]byte {
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() || fi.Size() > maxDistroCAFile {
		return nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	if certs := caCertBlocks(data); len(certs) > 0 {
		return certs
	}
	if c, err := x509.ParseCertificate(data); err == nil {
		return [][]byte{c.Raw}
	}
	return nil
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

	// Before the write of the new file. A start that ends here does this
	// again at the next start.
	old := a.oldCAs(certs)
	bundle, err := a.writeCABundles(caPEM, certs, old)
	if err != nil {
		return "", nil, err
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

	if err := a.linkCA(caPEM, certs, source); err != nil {
		a.log.printf("add the CA to %s: %v", caCertsDir, err)
	}
	return bundle, a.newTrustJob(caPEM, certs, source, trustTool), nil
}

// writeCABundles adds the CA to each bundle that exists and does not have
// it yet, and returns the first bundle that has it. It removes the
// certificates old of an earlier CA.
func (a *agent) writeCABundles(caPEM []byte, certs [][]byte, old certSet) (string, error) {
	s := a.sys
	found := false
	for _, b := range caBundles {
		p := s.path(b)
		if _, err := os.Stat(p); err != nil {
			continue
		}
		found = true
		if changed, err := addToBundle(p, caPEM, certs, old, false); err != nil {
			a.log.printf("add the CA to %s: %v", b, err)
		} else if changed {
			a.log.printf("wrote the Sandpit CA to %s", b)
		}
	}
	if !found {
		// No system bundle: public TLS does not verify in this template, but
		// TLS that the proxy does not intercept is end to end, so this is the
		// choice of the template.
		b := caBundles[0]
		if _, err := addToBundle(s.path(b), caPEM, certs, old, true); err != nil {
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
		if _, err := a.writeCABundles(j.caPEM, j.certs, nil); err != nil {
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
