package mcpdef

import (
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// ValidateNew checks a definition that a user adds. It is Validate, plus the
// checks that must not stop the start with an older mcp.yaml: an OAuth login
// needs an https URL, so a definition with http can never have one.
func ValidateNew(s Server) error {
	if err := Validate(s); err != nil {
		return err
	}
	if s.Auth.OAuth && !strings.HasPrefix(strings.ToLower(s.URL), "https://") {
		return fieldErr("auth.oauth", "an OAuth login needs an https URL")
	}
	return nil
}

// Validate checks a definition. It does not read Approved and CreatedAt.
// The error is a *FieldError, which wraps ErrInvalid. Validate accepts the
// forms that Store.Put changes to their normal form: an empty scope, a
// scope "sandbox:<name>", an Auth.Secret with no Auth.Kind, and Forward
// values in any order.
func Validate(s Server) error {
	if msg := checkName(s.Name); msg != "" {
		return &FieldError{Field: "name", Msg: msg}
	}
	if _, err := NormaliseScope(s.Scope); err != nil {
		return err
	}
	switch s.Source {
	case SourceUser, SourceEnv:
	default:
		return fieldErr("source", "use user or env, not %s", quote(string(s.Source), 32))
	}
	switch {
	case s.Transport.Remote():
		if err := checkRemote(s); err != nil {
			return err
		}
	case s.Transport == TransportStdio:
		if err := checkStdio(s); err != nil {
			return err
		}
	case s.Transport == "":
		return fieldErr("transport", "give the transport: http, sse or stdio")
	default:
		return fieldErr("transport", "use http, sse or stdio, not %s", quote(string(s.Transport), 32))
	}
	if err := checkToolPatterns("tools_allow", s.Tools.Allow); err != nil {
		return err
	}
	if err := checkToolPatterns("tools_deny", s.Tools.Deny); err != nil {
		return err
	}
	if len(s.ToolPrefix) > MaxToolPrefix || !toolChars(s.ToolPrefix, false) {
		return fieldErr("tool_prefix", "use at most %d letters, digits, '_', '.' and '-'", MaxToolPrefix)
	}
	if s.Timeout < 0 || s.Timeout > MaxTimeout || s.Timeout%time.Second != 0 {
		return fieldErr("timeout_seconds", "use a whole number of seconds from 0 to %d", int(MaxTimeout/time.Second))
	}
	if err := checkAgents(s.Agents); err != nil {
		return err
	}
	return checkForward(s.Forward)
}

// normalise returns a copy of s in its normal form: the normal scope, the
// default Auth.Kind, sorted Forward values, and nil for empty maps and
// lists. Validate must accept the result when it accepts s.
func normalise(s Server) Server {
	s = s.Clone()
	if scope, err := NormaliseScope(s.Scope); err == nil {
		s.Scope = scope
	}
	if s.Auth.Secret != "" && s.Auth.Kind == "" {
		s.Auth.Kind = AuthBearer
	}
	slices.Sort(s.Forward)
	s.Headers = nilIfEmptyMap(s.Headers)
	s.Env = nilIfEmptyMap(s.Env)
	s.Secrets = nilIfEmptyMap(s.Secrets)
	s.Auth.Scopes = nilIfEmpty(s.Auth.Scopes)
	s.Command = nilIfEmpty(s.Command)
	s.NetworkAllow = nilIfEmpty(s.NetworkAllow)
	s.Tools.Allow = nilIfEmpty(s.Tools.Allow)
	s.Tools.Deny = nilIfEmpty(s.Tools.Deny)
	s.Agents = nilIfEmpty(s.Agents)
	s.Forward = nilIfEmpty(s.Forward)
	if !s.CreatedAt.IsZero() {
		s.CreatedAt = s.CreatedAt.UTC()
	}
	return s
}

func nilIfEmpty(l []string) []string {
	if len(l) == 0 {
		return nil
	}
	return l
}

func nilIfEmptyMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

func fieldErr(field, format string, args ...any) error {
	return &FieldError{Field: field, Msg: fmt.Sprintf(format, args...)}
}

// checkName checks a server name. It returns "" when the name is valid.
func checkName(name string) string {
	if name == "" {
		return "give the name of the server"
	}
	if len(name) > MaxName || !lowerAlnum(name[0]) {
		return fmt.Sprintf("the name %s is not valid: use 1 to %d lower-case letters, digits and '-', and start with a letter or a digit", quote(name, 64), MaxName)
	}
	for i := 1; i < len(name); i++ {
		if !lowerAlnum(name[i]) && name[i] != '-' {
			return fmt.Sprintf("the name %s is not valid: use 1 to %d lower-case letters, digits and '-', and start with a letter or a digit", quote(name, 64), MaxName)
		}
	}
	return ""
}

func lowerAlnum(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }

func alnum(c byte) bool { return lowerAlnum(c) || c >= 'A' && c <= 'Z' }

// reservedSandboxNames cannot be sandbox names (the rules of the daemon).
var reservedSandboxNames = []string{"default", "global", "system"}

// checkSandboxName checks a sandbox name with the rules of the daemon. It
// returns "" when the name is valid.
func checkSandboxName(name string) string {
	if len(name) < 2 || len(name) > 63 {
		return fmt.Sprintf("the scope %s is not valid: use global, or a sandbox name of 2 to 63 characters", quote(name, 80))
	}
	for _, part := range strings.Split(name, ".") {
		if part == "" || !alnum(part[0]) || !alnum(part[len(part)-1]) {
			return fmt.Sprintf("the sandbox name %s is not valid: each part between periods must start and end with a letter or a digit", quote(name, 80))
		}
		for i := 0; i < len(part); i++ {
			if !alnum(part[i]) && part[i] != '-' {
				return fmt.Sprintf("the sandbox name %s is not valid: use only letters, digits, hyphens and periods", quote(name, 80))
			}
		}
	}
	if slices.Contains(reservedSandboxNames, strings.ToLower(name)) {
		return fmt.Sprintf("the sandbox name %s is reserved", quote(name, 80))
	}
	if looksLikeID(name) {
		return fmt.Sprintf("the scope %s looks like a sandbox ID: use the name of the sandbox", quote(name, 80))
	}
	return ""
}

// looksLikeID tells if s is 12 lower-case hex digits, the form of a
// sandbox ID.
func looksLikeID(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !(s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'f') {
			return false
		}
	}
	return true
}

