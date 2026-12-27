package credentials

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/publicsuffix"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// DefaultCustomPrefix is the usual start of the placeholder of a custom
// secret. The API and the CLI use it when the user gives no prefix.
const DefaultCustomPrefix = "sandpit-cs-"

// Limits of a custom secret definition.
const (
	// MaxCustomPrefix is the longest prefix of a placeholder.
	MaxCustomPrefix = 32
	// MaxCustomEnv is the largest number of guest variables of one custom
	// secret.
	MaxCustomEnv = 32
	// MaxCustomHosts is the largest number of hosts of one custom secret.
	MaxCustomHosts = 32
	// MinCustomValue is the shortest value of a custom secret, in bytes,
	// after the white space at the start and the end is removed. The proxy
	// cannot find a shorter value in requests and responses.
	MinCustomValue = minRealLen
	// MaxCustomSecrets is the largest number of definitions in a
	// CustomStore.
	MaxCustomSecrets = 1024
)

const (
	// maxCustomHost is the longest host of a definition: a host name of
	// 253 characters, a wildcard and a port.
	maxCustomHost = 253 + len("**.") + len(":65535")
	// maxCustomEnvName is the longest guest variable name.
	maxCustomEnvName = 128
	// maxCustomFile is the largest custom secrets file that the store
	// reads.
	maxCustomFile = 8 << 20
	// customFileVersion is the format version of the file.
	customFileVersion = 1
	// maxReplaceBuffer is the largest request body that the custom
	// replacement holds in memory to give it an exact length: 1 MiB.
	// A larger body is changed as a stream.
	maxReplaceBuffer = 1 << 20
	// maxSandboxReplaceBody is the most request body memory that the
	// custom replacement holds for one sandbox at the same time: 32 MiB.
	// With no room left, a body is changed as a stream.
	maxSandboxReplaceBody = 32 << 20
)

// The places of a request where the gateway replaces the placeholder of a
// custom secret.
const (
	// PlaceHeader is a header value, also the decoded credentials of a
	// Basic auth value.
	PlaceHeader = "header"
	// PlaceQuery is the query of the URL.
	PlaceQuery = "query"
	// PlaceBody is the request body.
	PlaceBody = "body"
)

// customPlaces are all places, in the order of the normal form.
var customPlaces = []string{PlaceHeader, PlaceQuery, PlaceBody}

// CustomPlaces returns all places of a custom secret.
func CustomPlaces() []string { return slices.Clone(customPlaces) }

// Custom is the definition of a custom secret. It holds no value: the
// value stays in the secret store, with the same scope and name.
type Custom struct {
	// Scope is secrets.ScopeGlobal or a sandbox name.
	Scope string
	// Name is the secret name. It is not the name of a built-in service.
	Name string
	// Hosts are the hosts that get the value: host names or IP addresses,
	// each with an optional ":port". With no port, all ports of the host
	// get the value. "*.example.com" is for the names with one more label,
	// and "**.example.com" is for all names below example.com. Neither is
	// for example.com itself.
	Hosts []string
	// Places are the places of a request where the gateway replaces the
	// placeholder: PlaceHeader, PlaceQuery and PlaceBody. Empty means
	// PlaceHeader only. A server can keep the query and the body, and show
	// them to other users. So with the header only, an agent cannot send
	// the value into a text that it can read again.
	Places []string
	// Env are the guest variables that get the placeholder.
	Env []string
	// Prefix is the start of the placeholder. 32 random characters follow
	// it. An empty prefix is valid; DefaultCustomPrefix is the usual one.
	Prefix string
	// UpdatedAt is the time of the last change of the definition.
	UpdatedAt time.Time
}

// customJSON is the form of a Custom in the custom secrets file. An older
// daemon knows only Host: it gives the value to the first host only.
type customJSON struct {
	Scope string   `json:"scope"`
	Name  string   `json:"name"`
	Host  string   `json:"host"`
	Hosts []string `json:"hosts,omitempty"`
	// Places is not set in the file of an older daemon, which replaced the
	// placeholder in all places. The definition keeps this meaning.
	Places    []string  `json:"places,omitempty"`
	Env       []string  `json:"env"`
	Prefix    string    `json:"prefix"`
	UpdatedAt time.Time `json:"updated_at"`
}

// MarshalJSON returns the form of the custom secrets file.
func (c Custom) MarshalJSON() ([]byte, error) {
	j := customJSON{Scope: c.Scope, Name: c.Name, Env: c.Env, Prefix: c.Prefix, UpdatedAt: c.UpdatedAt, Places: c.Places}
	if len(j.Places) == 0 {
		j.Places = []string{PlaceHeader}
	}
	if len(c.Hosts) > 0 {
		j.Host = c.Hosts[0]
	}
	if len(c.Hosts) > 1 {
		j.Hosts = c.Hosts
	}
	return json.Marshal(j)
}

