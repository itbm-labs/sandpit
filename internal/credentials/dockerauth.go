package credentials

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Docker registry logins of docker-auth@1.
//
// A kit asks for the login of some registries with the capability type
// docker-auth@1 of the Kit Specification. The daemon reads the logins on
// the host (ParseDockerConfig, or the credential helpers of the host
// user), and the guest gets placeholders only: a DockerAuth has one
// placeholder user name and one placeholder password for each registry.
// GuestConfig gives them as a Docker configuration file. The gateway
// changes a placeholder to the real value only in these requests:
//
//   - The Basic login of a registry, in an HTTPS request on port 443 to a
//     token service (realm) of the registry. A realm is known only after
//     the registry names it in a Bearer challenge (WWW-Authenticate) of a
//     401 answer to an HTTPS request on port 443 to its API. The request
//     must have the same host, the same path and the same service as the
//     challenge.
//   - The Basic login of a registry, in an HTTPS request on port 443 to an
//     API host of the registry with a path below /v2/, only after the
//     registry asked for a Basic login in such a challenge, and never at
//     the path of a realm. A token service can be below /v2/ on the API
//     host (for example /v2/auth), and the guest must not get the token
//     of a request that the gateway did not know as a token request.
//   - The password or the refresh token of a token request form (POST,
//     application/x-www-form-urlencoded) to a realm of the registry.
//   - A token placeholder, as a Bearer token in an HTTPS request on port
//     443 to an API host of its registry with a path below /v2/, until
//     the token of the issuer expires.
//
// The gateway removes each other Authorization header that holds a
// placeholder, and each Authorization header of a request to an API host
// or to a realm (its host and path) of a registry that has no valid
// placeholder in it. So an unknown, expired or withdrawn placeholder fails
// closed, and a request to another host never carries the login or a
// token of a registry. Other paths of a realm host keep their own
// Authorization headers, for example the header of another credential
// binding.
//
// The answer of a token service never goes to the guest as it is: the
// gateway keeps the real token and the refresh token, and gives the guest
// a token placeholder in their place. It keeps only the expiry fields and
// a few plain headers of the answer. It gives a fixed error body for an
// answer that is not a success.
//
// A redirect (Location) of a registry or a realm that holds a query or a
// user name is credential-bearing (for example a signed URL of a blob
// store, or the state of an upload). The gateway keeps the query and gives
// the guest an opaque location: the same scheme, host and path with the
// single query value DockerLocationParam. The gateway intercepts the TLS
// of that host, and puts the real query back in a request with the
// opaque value. The guest makes the request itself, so the network policy
// applies to it. An opaque location works for dockerLocationTTL.
//
// No log, event or error of this file holds a login, a placeholder, a
// token, a header value, a query or a body.

// Limits of the Docker logins.
const (
	// MaxDockerConfig is the largest Docker configuration file that
	// ParseDockerConfig reads, in bytes.
	MaxDockerConfig = 1 << 20
	// MaxDockerLogins is the largest number of logins in one Docker
	// configuration.
	MaxDockerLogins = 64
	// maxDockerText is the longest user name or password.
	maxDockerText = 16 << 10
	// maxDockerToken is the longest token of a token service.
	maxDockerToken = 64 << 10
	// maxDockerTokenAnswer is the largest answer of a token service that
	// the gateway reads.
	maxDockerTokenAnswer = 256 << 10
	// maxDockerForm is the largest form body of a token request.
	maxDockerForm = 64 << 10
	// maxDockerTokens is the largest number of token placeholders of one
	// sandbox.
	maxDockerTokens = 4096
	// maxDockerLocations is the largest number of opaque locations of
	// one sandbox.
	maxDockerLocations = 1024
	// maxDockerRealms is the largest number of realms of one registry.
	maxDockerRealms = 8
	// dockerLocationTTL is the time for which an opaque location works.
	dockerLocationTTL = time.Hour
	// dockerDefaultExpiry is the life of a token with no expires_in. The
	// token specification of the Docker registry gives 60 seconds.
	dockerDefaultExpiry = 60 * time.Second
	// maxDockerExpiry is the longest life of a token placeholder.
	maxDockerExpiry = 24 * time.Hour
)

// Forms of the placeholders.
const (
	// DockerPlaceholderPrefix starts each placeholder of docker-auth@1.
	DockerPlaceholderPrefix = "sandpit-docker-"
	dockerUserPrefix        = DockerPlaceholderPrefix + "user-"
	dockerSecretPrefix      = DockerPlaceholderPrefix + "secret-"
	dockerTokenPrefix       = DockerPlaceholderPrefix + "token-"
	dockerRefreshPrefix     = DockerPlaceholderPrefix + "refresh-"
	// DockerLocationParam is the query name of an opaque location.
	DockerLocationParam = "_sandpit_loc"
	// DockerHub is the registry name of Docker Hub.
	DockerHub = "docker.io"
	// dockerHubKey is the key of Docker Hub in a Docker configuration.
	dockerHubKey = "https://index.docker.io/v1/"
)