// checkRemote checks the fields of a remote server.
func checkRemote(s Server) error {
	if err := checkURL("url", s.URL, false); err != nil {
		return err
	}
	for _, f := range []struct {
		field string
		set   bool
	}{
		{"command", len(s.Command) > 0},
		{"image", s.Image != ""},
		{"env", len(s.Env) > 0},
		{"secrets", len(s.Secrets) > 0},
		{"network_allow", len(s.NetworkAllow) > 0},
		{"resources", s.Resources != Resources{}},
	} {
		if f.set {
			return fieldErr(f.field, "only a stdio server has %s; a remote server (http or sse) has a URL", f.field)
		}
	}
	if err := checkAuth(s.Auth); err != nil {
		return err
	}
	authHeader := ""
	if s.Auth.Kind == AuthHeader {
		authHeader = s.Auth.Header
	}
	return checkHeaders(s.Headers, authHeader)
}

// checkStdio checks the fields of a stdio server.
func checkStdio(s Server) error {
	switch {
	case s.URL != "":
		return fieldErr("url", "a stdio server has a command, not a URL")
	case len(s.Headers) > 0:
		return fieldErr("headers", "only a remote server (http or sse) has headers")
	case !s.Auth.IsZero():
		return fieldErr("auth", "only a remote server (http or sse) has auth; give a stdio server its secrets in secrets")
	}
	if err := checkCommand(s.Command); err != nil {
		return err
	}
	if len(s.Image) > MaxImage || !visibleASCII(s.Image) {
		return fieldErr("image", "use a template reference of at most %d characters, with no spaces", MaxImage)
	}
	if err := checkEnv(s.Env); err != nil {
		return err
	}
	if err := checkSecrets(s.Secrets, s.Env); err != nil {
		return err
	}
	if err := checkNetworkAllow(s.NetworkAllow); err != nil {
		return err
	}
	return checkResources(s.Resources)
}

