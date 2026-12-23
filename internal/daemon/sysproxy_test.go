package daemon

import (
	"net/url"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
)

// The proxy of the system settings applies only when the settings and the
// environment of the daemon have no proxy.
func TestUpstreamProxySystemHook(t *testing.T) {
	sysProxy, _ := url.Parse("http://system-proxy.corp:8080")
	old := systemProxy
	systemProxy = func() func(*url.URL) (*url.URL, error) {
		return func(*url.URL) (*url.URL, error) { return sysProxy, nil }
	}
	t.Cleanup(func() { systemProxy = old })
	target, _ := url.Parse("https://api.example.com/")
	proxyOf := func(settingsProxy string) string {
		t.Helper()
		fn, err := upstreamProxy(func() config.Settings {
			return config.Settings{Network: config.Network{UpstreamProxy: settingsProxy}}
		})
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
	if got := proxyOf(""); got != sysProxy.String() {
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

	// With no system proxy, the daemon connects directly.
	systemProxy = upstreamProxyOS
	setProxyEnv(t, "", "")
	if got := proxyOf(""); got != "" {
		t.Errorf("no proxy anywhere: proxy %q", got)
	}
}
