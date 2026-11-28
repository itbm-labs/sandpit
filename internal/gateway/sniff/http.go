package sniff

import (
	"bytes"
	"net/netip"
	"strings"
)

// Limits of the HTTP head parser.
const (
	maxMethodLen = 12
	maxHeaders   = 256
)

// methods are the HTTP/1.x methods that the sniffer accepts: the methods
// of RFC 9110 and RFC 5789, and the common WebDAV methods (RFC 4918, RFC
// 3253, RFC 4791 and RFC 5323).
var methods = map[string]bool{
	"GET": true, "HEAD": true, "POST": true, "PUT": true, "DELETE": true,
	"CONNECT": true, "OPTIONS": true, "TRACE": true, "PATCH": true,
	"PROPFIND": true, "PROPPATCH": true, "MKCOL": true, "COPY": true,
	"MOVE": true, "LOCK": true, "UNLOCK": true, "REPORT": true,
	"MKCALENDAR": true, "SEARCH": true,
}

// requestLine is a parsed HTTP/1.x request line.
type requestLine struct {
	method string
	target string
	// path is the path and query of the target, or "*", or "" for the
	// authority form.
	path string
	// authority is the host and port of an absolute or authority target.
	authority string
	hasAuth   bool
	version   string
}

// methodPrefix checks the start of b as an HTTP method. It returns the
// length of the method and true when b has the method and a space. It
// returns -1 when b cannot start a valid method, and 0 when more data is
// necessary.
func methodPrefix(b []byte) int {
	for i, c := range b {
		if c == ' ' {
			if i == 0 || !methods[string(b[:i])] {
				return -1
			}
			return i
		}
		if c < 'A' || c > 'Z' || i >= maxMethodLen {
			return -1
		}
	}
	if len(b) > maxMethodLen {
		return -1
	}
	return 0
}

// parseRequestLine parses a request line with no CRLF.
func parseRequestLine(line []byte) (requestLine, bool) {
	var rl requestLine
	m := methodPrefix(line)
	if m <= 0 {
		return rl, false
	}
	rest := line[m+1:]
	sp := bytes.IndexByte(rest, ' ')
	if sp <= 0 {
		return rl, false
	}
	target, version := rest[:sp], rest[sp+1:]
	switch string(version) {
	case "HTTP/1.0", "HTTP/1.1":
	default:
		return rl, false
	}
	for _, c := range target {
		if c < 0x21 || c > 0x7e {
			return rl, false
		}
	}
	rl.method = string(line[:m])
	rl.target = string(target)
	rl.version = string(version)
	t := rl.target
	switch {
	case rl.method == "CONNECT":
		// Authority form: host:port only.
		if strings.ContainsAny(t, "/?#@") {
			return rl, false
		}
		rl.authority, rl.hasAuth = t, true
		if _, port, ok := splitHostPort(t); !ok || port == "" {
			return rl, false
		}
	case t == "*":
		if rl.method != "OPTIONS" {
			return rl, false
		}
		rl.path = t
	case t[0] == '/':
		rl.path = t
	default:
		// Absolute form: http or https, with an authority.
		lower := strings.ToLower(t)
		var rest string
		switch {
		case strings.HasPrefix(lower, "http://"):
			rest = t[len("http://"):]
		case strings.HasPrefix(lower, "https://"):
			rest = t[len("https://"):]
		default:
			return rl, false
		}
		end := strings.IndexAny(rest, "/?#")
		auth, p := rest, "/"
		if end >= 0 {
			auth, p = rest[:end], rest[end:]
			if p[0] != '/' {
				p = "/" + p
			}
		}
		if auth == "" || strings.Contains(auth, "@") {
			return rl, false
		}
		rl.authority, rl.hasAuth, rl.path = auth, true, p
	}
	if strings.Contains(rl.path, "#") {
		return rl, false
	}
	return rl, true
}