// checkURL checks the URL of a remote server, or an https URL when
// httpsOnly is set. The messages never hold the URL, because its path or
// query can hold a value that the user does not want to show.
func checkURL(field, raw string, httpsOnly bool) error {
	use := "use https, or http with an IP address, for example https://mcp.example.com/mcp"
	if httpsOnly {
		use = "use an https URL, for example https://client.example.com/metadata.json"
	}
	if raw == "" {
		return fieldErr(field, "give the URL: %s", use)
	}
	if len(raw) > MaxURL {
		return fieldErr(field, "the URL is longer than %d bytes", MaxURL)
	}
	if !visibleASCII(raw) {
		return fieldErr(field, "the URL must be ASCII text with no spaces; write an international domain name in its punycode (xn--) form")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Host == "" {
		return fieldErr(field, "the URL is not valid: %s", use)
	}
	if u.User != nil {
		return fieldErr(field, "the URL must not have a user name or a password; use auth")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return fieldErr(field, "the URL must not have a fragment (#)")
	}
	host := u.Hostname()
	ip, ipErr := netip.ParseAddr(host)
	switch u.Scheme {
	case "https":
	case "http":
		if httpsOnly {
			return fieldErr(field, "the URL must use https")
		}
		if ipErr != nil {
			return fieldErr(field, "use https; http is allowed only with an IP address, for example http://192.0.2.10:8080/mcp")
		}
	default:
		return fieldErr(field, "the URL is not valid: %s", use)
	}
	if ipErr == nil {
		if ip.Zone() != "" {
			return fieldErr(field, "the URL must not have an IPv6 zone")
		}
	} else if msg := checkHostName(host); msg != "" {
		return fieldErr(field, "%s", msg)
	}
	if strings.HasSuffix(u.Host, ":") {
		return fieldErr(field, "the port of the URL is empty")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.ParseUint(p, 10, 16); err != nil || n == 0 {
			return fieldErr(field, "the port of the URL must be from 1 to 65535")
		}
	}
	if u.RawQuery != "" {
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return fieldErr(field, "the query of the URL is not valid")
		}
		keys := make([]string, 0, len(q))
		for k := range q {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if credentialName(k) {
				return fieldErr(field, "the URL has the query parameter %s, which looks like a credential: put the value in a secret and use auth", quote(k, 64))
			}
		}
	}
	return nil
}

// checkHostName checks a DNS name. It returns "" when the name is valid.
func checkHostName(host string) string {
	bad := fmt.Sprintf("the host %s of the URL is not a valid host name", quote(host, 64))
	if host == "" || len(host) > 253 {
		return bad
	}
	low := strings.ToLower(host)
	if low == "sandpit.internal" || strings.HasSuffix(low, ".sandpit.internal") {
		return fmt.Sprintf("the host %s is a name in the sandbox; use the address of the server", quote(host, 64))
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return bad
		}
		for i := 0; i < len(label); i++ {
			if !alnum(label[i]) && label[i] != '-' && label[i] != '_' {
				return bad
			}
		}
	}
	return ""
}

