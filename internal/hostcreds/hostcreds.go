// Package hostcreds keeps the remote daemon hosts of the CLI and their
// credentials.
//
// A saved host has a name and a URL: ssh://[user@]host[:port][/socket],
// tcp://host:port, https://host[:port], or http://host:port for this
// computer. The hosts file (paths.Paths.HostsFile, hosts.yaml) holds
// the name and the URL of each host, the current host, and the references
// of the credentials in the secret store. It holds no token and no private
// key.
//
// The credentials go in the OS keychain with the service "sandpit-host"
// (KeychainService). When the keychain does not work, they go in a secret
// file next to the hosts file, encrypted where the OS can (see package
// secrets). The credentials have their own index and secret files, so the
// daemon of the same user never lists or reads them. The token of a host is
// the secret "host/<name>.token". The client bundle of a tcp:// host (the CA
// certificate, the client certificate, its private key and a token) is the
// secret "host/<name>.tls". The extra headers of an https:// or an http://
// host are the secret "host/<name>.headers"; the hosts file has only their
// names.
//
// The CLI does not lock the hosts file. Two changes at the same time can
// lose one of them.
//
// No error of this package contains a token value, a private key, a bundle
// or the value of a header.
package hostcreds

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/atomicfile"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Constants of the hosts file and of the secret store.
const (
	// KeychainService is the keychain service name of the credentials of
	// the hosts. The daemon uses another service (secrets.DefaultService).
	KeychainService = "sandpit-host"
	// SecretScope is the scope of the credentials in the secret store.
	SecretScope = "host"
	// Local is the name of the local daemon. No saved host can have it.
	Local = "local"
	// FileVersion is the version of the format of the hosts file.
	FileVersion = 1
	// MaxHosts is the largest number of saved hosts.
	MaxHosts = 100
	// MaxNameLength is the largest number of bytes of a host name.
	MaxNameLength = 64
	// MaxURLLength is the largest number of bytes of a host URL.
	MaxURLLength = 2048
	// MaxFileSize is the largest hosts file that Load reads.
	MaxFileSize = 1 << 20
	// MaxTokenName is the largest number of bytes of the name of a token
	// on the server (the limit of the daemon).
	MaxTokenName = 64
	// MaxHeaders is the largest number of extra headers of a host, and
	// MaxHeaderName the largest number of bytes of the name of a header.
	MaxHeaders    = 16
	MaxHeaderName = 128
)

// The errors of this package. Use errors.Is to test for them.
var (
	// ErrNotFound tells that no saved host has the name.
	ErrNotFound = errors.New("no saved host has this name")
	// ErrExists tells that a saved host has the name.
	ErrExists = errors.New("a saved host has this name")
	// ErrLimit tells that the hosts file has MaxHosts hosts.
	ErrLimit = errors.New("the hosts file has too many hosts")
	// ErrNoCredentials tells that the credentials of a saved host are not
	// in the secret store.
	ErrNoCredentials = errors.New("the credentials of the host are not in the secret store")
)

// Host is a saved remote host. It never contains a credential.
type Host struct {
	// Name is the name of the host: 1 to MaxNameLength characters of a to
	// z, 0 to 9, ".", "_" and "-", which start with a letter or a digit.
	// It is not Local.
	Name string `yaml:"name" json:"name"`
	// URL is the address of the daemon in its normal form (NormalURL):
	// ssh://[user@]host[:port][/socket], tcp://host:port,
	// https://host[:port] or http://host:port.
	URL string `yaml:"url" json:"url"`
	// Token is the reference of the token in the secret store
	// ("host/<name>.token"), or empty when the host has no token of its
	// own.
	Token string `yaml:"token,omitempty" json:"token,omitempty"`
	// TLS is the reference of the client bundle in the secret store
	// ("host/<name>.tls"), or empty. Only a tcp:// host has a bundle.
	TLS string `yaml:"tls,omitempty" json:"tls,omitempty"`
	// Headers is the reference of the extra headers in the secret store
	// ("host/<name>.headers"), or empty. Only an https:// or an http://
	// host has headers.
	Headers string `yaml:"headers,omitempty" json:"headers,omitempty"`
	// HeaderNames are the sorted names of the extra headers. They are
	// public.
	HeaderNames []string `yaml:"header_names,omitempty" json:"header_names,omitempty"`
	// TokenID and TokenName identify the token on the server, so that
	// the user can revoke it there. They are public.
	TokenID   string `yaml:"token_id,omitempty" json:"token_id,omitempty"`
	TokenName string `yaml:"token_name,omitempty" json:"token_name,omitempty"`
	// Scope is the scope of the token: read, run or admin.
	Scope string `yaml:"scope,omitempty" json:"scope,omitempty"`
	// AddedAt is the time when the CLI saved the host.
	AddedAt time.Time `yaml:"added_at" json:"added_at"`
}

