package savelayer

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"path"
	"strings"
)

// Scrubber changes or drops the files of the layer that sandpit-init wrote
// at the start of the sandbox, before the scanner reads them. The guest
// writes these files again at the next start.
type Scrubber interface {
	// Match tells if the scrubber reads the regular file at path. path is
	// a clean, absolute guest path, for example
	// "/etc/ssl/certs/ca-certificates.crt".
	Match(path string) bool
	// Scrub gets the content of a file that Match selected. It returns the
	// new content, or drop true to leave the file out of the layer. The
	// file of the base template then stays. Scrub must not change data.
	Scrub(path string, data []byte) (out []byte, drop bool)
}

// LinkScrubber is an optional interface of a Scrubber. The filter asks it
// about each symbolic link of the layer.
type LinkScrubber interface {
	// DropLink tells if the filter leaves the symbolic link at path, with
	// the target link, out of the layer. path is as for Scrubber.Match.
	DropLink(path, link string) bool
}

// The CA bundles that sandpit-init and the trust store tools of the guest
// write. A file with one of these names, or a regular file in one of these
// folders, can hold the Sandpit CA.
var (
	caBundleNames = map[string]bool{
		"ca-certificates.crt": true, // Debian, Ubuntu, Alpine
		"ca-bundle.crt":       true, // RHEL, Fedora
		"cert.pem":            true, // Alpine, busybox
		"tls-ca-bundle.pem":   true, // RHEL, Fedora
		"ca-bundle.trust.crt": true, // RHEL, Fedora
		"ca-bundle.pem":       true, // openSUSE
	}
	caBundleDirs = []string{
		"/etc/ssl/certs/",
		"/etc/pki/ca-trust/extracted/",
		"/etc/pki/tls/certs/",
	}
	// caLinkDirs are the folders where a symbolic link to a Sandpit CA
	// file is dropped.
	caLinkDirs = []string{
		"/etc/ssl/certs/",
		"/etc/pki/",
	}
	// caFileNames are the names of the Sandpit CA files that
	// sandpit-init writes, and that a template save excludes.
	// ca-cert-sandpit.pem is the name that update-ca-certificates of
	// Alpine gives to its link to sandpit.crt.
	caFileNames = map[string]bool{"sandpit.pem": true, "sandpit.crt": true, "ca-cert-sandpit.pem": true}
)

// The marker lines of the section that sandpit-init adds to a CA bundle.
const (
	caMarkBegin = "# BEGIN Sandpit CA"
	caMarkEnd   = "# END Sandpit CA"
)

// CABundleScrubber returns a scrubber that removes the CAs of the guest
// from the CA bundles. caDER holds the DER bytes of each CA certificate
// that the guest trusts, for example the Sandpit CA.
//
// The scrubber reads the files with the usual bundle names
// (ca-certificates.crt, ca-bundle.crt, cert.pem, tls-ca-bundle.pem,
// ca-bundle.trust.crt and ca-bundle.pem) in each folder, and each regular
// file in /etc/ssl/certs, /etc/pki/ca-trust/extracted and
// /etc/pki/tls/certs. It does these steps:
//
//  1. It removes the section between the "# BEGIN Sandpit CA" and the
//     "# END Sandpit CA" lines.
//  2. It removes each PEM block "CERTIFICATE" equal to a certificate of
//     caDER, and each "TRUSTED CERTIFICATE" block that starts with one. It
//     also removes a comment line "# <common name>" just before the block,
//     as the trust store tools of Fedora write it.
//  3. It drops a file that still has the DER bytes of a certificate of
//     caDER, for example a Java key store, and a file that has only white
//     space after a change.
//
// The scrubber also drops a symbolic link in /etc/ssl/certs or /etc/pki
// whose target has the name sandpit.pem, sandpit.crt or
// ca-cert-sandpit.pem, for example the hash link that sandpit-init or
// update-ca-certificates makes. sandpit-init adds the CA again at the next
// start.
func CABundleScrubber(caDER [][]byte) Scrubber {
	c := caScrubber{}
	for _, der := range caDER {
		if len(der) == 0 {
			continue
		}
		cert := caCert{der: bytes.Clone(der)}
		if x, err := x509.ParseCertificate(der); err == nil && x.Subject.CommonName != "" {
			cert.label = "# " + x.Subject.CommonName
		}
		c.certs = append(c.certs, cert)
	}
	return c
}

type caCert struct {
	der []byte
	// label is the comment line that the trust store tools of Fedora
	// write before the certificate, or "".
	label string
}

