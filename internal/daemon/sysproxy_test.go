package daemon

import (
	"net/url"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
)

// The proxy of the system settings applies only when the settings and the
// environment of the daemon have no proxy.
func TestUpstreamProxySystemHook(t *testing.T) {
	const system = "http://system-proxy.corp:8080"
	sys := &sysProxyCache{read: func() sysProxy { return sysProxy{proxy: parseWinProxy("system-proxy.corp:8080", "")} }}
	var noProxy []string
	target, _ := url.Parse("https://api.example.com/")
	proxyOf := func(settingsProxy string) string {
		t.Helper()
		fn, err := upstreamProxy(func() config.Settings {
			return config.Settings{Network: config.Network{UpstreamProxy: settingsProxy, NoProxy: noProxy}}
		}, sys)
		if err != nil {
			t.Fatal(err)
		}
		u, err := fn(target)
		if err != nil {
			t.Fatal(err)
		}
		if u == nil {
			return ""
		}
		return u.String()
	}

	setProxyEnv(t, "", "")
	if got := proxyOf(""); got != system {
		t.Errorf("no settings and no variables: proxy %q, want the system proxy", got)
	}
	if got := proxyOf("http://settings-proxy.corp:3128"); got != "http://settings-proxy.corp:3128" {
		t.Errorf("with settings: proxy %q", got)
	}
	setProxyEnv(t, "http://env-proxy.corp:3128", "")
	if got := proxyOf(""); got != "http://env-proxy.corp:3128" {
		t.Errorf("with HTTPS_PROXY: proxy %q", got)
	}
	setProxyEnv(t, "", "http://env-proxy.corp:3128")
	if got := proxyOf(""); got != "" {
		t.Errorf("with only HTTP_PROXY, an HTTPS request: proxy %q, want none", got)
	}

	// network.no_proxy applies to the proxy of each source.
	noProxy = []string{"example.com"}
	setProxyEnv(t, "http://env-proxy.corp:3128", "")
	for _, p := range []string{"", "http://settings-proxy.corp:3128"} {
		if got := proxyOf(p); got != "" {
			t.Errorf("a host of no_proxy with the settings %q: proxy %q", p, got)
		}
	}
	setProxyEnv(t, "", "")
	if got := proxyOf(""); got != "" {
		t.Errorf("a host of no_proxy with the system proxy: %q", got)
	}
	noProxy = []string{"other.example.com", "10.0.0.0/8"}
	if got := proxyOf(""); got != system {
		t.Errorf("a host that no_proxy does not have: %q", got)
	}

	// With no system proxy, the daemon connects directly.
	sys = nil
	setProxyEnv(t, "", "")
	if got := proxyOf(""); got != "" {
		t.Errorf("no proxy anywhere: proxy %q", got)
	}
}
