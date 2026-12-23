package daemon

import (
	"context"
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

// The gateway connects only through HTTP and HTTPS proxies. A SOCKS proxy
// of the settings is refused at start, as the settings file refuses it.
func TestUpstreamProxySOCKSRefused(t *testing.T) {
	setProxyEnv(t, "", "")
	for _, p := range []string{"socks5://proxy.corp:1080", "socks5h://proxy.corp:1080", "ftp://x"} {
		if _, err := parseProxyURL(p); err == nil {
			t.Errorf("parseProxyURL(%q): no error", p)
		}
		if _, err := upstreamProxy(func() config.Settings {
			return config.Settings{Network: config.Network{UpstreamProxy: p}}
		}); err == nil {
			t.Errorf("upstreamProxy(%q): no error", p)
		}
	}
	for _, p := range []string{"http://proxy.corp:3128", "https://proxy.corp:3129"} {
		if _, err := parseProxyURL(p); err != nil {
			t.Errorf("parseProxyURL(%q): %v", p, err)
		}
	}
}

// A SOCKS proxy in the environment of the daemon is refused at start when
// the settings have no proxy. The error does not show the password.
func TestUpstreamProxyEnvironment(t *testing.T) {
	none := func() config.Settings { return config.Settings{} }
	for _, tc := range []struct{ https, http string }{
		{"socks5://user:hunter2@proxy.corp:1080", ""},
		{"", "socks5h://user:hunter2@proxy.corp:1080"},
		{"ftp://user:hunter2@proxy.corp", ""},
	} {
		setProxyEnv(t, tc.https, tc.http)
		_, err := upstreamProxy(none)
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
	fn, err := upstreamProxy(none)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("https://api.example.com/")
	if got, err := fn(u); err != nil || got == nil || got.Host != "env-proxy:8080" {
		t.Errorf("env proxy %v, %v", got, err)
	}
	setProxyEnv(t, "", "")
	if _, err := upstreamProxy(none); err != nil {
		t.Errorf("no proxy: %v", err)
	}
	setProxyEnv(t, "socks5://proxy.corp:1080", "")
	if _, err := upstreamProxy(func() config.Settings {
		return config.Settings{Network: config.Network{UpstreamProxy: "http://corp:3128"}}
	}); err != nil {
		t.Errorf("settings proxy with a SOCKS environment: %v", err)
	}
}

// A daemon with a SOCKS proxy in settings.yaml does not start.
func TestBadProxySettingsStopStart(t *testing.T) {
	useFileSecrets(t)
	setProxyEnv(t, "", "")
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.SettingsFile(), []byte("network:\n  upstream_proxy: socks5://proxy.corp:1080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Run(context.Background(), Options{Paths: p})
	if err == nil || !strings.Contains(err.Error(), "upstream_proxy") {
		t.Errorf("err %v", err)
	}
}
