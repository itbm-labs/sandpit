package daemon

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
)

// The remote socket, the TLS listener, the HTTP listener and the driver
// plug-ins are restart keys. The keys of the MCP gateway, the event sinks, the rate limits and
// the credential helpers apply with no restart.
func TestChangedRestartKeysRemoteAndPlugins(t *testing.T) {
	off, on := false, true
	sum := strings.Repeat("ab", 32)
	a := config.Defaults()
	a.Remote.TLS = config.RemoteTLS{Listen: "127.0.0.1:7443", Names: []string{"build.example.com"}}
	a.Drivers.Plugins = []config.DriverPlugin{{Name: "fc", Path: "/opt/fc", SHA256: sum, Args: []string{"-v"}}}

	for _, tc := range []struct {
		name   string
		change func(*config.Settings)
		want   []string
	}{
		{"nothing", func(*config.Settings) {}, nil},
		{"ssh on is the default", func(s *config.Settings) { s.Remote.SSH = &on }, nil},
		{"ssh off", func(s *config.Settings) { s.Remote.SSH = &off }, []string{"remote.ssh"}},
		{"listen", func(s *config.Settings) { s.Remote.TLS.Listen = "0.0.0.0:7443" }, []string{"remote.tls"}},
		{"no listener", func(s *config.Settings) { s.Remote.TLS.Listen = "" }, []string{"remote.tls"}},
		{"names", func(s *config.Settings) { s.Remote.TLS.Names = append(s.Remote.TLS.Names, "192.0.2.1") }, []string{"remote.tls"}},
		{"own certificate", func(s *config.Settings) {
			s.Remote.TLS.CertFile, s.Remote.TLS.KeyFile = "/etc/sandpit/server.pem", "/etc/sandpit/server.key"
		}, []string{"remote.tls"}},
		{"own client CA", func(s *config.Settings) { s.Remote.TLS.ClientCAFile = "/etc/sandpit/clients.pem" }, []string{"remote.tls"}},
		{"HTTP listen", func(s *config.Settings) { s.Remote.HTTP.Listen = "127.0.0.1:7780" }, []string{"remote.http"}},
		{"plug-in digest", func(s *config.Settings) { s.Drivers.Plugins[0].SHA256 = strings.Repeat("cd", 32) }, []string{"drivers.plugins"}},
		{"plug-in arguments", func(s *config.Settings) { s.Drivers.Plugins[0].Args = nil }, []string{"drivers.plugins"}},
		{"no plug-ins", func(s *config.Settings) { s.Drivers.Plugins = nil }, []string{"drivers.plugins"}},
		{"all", func(s *config.Settings) {
			s.DecisionHooks = []config.DecisionHook{{Exec: "/bin/true"}}
			s.Network.UpstreamCAFile = "/etc/ssl/company.pem"
			s.Remote.SSH = &off
			s.Remote.TLS = config.RemoteTLS{}
			s.Remote.HTTP.Listen = "127.0.0.1:7780"
			s.Drivers.Plugins = append(s.Drivers.Plugins, config.DriverPlugin{Name: "b", Path: "/b", SHA256: sum})
		}, []string{"decision_hooks", "network.upstream_ca_file", "remote.ssh", "remote.tls", "remote.http", "drivers.plugins"}},
		{"live keys", func(s *config.Settings) {
			s.MCP.Gateway = &off
			s.MCP.CallTimeout = config.Duration(5 * time.Minute)
			s.MCP.Helper.Resources.CPUs = 4
			s.EventSinks = []config.EventSink{{Name: "a", Type: config.SinkJSONL, Path: "/a"}}
			s.Credentials.RateLimits = map[string]config.RateLimit{"*": {N: 1, Per: time.Second}}
			s.CredentialHelpers.PassEnv = []string{"VAULT_ADDR"}
			s.CredentialHelpers.Timeout = config.Duration(time.Minute)
		}, nil},
	} {
		b := a
		// Copy the slices, so that a change does not reach a.
		b.Remote.TLS.Names = slices.Clone(a.Remote.TLS.Names)
		b.Drivers.Plugins = slices.Clone(a.Drivers.Plugins)
		tc.change(&b)
		if got := changedRestartKeys(a, b); !slices.Equal(got, tc.want) {
			t.Errorf("%s: keys %v, want %v", tc.name, got, tc.want)
		}
		if got := changedRestartKeys(b, a); !slices.Equal(got, tc.want) {
			t.Errorf("%s, back: keys %v, want %v", tc.name, got, tc.want)
		}
	}

	// A nil and an empty list are the same.
	c, d := config.Defaults(), config.Defaults()
	d.Remote.TLS.Names = []string{}
	d.Drivers.Plugins = []config.DriverPlugin{}
	if got := changedRestartKeys(c, d); len(got) != 0 {
		t.Errorf("empty lists: keys %v", got)
	}
}

// "sandpit settings" tells for each key when a change applies. The keys
// that need a restart are the same as the keys of a reload.
func TestRestartKeysOfSettingsCommand(t *testing.T) {
	restart := func(name string) bool {
		return slices.ContainsFunc(restartKeys, func(k struct {
			key  string
			same func(a, b config.Settings) bool
		}) bool {
			return name == k.key || strings.HasPrefix(name, k.key+".")
		})
	}
	for _, k := range config.Keys() {
		if got := k.Applies == config.AppliesRestart; got != restart(k.Name) {
			t.Errorf("%s applies %s, but restartKeys says %v", k.Name, k.Applies, restart(k.Name))
		}
	}
}