// checkAuth checks the authentication of a remote server.
func checkAuth(a Auth) error {
	if a.OAuth && a.Secret != "" {
		return fieldErr("auth", "use auth.oauth or auth.secret, not both")
	}
	if a.Secret == "" {
		switch {
		case a.Kind != "":
			return fieldErr("auth.kind", "give auth.secret with auth.kind")
		case a.Header != "":
			return fieldErr("auth.header", "give auth.secret and the kind header with auth.header")
		}
	} else {
		if msg := checkSecretName(a.Secret); msg != "" {
			return &FieldError{Field: "auth.secret", Msg: msg}
		}
		switch a.Kind {
		case "", AuthBearer, AuthBasicPassword:
			if a.Header != "" {
				return fieldErr("auth.header", "only the kind header has auth.header")
			}
		case AuthHeader:
			if a.Header == "" {
				return fieldErr("auth.header", "give the header name for the kind header, for example X-Api-Key")
			}
			if len(a.Header) > MaxHeaderName || !validToken(a.Header) {
				return fieldErr("auth.header", "the header name %s is not valid", quote(a.Header, 64))
			}
			if gatewayHeaders[strings.ToLower(a.Header)] || strings.EqualFold(a.Header, "Cookie") {
				return fieldErr("auth.header", "the header %s is not allowed for auth", quote(a.Header, 64))
			}
		default:
			return fieldErr("auth.kind", "use bearer, header or basic-password, not %s", quote(string(a.Kind), 32))
		}
	}
	if !a.OAuth {
		switch {
		case a.ClientID != "":
			return fieldErr("auth.client_id", "only an OAuth login (auth.oauth) has a client ID")
		case len(a.Scopes) > 0:
			return fieldErr("auth.scopes", "only an OAuth login (auth.oauth) has scopes")
		}
		return nil
	}
	if a.ClientID != "" {
		if strings.Contains(a.ClientID, "://") {
			if err := checkURL("auth.client_id", a.ClientID, true); err != nil {
				return err
			}
		} else if len(a.ClientID) > 256 || !visibleASCII(a.ClientID) {
			return fieldErr("auth.client_id", "use a client ID of at most 256 characters with no spaces, or an https URL")
		}
	}
	if len(a.Scopes) > MaxOAuthScopes {
		return fieldErr("auth.scopes", "give at most %d scopes", MaxOAuthScopes)
	}
	for i, sc := range a.Scopes {
		if sc == "" || len(sc) > MaxOAuthScope || !oauthScopeChars(sc) {
			return fieldErr("auth.scopes", "scope %d is not valid: use 1 to %d characters with no spaces, '\"' or '\\'", i+1, MaxOAuthScope)
		}
		if slices.Contains(a.Scopes[:i], sc) {
			return fieldErr("auth.scopes", "the scope %s is given twice", quote(sc, 64))
		}
	}
	return nil
}

