package hostcreds

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// newTestStore returns a Store in a temporary folder, with a secret store
// in memory.
func newTestStore(t *testing.T) (*Store, secrets.Store) {
	t.Helper()
	mem := secrets.NewMemory()
	s := New(filepath.Join(t.TempDir(), "config", "hosts.yaml"), func() (secrets.Store, error) { return mem, nil })
	s.now = func() time.Time { return time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC) }
	return s, mem
}

const testToken = "sandpit_abcdefghijklmnop_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func TestAddListGetRemove(t *testing.T) {
	s, mem := newTestStore(t)
	h, err := s.Add(Host{Name: "prod", URL: "SSH://me@Server.Example:2222/", TokenID: "abcdefghijklmnop", TokenName: "laptop-prod", Scope: "run"},
		Credentials{Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	if h.URL != "ssh://me@server.example:2222" || h.Token != "host/prod.token" || h.TLS != "" || h.AddedAt.IsZero() {
		t.Errorf("Add = %+v", h)
	}
	bundle := []byte(`{"format":"sandpit-tls-client/1"}`)
	if _, err := s.Add(Host{Name: "edge", URL: "tcp://10.0.0.5:7443"}, Credentials{Bundle: bundle}); err != nil {
		t.Fatal(err)
	}
	// The file holds no credential, and only the owner can read it.
	data, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(testToken)) || bytes.Contains(data, bundle) {
		t.Errorf("the hosts file holds a credential:\n%s", data)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(s.Path())
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("mode of the hosts file = %v, %v", fi.Mode(), err)
		}
	}
	if v, err := mem.Get("host", "prod.token"); err != nil || string(v) != testToken {
		t.Errorf("token in the secret store = %q, %v", v, err)
	}

	hosts, current, err := s.List()
	if err != nil || len(hosts) != 2 || hosts[0].Name != "edge" || hosts[1].Name != "prod" || current != "" {
		t.Fatalf("List = %+v, %q, %v", hosts, current, err)
	}
	got, err := s.Get("prod")
	if err != nil || !reflect.DeepEqual(got, h) {
		t.Errorf("Get = %+v, %v; want %+v", got, err, h)
	}
	if _, err := s.Get("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get of a missing host: %v", err)
	}
	c, err := s.Credentials(got)
	if err != nil || c.Token != testToken || c.Bundle != nil {
		t.Errorf("Credentials = %+v, %v", c, err)
	}
	edge, _ := s.Get("edge")
	if c, err := s.Credentials(edge); err != nil || c.Token != "" || !bytes.Equal(c.Bundle, bundle) {
		t.Errorf("Credentials of edge = %+v, %v", c, err)
	}

	// Find matches the normal form of the URL.
	for _, u := range []string{"ssh://me@server.example:2222", " ssh://me@SERVER.example:2222/ "} {
		if f, ok, err := s.Find(u); err != nil || !ok || f.Name != "prod" {
			t.Errorf("Find(%q) = %+v, %v, %v", u, f, ok, err)
		}
	}
	if _, ok, err := s.Find("ssh://other@server.example:2222"); ok || err != nil {
		t.Errorf("Find of another user = %v, %v", ok, err)
	}

	// A second host with the same name is refused.
	if _, err := s.Add(Host{Name: "prod", URL: "ssh://x"}, Credentials{Token: testToken}); !errors.Is(err, ErrExists) {
		t.Errorf("Add of a taken name: %v", err)
	}

	// Use and Current.
	if err := s.Use("prod"); err != nil {
		t.Fatal(err)
	}
	if cur, err := s.Current(); err != nil || cur != "prod" {
		t.Errorf("Current = %q, %v", cur, err)
	}
	if err := s.Use("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Use of a missing host: %v", err)
	}

	// Remove deletes the credentials and clears the current host.
	if r, err := s.Remove("prod"); err != nil || r.Name != "prod" {
		t.Fatalf("Remove = %+v, %v", r, err)
	}
	if _, err := mem.Get("host", "prod.token"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the token stays after Remove: %v", err)
	}
	if cur, _ := s.Current(); cur != "" {
		t.Errorf("Current after Remove = %q", cur)
	}
	if _, err := s.Remove("prod"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second Remove: %v", err)
	}
	if err := s.Use("edge"); err != nil {
		t.Fatal(err)
	}
	if err := s.Use(Local); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.Current(); cur != "" {
		t.Errorf("Current after Use(local) = %q", cur)
	}
}