// dockerHubHosts are the API hosts of Docker Hub.
var dockerHubHosts = []string{"registry-1.docker.io", "index.docker.io", "docker.io"}

// The fixed body of a failed token answer.
const dockerTokenFailed = `{"errors":[{"code":"UNAUTHORIZED","message":"the token service did not give a token"}]}`

// DockerLogin is the real login of one registry. Its text form never shows
// a value.
type DockerLogin struct {
	Username string
	Password string
}

// String returns Redacted.
func (l DockerLogin) String() string { return Redacted }

// GoString returns a text with no part of the login.
func (l DockerLogin) GoString() string { return "credentials.DockerLogin{" + Redacted + "}" }

// Format writes Redacted for each verb.
func (l DockerLogin) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('#') {
		_, _ = io.WriteString(f, l.GoString())
		return
	}
	_, _ = io.WriteString(f, Redacted)
}

// LogValue makes log/slog write Redacted.
func (l DockerLogin) LogValue() slog.Value { return slog.StringValue(Redacted) }

// valid tells if the login can go in a Basic header: a user name with no
// ":" and a password, each of 1 to maxDockerText bytes of UTF-8 text with
// no control character.
func (l DockerLogin) valid() bool {
	return dockerText(l.Username) && !strings.Contains(l.Username, ":") && dockerText(l.Password)
}

// dockerText tells if s is 1 to maxDockerText bytes of UTF-8 text with no
// control character.
func dockerText(s string) bool { return dockerTextMax(s, maxDockerText) }