func parseHTTPHead(b []byte) (method, path, host string, ok bool) {
	end := bytes.Index(b, []byte("\r\n\r\n"))
	if end < 0 {
		return "", "", "", false
	}
	head := b[:end+2] // Each line ends with CRLF.
	nl := bytes.Index(head, []byte("\r\n"))
	rl, ok := parseRequestLine(head[:nl])
	if !ok {
		return "", "", "", false
	}
	var hostHeader []byte
	hostCount := 0
	lines := head[nl+2:]
	count := 0
	for len(lines) > 0 {
		i := bytes.Index(lines, []byte("\r\n"))
		if i < 0 {
			return "", "", "", false
		}
		line := lines[:i]
		lines = lines[i+2:]
		count++
		if count > maxHeaders {
			return "", "", "", false
		}
		name, value, ok := parseHeaderLine(line)
		if !ok {
			return "", "", "", false
		}
		if strings.EqualFold(name, "Host") {
			hostCount++
			hostHeader = value
		}
	}
	if hostCount > 1 || rl.version == "HTTP/1.1" && hostCount == 0 {
		return "", "", "", false
	}
	authority := string(hostHeader)
	if rl.hasAuth {
		authority = rl.authority
	}
	h, ok := parseHostPort(authority)
	if !ok {
		return "", "", "", false
	}
	if rl.hasAuth && hostCount == 1 {
		// RFC 9112, section 3.2.2: the Host header must still be valid.
		if _, ok := parseHostPort(string(hostHeader)); !ok {
			return "", "", "", false
		}
	}
	return rl.method, rl.path, h, true
}

// parseHeaderLine parses "name: value" with no CRLF. It refuses line
// folding, white space before the colon, and control characters, so that a
// header cannot carry another header or a second request.
func parseHeaderLine(line []byte) (string, []byte, bool) {
	colon := bytes.IndexByte(line, ':')
	if colon <= 0 {
		return "", nil, false
	}
	for _, c := range line[:colon] {
		if !isTokenChar(c) {
			return "", nil, false
		}
	}
	value := line[colon+1:]
	for _, c := range value {
		if c == '\t' || c == ' ' || c >= 0x21 && c != 0x7f {
			continue
		}
		return "", nil, false
	}
	return string(line[:colon]), bytes.Trim(value, " \t"), true
}

// isTokenChar tells if c is a tchar of RFC 9110, section 5.6.2.
func isTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// splitHostPort splits "host", "host:port", "[v6]" or "[v6]:port". The
// port is "" when there is none.
func splitHostPort(s string) (host, port string, ok bool) {
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return "", "", false
		}
		host, rest := s[:end+1], s[end+1:]
		if rest == "" {
			return host, "", true
		}
		if rest[0] != ':' {
			return "", "", false
		}
		return host, rest[1:], validPort(rest[1:])
	}
	i := strings.IndexByte(s, ':')
	if i < 0 {
		return s, "", true
	}
	if strings.IndexByte(s[i+1:], ':') >= 0 {
		return "", "", false
	}
	return s[:i], s[i+1:], validPort(s[i+1:])
}

func validPort(p string) bool {
	if p == "" || len(p) > 5 {
		return false
	}
	n := 0
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
	}
	return n > 0 && n <= 65535
}

// parseHostPort reads a Host value or an authority and returns the host
// with no port, in lower case. An IPv6 literal comes back with no
// brackets. An empty value gives an empty host.
func parseHostPort(s string) (string, bool) {
	if s == "" {
		return "", true
	}
	host, _, ok := splitHostPort(s)
	if !ok || host == "" {
		return "", false
	}
	if host[0] == '[' {
		a, err := netip.ParseAddr(host[1 : len(host)-1])
		if err != nil || !a.Is6() || a.Zone() != "" {
			return "", false
		}
		return a.String(), true
	}
	h, ok := validHostName([]byte(host))
	if !ok {
		return "", false
	}
	return h, true
}