func TestAddRefuses(t *testing.T) {
	s, _ := newTestStore(t)
	for _, tc := range []struct {
		name string
		h    Host
		c    Credentials
		want string
	}{
		{"bad name", Host{Name: "Prod", URL: "ssh://x"}, Credentials{Token: testToken}, "host name"},
		{"local", Host{Name: "local", URL: "ssh://x"}, Credentials{Token: testToken}, "host name"},
		{"leading dot", Host{Name: ".x", URL: "ssh://x"}, Credentials{Token: testToken}, "host name"},
		{"long name", Host{Name: strings.Repeat("a", 65), URL: "ssh://x"}, Credentials{Token: testToken}, "host name"},
		{"unix URL", Host{Name: "x", URL: "unix:///run/s.sock"}, Credentials{Token: testToken}, "https://host[:port]"},
		{"password", Host{Name: "x", URL: "ssh://me:pw@server"}, Credentials{Token: testToken}, "password"},
		{"tcp user", Host{Name: "x", URL: "tcp://me@server:1"}, Credentials{Token: testToken}, "user"},
		{"tcp no port", Host{Name: "x", URL: "tcp://server"}, Credentials{Token: testToken}, "port"},
		{"tcp path", Host{Name: "x", URL: "tcp://server:1/x"}, Credentials{Token: testToken}, "path"},
		{"query", Host{Name: "x", URL: "ssh://server?x=1"}, Credentials{Token: testToken}, "query"},
		{"no credentials", Host{Name: "x", URL: "ssh://server"}, Credentials{}, "token or a client bundle"},
		{"ssh bundle", Host{Name: "x", URL: "ssh://server"}, Credentials{Bundle: []byte("{}")}, "only a tcp://"},
		{"https user", Host{Name: "x", URL: "https://me@server"}, Credentials{Token: testToken}, "user"},
		{"https password", Host{Name: "x", URL: "https://me:pw@server"}, Credentials{Token: testToken}, "password"},
		{"https path", Host{Name: "x", URL: "https://server/x"}, Credentials{Token: testToken}, "path"},
		{"http to a server", Host{Name: "x", URL: "http://server:7780"}, Credentials{Token: testToken}, "only for this computer"},
		{"http no port", Host{Name: "x", URL: "http://127.0.0.1"}, Credentials{Token: testToken}, "needs a port"},
		{"headers only", Host{Name: "x", URL: "https://server"}, Credentials{Headers: map[string]string{"X-A": "pw"}}, "token or a client bundle"},
		{"ssh headers", Host{Name: "x", URL: "ssh://server"}, Credentials{Token: testToken, Headers: map[string]string{"X-A": "pw"}}, "only an https://"},
		{"bad header", Host{Name: "x", URL: "https://server"}, Credentials{Token: testToken, Headers: map[string]string{"X A": "pw"}}, "name of a header"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Add(tc.h, tc.c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Add: %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "pw") || strings.Contains(err.Error(), testToken) {
				t.Errorf("the error has a credential: %v", err)
			}
		})
	}
	if hosts, _, err := s.List(); err != nil || len(hosts) != 0 {
		t.Errorf("List = %v, %v", hosts, err)
	}
}

// The extra headers of an https:// host go in the secret store. The hosts
// file has only their names.
func TestHeaders(t *testing.T) {
	s, mem := newTestStore(t)
	headers := map[string]string{"Cf-Access-Client-Secret": "hunter2", "Cf-Access-Client-Id": "laptop.access"}
	h, err := s.Add(Host{Name: "home", URL: "HTTPS://Sandpit.Example.com:443/"}, Credentials{Token: testToken, Headers: headers})
	if err != nil {
		t.Fatal(err)
	}
	if h.URL != "https://sandpit.example.com" || h.Headers != "host/home.headers" ||
		!slices.Equal(h.HeaderNames, []string{"Cf-Access-Client-Id", "Cf-Access-Client-Secret"}) {
		t.Errorf("Add = %+v", h)
	}
	data, err := os.ReadFile(s.Path())
	if err != nil || bytes.Contains(data, []byte("hunter2")) || bytes.Contains(data, []byte("laptop.access")) {
		t.Errorf("the hosts file has a value of a header, or %v:\n%s", err, data)
	}
	got, err := s.Get("home")
	if err != nil || !reflect.DeepEqual(got, h) {
		t.Errorf("Get = %+v, %v; want %+v", got, err, h)
	}
	if c, err := s.Credentials(got); err != nil || c.Token != testToken || !maps.Equal(c.Headers, headers) {
		t.Errorf("Credentials = %+v, %v", c, err)
	}
	if f, ok, err := s.Find("https://sandpit.example.com:443"); err != nil || !ok || f.Name != "home" {
		t.Errorf("Find = %+v, %v, %v", f, ok, err)
	}

	// Another content of the secret store gives an error with no value.
	for _, v := range []string{`{"Cf-Access-Client-Id":"hunter2"}`, `{"Cf-Access-Client-Id":hunter2}`} {
		if err := mem.Set("host", "home.headers", []byte(v)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Credentials(got); err == nil || !strings.Contains(err.Error(), "not valid") || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("Credentials with bad headers: %v", err)
		}
	}
	if _, err := s.Remove("home"); err != nil {
		t.Fatal(err)
	}
	if list, _ := mem.List(); len(list) != 0 {
		t.Errorf("the secret store keeps %v", list)
	}
	if _, err := s.Credentials(got); !errors.Is(err, ErrNoCredentials) {
		t.Errorf("Credentials after Remove: %v", err)
	}
}

