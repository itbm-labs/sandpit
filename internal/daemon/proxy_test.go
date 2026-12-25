package daemon

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
)

// setProxyEnv sets the proxy variables of the daemon environment for the
// test.
func setProxyEnv(t *testing.T, https, http string) {
	t.Helper()
	for _, k := range []string{"HTTPS_PROXY", "https_proxy"} {
		t.Setenv(k, https)
	}
	for _, k := range []string{"HTTP_PROXY", "http_proxy"} {
		t.Setenv(k, http)
	}
	for _, k := range []string{"NO_PROXY", "no_proxy", "ALL_PROXY", "all_proxy", "REQUEST_METHOD"} {
		t.Setenv(k, "")
	}
}

// The gateway connects through HTTP, HTTPS and SOCKS5 proxies. Another
// scheme of the settings is refused at start, as the settings file refuses
// it.
func TestUpstreamProxySchemes(t *testing.T) {
	setProxyEnv(t, "", "")
	for _, p := range []string{"socks4://proxy.corp:1080", "socks5h://user@proxy.corp:1080", "ftp://x"} {
		if _, err := parseProxyURL(p); err == nil {
			t.Errorf("parseProxyURL(%q): no error", p)
		}
		if _, err := upstreamProxy(func() config.Settings {
			return config.Settings{Network: config.Network{UpstreamProxy: p}}
		}, nil); err == nil {
			t.Errorf("upstreamProxy(%q): no error", p)
		}
	}
	for _, p := range []string{"http://proxy.corp:3128", "https://proxy.corp:3129", "socks5://proxy.corp:1080", "socks5h://user:pw@proxy.corp:1080"} {
		if _, err := parseProxyURL(p); err != nil {
			t.Errorf("parseProxyURL(%q): %v", p, err)
		}
	}
}

// A proxy in the environment of the daemon with a scheme that the gateway
// does not support is refused at start when the settings have no proxy. The error does not show the password.
func TestUpstreamProxyEnvironment(t *testing.T) {
	none := func() config.Settings { return config.Settings{} }
	for _, tc := range []struct{ https, http string }{
		{"socks4://user:hunter2@proxy.corp:1080", ""},
		{"", "socks4a://user:hunter2@proxy.corp:1080"},
		{"ftp://user:hunter2@proxy.corp", ""},
	} {
		setProxyEnv(t, tc.https, tc.http)
		_, err := upstreamProxy(none, nil)
		if err == nil {
			t.Errorf("%+v: no error", tc)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%+v: the error shows the password: %v", tc, err)
		}
	}
	// A good proxy, no proxy, and a proxy that the settings replace.
	setProxyEnv(t, "http://env-proxy:8080", "proxy.corp:3128")
	fn, err := upstreamProxy(none, nil)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("https://api.example.com/")
	if got, err := fn(u); err != nil || got == nil || got.Host != "env-proxy:8080" {
		t.Errorf("env proxy %v, %v", got, err)
	}
	setProxyEnv(t, "", "")
	if _, err := upstreamProxy(none, nil); err != nil {
		t.Errorf("no proxy: %v", err)
	}
	setProxyEnv(t, "socks4://proxy.corp:1080", "")
	if _, err := upstreamProxy(func() config.Settings {
		return config.Settings{Network: config.Network{UpstreamProxy: "http://corp:3128"}}
	}, nil); err != nil {
		t.Errorf("settings proxy with a bad environment: %v", err)
	}
}

// A loopback address is this computer, for example an MCP server. It gets no
// proxy, also with the proxy of the settings.
func TestUpstreamProxyLoopback(t *testing.T) {
	setProxyEnv(t, "", "")
	fn, err := upstreamProxy(func() config.Settings {
		return config.Settings{Network: config.Network{UpstreamProxy: "http://corp:3128"}}
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]bool{
		"http://127.0.0.1:3000/mcp":          false,
		"https://127.8.9.10:3000":            false,
		"http://[::1]:3000/":                 false,
		"http://[::ffff:127.0.0.1]:3000/":    false,
		"http://10.1.2.3:3000/":              true,
		"https://api.example.com:443":        true,
		"https://127.0.0.1.example.com:443/": true,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := fn(u); err != nil || (got != nil) != want {
			t.Errorf("%s: proxy %v, %v, want a proxy: %v", raw, got, err, want)
		}
	}
}

// A daemon with a SOCKS4 proxy in settings.yaml does not start.
func TestBadProxySettingsStopStart(t *testing.T) {
	useFileSecrets(t)
	setProxyEnv(t, "", "")
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.SettingsFile(), []byte("network:\n  upstream_proxy: socks4://proxy.corp:1080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Run(context.Background(), Options{Paths: p})
	if err == nil || !strings.Contains(err.Error(), "upstream_proxy") {
		t.Errorf("err %v", err)
	}
}

// TestRegistryTransport checks the proxy of the pulls of templates: the proxy
// of the settings, but not for a loopback registry and the hosts of NO_PROXY.
func TestRegistryTransport(t *testing.T) {
	setProxyEnv(t, "http://env-proxy:8080", "")
	t.Setenv("NO_PROXY", "registry.corp")
	var s config.Settings
	settings := func() config.Settings { return s }
	proxy, err := upstreamProxy(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	tr := registryTransport(settings, proxy, roots).(*http.Transport)
	if tr.TLSClientConfig.RootCAs != roots {
		t.Error("the transport does not use the roots of the gateway")
	}
	check := func(want string, urls ...string) {
		t.Helper()
		for _, x := range urls {
			r, err := http.NewRequest(http.MethodGet, x, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if u, err := tr.Proxy(r); err != nil {
				t.Errorf("%s: %v", x, err)
			} else if u != nil {
				got = u.String()
			}
			if got != want {
				t.Errorf("%s: proxy %q, want %q", x, got, want)
			}
		}
	}
	check("http://env-proxy:8080", "https://index.docker.io/v2/")
	// A change of the settings applies to the next request.
	s.Network.UpstreamProxy = "http://user:pw@proxy.corp:3128"
	check("http://user:pw@proxy.corp:3128", "https://index.docker.io/v2/", "http://registry.example.com/v2/")
	s.Network.NoProxy = []string{"registry.example.com"}
	check("", "http://registry.example.com/v2/")
	check("", "http://localhost:5000/v2/", "http://127.0.0.1:5000/v2/", "https://registry.corp/v2/")
}