// UnmarshalJSON reads the form of the custom secrets file.
func (c *Custom) UnmarshalJSON(b []byte) error {
	var j customJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*c = Custom{Scope: j.Scope, Name: j.Name, Hosts: j.Hosts, Places: j.Places, Env: j.Env, Prefix: j.Prefix, UpdatedAt: j.UpdatedAt}
	if len(c.Hosts) == 0 {
		c.Hosts = []string{j.Host}
	}
	if j.Places == nil {
		c.Places = CustomPlaces()
	}
	return nil
}

// clone returns a copy of c that shares no slice with it.
func (c Custom) clone() Custom {
	c.Hosts, c.Places, c.Env = slices.Clone(c.Hosts), slices.Clone(c.Places), slices.Clone(c.Env)
	return c
}

// CustomLookup gives the definitions of custom secrets. *CustomStore
// implements it. An implementation must be safe for concurrent use.
type CustomLookup interface {
	// Get returns the definition of the custom secret name in scope.
	Get(scope, name string) (Custom, bool)
	// List returns all definitions, sorted by scope and name.
	List() []Custom
}

// ValidateCustom checks a definition. It returns the definition in its
// normal form: the hosts in lower case with no trailing dot, and the hosts,
// the places and the guest variables with no duplicates. With no place, the
// place is PlaceHeader. With no guest variable, the variable is the name in
// upper case, with "_" for each "-" and ".".
// The error text never quotes the definition.
func ValidateCustom(c Custom) (Custom, error) { return validateCustom(c) }

// ValidateCustomValue checks the value of a custom secret. The value must
// have at least MinCustomValue bytes, after the white space at the start
// and the end is removed. The error text never quotes the value.
func ValidateCustomValue(value []byte) error {
	if len(bytes.TrimSpace(value)) < MinCustomValue {
		return fmt.Errorf("the value of a custom secret must have at least %d bytes; the gateway cannot find a shorter value in requests and responses", MinCustomValue)
	}
	return nil
}

// CustomStore keeps the definitions of the custom secrets in a file, for
// example paths.CustomSecretsFile(). The file holds no values. It has mode
// 0600, and each change replaces it atomically. The store reads the file
// only when it opens, so only one process (the daemon) must change it. A
// CustomStore is safe for concurrent use. A nil *CustomStore has no
// definitions.
type CustomStore struct {
	path string

	mu   sync.RWMutex
	defs map[customKey]Custom
}

type customKey struct{ scope, name string }

// customFile is the JSON form of the custom secrets file.
type customFile struct {
	Version int      `json:"version"`
	Secrets []Custom `json:"secrets"`
}

// OpenCustomStore reads the definitions from the file at path. A missing
// file gives an empty store, and the first change makes the file. A
// definition in the file that is not valid is ignored. An empty path
// keeps the definitions in memory only, for tests. The error text never
// quotes the file.
func OpenCustomStore(path string) (*CustomStore, error) {
	s := &CustomStore{path: path, defs: make(map[customKey]Custom)}
	if path == "" {
		return s, nil
	}
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the custom secrets file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("read the custom secrets file %s: it is not a regular file", path)
	}
	if fi.Size() > maxCustomFile {
		return nil, fmt.Errorf("read the custom secrets file %s: it is larger than %d bytes", path, maxCustomFile)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("set mode 0600 on %s: %w", path, err)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read the custom secrets file: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxCustomFile+1))
	if err != nil {
		return nil, fmt.Errorf("read the custom secrets file: %w", err)
	}
	if len(b) > maxCustomFile {
		return nil, fmt.Errorf("read the custom secrets file %s: it is larger than %d bytes", path, maxCustomFile)
	}
	var cf customFile
	if err := json.Unmarshal(b, &cf); err != nil {
		return nil, fmt.Errorf("read the custom secrets file %s: %w", path, customJSONError(err))
	}
	if cf.Version != customFileVersion {
		return nil, fmt.Errorf("read the custom secrets file %s: unknown version %d", path, cf.Version)
	}
	for _, c := range cf.Secrets {
		n, err := validateCustom(c)
		if err != nil || len(s.defs) >= MaxCustomSecrets {
			continue
		}
		s.defs[customKey{n.Scope, n.Name}] = n
	}
	return s, nil
}

// customJSONError returns a JSON error with no part of the input in its
// text.
func customJSONError(err error) error {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return fmt.Errorf("the file is not valid JSON (error at byte %d)", se.Offset)
	}
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		return fmt.Errorf("the file has a value of the wrong type for field %q", te.Field)
	}
	return errors.New("the file is not valid JSON")
}