// oauthScopeChars tells if s has only the characters of an OAuth scope
// token (RFC 6749): %x21, %x23-5B and %x5D-7E.
func oauthScopeChars(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// checkSecretName checks the name of a secret: 1 to MaxSecretName letters,
// digits, '.', '_' and '-', starting with a letter or a digit. It returns
// "" when the name is valid.
func checkSecretName(name string) string {
	ok := name != "" && len(name) <= MaxSecretName && alnum(name[0])
	for i := 1; ok && i < len(name); i++ {
		ok = alnum(name[i]) || name[i] == '.' || name[i] == '_' || name[i] == '-'
	}
	if !ok {
		return fmt.Sprintf("the secret name %s is not valid: use 1 to %d letters, digits, '.', '_' and '-', and start with a letter or a digit", quote(name, 64), MaxSecretName)
	}
	return ""
}

// gatewayHeaders are headers that the gateway or the HTTP client sets.
// A definition cannot set them. The HTTP client keeps control of
// Accept-Encoding and Content-Encoding, so that the gateway gets a plain
// body that it can read and scrub.
var gatewayHeaders = map[string]bool{
	"host":                 true,
	"content-length":       true,
	"content-type":         true,
	"transfer-encoding":    true,
	"connection":           true,
	"keep-alive":           true,
	"proxy-connection":     true,
	"upgrade":              true,
	"te":                   true,
	"trailer":              true,
	"accept":               true,
	"accept-encoding":      true,
	"content-encoding":     true,
	"last-event-id":        true,
	"mcp-session-id":       true,
	"mcp-protocol-version": true,
}

// checkHeaders checks the headers of a remote server. authHeader is the
// header of auth with the kind header, or "".
func checkHeaders(h map[string]string, authHeader string) error {
	if len(h) > MaxHeaders {
		return fieldErr("headers", "give at most %d headers", MaxHeaders)
	}
	names := make([]string, 0, len(h))
	for k := range h {
		names = append(names, k)
	}
	slices.Sort(names)
	seen := map[string]string{}
	for _, name := range names {
		if name == "" || len(name) > MaxHeaderName || !validToken(name) {
			return fieldErr("headers", "the header name %s is not valid", quote(name, 64))
		}
		low := strings.ToLower(name)
		if prev, dup := seen[low]; dup {
			return fieldErr("headers", "the header %s is given twice (also as %s)", quote(name, 64), quote(prev, 64))
		}
		seen[low] = name
		switch {
		case low == "authorization" || low == "proxy-authorization" || low == "cookie":
			return fieldErr("headers", "the header %s is not allowed: put the value in a secret and use auth", quote(name, 64))
		case gatewayHeaders[low]:
			return fieldErr("headers", "the header %s is not allowed: the gateway sets it", quote(name, 64))
		case credentialName(low):
			return fieldErr("headers", "the header %s looks like a credential: put the value in a secret and use auth with the kind header", quote(name, 64))
		case authHeader != "" && strings.EqualFold(name, authHeader):
			return fieldErr("headers", "the header %s is also the header of auth", quote(name, 64))
		}
		v := h[name]
		if len(v) > MaxHeaderValue {
			return fieldErr("headers", "the value of the header %s is longer than %d bytes", quote(name, 64), MaxHeaderValue)
		}
		for i := 0; i < len(v); i++ {
			if c := v[i]; (c < 0x20 || c > 0x7e) && c != '\t' {
				return fieldErr("headers", "the value of the header %s has a character that is not allowed: use printable ASCII text", quote(name, 64))
			}
		}
	}
	return nil
}

// validToken tells if s is an HTTP token (RFC 9110), the syntax of a header
// name.
func validToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if alnum(c) {
			continue
		}
		if !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return true
}

// credentialWords are the words of a name that make it look like a
// credential.
var credentialWords = map[string]bool{
	"auth": true, "authorization": true, "token": true, "tokens": true,
	"secret": true, "secrets": true, "password": true, "passwd": true,
	"passphrase": true, "credential": true, "credentials": true,
	"apikey": true, "cookie": true, "pat": true, "sig": true,
	"signature": true,
}

// credentialName tells if a header name, a query parameter name or an
// environment variable name looks like the name of a credential, for
// example X-Api-Key, access_token or GITHUB_TOKEN. The name is split into
// words at '-', '_' and '.'.
func credentialName(name string) bool {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return r == '-' || r == '_' || r == '.' })
	for i, w := range words {
		if credentialWords[w] {
			return true
		}
		for _, suffix := range []string{"token", "apikey", "password", "secret"} {
			if strings.HasSuffix(w, suffix) {
				return true
			}
		}
		if w == "key" {
			if i == len(words)-1 {
				return true
			}
			if i > 0 {
				switch words[i-1] {
				case "api", "access", "private", "secret", "subscription", "client":
					return true
				}
			}
		}
	}
	return false
}

// checkCommand checks the command of a stdio server.
func checkCommand(cmd []string) error {
	if len(cmd) == 0 {
		return fieldErr("command", "give the program of the stdio server and its arguments, for example [uvx, mcp-server-fetch]")
	}
	if len(cmd) > MaxCommand {
		return fieldErr("command", "give at most %d items: the program and its arguments", MaxCommand)
	}
	if cmd[0] == "" {
		return fieldErr("command", "the program name is empty")
	}
	for i, a := range cmd {
		if len(a) > MaxArg {
			return fieldErr("command", "item %d is longer than %d bytes", i+1, MaxArg)
		}
		if !validText(a) {
			return fieldErr("command", "item %d has a character that is not allowed, for example a control character", i+1)
		}
	}
	return nil
}