type caScrubber struct{ certs []caCert }

func (c caScrubber) Match(p string) bool {
	if caBundleNames[path.Base(p)] {
		return true
	}
	for _, d := range caBundleDirs {
		if strings.HasPrefix(p, d) {
			return true
		}
	}
	return false
}

func (c caScrubber) Scrub(_ string, data []byte) ([]byte, bool) {
	out := removeMarkerSection(data)
	out = c.removePEM(out)
	for _, cert := range c.certs {
		if bytes.Contains(out, cert.der) {
			// A binary trust store, for example a Java key store. The
			// tools of the guest make it again.
			return nil, true
		}
	}
	if len(out) != len(data) && len(bytes.TrimSpace(out)) == 0 {
		return nil, true
	}
	return out, false
}

func (c caScrubber) DropLink(p, link string) bool {
	if !caFileNames[path.Base(link)] {
		return false
	}
	for _, d := range caLinkDirs {
		if strings.HasPrefix(p, d) {
			return true
		}
	}
	return false
}

// lines calls fn for each line of data, with the start and the end of the
// line. The end includes the new line character.
func lines(data []byte, fn func(start, end int) bool) {
	for i := 0; i < len(data); {
		end := len(data)
		if k := bytes.IndexByte(data[i:], '\n'); k >= 0 {
			end = i + k + 1
		}
		if !fn(i, end) {
			return
		}
		i = end
	}
}

// trimLine removes the new line and the trailing white space of a line.
func trimLine(b []byte) []byte { return bytes.TrimRight(b, " \t\r\n") }

// removeMarkerSection removes each section between the marker lines of
// sandpit-init. A section with no end line goes to the end of the data.
func removeMarkerSection(data []byte) []byte {
	if !bytes.Contains(data, []byte(caMarkBegin)) {
		return data
	}
	var out []byte
	in := false
	lines(data, func(start, end int) bool {
		l := data[start:end]
		switch {
		case !in && bytes.HasPrefix(l, []byte(caMarkBegin)):
			in = true
		case in && bytes.HasPrefix(l, []byte(caMarkEnd)):
			in = false
		case !in:
			out = append(out, l...)
		}
		return true
	})
	return out
}

// pemTypes are the PEM block types that hold a CA certificate.
var pemTypes = []string{"CERTIFICATE", "TRUSTED CERTIFICATE"}

// removePEM removes the PEM blocks of the CAs, and the label line before
// each one.
func (c caScrubber) removePEM(data []byte) []byte {
	if len(c.certs) == 0 || !bytes.Contains(data, []byte("-----BEGIN ")) {
		return data
	}
	var out []byte
	last := 0       // the start of the data that is not copied yet
	prevStart := -1 // the start of the line before the current line
	skipTo := 0     // the end of the last block
	lines(data, func(start, end int) bool {
		if start < skipTo {
			return true
		}
		defer func() { prevStart = start }()
		typ, ok := pemBegin(trimLine(data[start:end]))
		if !ok {
			return true
		}
		blockEnd := pemEnd(data, end, typ)
		if blockEnd < 0 {
			return true
		}
		b, _ := pem.Decode(data[start:blockEnd])
		cert, ok := c.match(b)
		skipTo = blockEnd
		if !ok {
			return true
		}
		cut := start
		if prevStart >= last && cert.label != "" && string(trimLine(data[prevStart:start])) == cert.label {
			cut = prevStart
		}
		out = append(out, data[last:cut]...)
		last = blockEnd
		return true
	})
	if last == 0 {
		return data
	}
	return append(out, data[last:]...)
}

// pemBegin gives the type of a PEM begin line of a certificate.
func pemBegin(line []byte) (string, bool) {
	for _, t := range pemTypes {
		if string(line) == "-----BEGIN "+t+"-----" {
			return t, true
		}
	}
	return "", false
}

// pemEnd finds the end line of a PEM block of type typ from position i. It
// returns the end of that line, or -1 when another begin line or the end
// of the data comes first.
func pemEnd(data []byte, i int, typ string) int {
	endLine := "-----END " + typ + "-----"
	res := -1
	lines(data[i:], func(start, end int) bool {
		l := trimLine(data[i+start : i+end])
		if string(l) == endLine {
			res = i + end
			return false
		}
		return !bytes.HasPrefix(l, []byte("-----BEGIN "))
	})
	return res
}