// dockerTextMax tells if s is 1 to limit bytes of UTF-8 text with no
// control character.
func dockerTextMax(s string, limit int) bool {
	if s == "" || len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// dockerConfigFile is the part of a Docker configuration file that
// ParseDockerConfig reads. Bindings is the form of the binding file of
// the Kit Specification conformance suite.
type dockerConfigFile struct {
	Auths    map[string]dockerAuthEntry `json:"auths"`
	Bindings map[string]dockerAuthEntry `json:"bindings"`
}

// dockerAuthEntry is one login of a Docker configuration file.
type dockerAuthEntry struct {
	Auth          string `json:"auth"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	IdentityToken string `json:"identitytoken"`
}

// errDockerLogin is the error of a login that is not valid. It names no
// value.
var errDockerLogin = errors.New("the user name or the password is not valid")

// login returns the login of the entry. ok is false for an entry with no
// user name and password, for example an entry with only an identity
// token: Sandpit cannot use it.
func (e dockerAuthEntry) login() (DockerLogin, bool, error) {
	var l DockerLogin
	switch {
	case e.Auth != "":
		raw, err := base64.StdEncoding.DecodeString(e.Auth)
		if err != nil {
			return l, false, errors.New("the auth value is not valid base64")
		}
		user, pass, ok := strings.Cut(string(raw), ":")
		if !ok {
			return l, false, errDockerLogin
		}
		l = DockerLogin{Username: user, Password: pass}
	case e.Username != "" || e.Password != "":
		l = DockerLogin{Username: e.Username, Password: e.Password}
	default:
		return l, false, nil
	}
	if !l.valid() {
		return DockerLogin{}, false, errDockerLogin
	}
	return l, true, nil
}

// ParseDockerConfig reads the logins of a Docker configuration file: the
// "auths" entries with an "auth" value or with "username" and "password",
// and the "bindings" entries of the binding file of the Kit Specification
// conformance suite. A binding wins over an auths entry of the same
// registry. An entry with only an identity token is skipped. The keys are
// registry names (DockerRegistryName). The errors name no value.
func ParseDockerConfig(data []byte) (map[string]DockerLogin, error) {
	if len(data) > MaxDockerConfig {
		return nil, fmt.Errorf("the Docker configuration is larger than %d bytes", MaxDockerConfig)
	}
	var f dockerConfigFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, errors.New("the Docker configuration is not a valid JSON object")
	}
	if len(f.Auths)+len(f.Bindings) > MaxDockerLogins {
		return nil, fmt.Errorf("the Docker configuration has more than %d logins", MaxDockerLogins)
	}
	logins := map[string]DockerLogin{}
	add := func(entries map[string]dockerAuthEntry) error {
		keys := make([]string, 0, len(entries))
		for k := range entries {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			reg, ok := DockerRegistryName(k)
			if !ok {
				return errors.New("the Docker configuration has a registry name that is not valid")
			}
			l, ok, err := entries[k].login()
			if err != nil {
				return fmt.Errorf("the Docker login of %s: %w", reg, err)
			}
			if ok {
				logins[reg] = l
			}
		}
		return nil
	}
	if err := add(f.Auths); err != nil {
		return nil, err
	}
	if err := add(f.Bindings); err != nil {
		return nil, err
	}
	return logins, nil
}

// DockerRegistryName returns the registry name of a key of a Docker
// configuration: the host, in lower case, with its port when it has one.
// It removes an http or https scheme and a path. The Docker Hub names
// (index.docker.io, registry-1.docker.io, registry.hub.docker.com and the
// key https://index.docker.io/v1/) give DockerHub.
func DockerRegistryName(key string) (string, bool) {
	s := strings.TrimSpace(key)
	if i := strings.Index(s, "://"); i >= 0 {
		switch strings.ToLower(s[:i]) {
		case "http", "https":
		default:
			return "", false
		}
		s = s[i+3:]
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	s = strings.ToLower(s)
	switch s {
	case "docker.io", "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com":
		return DockerHub, true
	}
	host, port := s, ""
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		host, port = s[:i], s[i+1:]
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
			return "", false
		}
	}
	if !dockerHostName(host) {
		return "", false
	}
	return s, true
}

// dockerHostName tells if s is a DNS name in lower case: labels of
// letters, digits and hyphens, with no hyphen at the start or the end of a
// label.
func dockerHostName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for _, l := range strings.Split(s, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// DockerPlaceholder is the placeholder login of one registry.
type DockerPlaceholder struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// valid tells if p has the form of a placeholder login of this file.
func (p DockerPlaceholder) valid() bool {
	return dockerPlaceholderForm(p.Username, dockerUserPrefix) && dockerPlaceholderForm(p.Password, dockerSecretPrefix)
}

// dockerPlaceholderForm tells if s is prefix and 32 hex digits.
func dockerPlaceholderForm(s, prefix string) bool {
	rest, ok := strings.CutPrefix(s, prefix)
	if !ok || len(rest) != 32 {
		return false
	}
	_, err := hex.DecodeString(rest)
	return err == nil && strings.ToLower(rest) == rest
}

// newDockerPlaceholder returns prefix and 128 random bits in hex.
func newDockerPlaceholder(prefix string) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

// DockerAuth is the docker-auth@1 state of one run of a sandbox: the real
// logins, their placeholders, the realms that the registries named, the
// token placeholders and the opaque locations. Its methods are safe for
// concurrent use.
type DockerAuth struct {
	mu     sync.Mutex
	regs   map[string]*dockerRegistry
	users  map[string]*dockerRegistry
	tokens map[string]*dockerToken
	locs   map[string]*dockerLocation
	ended  bool
	now    func() time.Time
}

// dockerRegistry is the login of one registry.
type dockerRegistry struct {
	name   string
	hosts  []string
	login  DockerLogin
	ph     DockerPlaceholder
	realms []dockerRealm
	// basic tells that the registry asked for a Basic login in a
	// challenge of its API.
	basic bool
}

// dockerRealm is a token service that a registry named in a challenge.
type dockerRealm struct {
	host    string // the host name, in lower case
	path    string
	service string // "" when the challenge named no service
}

// dockerToken is a token or a refresh token of a token service.
type dockerToken struct {
	reg     *dockerRegistry
	real    string
	refresh bool
	realm   dockerRealm // the realm of a refresh token
	made    time.Time
	expires time.Time // zero for a refresh token
}

// dockerLocation is the real target of an opaque location.
type dockerLocation struct {
	host     string // "host:port"
	path     string
	rawQuery string
	user     *url.Userinfo
	expires  time.Time
}

// NewDockerAuth returns the state for the logins, by registry name. keep
// holds placeholders of an earlier state of the same run (after a restart
// of the daemon): a registry keeps its placeholder when keep has a valid
// one for it, and gets a new one otherwise.
func NewDockerAuth(logins map[string]DockerLogin, keep map[string]DockerPlaceholder) (*DockerAuth, error) {
	d := &DockerAuth{
		regs:   map[string]*dockerRegistry{},
		users:  map[string]*dockerRegistry{},
		tokens: map[string]*dockerToken{},
		locs:   map[string]*dockerLocation{},
		now:    time.Now,
	}
	names := make([]string, 0, len(logins))
	for name := range logins {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		l := logins[name]
		reg, ok := DockerRegistryName(name)
		if !ok || reg != name {
			return nil, errors.New("docker-auth: a registry name is not valid")
		}
		if !l.valid() {
			return nil, fmt.Errorf("docker-auth: the login of %s is not valid", name)
		}
		ph, ok := keep[name]
		if !ok || !ph.valid() || d.users[ph.Username] != nil {
			ph = DockerPlaceholder{Username: newDockerPlaceholder(dockerUserPrefix), Password: newDockerPlaceholder(dockerSecretPrefix)}
		}
		r := &dockerRegistry{name: name, hosts: []string{name}, login: l, ph: ph}
		if name == DockerHub {
			r.hosts = slices.Clone(dockerHubHosts)
		}
		d.regs[name] = r
		d.users[ph.Username] = r
	}
	return d, nil
}

// Registries returns the registry names, sorted.
func (d *DockerAuth) Registries() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	names := make([]string, 0, len(d.regs))
	for n := range d.regs {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// Placeholders returns the placeholder login of each registry.
func (d *DockerAuth) Placeholders() map[string]DockerPlaceholder {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make(map[string]DockerPlaceholder, len(d.regs))
	for n, r := range d.regs {
		out[n] = r.ph
	}
	return out
}

// GuestConfig returns the Docker configuration file of the guest: an
// "auths" entry with the placeholder login of each registry. Docker Hub
// has the key that the Docker CLI uses and the key docker.io.
func (d *DockerAuth) GuestConfig() []byte {
	type entry struct {
		Auth string `json:"auth"`
	}
	auths := map[string]entry{}
	for name, ph := range d.Placeholders() {
		e := entry{Auth: base64.StdEncoding.EncodeToString([]byte(ph.Username + ":" + ph.Password))}
		auths[name] = e
		if name == DockerHub {
			auths[dockerHubKey] = e
		}
	}
	b, _ := json.MarshalIndent(map[string]any{"auths": auths}, "", "\t")
	return append(b, '\n')
}

// End withdraws all placeholders. Each later request with a placeholder
// fails closed.
func (d *DockerAuth) End() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ended = true
	clear(d.tokens)
	clear(d.locs)
}

// Intercepts tells if the gateway must decrypt the TLS of a connection to
// host (a name) and port: an API host or a known realm of a registry, or
// the host of an opaque location.
func (d *DockerAuth) Intercepts(host string, port uint16) bool {
	if d == nil {
		return false
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ended {
		return false
	}
	if port == 443 {
		for _, r := range d.regs {
			if slices.Contains(r.hosts, host) || slices.ContainsFunc(r.realms, func(rl dockerRealm) bool { return rl.host == host }) {
				return true
			}
		}
	}
	hp := net.JoinHostPort(host, strconv.Itoa(int(port)))
	now := d.now()
	for _, l := range d.locs {
		if l.host == hp && now.Before(l.expires) {
			return true
		}
	}
	return false
}

// DockerExchange is the docker-auth@1 state of one request. Response uses
// it for the answer.
type DockerExchange struct {
	d   *DockerAuth
	url *url.URL
	// regs are the registries for which the host is an API host.
	regs []*dockerRegistry
	// login is the registry whose real login a token request got.
	login *dockerRegistry
	realm dockerRealm
	// challenge tells that a challenge of the answer applies to regs: the
	// request is an HTTPS request on port 443 to the API.
	challenge bool
	// secrets are the real values in the request.
	secrets []string
}

// errDockerLocation is the error of an opaque location that is not known.
var errDockerLocation = errors.New("docker-auth: the location is not known or it ended")

// Prepare changes the placeholders of the request r to the real values
// where the rules of this file allow it, and removes them elsewhere. host
// is "name:port" of the request, and tls tells if the request is HTTPS.
// It returns nil when the answer needs no change. An error is a
// *RequestError with no request data.
func (d *DockerAuth) Prepare(r *http.Request, host string, tls bool) (*DockerExchange, error) {
	if d == nil || r == nil || r.URL == nil {
		return nil, nil
	}
	name, portText, err := net.SplitHostPort(host)
	if err != nil {
		return nil, nil
	}
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	port, _ := strconv.Atoi(portText)
	hp := net.JoinHostPort(name, portText)

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ended {
		return nil, nil
	}
	now := d.now()
	x := &DockerExchange{d: d}
	if err := d.restoreLocation(r, hp, tls, now); err != nil {
		return nil, err
	}
	secure := tls && port == 443
	var realmRegs []*dockerRegistry
	// realmPath tells that the request goes to the host and the path of
	// a realm, whatever its service.
	realmPath := false
	for _, reg := range d.regs {
		if slices.Contains(reg.hosts, name) {
			x.regs = append(x.regs, reg)
		}
		if slices.ContainsFunc(reg.realms, func(rl dockerRealm) bool { return rl.host == name }) {
			realmRegs = append(realmRegs, reg)
		}
		if slices.ContainsFunc(reg.realms, func(rl dockerRealm) bool { return rl.host == name && rl.path == r.URL.Path }) {
			realmPath = true
		}
	}
	guarded := len(x.regs) > 0 || realmPath
	api := secure && dockerAPIPath(r.URL.Path)
	x.challenge = api && len(x.regs) > 0
	service := r.URL.Query().Get("service")

	// realmOf returns the realm of reg that the request goes to, when the
	// request is a token request of that realm.
	realmOf := func(reg *dockerRegistry, svc string) (dockerRealm, bool) {
		if !secure {
			return dockerRealm{}, false
		}
		for _, rl := range reg.realms {
			if rl.host == name && rl.path == r.URL.Path && (rl.service == "" || rl.service == svc) {
				return rl, true
			}
		}
		return dockerRealm{}, false
	}

	var out []string
	for _, v := range r.Header.Values("Authorization") {
		scheme, param, _ := strings.Cut(strings.TrimSpace(v), " ")
		param = strings.TrimSpace(param)
		switch strings.ToLower(scheme) {
		case "basic":
			user, pass, ok := decodeBasic(param)
			reg := d.users[user]
			if ok && reg != nil {
				if pass != reg.ph.Password {
					continue
				}
				// A token request first: its answer must get token
				// placeholders.
				if rl, ok := realmOf(reg, service); ok {
					h := basicHeader(reg.login)
					out = append(out, h)
					x.secrets = append(x.secrets, reg.login.Username, reg.login.Password, strings.TrimPrefix(h, "Basic "))
					x.login, x.realm = reg, rl
					continue
				}
				if reg.basic && api && !realmPath && slices.Contains(x.regs, reg) {
					h := basicHeader(reg.login)
					out = append(out, h)
					// An echo of the encoded login is also the real login.
					x.secrets = append(x.secrets, reg.login.Username, reg.login.Password, strings.TrimPrefix(h, "Basic "))
				}
				continue
			}
			if ok && (strings.HasPrefix(user, DockerPlaceholderPrefix) || strings.HasPrefix(pass, DockerPlaceholderPrefix)) {
				continue
			}
		case "bearer":
			if t := d.tokens[param]; t != nil {
				if !t.refresh && api && slices.Contains(x.regs, t.reg) && now.Before(t.expires) {
					out = append(out, "Bearer "+t.real)
					x.secrets = append(x.secrets, t.real)
				}
				continue
			}
			if strings.HasPrefix(param, DockerPlaceholderPrefix) {
				continue
			}
		}
		if guarded {
			// An API host or a realm of a registry gets only the login
			// of Sandpit: another value fails closed.
			continue
		}
		out = append(out, v)
	}
	r.Header.Del("Authorization")
	for _, v := range out {
		r.Header.Add("Authorization", v)
	}
	if len(realmRegs) > 0 && secure && r.Method == http.MethodPost {
		if err := d.prepareForm(r, x, realmRegs, realmOf, service, now); err != nil {
			return nil, err
		}
	}
	if x.login != nil {
		// The answer must be plain text, so that Response can read the
		// tokens. The gateway asks for a body with no content coding (see
		// ReadsAnswer).
		r.Header.Del("Accept-Encoding")
	}
	if !guarded {
		return nil, nil
	}
	u := *r.URL
	u.Scheme = "http"
	if tls {
		u.Scheme = "https"
	}
	u.Host = hp
	if (tls && port == 443) || (!tls && port == 80) {
		u.Host = name
	}
	x.url = &u
	return x, nil
}

// dockerAPIPath tells if p is a path of the registry API.
func dockerAPIPath(p string) bool {
	return p == "/v2" || strings.HasPrefix(p, "/v2/")
}

// decodeBasic returns the user name and the password of a Basic value.
func decodeBasic(param string) (user, pass string, ok bool) {
	raw, err := base64.StdEncoding.DecodeString(param)
	if err != nil || !utf8.Valid(raw) {
		return "", "", false
	}
	return strings.Cut(string(raw), ":")
}

// basicHeader returns the Basic header value of the login.
func basicHeader(l DockerLogin) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(l.Username+":"+l.Password))
}

// restoreLocation puts the real query of an opaque location back in r.
// Call it with d.mu held.
func (d *DockerAuth) restoreLocation(r *http.Request, hp string, tls bool, now time.Time) error {
	raw := r.URL.RawQuery
	if !strings.Contains(raw, DockerLocationParam) {
		return nil
	}
	var id string
	var rest []string
	for _, part := range strings.Split(raw, "&") {
		k, v, _ := strings.Cut(part, "=")
		if uk, err := url.QueryUnescape(k); err == nil && uk == DockerLocationParam {
			if id != "" {
				return requestError(http.StatusForbidden, errDockerLocation)
			}
			uv, err := url.QueryUnescape(v)
			if err != nil || uv == "" {
				return requestError(http.StatusForbidden, errDockerLocation)
			}
			id = uv
			continue
		}
		if part != "" {
			rest = append(rest, part)
		}
	}
	if id == "" {
		return nil
	}
	l := d.locs[id]
	if l == nil || !tls || l.host != hp || l.path != r.URL.Path || !now.Before(l.expires) {
		return requestError(http.StatusForbidden, errDockerLocation)
	}
	q := l.rawQuery
	if len(rest) > 0 {
		if q != "" {
			q += "&"
		}
		q += strings.Join(rest, "&")
	}
	r.URL.RawQuery = q
	r.URL.ForceQuery = false
	if l.user != nil {
		r.URL.User = l.user
	}
	return nil
}

// prepareForm changes the placeholders of a token request form to the
// real values, and removes each other placeholder of the form. Call it
// with d.mu held.
func (d *DockerAuth) prepareForm(r *http.Request, x *DockerExchange, regs []*dockerRegistry,
	realmOf func(*dockerRegistry, string) (dockerRealm, bool), service string, now time.Time) error {
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/x-www-form-urlencoded" {
		return nil
	}
	if enc := r.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return requestError(http.StatusUnsupportedMediaType, errors.New("docker-auth: a token request form must not be encoded"))
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxDockerForm+1))
	_ = r.Body.Close()
	if err != nil {
		return fmt.Errorf("docker-auth: read the token request: %w", err)
	}
	if len(body) > maxDockerForm {
		return requestError(http.StatusRequestEntityTooLarge, fmt.Errorf("docker-auth: a token request form is larger than %d bytes", maxDockerForm))
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return requestError(http.StatusBadRequest, errors.New("docker-auth: the token request form is not valid"))
	}
	if s := form.Get("service"); s != "" {
		service = s
	}
	changed := false
	switch form.Get("grant_type") {
	case "password":
		reg := d.users[form.Get("username")]
		if reg != nil && slices.Contains(regs, reg) && form.Get("password") == reg.ph.Password {
			if rl, ok := realmOf(reg, service); ok {
				form.Set("username", reg.login.Username)
				form.Set("password", reg.login.Password)
				x.secrets = append(x.secrets, reg.login.Username, reg.login.Password)
				x.login, x.realm, changed = reg, rl, true
			}
		}
	case "refresh_token":
		t := d.tokens[form.Get("refresh_token")]
		if t != nil && t.refresh && slices.Contains(regs, t.reg) {
			if rl, ok := realmOf(t.reg, service); ok && rl == t.realm {
				form.Set("refresh_token", t.real)
				x.secrets = append(x.secrets, t.real)
				x.login, x.realm, changed = t.reg, rl, true
			}
		}
	}
	if !changed {
		for k, vs := range form {
			if slices.ContainsFunc(vs, func(v string) bool { return strings.Contains(v, DockerPlaceholderPrefix) }) {
				delete(form, k)
			}
		}
	}
	enc := []byte(form.Encode())
	if !changed && bytes.Equal(enc, body) {
		enc = body
	}
	r.Body = io.NopCloser(bytes.NewReader(enc))
	r.ContentLength = int64(len(enc))
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(enc)), nil }
	r.Header.Del("Content-Length")
	return nil
}

// ReadsAnswer tells if Response reads the body of the answer. The proxy
// then gives it an answer with no content coding.
func (x *DockerExchange) ReadsAnswer() bool { return x != nil && x.login != nil }

// Response changes the answer of the request of x: it learns the realms
// of a challenge, gives an opaque location for a credential-bearing
// redirect, keeps the tokens of a token answer and removes a header that
// holds a real value. An error is a *RequestError; the caller then closes
// the body.
func (x *DockerExchange) Response(resp *http.Response) error {
	if x == nil || resp == nil {
		return nil
	}
	d := x.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ended {
		return requestError(http.StatusBadGateway, errors.New("docker-auth: the registry login of the sandbox ended"))
	}
	now := d.now()
	if resp.StatusCode == http.StatusUnauthorized && x.challenge {
		for _, c := range resp.Header.Values("Www-Authenticate") {
			if rl, ok := parseDockerChallenge(c); ok {
				for _, reg := range x.regs {
					reg.addRealm(rl)
				}
			} else if dockerBasicChallenge(c) {
				for _, reg := range x.regs {
					reg.basic = true
				}
			}
		}
	}
	if err := d.opaqueLocation(resp, x.url, now); err != nil {
		return err
	}
	if x.login != nil {
		return d.tokenAnswer(resp, x, now)
	}
	if len(x.secrets) > 0 {
		for k, vs := range resp.Header {
			for _, v := range vs {
				if slices.ContainsFunc(x.secrets, func(s string) bool { return strings.Contains(v, s) }) {
					delete(resp.Header, k)
					break
				}
			}
		}
	}
	return nil
}

// addRealm adds a realm. The oldest realm goes when the registry has
// maxDockerRealms.
func (r *dockerRegistry) addRealm(rl dockerRealm) {
	if slices.Contains(r.realms, rl) {
		return
	}
	if len(r.realms) >= maxDockerRealms {
		r.realms = slices.Delete(r.realms, 0, 1)
	}
	r.realms = append(r.realms, rl)
}

// parseDockerChallenge returns the realm of a Bearer challenge. The realm
// must be an HTTPS URL on port 443 with no user name.
func parseDockerChallenge(v string) (dockerRealm, bool) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(v), " ")
	if !strings.EqualFold(scheme, "bearer") {
		return dockerRealm{}, false
	}
	params := parseAuthParams(rest)
	u, err := url.Parse(params["realm"])
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || (u.Port() != "" && u.Port() != "443") {
		return dockerRealm{}, false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if !dockerHostName(host) {
		return dockerRealm{}, false
	}
	path := u.Path
	if path == "" {
		path = "/"
	}
	return dockerRealm{host: host, path: path, service: params["service"]}, true
}

// dockerBasicChallenge tells if v is a Basic challenge.
func dockerBasicChallenge(v string) bool {
	scheme, _, _ := strings.Cut(strings.TrimSpace(v), " ")
	return strings.EqualFold(scheme, "basic")
}

// parseAuthParams reads the parameters of a challenge: name=value or
// name="quoted value", separated by commas. A later name does not replace
// an earlier one.
func parseAuthParams(s string) map[string]string {
	out := map[string]string{}
	for len(s) > 0 && len(out) < 16 {
		s = strings.TrimLeft(s, " \t,")
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			break
		}
		name := strings.ToLower(strings.TrimSpace(s[:eq]))
		s = strings.TrimLeft(s[eq+1:], " \t")
		var val string
		if strings.HasPrefix(s, `"`) {
			var b strings.Builder
			i := 1
			for ; i < len(s); i++ {
				c := s[i]
				if c == '\\' && i+1 < len(s) {
					i++
					b.WriteByte(s[i])
					continue
				}
				if c == '"' {
					break
				}
				b.WriteByte(c)
			}
			if i >= len(s) {
				break
			}
			val, s = b.String(), s[i+1:]
		} else {
			end := strings.IndexByte(s, ',')
			if end < 0 {
				end = len(s)
			}
			val, s = strings.TrimSpace(s[:end]), s[end:]
		}
		if _, ok := out[name]; !ok {
			out[name] = val
		}
	}
	return out
}