// Credentials are the secret parts of a saved host. Do not log them.
type Credentials struct {
	// Token is the API token value (sandpit_…), or empty.
	Token string
	// Bundle is the client bundle file of a tcp:// host (format
	// sandpit-tls-client/1), or nil.
	Bundle []byte
	// Headers are the extra headers of an https:// or an http:// host: the
	// value of each name.
	Headers map[string]string
}

// File is the content of the hosts file.
type File struct {
	Version int `yaml:"version"`
	// Current is the name of the host that the CLI uses when neither
	// --host nor SANDPIT_HOST selects a daemon. Empty means the local
	// daemon.
	Current string `yaml:"current,omitempty"`
	Hosts   []Host `yaml:"hosts"`
}

// FileError is an error in the content of the hosts file.
type FileError struct {
	Path string
	Err  error
}

func (e *FileError) Error() string {
	return fmt.Sprintf("the hosts file %s is not valid: %v", e.Path, e.Err)
}

// Unwrap returns the error of the content.
func (e *FileError) Unwrap() error { return e.Err }

// Store reads and changes the saved hosts. It opens the secret store only
// when a call needs a credential.
type Store struct {
	path string
	open func() (secrets.Store, error)
	now  func() time.Time

	once   sync.Once
	sec    secrets.Store
	secErr error
}

// New returns a Store for the hosts file at path. openSecrets opens the
// secret store of the credentials; Open gives the store of the OS.
func New(path string, openSecrets func() (secrets.Store, error)) *Store {
	return &Store{path: path, open: openSecrets, now: time.Now}
}

// Open returns the Store of the user: the hosts file of p, and the OS
// keychain with the service KeychainService (or the secret file of
// SecretsFile, with the index of IndexFile).
func Open(p paths.Paths) *Store {
	return New(p.HostsFile(), func() (secrets.Store, error) {
		return secrets.Open(secrets.Options{
			FilePath:  SecretsFile(p),
			IndexPath: IndexFile(p),
			Service:   KeychainService,
		})
	})
}

// SecretsFile is the secret file of the host credentials, for a computer
// where the keychain does not work.
func SecretsFile(p paths.Paths) string { return filepath.Join(p.ConfigDir, "host-secrets.json") }

// IndexFile is the index of the host credentials in the secret store. It
// holds names only.
func IndexFile(p paths.Paths) string { return filepath.Join(p.ConfigDir, "host-secrets-index.json") }

// Path returns the path of the hosts file.
func (s *Store) Path() string { return s.path }

func (s *Store) secrets() (secrets.Store, error) {
	s.once.Do(func() {
		s.sec, s.secErr = s.open()
		if s.secErr != nil {
			s.secErr = fmt.Errorf("open the secret store of the host credentials: %w", s.secErr)
		}
	})
	return s.sec, s.secErr
}