// reservedEnv are variables that Sandpit or the guest sets. A stdio server
// cannot set them. The names that start with SANDPIT or LD_ are reserved
// too. The comparison ignores case.
var reservedEnv = []string{
	"PATH", "HOME", "USER", "SHELL", "SSH_AUTH_SOCK",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
	"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR",
	"REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO",
}

// checkEnvName checks the name of an environment variable of a stdio
// server. It returns "" when the name is valid.
func checkEnvName(name string) string {
	ok := name != "" && len(name) <= MaxEnvName && !(name[0] >= '0' && name[0] <= '9')
	for i := 0; ok && i < len(name); i++ {
		ok = alnum(name[i]) || name[i] == '_'
	}
	if !ok {
		return fmt.Sprintf("the variable name %s is not valid: use 1 to %d letters, digits and '_', and do not start with a digit", quote(name, 64), MaxEnvName)
	}
	up := strings.ToUpper(name)
	if slices.Contains(reservedEnv, up) || strings.HasPrefix(up, "SANDPIT") || strings.HasPrefix(up, "LD_") {
		return fmt.Sprintf("the variable %s is reserved: Sandpit or the guest sets it", quote(name, 64))
	}
	return ""
}

// checkEnv checks the environment of a stdio server.
func checkEnv(env map[string]string) error {
	if len(env) > MaxEnv {
		return fieldErr("env", "give at most %d variables", MaxEnv)
	}
	for _, name := range sortedKeys(env) {
		if msg := checkEnvName(name); msg != "" {
			return &FieldError{Field: "env", Msg: msg}
		}
		if credentialName(name) {
			return fieldErr("env", "the variable %s looks like a credential: give it a secret in secrets", quote(name, 64))
		}
		v := env[name]
		if len(v) > MaxEnvValue {
			return fieldErr("env", "the value of the variable %s is longer than %d bytes", quote(name, 64), MaxEnvValue)
		}
		if !validText(v) {
			return fieldErr("env", "the value of the variable %s has a character that is not allowed, for example a control character", quote(name, 64))
		}
	}
	return nil
}

// checkSecrets checks the secret variables of a stdio server.
func checkSecrets(secrets, env map[string]string) error {
	if len(secrets) > MaxSecrets {
		return fieldErr("secrets", "give at most %d variables", MaxSecrets)
	}
	for _, name := range sortedKeys(secrets) {
		if msg := checkEnvName(name); msg != "" {
			return &FieldError{Field: "secrets", Msg: msg}
		}
		if _, dup := env[name]; dup {
			return fieldErr("secrets", "the variable %s is also in env", quote(name, 64))
		}
		if msg := checkSecretName(secrets[name]); msg != "" {
			return &FieldError{Field: "secrets", Msg: msg}
		}
	}
	return nil
}

// checkNetworkAllow checks the host patterns of a helper sandbox.
func checkNetworkAllow(hosts []string) error {
	if len(hosts) > MaxNetworkAllow {
		return fieldErr("network_allow", "give at most %d host patterns", MaxNetworkAllow)
	}
	for i, h := range hosts {
		if h == "" || len(h) > 300 || !visibleASCII(h) {
			return fieldErr("network_allow", "host pattern %d is not valid: use for example api.github.com or *.example.com", i+1)
		}
		if _, err := policy.ParsePattern(h); err != nil {
			return fieldErr("network_allow", "host pattern %d is not valid: %s", i+1, cleanText(err.Error(), 200))
		}
	}
	return nil
}

// checkResources checks the limits of a helper sandbox.
func checkResources(r Resources) error {
	switch {
	case r.CPUs < 0 || r.CPUs > MaxCPUs:
		return fieldErr("resources", "cpus must be from 0 to %d", MaxCPUs)
	case r.MemoryBytes != 0 && (r.MemoryBytes < MinMemory || r.MemoryBytes > MaxMemory):
		return fieldErr("resources", "memory_bytes must be 0, or from %d MiB to %d GiB", MinMemory>>20, MaxMemory>>30)
	case r.DiskBytes != 0 && (r.DiskBytes < MinDisk || r.DiskBytes > MaxDisk):
		return fieldErr("resources", "disk_bytes must be 0, or from %d MiB to %d TiB", MinDisk>>20, MaxDisk>>40)
	}
	return nil
}

