package cli

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file selects the daemon of the CLI: the local daemon, a socket, the
// URL of a remote daemon (client.IsRemoteHost), or a saved host (sandpit
// host). It also gives the credentials of a remote host to the SDK.

// target is the daemon that the CLI talks to.
type target struct {
	// host is the host value for client.New: "" for the local daemon.
	host string
	// name is the name of the saved host, or "".
	name string
	// opts are the options of the credentials and of the environment.
	opts []client.Option
}

// hostStore returns the store of the saved hosts.
func (a *app) hostStore() (*hostcreds.Store, error) {
	if a.hosts != nil {
		return a.hosts, nil
	}
	p, err := a.d.Paths()
	if err != nil {
		return nil, err
	}
	if a.d.HostSecrets == nil {
		a.hosts = hostcreds.Open(p)
	} else {
		a.hosts = hostcreds.New(p.HostsFile(), func() (secrets.Store, error) { return a.d.HostSecrets(p) })
	}
	return a.hosts, nil
}

// isHostName tells if a --host value is the name of a saved host, not a
// URL or a socket path.
func isHostName(v string) bool {
	return v != "" && !strings.ContainsAny(v, `:/\`)
}

// target finds the daemon: --host, then SANDPIT_HOST, then the current
// host of "sandpit host use". The name "local" is the local daemon. A name
// is a saved host; the CLI reads its credentials from the keychain. For the
// URL of a remote daemon, the CLI uses the credentials of a saved host with
// the same URL. The variables SANDPIT_TOKEN, SANDPIT_TLS_BUNDLE,
// SANDPIT_HEADERS and SANDPIT_SSH_COMMAND come last, so they replace the
// saved credentials.
// When the variables replace all the saved credentials of the host, the
// CLI does not read them (see envReplacesSaved).
func (a *app) target() (target, error) {
	v, from := strings.TrimSpace(a.host), "--host"
	if v == "" {
		v, from = strings.TrimSpace(a.d.Getenv(client.EnvHost)), client.EnvHost
	}
	if v == "" {
		cur, err := a.currentHost()
		if err != nil {
			return target{}, err
		}
		v, from = cur, "sandpit host use"
	}
	var t target
	switch {
	case v == "" || v == hostcreds.Local:
	case isHostName(v):
		hs, err := a.hostStore()
		if err != nil {
			return target{}, err
		}
		h, err := hs.Get(v)
		if errors.Is(err, hostcreds.ErrNotFound) {
			return target{}, &sandpitError{
				msg:  fmt.Sprintf("no saved host has the name %q (from %s)", v, from),
				hint: "List the saved hosts with: sandpit host ls. Save a host with: sandpit host add NAME URL",
			}
		}
		if err != nil {
			return target{}, hostsFileError(err)
		}
		t = target{host: h.URL, name: h.Name}
		if !a.envReplacesSaved(h.URL, h.Headers != "") {
			if t.opts, err = a.credentialOptions(hs, h); err != nil {
				return target{}, err
			}
		}
	default:
		t.host = v
		if hs, err := a.hostStore(); err == nil && client.IsRemoteHost(v) && !a.envReplacesSaved(v, true) {
			h, ok, err := hs.Find(v)
			if err != nil {
				return target{}, hostsFileError(err)
			}
			if ok {
				t.name = h.Name
			}
			if ok && !a.envReplacesSaved(h.URL, h.Headers != "") {
				if t.opts, err = a.credentialOptions(hs, h); err != nil {
					return target{}, err
				}
			}
		}
	}
	t.opts = append(t.opts, client.OptionsFromEnv(a.d.Getenv)...)
	return t, nil
}

// envReplacesSaved tells if the variables replace all the saved
// credentials of a remote host with the URL u. For a tcp:// host,
// SANDPIT_TLS_BUNDLE replaces the saved bundle and its token, so that the
// token of a saved bundle never goes with the certificate of another
// bundle. For the other hosts, SANDPIT_TOKEN replaces the saved token, and
// SANDPIT_TLS_BUNDLE does not apply. An https:// or an http:// host with
// saved headers (headers) needs SANDPIT_HEADERS too. In these cases, the
// CLI does not open the keychain.
func (a *app) envReplacesSaved(u string, headers bool) bool {
	if strings.HasPrefix(strings.TrimSpace(u), "tcp://") {
		return a.d.Getenv(client.EnvTLSBundle) != ""
	}
	if headers && isHTTPHost(u) && strings.TrimSpace(a.d.Getenv(client.EnvHeaders)) == "" {
		return false
	}
	return strings.TrimSpace(a.d.Getenv(client.EnvToken)) != ""
}

// isHTTPHost tells if a host value is an https:// or an http:// URL: the
// HTTP listener of a daemon, which can have a server in front of it.
func isHTTPHost(u string) bool {
	u = strings.TrimSpace(u)
	return strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")
}

// currentHost returns the current host of "sandpit host use", or "" for
// the local daemon. With no paths, it returns "".
func (a *app) currentHost() (string, error) {
	hs, err := a.hostStore()
	if err != nil {
		return "", nil
	}
	cur, err := hs.Current()
	if err != nil {
		return "", hostsFileError(err)
	}
	return cur, nil
}

// hostsFileError gives a hint for an error of the hosts file.
func hostsFileError(err error) error {
	var fe *hostcreds.FileError
	if errors.As(err, &fe) {
		return &sandpitError{msg: err.Error(), hint: "Correct the file, or remove it and add the hosts again: " + fe.Path}
	}
	return &sandpitError{msg: err.Error()}
}

// credentialOptions reads the credentials of a saved host, and returns the
// options of the SDK for them.
func (a *app) credentialOptions(hs *hostcreds.Store, h hostcreds.Host) ([]client.Option, error) {
	c, err := hs.Credentials(h)
	if err != nil {
		hint := "Remove the host and add it again: sandpit host rm " + h.Name
		if !errors.Is(err, hostcreds.ErrNoCredentials) {
			hint = "Unlock the keychain, or remove the host and add it again: sandpit host rm " + h.Name
		}
		return nil, &sandpitError{msg: err.Error(), hint: hint}
	}
	return credentialOpts(h.Name, c, time.Now())
}

// credentialOpts returns the options of the SDK for the credentials of the
// saved host name.
func credentialOpts(name string, c hostcreds.Credentials, now time.Time) ([]client.Option, error) {
	var opts []client.Option
	if len(c.Bundle) > 0 {
		cfg, token, err := bundleConfig(c.Bundle, now)
		if err != nil {
			return nil, &sandpitError{
				msg:  fmt.Sprintf("the saved client bundle of host %s: %v", name, err),
				hint: "Make a new bundle on the server (sandpit system tls client create), then run: sandpit host rm " + name + " && sandpit host add " + name + " --bundle FILE",
			}
		}
		opts = append(opts, client.WithTLSConfig(cfg))
		if c.Token == "" {
			opts = append(opts, client.WithToken(token))
		}
	}
	if c.Token != "" {
		opts = append(opts, client.WithToken(c.Token))
	}
	if len(c.Headers) > 0 {
		opts = append(opts, client.WithHeaders(headerValues(c.Headers)))
	}
	return opts, nil
}

// headerValues returns the extra headers for the SDK.
func headerValues(m map[string]string) http.Header {
	h := http.Header{}
	for name, value := range m {
		h[name] = []string{value}
	}
	return h
}

// bundleConfig checks a client bundle and returns its TLS configuration and
// its token. It refuses a client certificate that has expired. The errors
// never contain the key or the token.
func bundleConfig(data []byte, now time.Time) (*tls.Config, string, error) {
	b, err := client.ParseTLSBundle(data)
	if err != nil {
		return nil, "", err
	}
	cfg, err := client.TLSBundleConfig(b)
	if err != nil {
		return nil, "", err
	}
	if len(cfg.Certificates) == 0 || len(cfg.Certificates[0].Certificate) == 0 {
		return nil, "", errors.New("the bundle has no client certificate")
	}
	leaf, err := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
	if err != nil {
		return nil, "", errors.New("the client certificate is not valid")
	}
	if now.After(leaf.NotAfter) {
		return nil, "", fmt.Errorf("the client certificate expired at %s", leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	return cfg, b.Token.Value, nil
}

// clientHint is the hint for an error of the SDK when the CLI makes the
// client of host: the extra headers are not valid, or the host value is not.
func clientHint(err error, host string) string {
	if errors.Is(err, client.ErrHeaders) {
		return "Give one \"Name: value\" on each line of " + client.EnvHeaders + ", or save the headers of the host with: sandpit host add NAME URL --header HEADER."
	}
	return remoteHostHint(host)
}

// remoteHostHint is the hint for a host value that the SDK refuses.
func remoteHostHint(host string) string {
	if strings.HasPrefix(strings.TrimSpace(host), "tcp://") {
		return "A tcp:// host needs a client bundle. Save the host with: sandpit host add NAME --bundle FILE, or set SANDPIT_TLS_BUNDLE."
	}
	return "Use --host with the name of a saved host (sandpit host ls), ssh://[user@]host[:port], tcp://host:port, https://host[:port], http://127.0.0.1:port or unix:///path/to/sandpitd.sock (npipe:////./pipe/NAME on Windows), or leave it empty for the local daemon."
}

// daemonAddress returns the address of the daemon of c for a message: the
// socket of the local daemon, or the URL of a remote daemon.
func daemonAddress(c *client.Client) string {
	if c.Remote() {
		return c.Host()
	}
	return c.Socket()
}