// A failed write of the hosts file removes the credentials again.
func TestAddUndo(t *testing.T) {
	mem := secrets.NewMemory()
	dir := t.TempDir()
	// The hosts file is a folder, so the rename fails.
	path := filepath.Join(dir, "hosts.yaml")
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := New(path, func() (secrets.Store, error) { return mem, nil })
	if _, err := s.Add(Host{Name: "prod", URL: "https://server"}, Credentials{Token: testToken, Headers: map[string]string{"X-A": "1"}}); err == nil {
		t.Fatal("Add over a folder worked")
	}
	if list, _ := mem.List(); len(list) != 0 {
		t.Errorf("the secret store keeps %v", list)
	}
}

func TestCredentialsMissing(t *testing.T) {
	s, mem := newTestStore(t)
	h, err := s.Add(Host{Name: "prod", URL: "ssh://server"}, Credentials{Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Delete("host", "prod.token"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Credentials(h); !errors.Is(err, ErrNoCredentials) {
		t.Errorf("Credentials: %v", err)
	}
}

func TestSecretStoreError(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "hosts.yaml"), func() (secrets.Store, error) {
		return nil, errors.New("no keychain")
	})
	_, err := s.Add(Host{Name: "prod", URL: "ssh://server"}, Credentials{Token: testToken})
	if err == nil || !strings.Contains(err.Error(), "no keychain") {
		t.Errorf("Add: %v", err)
	}
	if hosts, _, _ := s.List(); len(hosts) != 0 {
		t.Errorf("List = %v", hosts)
	}
}

func TestParse(t *testing.T) {
	good := `version: 1
current: prod
hosts:
  - name: prod
    url: ssh://me@server
    token: host/prod.token
    token_id: abcdefghijklmnop
    token_name: laptop-prod
    scope: run
    added_at: 2026-12-14T10:00:00Z
  - name: edge
    url: tcp://10.0.0.5:7443
    tls: host/edge.tls
    added_at: 2026-12-14T10:00:00Z
  - name: home
    url: https://sandpit.example.com
    token: host/home.token
    headers: host/home.headers
    header_names: [Cf-Access-Client-Id, Cf-Access-Client-Secret]
    added_at: 2026-12-14T10:00:00Z
`
	f, err := Parse([]byte(good))
	if err != nil || f.Current != "prod" || len(f.Hosts) != 3 {
		t.Fatalf("Parse = %+v, %v", f, err)
	}
	if f, err := Parse(nil); err != nil || len(f.Hosts) != 0 || f.Version != FileVersion {
		t.Errorf("Parse of an empty file = %+v, %v", f, err)
	}
	for name, tc := range map[string]struct{ in, want string }{
		"version":      {"version: 2\nhosts: []\n", "version"},
		"unknown key":  {"version: 1\nhosts: []\nother: 1\n", "not valid"},
		"two docs":     {"version: 1\nhosts: []\n---\nversion: 1\n", "more than one"},
		"current":      {"version: 1\ncurrent: x\nhosts: []\n", "current"},
		"twice":        {"version: 1\nhosts:\n- {name: a, url: 'ssh://s', token: host/a.token}\n- {name: a, url: 'ssh://s', token: host/a.token}\n", "twice"},
		"ref":          {"version: 1\nhosts:\n- {name: a, url: 'ssh://s', token: host/b.token}\n", "reference"},
		"tls on ssh":   {"version: 1\nhosts:\n- {name: a, url: 'ssh://s', tls: host/a.tls}\n", "only a tcp://"},
		"no creds":     {"version: 1\nhosts:\n- {name: a, url: 'ssh://s'}\n", "no credentials"},
		"normal form":  {"version: 1\nhosts:\n- {name: a, url: 'ssh://S/', token: host/a.token}\n", "normal form"},
		"bad scope":    {"version: 1\nhosts:\n- {name: a, url: 'ssh://s', token: host/a.token, scope: root}\n", "scope"},
		"control char": {"version: 1\nhosts:\n- {name: a, url: 'ssh://s', token: host/a.token, token_name: \"a\\x1b[2J\"}\n", "token name"},
		"headers ref":  {"version: 1\nhosts:\n- {name: a, url: 'https://s', token: host/a.token, headers: host/b.headers, header_names: [X-A]}\n", "reference"},
		"no names":     {"version: 1\nhosts:\n- {name: a, url: 'https://s', token: host/a.token, headers: host/a.headers}\n", "names of headers"},
		"names only":   {"version: 1\nhosts:\n- {name: a, url: 'https://s', token: host/a.token, header_names: [X-A]}\n", "reference"},
		"name order":   {"version: 1\nhosts:\n- {name: a, url: 'https://s', token: host/a.token, headers: host/a.headers, header_names: [X-B, X-A]}\n", "in order"},
		"headers ssh":  {"version: 1\nhosts:\n- {name: a, url: 'ssh://s', token: host/a.token, headers: host/a.headers, header_names: [X-A]}\n", "only an https://"},
		"too large":    {strings.Repeat("#", MaxFileSize+1), "larger"},
	} {
		if _, err := Parse([]byte(tc.in)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Parse: %v, want %q", name, err, tc.want)
		}
	}
}

// Load gives a *FileError for a bad file, and no hosts for a missing file.
func TestLoad(t *testing.T) {
	s, _ := newTestStore(t)
	f, err := s.Load()
	if err != nil || len(f.Hosts) != 0 {
		t.Fatalf("Load of a missing file = %+v, %v", f, err)
	}
	if err := os.MkdirAll(filepath.Dir(s.Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(), []byte("version: 9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var fe *FileError
	if _, err := s.Load(); !errors.As(err, &fe) || fe.Path != s.Path() {
		t.Errorf("Load of a bad file: %v", err)
	}
}

func TestOpenPaths(t *testing.T) {
	p := paths.Paths{ConfigDir: filepath.Join("c", "sandpit")}
	s := Open(p)
	if s.Path() != p.HostsFile() || SecretsFile(p) != filepath.Join("c", "sandpit", "host-secrets.json") ||
		IndexFile(p) != filepath.Join("c", "sandpit", "host-secrets-index.json") {
		t.Errorf("paths: %s %s %s", s.Path(), SecretsFile(p), IndexFile(p))
	}
}

func TestNormalURL(t *testing.T) {
	for in, want := range map[string]string{
		"ssh://server":                 "ssh://server",
		"ssh://Me@Server:22/":          "ssh://Me@server:22",
		"ssh://me@server/run/s.sock":   "ssh://me@server/run/s.sock",
		"SSH://[2001:DB8::1]:2222":     "ssh://[2001:db8::1]:2222",
		"tcp://Host.Example:7443":      "tcp://host.example:7443",
		"tcp://host.example:7443/":     "tcp://host.example:7443",
		"  tcp://host.example:7443  ":  "tcp://host.example:7443",
		"ssh://me@server.example:2222": "ssh://me@server.example:2222",
		"HTTPS://Host.Example:443/":    "https://host.example",
		"https://host.example:8443":    "https://host.example:8443",
		"https://[2001:DB8::1]":        "https://[2001:db8::1]",
		"http://LOCALHOST:7780/":       "http://localhost:7780",
		"http://127.0.0.1:443":         "http://127.0.0.1:443",
	} {
		got, err := NormalURL(in)
		if err != nil || got != want {
			t.Errorf("NormalURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "server", "unix:///x", "http://x", "http://x:1", "http://0.0.0.0:1", "http://[::ffff:127.0.0.1]:1", "https://x/y", "https://me@x", "https://x?y", "ssh://", "ssh://:22", "ssh://x:", "ssh://x#f", "ssh://a b", "ssh://ü", "tcp://x"} {
		if _, err := NormalURL(in); err == nil {
			t.Errorf("NormalURL(%q) works", in)
		}
	}
}
