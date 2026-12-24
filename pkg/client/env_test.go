package client

import (
	"context"
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// NewFromEnv reads the host, the token, the TLS bundle and the ssh program
// from the SANDPIT_* variables. An option of the caller wins.
func TestNewFromEnv(t *testing.T) {
	srv := clienttest.New(t)
	t.Setenv(EnvHost, srv.Host())
	t.Setenv(EnvToken, " "+testToken+"\n")
	t.Setenv(EnvTLSBundle, "")
	t.Setenv(EnvSSHCommand, "")
	c, err := NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	direct, err := New(srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	if c.Socket() != direct.Socket() {
		t.Errorf("socket %q", c.Socket())
	}
	checkTokenOnAllKinds(t, c, srv, testToken)

	other := testToken[:len(testToken)-1] + "H"
	c, err = NewFromEnv(WithToken(other))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	reqs := srv.RequestsTo("GET", "/v1/system/health")
	if got := reqs[len(reqs)-1].Header.Get("Authorization"); got != "Bearer "+other {
		t.Errorf("Authorization %q, want the token of the option", got)
	}

	// SANDPIT_SSH_COMMAND sets the ssh program of an ssh:// host.
	exe, log := useFakeSSHProxy(t, srv)
	t.Setenv(EnvHost, "ssh://me@server"+remoteSocket)
	t.Setenv(EnvSSHCommand, exe)
	c, err = NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	if runs := fakeSSHRuns(t, log); len(runs) != 1 || !slices.Contains(runs[0], "me@server") {
		t.Errorf("ssh runs %q", runs)
	}
	c.CloseIdleConnections()

	// SANDPIT_TLS_BUNDLE sets the bundle of a tcp:// host.
	ca := newTestCA(t)
	host := tlsListener(t, ca, srv, 0)
	t.Setenv(EnvHost, host)
	t.Setenv(EnvToken, "")
	t.Setenv(EnvTLSBundle, writeBundle(t, testBundle(t, ca, host), 0o600))
	c, err = NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	reqs = srv.RequestsTo("GET", "/v1/system/health")
	if got := reqs[len(reqs)-1].Header.Get("Authorization"); got != "Bearer "+testToken {
		t.Errorf("Authorization %q, want the token of the bundle", got)
	}

	// With no SANDPIT_HOST, the client uses the local daemon.
	_, want := localSocket(t, t.TempDir())
	t.Setenv(EnvHost, "")
	t.Setenv(EnvTLSBundle, "")
	c, err = NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.Remote() || c.Socket() != want {
		t.Errorf("local daemon: remote %v, socket %q", c.Remote(), c.Socket())
	}
}

func TestOptionsFromEnv(t *testing.T) {
	env := map[string]string{EnvToken: "", EnvTLSBundle: "", EnvSSHCommand: ""}
	if opts := OptionsFromEnv(func(k string) string { return env[k] }); len(opts) != 0 {
		t.Errorf("%d options from empty variables", len(opts))
	}
	env = map[string]string{EnvToken: testToken, EnvTLSBundle: "/b.json", EnvSSHCommand: "/usr/bin/ssh"}
	var c Client
	for _, o := range OptionsFromEnv(func(k string) string { return env[k] }) {
		o(&c)
	}
	if c.token != testToken || c.tlsBundle != "/b.json" || c.sshCommand != "/usr/bin/ssh" {
		t.Errorf("client %+v", c)
	}
}
