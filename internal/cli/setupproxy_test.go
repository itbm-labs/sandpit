package cli

import (
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// proxyHost is a computer with a shell that has a proxy, and a daemon with
// the settings file of the harness.
func proxyHost(t *testing.T, env map[string]string) *setupHost {
	t.Helper()
	s := newSetupHost(t)
	for k, v := range env {
		s.env[k] = v
	}
	s.daemon = func(srv *clienttest.Server) { srv.Settings.File = s.paths.SettingsFile() }
	return s
}

// network returns the proxy settings of the file.
func (s *setupHost) network() config.Network {
	s.t.Helper()
	v, err := config.Load(s.paths.SettingsFile())
	if err != nil {
		s.t.Fatal(err)
	}
	return v.Network
}

func TestSetupProxy(t *testing.T) {
	const skip = "linger,preset,credentials,agent,completion,updates,test"
	certs := filepath.Join(t.TempDir(), "corp ca.pem")
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	if err := os.WriteFile(certs, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("yes", func(t *testing.T) {
		s := proxyHost(t, map[string]string{"HTTPS_PROXY": "http://jo:pa55word@proxy.corp:3128", certsEnv: certs})
		s.answers("", "")
		s.mustRun(0, "setup", "--skip", skip)
		s.has("A service does not get the variables of your shell. Write the proxy http://[hidden]@proxy.corp:3128 (HTTPS_PROXY) and the certificates in "+certs+" (SSL_CERT_FILE) to the settings of the daemon?",
			"The settings file then has the password of the proxy. [Y/n]", "ok    proxy: the daemon uses the proxy http://[hidden]@proxy.corp:3128 (HTTPS_PROXY)", "ok    sandboxes:")
		s.hasNot("pa55word")
		if n := s.network(); n.UpstreamProxy != "http://jo:pa55word@proxy.corp:3128" || n.UpstreamCAFile != certs {
			t.Errorf("settings: %+v", n)
		}
		// The certificates apply at the start of the daemon.
		if got := strings.Join(s.svc.calls, ","); got != "install,start,stop,start" {
			t.Errorf("service calls %q", got)
		}
		// A second setup asks nothing.
		s.answers()
		s.mustRun(0, "setup", "--skip", skip)
		s.has("ok    proxy: the daemon uses http://[hidden]@proxy.corp:3128")
		s.hasNot("pa55word", "[Y/n]")
	})
	t.Run("no", func(t *testing.T) {
		s := proxyHost(t, map[string]string{"http_proxy": "proxy.corp:3128", certsEnv: certs})
		s.answers("", "n")
		s.mustRun(0, "setup", "--skip", skip)
		s.has("todo  proxy: your shell uses the proxy http://proxy.corp:3128 (http_proxy) and the certificates in ",
			"proxy: Run: sandpit settings set network.upstream_proxy http://proxy.corp:3128 && sandpit settings set network.upstream_ca_file "+shellQuoted(certs)+" && sandpit daemon restart")
		if n := s.network(); !reflect.DeepEqual(n, config.Network{}) {
			t.Errorf("settings: %+v", n)
		}
	})
	t.Run("in a script", func(t *testing.T) {
		s := proxyHost(t, map[string]string{"HTTPS_PROXY": "http://jo:pa55word@proxy.corp:3128", certsEnv: "/no/such/file"})
		s.mustRun(0, "setup", "--no-input", "--skip", skip)
		s.has("proxy: Run: printenv HTTPS_PROXY | sandpit settings set network.upstream_proxy --value-stdin\n")
		s.hasNot("pa55word", "/no/such/file")
		s.mustRun(0, "setup", "--yes", "--skip", skip)
		s.has("ok    proxy: the daemon uses the proxy http://[hidden]@proxy.corp:3128 (HTTPS_PROXY)")
		if n := s.network(); n.UpstreamProxy != "http://jo:pa55word@proxy.corp:3128" || n.UpstreamCAFile != "" {
			t.Errorf("settings: %+v", n)
		}
	})
	t.Run("a proxy that the daemon cannot use", func(t *testing.T) {
		s := proxyHost(t, map[string]string{"HTTPS_PROXY": "socks4://jo:pa55word@proxy.corp:1080"})
		s.mustRun(0, "setup", "--yes", "--skip", skip)
		s.has("todo  proxy: the daemon cannot use the proxy of your shell (HTTPS_PROXY)", "proxy: Set such a proxy: sandpit settings set network.upstream_proxy http://HOST:PORT")
		s.hasNot("pa55word")
	})
	t.Run("the daemon has a proxy", func(t *testing.T) {
		s := proxyHost(t, map[string]string{"HTTPS_PROXY": "http://proxy.corp:3128"})
		s.daemon = func(srv *clienttest.Server) {
			srv.EditSettings = func(l *api.SettingsList) {
				for i, x := range l.Settings {
					if x.Key == proxyKey {
						const v = "http://other.corp:3128"
						l.Settings[i].Value, l.Settings[i].Text, l.Settings[i].Summary = v, v, v
						l.Settings[i].Source = api.SettingSourceEnvironment
					}
				}
			}
		}
		s.mustRun(0, "setup", "--yes", "--skip", skip)
		s.has("ok    proxy: the daemon uses http://other.corp:3128")
		s.mustRun(0, "setup", "--yes", "--skip", skip+",proxy")
		s.hasNot("proxy:")
	})
	t.Run("the pull fails", func(t *testing.T) {
		s := proxyHost(t, map[string]string{"HTTPS_PROXY": "http://proxy.corp:3128", certsEnv: certs})
		msg := "cannot pull the template alpine:3.22: Get \"https://index.docker.io/v2/\": dial tcp: lookup index.docker.io: no such host"
		next := s.daemon
		s.daemon = func(srv *clienttest.Server) {
			next(srv)
			srv.FailCreate = &api.Error{Code: "unavailable", Message: msg, Hint: ptr("Check the reference")}
		}
		args := []string{"setup", "--no-input", "--skip", "linger,preset,credentials,agent,completion,updates,proxy"}
		if code := s.run(args...); code != 1 {
			t.Errorf("exit %d", code)
		}
		s.has("fail  test: ", "test: The daemon does not know the proxy http://proxy.corp:3128 (HTTPS_PROXY) of your shell. Run: sandpit settings set network.upstream_proxy http://proxy.corp:3128. Then run: sandpit setup")
		// With the proxy, its certificates are missing.
		s.mustRun(0, "settings", "set", proxyKey, "http://proxy.corp:3128")
		s.svc.srv.Lock()
		s.svc.srv.FailCreate.Message = "cannot pull the template alpine:3.22: tls: failed to verify certificate: x509: certificate signed by unknown authority"
		s.svc.srv.Unlock()
		if code := s.run(args...); code != 1 {
			t.Errorf("exit %d", code)
		}
		s.has("test: The daemon does not know the certificates in " + certs + " (SSL_CERT_FILE) of your shell.")
		// Another error keeps its hint.
		s.svc.srv.Lock()
		s.svc.srv.FailCreate.Message = "cannot pull the template alpine:3.22: 500"
		s.svc.srv.Unlock()
		if code := s.run(args...); code != 1 {
			t.Errorf("exit %d", code)
		}
		s.has("test: Check the reference")
	})
}

// TestSetupSettingsError checks that setup does not say "Ready" for a
// settings file with an error, also when a daemon runs with its old settings.
func TestSetupSettingsError(t *testing.T) {
	s := proxyHost(t, nil)
	s.mustRun(0, "setup", "--no-input")
	s.writeSettingsFile("backend: nope\n")
	calls := len(s.svc.calls)
	for _, args := range [][]string{{"setup", "--no-input"}, {"setup", "--no-input", "--skip", "host"}} {
		if code := s.run(args...); code != 1 || s.out() != "sandpit setup\n" {
			t.Errorf("%q: exit %d, %q", args, code, s.out())
		}
		s.has("fail  settings: the settings file has an error: ", "settings: Correct the file with: sandpit settings edit.", "Then run: sandpit setup", "After you correct the problems, run:")
		s.hasNot("ok  ", "Ready")
	}
	if got := s.svc.calls[calls:]; len(got) != 0 {
		t.Errorf("service calls %q", got)
	}
}

func TestDoctorProxy(t *testing.T) {
	h := newHarness(t)
	h.srv.Settings.File = h.paths.SettingsFile()
	h.env["HTTPS_PROXY"] = "http://jo:pa55word@proxy.corp:3128"
	h.run("doctor")
	if !strings.Contains(h.out(), "your shell uses a proxy (HTTPS_PROXY), and the daemon does not know it") || strings.Contains(h.out()+h.errs(), "corp") {
		t.Errorf("doctor: %s", h.out())
	}
	h.writeSettingsFile("network:\n  upstream_proxy: http://proxy.corp:3128\n")
	h.run("doctor")
	if strings.Contains(h.out(), "your shell uses a proxy") || !strings.Contains(h.out(), "the daemon uses http://proxy.corp:3128 from network.upstream_proxy") {
		t.Errorf("doctor: %s", h.out())
	}
	// A bug report does not have the host of the proxy.
	h.writeSettingsFile("network:\n  upstream_proxy: socks5h://jo:pa55word@proxy.corp:1080\n  no_proxy: [intranet.corp]\n")
	h.run("doctor", "--format", "markdown")
	if out := h.out() + h.errs(); strings.Contains(out, "corp") || strings.Contains(out, "pa55") || !strings.Contains(out, "no proxy for the hosts of network.no_proxy") {
		t.Errorf("doctor --format markdown: %s", out)
	}
}