// checkToolPatterns checks a list of tool patterns.
func checkToolPatterns(field string, patterns []string) error {
	if len(patterns) > MaxToolPatterns {
		return fieldErr(field, "give at most %d patterns", MaxToolPatterns)
	}
	for i, p := range patterns {
		if p == "" || len(p) > MaxToolPattern || !toolChars(p, true) {
			return fieldErr(field, "pattern %d is not valid: use 1 to %d letters, digits, '_', '.', '-' and the pattern characters '*', '?', '[', ']', '!' and '^'", i+1, MaxToolPattern)
		}
		if _, err := path.Match(p, ""); err != nil {
			return fieldErr(field, "pattern %d is not valid: check each '[' and its ']'", i+1)
		}
	}
	return nil
}

// toolChars tells if s has only the characters of a tool name, and the
// characters of a path.Match pattern when pattern is set.
func toolChars(s string, pattern bool) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case alnum(c), c == '_', c == '.', c == '-':
		case pattern && strings.IndexByte("*?[]!^", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// validToolName tells if name is a tool name that ToolAllowed can check.
func validToolName(name string) bool {
	return name != "" && len(name) <= MaxToolName && toolChars(name, false)
}

// checkAgents checks the agent list.
func checkAgents(agents []string) error {
	if len(agents) > MaxAgents {
		return fieldErr("agents", "give at most %d agents", MaxAgents)
	}
	for i, a := range agents {
		if checkName(a) != "" {
			return fieldErr("agents", "the agent name %s is not valid: use for example claude or codex", quote(a, 64))
		}
		if slices.Contains(agents[:i], a) {
			return fieldErr("agents", "the agent %s is given twice", quote(a, 64))
		}
	}
	return nil
}

// checkForward checks the Forward values.
func checkForward(forward []string) error {
	for i, f := range forward {
		if f != ForwardSampling && f != ForwardElicitation {
			return fieldErr("forward", "use sampling or elicitation, not %s", quote(f, 32))
		}
		if slices.Contains(forward[:i], f) {
			return fieldErr("forward", "the value %s is given twice", f)
		}
	}
	return nil
}

// visibleASCII tells if s has only the characters from '!' to '~'.
func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// validText tells if s is UTF-8 text with no control character (a tab is
// allowed), no line or paragraph separator, no bidi control, no byte order
// mark and no noncharacter.
func validText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == '\t' {
			continue
		}
		if unicode.IsControl(r) || r == 0x2028 || r == 0x2029 || r == 0xfeff ||
			unicode.Is(unicode.Bidi_Control, r) || r&0xfffe == 0xfffe || r >= 0xfdd0 && r <= 0xfdef {
			return false
		}
	}
	return true
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// quote returns s in double quotes for a message, with at most max bytes
// of s. Go escapes each rune that is not printable, so a control character
// or a bidi control cannot hide text.
func quote(s string, max int) string {
	cut := false
	if len(s) > max {
		s = s[:max]
		// Remove only a rune that the cut left incomplete at the end. A
		// bad byte before it stays, and strconv.Quote escapes it.
		j := len(s) - 1
		for j > 0 && j > len(s)-utf8.UTFMax && !utf8.RuneStart(s[j]) {
			j--
		}
		if j >= 0 && !utf8.FullRuneInString(s[j:]) {
			s = s[:j]
		}
		cut = true
	}
	q := strconv.Quote(s)
	if cut {
		q += "..."
	}
	return q
}

// cleanText returns s with each control character, bidi control, line or
// paragraph separator and bad UTF-8 byte changed to a space, cut to at
// most max bytes.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == 0x2028 || r == 0x2029 ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