// opaqueLocation gives the guest an opaque location in place of a
// credential-bearing Location header. Call it with d.mu held.
func (d *DockerAuth) opaqueLocation(resp *http.Response, base *url.URL, now time.Time) error {
	loc := resp.Header.Get("Location")
	if loc == "" || base == nil {
		return nil
	}
	u, err := base.Parse(loc)
	if err != nil {
		resp.Header.Del("Location")
		return nil
	}
	if u.User == nil && u.RawQuery == "" && !u.ForceQuery {
		return nil
	}
	if u.Scheme != "https" || u.Hostname() == "" {
		return requestError(http.StatusBadGateway, errors.New("docker-auth: the registry gave a credential-bearing location that is not HTTPS"))
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if len(d.locs) >= maxDockerLocations {
		for id, l := range d.locs {
			if !now.Before(l.expires) {
				delete(d.locs, id)
			}
		}
		if len(d.locs) >= maxDockerLocations {
			var oldest string
			for id, l := range d.locs {
				if oldest == "" || l.expires.Before(d.locs[oldest].expires) {
					oldest = id
				}
			}
			delete(d.locs, oldest)
		}
	}
	id := newDockerPlaceholder("")
	d.locs[id] = &dockerLocation{host: net.JoinHostPort(host, port), path: u.Path, rawQuery: u.RawQuery, user: u.User, expires: now.Add(dockerLocationTTL)}
	out := url.URL{Scheme: "https", Host: u.Host, Path: u.Path, RawPath: u.RawPath, RawQuery: DockerLocationParam + "=" + id}
	resp.Header.Set("Location", out.String())
	return nil
}

// dockerAnswerHeaders are the headers of a token answer that the guest
// gets.
var dockerAnswerHeaders = []string{"Content-Type", "Date", "Cache-Control", "Pragma", "Expires", "Location"}

// tokenAnswer keeps the tokens of the answer of a token request with a
// real login, and gives the guest placeholders. Call it with d.mu held.
func (d *DockerAuth) tokenAnswer(resp *http.Response, x *DockerExchange, now time.Time) error {
	keep := http.Header{}
	for _, k := range dockerAnswerHeaders {
		if vs := resp.Header.Values(k); len(vs) > 0 {
			keep[k] = vs
		}
	}
	enc := resp.Header.Get("Content-Encoding")
	resp.Header = keep
	resp.Trailer = nil
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		setDockerBody(resp, []byte(dockerTokenFailed))
		return nil
	}
	if enc != "" && !strings.EqualFold(enc, "identity") {
		return requestError(http.StatusBadGateway, errors.New("docker-auth: the token service gave an encoded answer"))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDockerTokenAnswer+1))
	_ = resp.Body.Close()
	resp.Body = http.NoBody
	if err != nil {
		return requestError(http.StatusBadGateway, errors.New("docker-auth: cannot read the answer of the token service"))
	}
	if len(body) > maxDockerTokenAnswer {
		return requestError(http.StatusBadGateway, fmt.Errorf("docker-auth: the answer of the token service is larger than %d bytes", maxDockerTokenAnswer))
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal(body, &in); err != nil {
		return requestError(http.StatusBadGateway, errors.New("docker-auth: the answer of the token service is not a JSON object"))
	}
	str := func(k string) (string, bool) {
		raw, ok := in[k]
		if !ok {
			return "", false
		}
		var s string
		if json.Unmarshal(raw, &s) != nil || !dockerTextMax(s, maxDockerToken) {
			return "", false
		}
		return s, true
	}
	tok, hasTok := str("token")
	acc, hasAcc := str("access_token")
	if !hasTok && !hasAcc {
		return requestError(http.StatusBadGateway, errors.New("docker-auth: the answer of the token service has no token"))
	}
	life := dockerDefaultExpiry
	var expiresIn int64
	if raw, ok := in["expires_in"]; ok {
		if json.Unmarshal(raw, &expiresIn) == nil && expiresIn > 0 {
			life = maxDockerExpiry
			if expiresIn < int64(maxDockerExpiry/time.Second) {
				life = time.Duration(expiresIn) * time.Second
			}
		}
	}
	start := now
	issued, hasIssued := str("issued_at")
	if hasIssued {
		if t, err := time.Parse(time.RFC3339Nano, issued); err == nil && t.Before(now) && now.Sub(t) < maxDockerExpiry {
			start = t
		}
	}
	expires := start.Add(life)
	out := map[string]any{}
	add := func(real string, refresh bool) string {
		for ph, t := range d.tokens {
			if t.real == real && t.reg == x.login && t.refresh == refresh && (refresh || t.expires.Equal(expires)) {
				return ph
			}
		}
		d.pruneTokens(now)
		ph := newDockerPlaceholder(dockerTokenPrefix)
		t := &dockerToken{reg: x.login, real: real, refresh: refresh, made: now, expires: expires}
		if refresh {
			ph = newDockerPlaceholder(dockerRefreshPrefix)
			t.realm, t.expires = x.realm, time.Time{}
		}
		d.tokens[ph] = t
		return ph
	}
	if hasTok {
		out["token"] = add(tok, false)
	}
	if hasAcc {
		out["access_token"] = add(acc, false)
	}
	if rt, ok := str("refresh_token"); ok {
		out["refresh_token"] = add(rt, true)
	}
	if expiresIn > 0 {
		out["expires_in"] = int64(life / time.Second)
	}
	if hasIssued {
		out["issued_at"] = issued
	}
	b, _ := json.Marshal(out)
	resp.Header.Set("Content-Type", "application/json")
	setDockerBody(resp, b)
	return nil
}

