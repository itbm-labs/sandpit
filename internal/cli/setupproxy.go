package cli

import (
	"context"
	"crypto/x509"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/scrub"
	"github.com/itbm-labs/sandpit/internal/settings"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file finds a company proxy that the shell of the user knows and the
// daemon does not. A service of the user gets no variables of a shell, so
// without this step each pull and each connection of a sandbox fails.

// The settings of the proxy, and the variable of the certificates.
const (
	proxyKey  = "network.upstream_proxy"
	proxyCA   = "network.upstream_ca_file"
	certsEnv  = "SSL_CERT_FILE"
	maxCAFile = 4 << 20 // as the daemon
)

// proxyGap is what the shell knows about a proxy, and what the daemon does
// not have.
type proxyGap struct {
	// name is the variable of the shell with the proxy, or empty when the
	// shell has no proxy.
	name string
	// url is the proxy for network.upstream_proxy, or empty when the daemon
	// has a proxy. It can have a password.
	url string
	// ca is the file for network.upstream_ca_file, or empty when the shell
	// has none or the daemon has one.
	ca string
	// daemon is the proxy that the daemon has.
	daemon string
}

// proxyGap compares the proxy of the shell with the one of the daemon c. ok
// is false when it cannot tell, for example with an older daemon.
func (a *app) proxyGap(ctx context.Context, c *client.Client) (g proxyGap, ok bool) {
	name, value := settings.EnvProxy(a.d.Getenv)
	ca := a.d.Getenv(certsEnv)
	if name == "" && ca == "" {
		return g, false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := c.Settings(ctx)
	if err != nil {
		return g, false
	}
	proxy, err := settings.Find(list.Settings, proxyKey)
	if err != nil {
		return g, false
	}
	certs, err := settings.Find(list.Settings, proxyCA)
	if err != nil {
		return g, false
	}
	g.name, g.daemon = name, proxy.Summary
	if name != "" && proxy.Text == "" {
		if g.url = value; !strings.Contains(value, "://") {
			g.url = "http://" + value // as Go and curl read it
		}
	}
	if certs.Text == "" && certsFile(ca) {
		g.ca = ca
	}
	return g, true
}

// certsFile tells if the daemon can use the file p for
// network.upstream_ca_file. The daemon does not start with a bad file.
func certsFile(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	data, err := readSmallFile(p, maxCAFile)
	return err == nil && x509.NewCertPool().AppendCertsFromPEM(data)
}

// change is the change of the settings that closes the gap.
func (g proxyGap) change() api.SettingsChange {
	var set []api.SettingValue
	if g.url != "" {
		set = append(set, api.SettingValue{Key: proxyKey, Values: []string{g.url}})
	}
	if g.ca != "" {
		set = append(set, api.SettingValue{Key: proxyCA, Values: []string{g.ca}})
	}
	return api.SettingsChange{Set: &set}
}

// what names the values of the change, with no password.
func (g proxyGap) what() string {
	var parts []string
	if g.url != "" {
		parts = append(parts, "the proxy "+scrub.Endpoint(g.url)+" ("+g.name+")")
	}
	if g.ca != "" {
		parts = append(parts, "the certificates in "+g.ca+" ("+certsEnv+")")
	}
	return strings.Join(parts, " and ")
}

// byHand returns the command that makes the change. The password of a proxy
// is not in it.
func (g proxyGap) byHand() string {
	var out []string
	switch {
	case g.url == "":
	case g.url == scrub.Endpoint(g.url):
		out = append(out, shellquote.Command("sandpit", "settings", "set", proxyKey, g.url))
	default:
		out = append(out, "printenv "+g.name+" | sandpit settings set "+proxyKey+" --value-stdin")
	}
	if g.ca != "" {
		out = append(out, shellquote.Command("sandpit", "settings", "set", proxyCA, g.ca), "sandpit daemon restart")
	}
	return strings.Join(out, " && ")
}

// proxy gives the daemon the proxy of the shell.
func (s *setupRun) proxy(ctx context.Context) error {
	g, ok := s.a.proxyGap(ctx, s.c)
	if !ok || g.name == "" {
		return nil
	}
	if g.url != "" {
		if _, err := config.ParseUpstreamProxy(g.url); err != nil {
			s.say(stepTodo, stepProxy, "the daemon cannot use the proxy of your shell ("+g.name+"): it supports only http://, https:// and socks5h:// proxies",
				"Set such a proxy: sandpit settings set "+proxyKey+" http://HOST:PORT")
			return nil
		}
	}
	if g.url == "" && g.ca == "" {
		s.say(stepOK, stepProxy, "the daemon uses "+g.daemon, "")
		return nil
	}
	q := "A service does not get the variables of your shell. Write " + g.what() + " to the settings of the daemon?"
	if g.url != "" && g.url != scrub.Endpoint(g.url) {
		q += " The settings file then has the password of the proxy."
	}
	yes, err := s.choose(ctx, q, true, false)
	if err != nil {
		return err
	}
	if !yes {
		s.say(stepTodo, stepProxy, "your shell uses "+g.what()+", and the daemon does not", "Run: "+g.byHand())
		return nil
	}
	f, err := s.a.localSettings(ctx, s.c)
	if err != nil {
		return err
	}
	if _, err := s.a.writeSettings(ctx, f, g.change()); err != nil {
		return err
	}
	if g.ca != "" {
		s.restart = true // The key applies at the start of the daemon.
		if err := s.restartDaemon(ctx); err != nil {
			return err
		}
	}
	s.say(stepOK, stepProxy, "the daemon uses "+g.what(), "")
	return nil
}

// proxyHint returns the hint for a pull of the test sandbox that failed with
// the message msg, or "" when the proxy is not the cause.
func (s *setupRun) proxyHint(ctx context.Context, msg string) string {
	if !strings.Contains(msg, "cannot pull the template") {
		return ""
	}
	g, ok := s.a.proxyGap(ctx, s.c)
	if !strings.Contains(msg, "certificate") {
		g.ca = ""
	}
	if !ok || g.url == "" && g.ca == "" {
		return ""
	}
	return "The daemon does not know " + g.what() + " of your shell. Run: " + g.byHand() + ". Then run: sandpit setup"
}

// checkProxy names the proxy that the daemon uses, and tells when the shell
// has a proxy and the daemon has none, or when the system has only a proxy
// script. A report of doctor hides the host of the proxy (scrubber).
func (a *app) checkProxy(ctx context.Context, cl *client.Client) []check {
	if g, ok := a.proxyGap(ctx, cl); ok && g.url != "" {
		return []check{{Name: "proxy", Status: checkWarn,
			Message: "your shell uses a proxy (" + g.name + "), and the daemon does not know it",
			Hint:    "Run sandpit setup, or give the daemon the proxy: sandpit settings set " + proxyKey + " URL"}}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list, err := cl.Settings(ctx)
	if err != nil {
		return nil // An older daemon.
	}
	x, err := settings.Find(list.Settings, proxyKey)
	if err != nil {
		return nil
	}
	if x.Text == "" {
		if x.Note == nil {
			return nil
		}
		// Only a proxy script gives an empty value a note.
		return []check{{Name: "proxy", Status: checkWarn, Message: "the daemon uses no proxy, but the operating system has a proxy script (PAC), which the daemon does not run",
			Hint: "When your network needs a proxy, give the daemon its address: sandpit settings set " + proxyKey + " http://HOST:PORT"}}
	}
	proxy := scrub.Endpoint(x.Text)
	a.proxyHost = endpointHost(proxy)
	c := check{Name: "proxy", Status: checkOK, Message: "the daemon uses " + proxy}
	switch x.Source {
	case api.SettingSourceEnvironment:
		c.Message += " from its environment"
	case api.SettingSourceSystem:
		c.Message += " from the settings of the operating system"
	default:
		c.Message += " from " + proxyKey
	}
	if no, err := settings.Find(list.Settings, "network.no_proxy"); err == nil && no.Text != "" {
		c.Message += ", and no proxy for the hosts of network.no_proxy"
	}
	return []check{c}
}

// endpointHost returns the host of a proxy with a scheme or with none, or
// "".
func endpointHost(s string) string {
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