// ValidName tells if name can be the name of a saved host: 1 to
// MaxNameLength characters of a to z, 0 to 9, ".", "_" and "-", which start
// with a letter or a digit. Local is not valid.
func ValidName(name string) bool {
	if name == "" || len(name) > MaxNameLength || name == Local {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case 'a' <= c && c <= 'z', '0' <= c && c <= '9':
		case (c == '.' || c == '_' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

// errName is the error for a host name that is not valid. It does not
// quote the name, because a user can give a token by mistake.
var errName = fmt.Errorf("a host name has 1 to %d characters (a to z, 0 to 9, \".\", \"_\" and \"-\"), starts with a letter or a digit, and is not %q", MaxNameLength, Local)

// hasHeaders tells if a host with the URL u can have extra headers: an
// https:// or an http:// host.
func hasHeaders(u string) bool {
	return strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")
}

// urlForms are the forms of a host URL, for messages.
const urlForms = "ssh://[user@]host[:port][/socket], tcp://host:port, https://host[:port], or http://127.0.0.1:port for this computer"

// NormalURL checks a host URL and returns its normal form: the scheme and
// the host name in lower case, no "/" path, and no default port of
// https://. It accepts ssh://[user@]host[:port][/socket], tcp://host:port,
// https://host[:port], and http://host:port with a host name of this
// computer. It refuses a password, a query and a fragment. The errors never contain the URL,
// because it can contain a password. The SDK (package client) checks the
// other parts when the CLI connects.
func NormalURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if len(s) > MaxURLLength {
		return "", fmt.Errorf("the host URL is longer than %d bytes", MaxURLLength)
	}
	for _, r := range s {
		if r <= ' ' || r == 0x7f || r > unicode.MaxASCII {
			return "", errors.New("the host URL must have only visible ASCII characters")
		}
	}
	scheme, _, ok := strings.Cut(s, "://")
	scheme = strings.ToLower(scheme)
	if !ok || !slices.Contains([]string{"ssh", "tcp", "https", "http"}, scheme) {
		return "", errors.New("a saved host needs one of these URLs: " + urlForms)
	}
	u, err := url.Parse(scheme + s[len(scheme):])
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return "", errors.New("the host URL is not valid: use " + urlForms)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(s, "?#") {
		return "", errors.New("the host URL must not have a query or a fragment")
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", errors.New("the port of the host URL is empty")
	}
	out := scheme + "://"
	if u.User != nil {
		if _, ok := u.User.Password(); ok {
			return "", errors.New("the host URL must not have a password")
		}
		if scheme == "tcp" {
			return "", errors.New("a tcp:// URL must not have a user: the client bundle identifies you")
		}
		if scheme != "ssh" {
			return "", fmt.Errorf("the %s:// URL of a host must not have a user: the token identifies you", scheme)
		}
		out += u.User.Username() + "@"
	}
	host := strings.ToLower(u.Host)
	switch scheme {
	case "tcp":
		if u.Path != "" && u.Path != "/" {
			return "", errors.New("a tcp:// URL must not have a path")
		}
		if u.Port() == "" {
			return "", errors.New("a tcp:// URL needs a port: tcp://host:port")
		}
		return out + host, nil
	case "https", "http":
		if u.Path != "" && u.Path != "/" {
			return "", fmt.Errorf("the %s:// URL of a host must not have a path", scheme)
		}
		if scheme == "https" {
			return out + strings.TrimSuffix(host, ":443"), nil
		}
		if !loopback(u.Hostname()) {
			return "", errors.New("an http:// URL is only for this computer (127.0.0.1, [::1] or localhost), because it has no encryption; use https:// for another computer")
		}
		if u.Port() == "" {
			return "", errors.New("an http:// URL needs a port: http://127.0.0.1:port")
		}
		return out + host, nil
	}
	p := u.EscapedPath()
	if p == "/" {
		p = ""
	}
	return out + host + p, nil
}

// loopback tells if a host name is this computer: localhost, or a loopback
// address. The SDK checks the same.
func loopback(name string) bool {
	if strings.EqualFold(name, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(name)
	return err == nil && a.IsLoopback() && !a.Is4In6()
}

// TokenRef returns the reference of the token of a host in the secret
// store.
func TokenRef(name string) string { return SecretScope + "/" + name + ".token" }

// TLSRef returns the reference of the client bundle of a host.
func TLSRef(name string) string { return SecretScope + "/" + name + ".tls" }

// HeadersRef returns the reference of the extra headers of a host.
func HeadersRef(name string) string { return SecretScope + "/" + name + ".headers" }

// splitRef returns the scope and the name of a reference.
func splitRef(ref string) (scope, name string) {
	scope, name, _ = strings.Cut(ref, "/")
	return scope, name
}

// Parse reads the content of a hosts file and checks it: the size, the
// version, each host, and the current host. An empty file has no hosts.
func Parse(data []byte) (*File, error) {
	if len(data) > MaxFileSize {
		return nil, fmt.Errorf("the file is larger than %d bytes", MaxFileSize)
	}
	f := &File{Version: FileVersion}
	if len(bytes.TrimSpace(data)) == 0 {
		return f, nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var in File
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("the YAML is not valid: %s", yamlErrorText(err))
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("the file has more than one YAML document")
	}
	if in.Version != FileVersion {
		return nil, fmt.Errorf("the version is %d; this sandpit reads version %d", in.Version, FileVersion)
	}
	if len(in.Hosts) > MaxHosts {
		return nil, fmt.Errorf("the file has %d hosts; the limit is %d", len(in.Hosts), MaxHosts)
	}
	seen := map[string]bool{}
	for i, h := range in.Hosts {
		if err := checkHost(h); err != nil {
			return nil, fmt.Errorf("hosts[%d]: %w", i, err)
		}
		if seen[h.Name] {
			return nil, fmt.Errorf("hosts[%d]: the name %s is there twice", i, h.Name)
		}
		seen[h.Name] = true
	}
	if in.Current != "" && !seen[in.Current] {
		return nil, errors.New("current names no saved host")
	}
	return &in, nil
}

// yamlErrorText returns the error of the YAML parser on one line. The
// parser can quote a part of the file, so the text is cut.
func yamlErrorText(err error) string {
	s := strings.Join(strings.Fields(err.Error()), " ")
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, s)
}

// checkHost checks a host of the hosts file.
func checkHost(h Host) error {
	if !ValidName(h.Name) {
		return errName
	}
	norm, err := NormalURL(h.URL)
	if err != nil {
		return err
	}
	if norm != h.URL {
		return errors.New("the URL is not in its normal form")
	}
	if h.Token != "" && h.Token != TokenRef(h.Name) {
		return fmt.Errorf("the token reference must be %s", TokenRef(h.Name))
	}
	if h.TLS != "" && h.TLS != TLSRef(h.Name) {
		return fmt.Errorf("the TLS reference must be %s", TLSRef(h.Name))
	}
	if h.TLS != "" && !strings.HasPrefix(h.URL, "tcp://") {
		return errors.New("only a tcp:// host has a client bundle")
	}
	if h.Token == "" && h.TLS == "" {
		return errors.New("the host has no credentials")
	}
	if err := checkHeaderNames(h); err != nil {
		return err
	}
	if len(h.TokenID) > 64 || len(h.TokenName) > MaxTokenName || !printable(h.TokenID) || !printable(h.TokenName) {
		return errors.New("the token ID or the token name is not valid")
	}
	switch h.Scope {
	case "", "read", "run", "admin":
	default:
		return errors.New("the scope must be read, run or admin")
	}
	return nil
}

// checkHeaderNames checks the reference and the names of the extra headers
// of a host. The SDK checks the names and the values again.
func checkHeaderNames(h Host) error {
	if h.Headers == "" && len(h.HeaderNames) == 0 {
		return nil
	}
	if !hasHeaders(h.URL) {
		return errors.New("only an https:// or an http:// host has extra headers")
	}
	if h.Headers != HeadersRef(h.Name) {
		return fmt.Errorf("the reference of the headers must be %s", HeadersRef(h.Name))
	}
	if n := len(h.HeaderNames); n == 0 || n > MaxHeaders {
		return fmt.Errorf("a host with extra headers has 1 to %d names of headers", MaxHeaders)
	}
	for i, n := range h.HeaderNames {
		if n == "" || len(n) > MaxHeaderName || !printable(n) {
			return errors.New("the name of a header is not valid")
		}
		if i > 0 && h.HeaderNames[i-1] >= n {
			return errors.New("the names of the headers must be in order, and each name only one time")
		}
	}
	return nil
}

// printable tells if s has only visible ASCII characters.
func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

// Load reads the hosts file. A missing file has no hosts. An error in the
// content is a *FileError.
func (s *Store) Load() (*File, error) {
	data, err := readLimited(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return &File{Version: FileVersion}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the hosts file: %w", err)
	}
	f, err := Parse(data)
	if err != nil {
		return nil, &FileError{Path: s.path, Err: err}
	}
	return f, nil
}

// readLimited reads a regular file of at most MaxFileSize bytes.
func readLimited(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("it is not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileSize {
		return nil, fmt.Errorf("the file is larger than %d bytes", MaxFileSize)
	}
	return data, nil
}

// save writes the hosts file in one step, with mode 0600.
func (s *Store) save(f *File) error {
	f.Version = FileVersion
	if f.Hosts == nil {
		f.Hosts = []Host{}
	}
	body, err := yaml.Marshal(f)
	if err != nil {
		return err
	}
	data := append([]byte("# The remote hosts of the sandpit CLI. Change them with \"sandpit host\".\n"+
		"# This file holds no token and no private key: they are in the keychain.\n"), body...)
	return writeFile(s.path, data)
}

// List returns the saved hosts, sorted by name, and the name of the
// current host ("" for the local daemon).
func (s *Store) List() ([]Host, string, error) {
	f, err := s.Load()
	if err != nil {
		return nil, "", err
	}
	hosts := slices.Clone(f.Hosts)
	slices.SortFunc(hosts, func(a, b Host) int { return strings.Compare(a.Name, b.Name) })
	return hosts, f.Current, nil
}

// Get returns the saved host with the name.
func (s *Store) Get(name string) (Host, error) {
	f, err := s.Load()
	if err != nil {
		return Host{}, err
	}
	for _, h := range f.Hosts {
		if h.Name == name {
			return h, nil
		}
	}
	return Host{}, ErrNotFound
}

// Find returns the first saved host, by name, whose URL has the normal form
// of rawURL. ok is false when no host has it.
func (s *Store) Find(rawURL string) (h Host, ok bool, err error) {
	norm, err := NormalURL(rawURL)
	if err != nil {
		return Host{}, false, nil
	}
	hosts, _, err := s.List()
	if err != nil {
		return Host{}, false, err
	}
	for _, h := range hosts {
		if h.URL == norm {
			return h, true, nil
		}
	}
	return Host{}, false, nil
}

// Current returns the name of the current host, or "" for the local
// daemon.
func (s *Store) Current() (string, error) {
	f, err := s.Load()
	if err != nil {
		return "", err
	}
	return f.Current, nil
}

// Add saves a new host with its credentials. It sets the URL to its
// normal form, the references of the credentials and AddedAt, and returns
// the saved host. It refuses a name that a saved host has (ErrExists). It
// writes the credentials first: when the hosts file cannot be written, it
// removes them again.
func (s *Store) Add(h Host, c Credentials) (Host, error) {
	if !ValidName(h.Name) {
		return Host{}, errName
	}
	norm, err := NormalURL(h.URL)
	if err != nil {
		return Host{}, err
	}
	h.URL = norm
	if c.Token == "" && len(c.Bundle) == 0 {
		return Host{}, errors.New("a saved host needs a token or a client bundle")
	}
	if len(c.Bundle) > 0 && !strings.HasPrefix(h.URL, "tcp://") {
		return Host{}, errors.New("only a tcp:// host has a client bundle")
	}
	if len(c.Headers) > 0 && !hasHeaders(h.URL) {
		return Host{}, errors.New("only an https:// or an http:// host has extra headers")
	}
	h.Token, h.TLS, h.Headers, h.HeaderNames = "", "", "", nil
	if c.Token != "" {
		h.Token = TokenRef(h.Name)
	}
	if len(c.Bundle) > 0 {
		h.TLS = TLSRef(h.Name)
	}
	var headers []byte
	if len(c.Headers) > 0 {
		h.Headers = HeadersRef(h.Name)
		h.HeaderNames = slices.Sorted(maps.Keys(c.Headers))
		if headers, err = json.Marshal(c.Headers); err != nil {
			return Host{}, errors.New("the extra headers are not valid")
		}
	}
	if h.AddedAt.IsZero() {
		h.AddedAt = s.now().UTC().Truncate(time.Second)
	}
	if err := checkHost(h); err != nil {
		return Host{}, err
	}
	f, err := s.Load()
	if err != nil {
		return Host{}, err
	}
	for _, o := range f.Hosts {
		if o.Name == h.Name {
			return Host{}, ErrExists
		}
	}
	if len(f.Hosts) >= MaxHosts {
		return Host{}, ErrLimit
	}
	sec, err := s.secrets()
	if err != nil {
		return Host{}, err
	}
	var written []string
	undo := func() {
		for _, ref := range written {
			scope, name := splitRef(ref)
			_ = sec.Delete(scope, name)
		}
	}
	for _, item := range []struct {
		ref   string
		value []byte
	}{{h.Token, []byte(c.Token)}, {h.TLS, c.Bundle}, {h.Headers, headers}} {
		if item.ref == "" {
			continue
		}
		scope, name := splitRef(item.ref)
		if err := sec.Set(scope, name, item.value); err != nil {
			undo()
			return Host{}, fmt.Errorf("save the credentials of host %s: %w", h.Name, err)
		}
		written = append(written, item.ref)
	}
	f.Hosts = append(f.Hosts, h)
	if err := s.save(f); err != nil {
		undo()
		return Host{}, fmt.Errorf("write the hosts file: %w", err)
	}
	return h, nil
}

// Remove deletes a saved host and its credentials, and returns the host.
// When the host is the current host, the local daemon becomes the current
// host. It removes the host from the hosts file first. An error of the
// secret store after that leaves the host removed: the error tells that
// the credentials stay in the store.
func (s *Store) Remove(name string) (Host, error) {
	f, err := s.Load()
	if err != nil {
		return Host{}, err
	}
	i := slices.IndexFunc(f.Hosts, func(h Host) bool { return h.Name == name })
	if i < 0 {
		return Host{}, ErrNotFound
	}
	h := f.Hosts[i]
	f.Hosts = slices.Delete(f.Hosts, i, i+1)
	if f.Current == name {
		f.Current = ""
	}
	if err := s.save(f); err != nil {
		return Host{}, fmt.Errorf("write the hosts file: %w", err)
	}
	sec, err := s.secrets()
	if err != nil {
		return h, fmt.Errorf("host %s is removed, but its credentials stay in the secret store: %w", name, err)
	}
	for _, ref := range []string{h.Token, h.TLS, h.Headers} {
		if ref == "" {
			continue
		}
		scope, n := splitRef(ref)
		if err := sec.Delete(scope, n); err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return h, fmt.Errorf("host %s is removed, but its credentials stay in the secret store: %w", name, err)
		}
	}
	return h, nil
}

// Use sets the current host. The name "" or Local selects the local daemon.
func (s *Store) Use(name string) error {
	f, err := s.Load()
	if err != nil {
		return err
	}
	if name == Local {
		name = ""
	}
	if name != "" && !slices.ContainsFunc(f.Hosts, func(h Host) bool { return h.Name == name }) {
		return ErrNotFound
	}
	if f.Current == name {
		return nil
	}
	f.Current = name
	return s.save(f)
}

// Credentials reads the credentials of a saved host from the secret store.
// A missing credential gives an error that wraps ErrNoCredentials.
func (s *Store) Credentials(h Host) (Credentials, error) {
	var c Credentials
	if h.Token == "" && h.TLS == "" {
		return c, nil
	}
	sec, err := s.secrets()
	if err != nil {
		return c, err
	}
	get := func(ref string) ([]byte, error) {
		scope, name := splitRef(ref)
		v, err := sec.Get(scope, name)
		if errors.Is(err, secrets.ErrNotFound) {
			return nil, fmt.Errorf("host %s: %w", h.Name, ErrNoCredentials)
		}
		if err != nil {
			return nil, fmt.Errorf("read the credentials of host %s: %w", h.Name, err)
		}
		return v, nil
	}
	if h.Token != "" {
		v, err := get(h.Token)
		if err != nil {
			return Credentials{}, err
		}
		c.Token = string(v)
	}
	if h.TLS != "" {
		v, err := get(h.TLS)
		if err != nil {
			return Credentials{}, err
		}
		c.Bundle = v
	}
	if h.Headers != "" {
		v, err := get(h.Headers)
		if err != nil {
			return Credentials{}, err
		}
		// The error of the JSON parser can quote a part of a value.
		if err := json.Unmarshal(v, &c.Headers); err != nil || !slices.Equal(slices.Sorted(maps.Keys(c.Headers)), h.HeaderNames) {
			return Credentials{}, fmt.Errorf("host %s: the extra headers in the secret store are not valid", h.Name)
		}
	}
	return c, nil
}

// writeFile replaces the file at path in one step, with mode 0600. It makes
// the folder with mode 0700. When path is a symbolic link, it replaces the
// target of the link.
func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, data, 0o600)
}