// Get returns the definition of the custom secret name in scope.
func (s *CustomStore) Get(scope, name string) (Custom, bool) {
	if s == nil {
		return Custom{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.defs[customKey{scope, name}]
	if !ok {
		return Custom{}, false
	}
	return c.clone(), true
}

// List returns all definitions, sorted by scope and name.
func (s *CustomStore) List() []Custom {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Custom, 0, len(s.defs))
	for _, c := range s.defs {
		out = append(out, c.clone())
	}
	sortCustom(out)
	return out
}

// Put checks the definition with ValidateCustom, sets UpdatedAt to the
// current time, and saves it. It replaces a definition with the same scope
// and name. A guest variable of another definition in the same scope is
// an error. It returns the saved definition. On an error, the store does
// not change.
func (s *CustomStore) Put(c Custom) (Custom, error) {
	if s == nil {
		return Custom{}, errors.New("there is no store for custom secrets")
	}
	n, err := validateCustom(c)
	if err != nil {
		return Custom{}, err
	}
	n.UpdatedAt = time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	k := customKey{n.Scope, n.Name}
	if _, ok := s.defs[k]; !ok && len(s.defs) >= MaxCustomSecrets {
		return Custom{}, fmt.Errorf("there are already %d custom secrets, which is the limit", MaxCustomSecrets)
	}
	for key, o := range s.defs {
		if key == k || o.Scope != n.Scope {
			continue
		}
		for i, e := range n.Env {
			if slices.Contains(o.Env, e) {
				return Custom{}, fmt.Errorf("guest variable %d of the custom secret is already a variable of the custom secret %s in the same scope", i+1, o.Name)
			}
		}
	}
	next := maps.Clone(s.defs)
	if next == nil {
		next = make(map[customKey]Custom, 1)
	}
	next[k] = n
	if err := s.saveLocked(next); err != nil {
		return Custom{}, err
	}
	s.defs = next
	return n.clone(), nil
}

// Delete removes the definition of the custom secret name in scope. It
// tells if the definition was there. It does not remove the value from the
// secret store.
func (s *CustomStore) Delete(scope, name string) (bool, error) {
	if s == nil {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := customKey{scope, name}
	if _, ok := s.defs[k]; !ok {
		return false, nil
	}
	next := make(map[customKey]Custom, len(s.defs))
	for key, d := range s.defs {
		if key != k {
			next[key] = d
		}
	}
	if err := s.saveLocked(next); err != nil {
		return false, err
	}
	s.defs = next
	return true, nil
}

// DeleteScope removes all definitions of the scope, for example when the
// sandbox of the scope is removed. It returns the number of definitions
// that it removed. It does not remove the values from the secret store.
func (s *CustomStore) DeleteScope(scope string) (int, error) {
	if s == nil {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make(map[customKey]Custom, len(s.defs))
	for key, d := range s.defs {
		if key.scope != scope {
			next[key] = d
		}
	}
	n := len(s.defs) - len(next)
	if n == 0 {
		return 0, nil
	}
	if err := s.saveLocked(next); err != nil {
		return 0, err
	}
	s.defs = next
	return n, nil
}

// saveLocked writes the definitions to the file. The caller holds s.mu.
func (s *CustomStore) saveLocked(defs map[customKey]Custom) error {
	if s.path == "" {
		return nil
	}
	cf := customFile{Version: customFileVersion, Secrets: make([]Custom, 0, len(defs))}
	for _, c := range defs {
		cf.Secrets = append(cf.Secrets, c)
	}
	sortCustom(cf.Secrets)
	b, err := json.MarshalIndent(cf, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := writeCustomFile(s.path, b); err != nil {
		return fmt.Errorf("write the custom secrets file: %w", err)
	}
	return nil
}

func sortCustom(list []Custom) {
	slices.SortFunc(list, func(a, b Custom) int {
		if c := strings.Compare(a.Scope, b.Scope); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
}

// writeCustomFile writes data to path through a temporary file in the
// same folder and a rename. It makes the folder with mode 0700 if
// necessary. The file gets mode 0600 whatever the umask is.
func writeCustomFile(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make folder %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		// Some file systems cannot sync a folder.
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func validateCustom(c Custom) (Custom, error) {
	if c.Scope != secrets.ScopeGlobal && !validSandboxScope(c.Scope) {
		return Custom{}, errors.New("the scope of a custom secret must be global or a sandbox name")
	}
	if !secrets.ValidName(c.Name) {
		return Custom{}, errors.New("the name of a custom secret must have 1 to 128 letters, digits, '.', '_' and '-', and start with a letter or a digit")
	}
	if _, ok := compiled[c.Name]; ok {
		return Custom{}, errors.New("the name of a custom secret must not be the name of a built-in credential service")
	}
	hosts, err := normalizeCustomHosts(c.Hosts)
	if err != nil {
		return Custom{}, err
	}
	places, err := normalizeCustomPlaces(c.Places)
	if err != nil {
		return Custom{}, err
	}
	env, err := normalizeCustomEnv(c.Name, c.Env)
	if err != nil {
		return Custom{}, err
	}
	if !validCustomPrefix(c.Prefix) {
		return Custom{}, fmt.Errorf("the prefix of a custom secret must have 0 to %d letters, digits, '.', '_', '~' and '-'", MaxCustomPrefix)
	}
	c.Hosts, c.Places, c.Env = hosts, places, env
	return c, nil
}

// normalizeCustomPlaces checks the places of a definition. It returns them
// in the order of customPlaces, or PlaceHeader when there are none.
func normalizeCustomPlaces(places []string) ([]string, error) {
	if len(places) == 0 {
		return []string{PlaceHeader}, nil
	}
	for _, p := range places {
		if !slices.Contains(customPlaces, p) {
			return nil, errors.New("a place of a custom secret must be header, query or body")
		}
	}
	return slices.DeleteFunc(CustomPlaces(), func(p string) bool { return !slices.Contains(places, p) }), nil
}

// Errors for a host that is not valid. They do not quote the host.
var (
	errCustomHost     = errors.New("a host of a custom secret must be a host name or an IP address, with an optional :port. A wildcard must be the first label: *.example.com or **.example.com")
	errCustomWildcard = errors.New("the domain after the wildcard of a custom secret host must belong to one owner, as example.com does. Different owners can have names below this domain, so they would get the value")
	errCustomNoHost   = errors.New("a custom secret needs at least one host")
)

// normalizeCustomHosts checks the hosts of a definition and returns their
// normal forms, with no duplicates.
func normalizeCustomHosts(hosts []string) ([]string, error) {
	switch {
	case len(hosts) == 0:
		return nil, errCustomNoHost
	case len(hosts) > MaxCustomHosts:
		return nil, fmt.Errorf("a custom secret can have at most %d hosts", MaxCustomHosts)
	}
	out := make([]string, 0, len(hosts))
	for i, h := range hosts {
		n, err := normalizeCustomHost(h)
		if err != nil {
			if len(hosts) > 1 {
				err = fmt.Errorf("host %d: %w", i+1, err)
			}
			return nil, err
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

// normalizeCustomHost checks a host of a definition and returns its normal
// form: a host name in lower case with no trailing dot, or an IP address. A
// port follows after ":", and an IPv6 address with a port is in brackets. A
// host name can start with "*." or "**.".
func normalizeCustomHost(s string) (string, error) {
	if len(s) > maxCustomHost {
		return "", errCustomHost
	}
	wild := ""
	for _, w := range []string{"**.", "*."} {
		if strings.HasPrefix(s, w) {
			wild, s = w, s[len(w):]
			break
		}
	}
	n, err := normalizeCustomName(s)
	if err != nil || wild == "" {
		return n, err
	}
	base, _, err := splitHostPort(n)
	if err != nil || base == "" {
		return "", errCustomHost
	}
	if _, err := netip.ParseAddr(base); err == nil {
		return "", errCustomHost
	}
	if _, err := publicsuffix.EffectiveTLDPlusOne(base); err != nil {
		return "", errCustomWildcard
	}
	return wild + n, nil
}

// normalizeCustomName is normalizeCustomHost with no wildcard.
func normalizeCustomName(s string) (string, error) {
	if s == "" || strings.Contains(s, "*") {
		return "", errCustomHost
	}
	host, port, err := splitHostPort(s)
	if err != nil || host == "" {
		return "", errCustomHost
	}
	withPort := func(h string) string {
		if port == 0 {
			return h
		}
		return net.JoinHostPort(h, strconv.Itoa(int(port)))
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return "", errCustomHost
		}
		return withPort(ip.Unmap().String()), nil
	}
	if strings.HasPrefix(s, "[") {
		// Only an IPv6 address goes in brackets.
		return "", errCustomHost
	}
	name := strings.TrimSuffix(strings.ToLower(host), ".")
	if name == "" || len(name) > 253 {
		return "", errCustomHost
	}
	for _, l := range strings.Split(name, ".") {
		if !validLabel(l) {
			return "", errCustomHost
		}
	}
	return withPort(name), nil
}

// reservedEnv are guest variables that Sandpit or the guest needs. A
// custom secret cannot use them. The names that start with SANDPIT or
// LD_ are also reserved.
var reservedEnv = []string{
	"PATH", "HOME", "SSH_AUTH_SOCK",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
	"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR",
	"REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO",
}

// validCustomEnv tells if name can be a guest variable of a custom secret:
// [A-Z_][A-Z0-9_]* and not reserved.
func validCustomEnv(name string) bool {
	if name == "" || len(name) > maxCustomEnvName || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	if strings.HasPrefix(name, "SANDPIT") || strings.HasPrefix(name, "LD_") {
		return false
	}
	return !slices.Contains(reservedEnv, name)
}

// defaultCustomEnv returns the guest variable of a custom secret with no
// variables: the name in upper case, with "_" for each "-" and ".".
func defaultCustomEnv(name string) string {
	return strings.NewReplacer("-", "_", ".", "_").Replace(strings.ToUpper(name))
}

func normalizeCustomEnv(name string, env []string) ([]string, error) {
	if len(env) == 0 {
		d := defaultCustomEnv(name)
		if !validCustomEnv(d) {
			return nil, errors.New("the name of the custom secret does not give a valid guest variable; give the guest variables of the custom secret")
		}
		return []string{d}, nil
	}
	if len(env) > MaxCustomEnv {
		return nil, fmt.Errorf("a custom secret can have at most %d guest variables", MaxCustomEnv)
	}
	out := make([]string, 0, len(env))
	for i, e := range env {
		if !validCustomEnv(e) {
			return nil, fmt.Errorf("guest variable %d of the custom secret is not valid: use A to Z, 0 to 9 and '_', do not start with a digit, and do not use PATH, HOME, SSH_AUTH_SOCK, a proxy or CA variable, or a name that starts with SANDPIT or LD_", i+1)
		}
		if !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out, nil
}

// validCustomPrefix tells if p matches [A-Za-z0-9._~-]{0,32}. These
// characters need no escape in a URL, in a form or in JSON, so the
// placeholder is the same text in each encoding.
func validCustomPrefix(p string) bool {
	if len(p) > MaxCustomPrefix {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '~' || c == '-') {
			return false
		}
	}
	return true
}

// customPlaceholderFits tells if p is a placeholder for the prefix: the
// prefix and placeholderRandomLen characters of placeholderAlphabet.
func customPlaceholderFits(p, prefix string) bool {
	if len(p) != len(prefix)+placeholderRandomLen || !strings.HasPrefix(p, prefix) {
		return false
	}
	for i := len(prefix); i < len(p); i++ {
		if strings.IndexByte(placeholderAlphabet, p[i]) < 0 {
			return false
		}
	}
	return true
}

// resolveCustom returns the definition of the custom secret name for the
// sandbox: the definition of the sandbox scope, else the definition of the
// global scope. It checks the definition again, so that a definition that
// is not valid never binds a host.
func resolveCustom(custom CustomLookup, sandbox, name string) (Custom, bool) {
	if custom == nil {
		return Custom{}, false
	}
	try := func(scope string) (Custom, bool) {
		c, ok := custom.Get(scope, name)
		if !ok || c.Scope != scope || c.Name != name {
			return Custom{}, false
		}
		n, err := validateCustom(c)
		return n, err == nil
	}
	if validSandboxScope(sandbox) {
		if c, ok := try(sandbox); ok {
			return c, true
		}
	}
	return try(secrets.ScopeGlobal)
}

// compileCustom returns the service form of a valid definition: its hosts
// and the injection kind InjectReplace.
func compileCustom(c Custom) (*compiledService, bool) {
	hosts := make([]hostPattern, len(c.Hosts))
	for i, h := range c.Hosts {
		p, err := parseHostPattern(h)
		if err != nil {
			return nil, false
		}
		p.owned = true
		hosts[i] = p
	}
	svc := Service{
		Name:              c.Name,
		EnvVars:           slices.Clone(c.Env),
		Hosts:             slices.Clone(c.Hosts),
		Inject:            []InjectRule{{Kind: InjectReplace}},
		PlaceholderFormat: c.Prefix + "%s",
		available:         true,
	}
	return &compiledService{svc: svc, hosts: hosts, rules: [][]hostPattern{nil}}, true
}

// customBinding returns the definition and the service form of a custom
// binding of the sandbox.
func customBinding(custom CustomLookup, sandbox string, b Binding) (Custom, *compiledService, bool) {
	if !b.Custom || b.Placeholder == "" {
		return Custom{}, nil, false
	}
	c, ok := resolveCustom(custom, sandbox, b.Service)
	if !ok {
		return Custom{}, nil, false
	}
	cs, ok := compileCustom(c)
	if !ok {
		return Custom{}, nil, false
	}
	return c, cs, true
}

// lookupCustomValue reads the value of a custom secret from the scope of
// its definition. It trims white space. A missing value, or a value that is
// shorter than MinCustomValue, gives secrets.ErrNotFound: the proxy never
// writes a value that it cannot find again.
func lookupCustomValue(store secrets.Store, c Custom) ([]byte, error) {
	if store == nil {
		return nil, secrets.ErrNotFound
	}
	v, err := store.Get(c.Scope, c.Name)
	if errors.Is(err, secrets.ErrNotFound) {
		return nil, secrets.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read the value of custom secret %s: %w", c.Name, err)
	}
	v = bytes.TrimSpace(v)
	if len(v) < MinCustomValue {
		return nil, secrets.ErrNotFound
	}
	return v, nil
}

// ensureCustom implements Sandbox.EnsureCustom.
func (s *Sandbox) ensureCustom(custom CustomLookup) bool {
	if s == nil || custom == nil {
		return false
	}
	local := validSandboxScope(s.Name)
	defs := make(map[string]Custom)
	for _, c := range custom.List() {
		// Only a valid definition takes part, as in resolveCustom. A
		// definition of the sandbox scope that is not valid then does not
		// hide the definition of the global scope.
		c, err := validateCustom(c)
		if err != nil {
			continue
		}
		switch {
		case c.Scope == secrets.ScopeGlobal:
			if _, ok := defs[c.Name]; !ok {
				defs[c.Name] = c
			}
		case local && c.Scope == s.Name:
			// The sandbox scope wins.
			defs[c.Name] = c
		}
	}
	have := make(map[string]int)
	for i, b := range s.Bindings {
		if b.Custom {
			have[b.Service] = i
		}
	}
	changed, copied := false, false
	for _, name := range slices.Sorted(maps.Keys(defs)) {
		c := defs[name]
		if _, ok := compileCustom(c); !ok {
			continue
		}
		if i, ok := have[name]; ok {
			if customPlaceholderFits(s.Bindings[i].Placeholder, c.Prefix) {
				continue
			}
			// The prefix changed. Change a copy, so that a caller that
			// shares the slice does not see the change.
			if !copied {
				s.Bindings = slices.Clone(s.Bindings)
				copied = true
			}
			s.Bindings[i].Placeholder = newPlaceholder(c.Prefix + "%s")
			s.Bindings[i].Vars = nil
			changed = true
			continue
		}
		s.Bindings = append(s.Bindings, Binding{Service: name, Placeholder: newPlaceholder(c.Prefix + "%s"), Custom: true})
		have[name] = len(s.Bindings) - 1
		changed = true
	}
	return changed
}

// envWith implements Sandbox.EnvWith.
func (s *Sandbox) envWith(store secrets.Store, custom CustomLookup) map[string]string {
	out := s.env(store)
	if s == nil || custom == nil {
		return out
	}
	type item struct {
		c Custom
		p string
	}
	var global, local []item
	for _, b := range s.Bindings {
		c, _, ok := customBinding(custom, s.Name, b)
		if !ok {
			continue
		}
		if _, err := lookupCustomValue(store, c); err != nil && !helperFailed(err) {
			continue
		}
		if c.Scope == secrets.ScopeGlobal {
			global = append(global, item{c, b.Placeholder})
		} else {
			local = append(local, item{c, b.Placeholder})
		}
	}
	byName := func(a, b item) int { return strings.Compare(a.c.Name, b.c.Name) }
	slices.SortFunc(global, byName)
	slices.SortFunc(local, byName)
	// A variable of the sandbox scope wins over the same variable of the
	// global scope.
	for _, it := range append(global, local...) {
		for _, e := range it.c.Env {
			out[e] = it.p
		}
	}
	return out
}

// placeMatcher finds the placeholders of the custom secrets that bind one
// place of a request.
type placeMatcher struct {
	m      *matcher
	raw    [][]byte
	owners []value
}

// matchPlace returns the matcher for the owners that bind the place, or nil.
func matchPlace(owners []value, place string) *placeMatcher {
	pairs := make(map[string]value, len(owners))
	pats := make([]string, 0, len(owners))
	for _, o := range owners {
		if o.b.Placeholder == "" || o.real == nil || !slices.Contains(o.places, place) {
			continue
		}
		pairs[o.b.Placeholder] = o
		pats = append(pats, o.b.Placeholder)
	}
	m := newMatcher(pats)
	if m == nil {
		return nil
	}
	pm := &placeMatcher{m: m, raw: make([][]byte, len(m.pats)), owners: make([]value, len(m.pats))}
	for i, p := range m.pats {
		pm.owners[i] = pairs[string(p)]
		pm.raw[i] = pm.owners[i].real
	}
	return pm
}

// replaceCustom replaces the placeholder of each owner of the request (all
// custom bindings) with its real value, in the places of its definition:
// the header values, the query and the body. It does not change the path,
// the header names or the trailers.
func (v *Values) replaceCustom(r *http.Request, owners []value) error {
	if pm := matchPlace(owners, PlaceHeader); pm != nil {
		if err := replaceHeader(r.Header, pm.m, pm.raw, func(s string) string {
			for i, p := range pm.m.pats {
				if strings.Contains(s, string(p)) {
					return pm.owners[i].b.Service
				}
			}
			return ""
		}); err != nil {
			return err
		}
	}
	if pm := matchPlace(owners, PlaceQuery); pm != nil && r.URL.RawQuery != "" {
		r.URL.RawQuery = replaceQuery(r.URL.RawQuery, pm.m, pm.raw)
	}
	if pm := matchPlace(owners, PlaceBody); pm != nil {
		return v.replaceBody(r, pm.m, pm.raw)
	}
	return nil
}

// replaceHeader replaces the patterns of m in the values of h. In a Basic
// auth value, it replaces in the decoded credentials and encodes them
// again. A new value must be a valid header value; name gives the custom
// secret of a value for the error.
func replaceHeader(h http.Header, m *matcher, raw [][]byte, name func(string) string) error {
	for k, vs := range h {
		for j, hv := range vs {
			if nv, ok := replaceBasic(hv, m, raw); ok {
				h[k][j] = nv
				continue
			}
			nv := replaceAll(hv, m, raw)
			if nv == hv {
				continue
			}
			if !httpguts.ValidHeaderFieldValue(nv) {
				return fmt.Errorf("the value of custom secret %s has characters that an HTTP header cannot have", name(hv))
			}
			h[k][j] = nv
		}
	}
	return nil
}

// replaceBasic replaces the patterns of m in the decoded credentials of a
// Basic auth value. It returns false when v is not a Basic auth value with
// a pattern in it.
func replaceBasic(v string, m *matcher, raw [][]byte) (string, bool) {
	const prefix = "basic "
	if len(v) <= len(prefix) || !strings.EqualFold(v[:len(prefix)], prefix) {
		return "", false
	}
	dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v[len(prefix):]))
	if err != nil {
		return "", false
	}
	nd := replaceAllBytes(dec, m, raw)
	if bytes.Equal(nd, dec) {
		return "", false
	}
	// Keep the spelling of the scheme name.
	return v[:len(prefix)] + base64.StdEncoding.EncodeToString(nd), true
}

// replaceQuery replaces the patterns of m with their raw values in the
// keys and the values of a raw query. A key or value with escapes is
// decoded, changed and escaped again with url.QueryEscape. A key or value
// with no escapes keeps all of its other bytes, and each value goes in
// escaped. A key or value with no pattern, or with an escape that is not
// valid, does not change.
func replaceQuery(raw string, m *matcher, repl [][]byte) string {
	if raw == "" || m == nil {
		return raw
	}
	esc := make([][]byte, len(repl))
	for i, r := range repl {
		esc[i] = []byte(url.QueryEscape(string(r)))
	}
	parts := strings.Split(raw, "&")
	changed := false
	for i, part := range parts {
		k, val, eq := strings.Cut(part, "=")
		nk, ck := replaceQueryText(k, m, repl, esc)
		nv, cv := replaceQueryText(val, m, repl, esc)
		if !ck && !cv {
			continue
		}
		if eq {
			parts[i] = nk + "=" + nv
		} else {
			parts[i] = nk
		}
		changed = true
	}
	if !changed {
		return raw
	}
	return strings.Join(parts, "&")
}

func replaceQueryText(s string, m *matcher, repl, esc [][]byte) (string, bool) {
	if s == "" {
		return s, false
	}
	if !strings.ContainsAny(s, "%+") {
		// The text is the same when it is decoded, so each pattern is in
		// it as it is.
		out := replaceAll(s, m, esc)
		return out, out != s
	}
	d, err := url.QueryUnescape(s)
	if err != nil {
		return s, false
	}
	nd := replaceAll(d, m, repl)
	if nd == d {
		return s, false
	}
	return url.QueryEscape(nd), true
}

// Body escapes of the custom replacement.
const (
	escapeRaw = iota
	escapeJSON
	escapeForm
)

// bodyEscape returns the escape for a body of the content type: JSON for
// application/json and each +json type, form for
// application/x-www-form-urlencoded, and raw for all other types.
func bodyEscape(contentType string) int {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		mt, _, _ = strings.Cut(contentType, ";")
		mt = strings.ToLower(strings.TrimSpace(mt))
	}
	switch {
	case mt == "application/json" || strings.HasSuffix(mt, "+json"):
		return escapeJSON
	case mt == "application/x-www-form-urlencoded":
		return escapeForm
	}
	return escapeRaw
}

// escapeValue returns the form of a real value for a body with the escape.
func escapeValue(real []byte, escape int) []byte {
	switch escape {
	case escapeJSON:
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(string(real)) // A string always encodes.
		out := bytes.TrimSuffix(b.Bytes(), []byte("\n"))
		// Remove the quotes: the placeholder is inside a JSON string.
		return out[1 : len(out)-1]
	case escapeForm:
		return []byte(url.QueryEscape(string(real)))
	}
	return real
}

// identityBody tells if the body with the header h has no content coding, or
// only the identity coding. A message can have the header more than one time.
func identityBody(h http.Header) bool {
	for _, v := range h.Values("Content-Encoding") {
		for _, c := range strings.Split(v, ",") {
			if c = strings.TrimSpace(c); c != "" && !strings.EqualFold(c, "identity") {
				return false
			}
		}
	}
	return true
}

// replaceBody replaces the patterns of m in the request body, with the
// escape of the content type of the body. It does not change a body with a
// content coding. A body with a known length of up to maxReplaceBuffer
// bytes is read into memory, so that it keeps an exact length. Any other
// body is changed as a stream, and gets an unknown length (chunked on
// HTTP/1.1) when a value has another length than its placeholder.
func (v *Values) replaceBody(r *http.Request, m *matcher, raw [][]byte) error {
	if r.Body == nil || r.Body == http.NoBody || !identityBody(r.Header) {
		return nil
	}
	escape := bodyEscape(r.Header.Get("Content-Type"))
	repl := make([][]byte, len(raw))
	sameLen := true
	for i, x := range raw {
		repl[i] = escapeValue(x, escape)
		if len(repl[i]) != len(m.pats[i]) {
			sameLen = false
		}
	}
	if n := r.ContentLength; n > 0 && n <= maxReplaceBuffer {
		done, err := v.replaceBuffered(r, m, repl)
		if err != nil || done {
			return err
		}
	}
	wrap := func(body io.ReadCloser) io.ReadCloser {
		if body == nil || body == http.NoBody {
			return body
		}
		s := newStream(body, m, func(i int) ([]byte, error) { return repl[i], nil })
		return readCloser{Reader: s, Closer: body}
	}
	r.Body = wrap(r.Body)
	if r.GetBody != nil {
		get := r.GetBody
		r.GetBody = func() (io.ReadCloser, error) {
			b, err := get()
			if err != nil {
				return nil, err
			}
			return wrap(b), nil
		}
	}
	if !sameLen && r.ContentLength != 0 {
		r.ContentLength = -1
		r.Header.Del("Content-Length")
	}
	return nil
}

// replaceBuffered reads a body of a known length into memory, replaces the
// patterns, and gives r the new body with an exact length. It returns
// false, with r still ready to read, when the sandbox has no room for the
// body, or when the body is longer than its length. The memory of the body
// counts in the limit of the sandbox until r ends.
func (v *Values) replaceBuffered(r *http.Request, m *matcher, repl [][]byte) (bool, error) {
	n := r.ContentLength
	budget := v.replace
	room := budget.take(v.sandbox, n)
	if room < n {
		budget.give(v.sandbox, room)
		return false, nil
	}
	var buf bytes.Buffer
	buf.Grow(int(n) + bytes.MinRead)
	_, err := buf.ReadFrom(io.LimitReader(r.Body, n+1))
	if err != nil {
		budget.give(v.sandbox, room)
		_ = r.Body.Close()
		return false, fmt.Errorf("read the request body: %w", err)
	}
	if int64(buf.Len()) != n {
		budget.give(v.sandbox, room)
		if int64(buf.Len()) < n {
			_ = r.Body.Close()
			return false, errors.New("read the request body: the body is shorter than its Content-Length")
		}
		// The body is longer than its length. Give back the bytes that
		// were read, and change it as a stream.
		r.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(buf.Bytes()), r.Body), Closer: r.Body}
		return false, nil
	}
	_ = r.Body.Close()
	out := replaceAllBytes(buf.Bytes(), m, repl)
	// Count the memory of the new body.
	if diff := int64(len(out)) - n; diff > 0 {
		room += budget.take(v.sandbox, diff)
	} else if diff < 0 {
		budget.give(v.sandbox, -diff)
		room += diff
	}
	setSigV4Body(r, out)
	if r.Header.Get("Content-Length") != "" {
		r.Header.Set("Content-Length", strconv.Itoa(len(out)))
	}
	budget.holdUntilEnd(r, v.sandbox, room)
	return true, nil
}