// match gives the CA of a PEM block.
func (c caScrubber) match(b *pem.Block) (caCert, bool) {
	if b == nil {
		return caCert{}, false
	}
	for _, cert := range c.certs {
		switch b.Type {
		case "CERTIFICATE":
			if bytes.Equal(b.Bytes, cert.der) {
				return cert, true
			}
		case "TRUSTED CERTIFICATE":
			// The certificate, then the trust settings of OpenSSL.
			if bytes.HasPrefix(b.Bytes, cert.der) {
				return cert, true
			}
		}
	}
	return caCert{}, false
}

// GitIdentityScrubber returns a scrubber that removes the Git identity of
// the host user from home/.gitconfig: the "name =" and "email =" lines of
// a [user] section whose values are name and email, as sandpit-init writes
// them. It also removes a [user] header that has no keys after this. It
// drops the file when only white space is left. home is the absolute guest
// path of the home folder of the agent user. With no name and no email, or
// with a home that is not absolute, the scrubber reads no file.
func GitIdentityScrubber(home, name, email string) Scrubber {
	g := gitScrubber{name: gitClean(name), email: gitClean(email)}
	if path.IsAbs(home) {
		g.path = path.Join(path.Clean(home), ".gitconfig")
	}
	return g
}

type gitScrubber struct{ path, name, email string }

func (g gitScrubber) Match(p string) bool {
	return g.path != "" && p == g.path && (g.name != "" || g.email != "")
}

func (g gitScrubber) Scrub(_ string, data []byte) ([]byte, bool) {
	type line struct {
		start, end int
		header     bool // a [user] header with nothing after it
		keep       bool
	}
	var ls []line
	section := ""
	header := -1 // the index of the open [user] header
	used := false
	closeSection := func() {
		if header >= 0 && !used {
			ls[header].keep = false
		}
		header, used = -1, false
	}
	changed := false
	lines(data, func(start, end int) bool {
		l := line{start: start, end: end, keep: true}
		t := strings.TrimSpace(string(data[start:end]))
		switch {
		case t == "" || t[0] == '#' || t[0] == ';':
		case t[0] == '[':
			closeSection()
			section = gitSection(t)
			if section == "user" {
				if rest := t[strings.IndexByte(t, ']')+1:]; strings.TrimSpace(rest) == "" {
					header = len(ls)
					l.header = true
				}
			}
		case section == "user":
			key, value, _ := strings.Cut(t, "=")
			switch v := strings.TrimSpace(gitValue(value)); strings.ToLower(strings.TrimSpace(key)) {
			case "name":
				l.keep = g.name == "" || v != g.name
			case "email":
				l.keep = g.email == "" || v != g.email
			}
			if l.keep {
				used = true
			} else {
				changed = true
			}
		}
		ls = append(ls, l)
		return true
	})
	closeSection()
	if !changed {
		return data, false
	}
	var out []byte
	for _, l := range ls {
		if l.keep {
			out = append(out, data[l.start:l.end]...)
		}
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, true
	}
	return out, false
}

// gitSection gives the lower-case name of the section of a header line,
// with the subsection when it has one. A bad header gives "".
func gitSection(t string) string {
	end := strings.IndexByte(t, ']')
	if end < 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(t[1:end]))
}

// gitValue gives the value of a Git configuration line: it removes the
// quotes, the escapes and a comment.
func gitValue(raw string) string {
	var b strings.Builder
	quoted := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == '"':
			quoted = !quoted
		case c == '\\' && i+1 < len(raw):
			i++
			switch raw[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'b':
				b.WriteByte('\b')
			default:
				b.WriteByte(raw[i])
			}
		case !quoted && (c == '#' || c == ';'):
			return b.String()
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// gitClean removes the control characters of a value, as sandpit-init does
// when it writes the value, and the white space at the ends.
func gitClean(v string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, v))
}

// MarkerFileScrubber returns a scrubber that drops the file at path when
// it has marker, for example a configuration file that sandpit-init wrote
// with a marker comment. A file with no marker stays as it is. An empty
// marker drops the file at path in all cases. path is an absolute guest
// path; a path that is not absolute matches no file.
func MarkerFileScrubber(p, marker string) Scrubber {
	m := markerScrubber{marker: []byte(marker)}
	if path.IsAbs(p) {
		m.path = path.Clean(p)
	}
	return m
}

type markerScrubber struct {
	path   string
	marker []byte
}

func (m markerScrubber) Match(p string) bool { return m.path != "" && p == m.path }

func (m markerScrubber) Scrub(_ string, data []byte) ([]byte, bool) {
	if bytes.Contains(data, m.marker) {
		return nil, true
	}
	return data, false
}
