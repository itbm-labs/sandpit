//go:build linux

package agent

import (
	"bytes"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Bundle paths, in the order of preference for SSL_CERT_FILE.
var caBundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",                // Debian, Ubuntu, Alpine
	"/etc/pki/tls/certs/ca-bundle.crt",                  // RHEL, Fedora
	"/etc/ssl/cert.pem",                                 // Alpine, busybox
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", // RHEL, Fedora
}

const (
	caMarkBegin = "# BEGIN Sandpit CA (written by sandpit-init)\n"
	caMarkEnd   = "# END Sandpit CA\n"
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
	return true, writeInPlace(path, out, 0o644)
}

// installCA adds the Sandpit CA to the system trust store, and returns the
// guest path of a bundle that has it. It runs the update tool of the
// distribution if there is one. It is idempotent.
func (a *agent) installCA() (string, error) {
	s := a.sys
	caPEM, err := s.readFile(guestproto.CACertPath)
	if err != nil {
		return "", fmt.Errorf("read the CA certificate: %w", err)
	}
	certs := caCertBlocks(caPEM)
	if len(certs) == 0 {
		return "", errors.New("the CA file has no PEM certificate")
	}
	if !bytes.HasSuffix(caPEM, []byte("\n")) {
		caPEM = append(caPEM, '\n')
	}

	// Debian, Ubuntu and Alpine with the ca-certificates package.
	tool := s.findExecutable("update-ca-certificates")
	if tool != "" || s.isDir("/usr/local/share/ca-certificates") {
		dst := s.path("/usr/local/share/ca-certificates/sandpit.crt")
		changed, err := writeIfChanged(dst, caPEM)
		if err != nil {
			a.log.printf("write %s: %v", "/usr/local/share/ca-certificates/sandpit.crt", err)
		}
		if tool != "" && (changed || !a.bundleHasCA("/etc/ssl/certs/ca-certificates.crt", certs)) {
			a.runTool(tool)
		}
	}
	// RHEL and Fedora.
	tool = s.findExecutable("update-ca-trust")
	if tool != "" || s.isDir("/etc/pki/ca-trust/source/anchors") {
		dst := s.path("/etc/pki/ca-trust/source/anchors/sandpit.pem")
		changed, err := writeIfChanged(dst, caPEM)
		if err != nil {
			a.log.printf("write %s: %v", "/etc/pki/ca-trust/source/anchors/sandpit.pem", err)
		}
		if tool != "" && (changed || !a.bundleHasCA("/etc/pki/tls/certs/ca-bundle.crt", certs)) {
			a.runTool(tool, "extract")
		}
	}

	// Add the CA to each bundle that exists and does not have it yet. This
	// covers systems with no update tool, and a tool that failed.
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

func (a *agent) bundleHasCA(guestPath string, certs [][]byte) bool {
	data, err := a.sys.readFile(guestPath)
	return err == nil && bundleHas(data, certs)
}

// runTool runs a trust store tool and logs its result.
func (a *agent) runTool(tool string, args ...string) {
	env := []string{"PATH=" + defaultPath, "HOME=/root", "LANG=C.UTF-8"}
	if a.sys != "" && a.sys != "/" {
		// Tests use a temporary root; never run a system tool there.
		a.log.printf("skip %s in a test root", tool)
		return
	}
	out, code, err := a.runCommand(2*time.Minute, env, tool, args...)
	if err != nil {
		a.log.printf("run %s: %v", tool, err)
		return
	}
	if code != 0 {
		a.log.printf("%s exited with code %d: %s", tool, code, lastLine(out))
		return
	}
	a.log.printf("ran %s", tool)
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