// pruneTokens makes room for a new token: it removes the expired tokens,
// and the oldest token when there is still no room. Call it with d.mu
// held.
func (d *DockerAuth) pruneTokens(now time.Time) {
	if len(d.tokens) < maxDockerTokens {
		return
	}
	for ph, t := range d.tokens {
		if !t.refresh && !now.Before(t.expires) {
			delete(d.tokens, ph)
		}
	}
	if len(d.tokens) < maxDockerTokens {
		return
	}
	var oldest string
	for ph, t := range d.tokens {
		if oldest == "" || t.made.Before(d.tokens[oldest].made) {
			oldest = ph
		}
	}
	delete(d.tokens, oldest)
}

// setDockerBody replaces the body of the answer.
func setDockerBody(resp *http.Response, b []byte) {
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	resp.Body = io.NopCloser(bytes.NewReader(b))
	resp.ContentLength = int64(len(b))
	resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
	resp.Header.Del("Content-Encoding")
	resp.TransferEncoding = nil
	resp.Uncompressed = false
}

// The docker-auth@1 state of each sandbox that runs, by sandbox ID.
var dockerAuths struct {
	mu sync.RWMutex
	m  map[string]*DockerAuth
}

// SetDockerAuth makes d the docker-auth@1 state of the sandbox with the ID
// id. It ends the state that the sandbox had before.
func SetDockerAuth(id string, d *DockerAuth) {
	dockerAuths.mu.Lock()
	old := dockerAuths.m[id]
	if dockerAuths.m == nil {
		dockerAuths.m = map[string]*DockerAuth{}
	}
	dockerAuths.m[id] = d
	dockerAuths.mu.Unlock()
	if old != nil && old != d {
		old.End()
	}
}

// DockerAuthFor returns the docker-auth@1 state of the sandbox with the ID
// id, or nil.
func DockerAuthFor(id string) *DockerAuth {
	dockerAuths.mu.RLock()
	defer dockerAuths.mu.RUnlock()
	return dockerAuths.m[id]
}

// EndDockerAuth ends and removes the docker-auth@1 state of the sandbox
// with the ID id.
func EndDockerAuth(id string) {
	dockerAuths.mu.Lock()
	d := dockerAuths.m[id]
	delete(dockerAuths.m, id)
	dockerAuths.mu.Unlock()
	if d != nil {
		d.End()
	}
}
