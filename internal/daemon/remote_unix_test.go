//go:build !windows

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// doJSON sends a request with an optional token and JSON body, and decodes
// the answer into out when out is not nil. It returns the status.
func doJSON(t *testing.T, c *http.Client, method, path, token string, body, out any) int {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://sandpitd"+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode < 300 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("%s %s: decode: %v", method, path, err)
		}
	}
	return resp.StatusCode
}

// freePort returns a TCP port of 127.0.0.1 that is free now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

// writeTestSettings writes the settings file of p.
func writeTestSettings(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestRemoteSocket checks the remote socket of a daemon with the default
// settings: it has mode 0600, each request on it needs a token, a request
// with a token has the ssh transport, and the socket goes away at the
// stop.
func TestRemoteSocket(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	stop := startDaemon(t, p)

	fi, err := os.Lstat(p.RemoteSocket())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Errorf("remote socket mode %v", fi.Mode())
	}

	local := unixClient(p.Socket())
	remote := unixClient(p.RemoteSocket())
	if code := doJSON(t, remote, http.MethodGet, "/v1/system/info", "", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("remote socket with no token: %d, want 401", code)
	}
	var created api.TokenCreated
	if code := doJSON(t, local, http.MethodPost, "/v1/tokens", "", api.TokenCreate{Name: "ci", Scope: api.TokenScopeRead}, &created); code != http.StatusCreated {
		t.Fatalf("create token: %d", code)
	}
	var info api.SystemInfo
	if code := doJSON(t, remote, http.MethodGet, "/v1/system/info", created.Value, nil, &info); code != http.StatusOK {
		t.Fatalf("remote socket with a token: %d", code)
	}
	if info.Client == nil || info.Client.Transport != api.ClientAccessTransportSSH || info.Client.Scope != api.TokenScopeRead {
		t.Errorf("client %+v, want the ssh transport and the read scope", info.Client)
	}
	// The read scope cannot make a token.
	if code := doJSON(t, remote, http.MethodPost, "/v1/tokens", created.Value, api.TokenCreate{Name: "x", Scope: api.TokenScopeRead}, nil); code != http.StatusForbidden {
		t.Errorf("token create with the read scope: %d, want 403", code)
	}

	var ra api.RemoteAccess
	if code := doJSON(t, local, http.MethodGet, "/v1/system/remote", "", nil, &ra); code != http.StatusOK {
		t.Fatalf("remote access: %d", code)
	}
	if !ra.Ssh.Enabled || ra.Ssh.Socket == nil || *ra.Ssh.Socket != p.RemoteSocket() || ra.Tls.Enabled {
		t.Errorf("remote access %+v", ra)
	}
	var problem api.Error
	if code := doJSON(t, local, http.MethodPost, "/v1/system/remote/tls-clients", "", api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeRead}, &problem); code != http.StatusConflict {
		t.Errorf("TLS client with no TLS listener: %d, want 409", code)
	}

	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p.RemoteSocket()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("remote socket after the stop: %v", err)
	}
	if !logHas(t, p.DaemonLog(), "the remote socket listens", "") {
		t.Error("the log has no line for the remote socket")
	}
}

// TestRemoteSocketOff checks that remote.ssh: false gives no remote
// socket.
func TestRemoteSocketOff(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	writeTestSettings(t, p.SettingsFile(), "remote:\n  ssh: false\n")
	startDaemon(t, p)
	if _, err := os.Lstat(p.RemoteSocket()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("remote socket with remote.ssh off: %v", err)
	}
	var ra api.RemoteAccess
	if code := doJSON(t, unixClient(p.Socket()), http.MethodGet, "/v1/system/remote", "", nil, &ra); code != http.StatusOK || ra.Ssh.Enabled || ra.Ssh.Socket != nil {
		t.Errorf("remote access %d %+v", code, ra)
	}
}

// TestRemoteSocketStale checks that the daemon replaces a stale remote
// socket, and that a file that is not a socket leaves the remote socket
// off but does not stop the daemon.
func TestRemoteSocketStale(t *testing.T) {
	useFileSecrets(t)
	t.Run("socket", func(t *testing.T) {
		p := testPaths(t)
		if err := p.Ensure(); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", p.RemoteSocket())
		if err != nil {
			t.Fatal(err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		ln.Close()
		startDaemon(t, p)
		if code := doJSON(t, unixClient(p.RemoteSocket()), http.MethodGet, "/v1/system/info", "", nil, nil); code != http.StatusUnauthorized {
			t.Errorf("remote socket: %d, want 401", code)
		}
	})
	t.Run("file", func(t *testing.T) {
		p := testPaths(t)
		if err := p.Ensure(); err != nil {
			t.Fatal(err)
		}
		writeTestSettings(t, p.RemoteSocket(), "x")
		stop := startDaemon(t, p)
		var ra api.RemoteAccess
		if code := doJSON(t, unixClient(p.Socket()), http.MethodGet, "/v1/system/remote", "", nil, &ra); code != http.StatusOK || ra.Ssh.Enabled {
			t.Errorf("remote access %d %+v", code, ra)
		}
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(p.RemoteSocket()); err != nil || string(b) != "x" {
			t.Errorf("the file at the remote socket path changed: %q %v", b, err)
		}
		if !logHas(t, p.DaemonLog(), "the remote socket does not start; SSH access to the daemon does not work until a restart", "") {
			t.Error("the log has no error for the remote socket")
		}
	})
}

// TestTLSListenerDaemon checks the TLS listener of a daemon: the state in
// GET /v1/system/remote, a client bundle that works with the SDK, a
// request with no token, and the folder of the certificates.
func TestTLSListenerDaemon(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(freePort(t))
	writeTestSettings(t, p.SettingsFile(), "remote:\n  tls:\n    listen: 127.0.0.1:"+port+"\n    names: [localhost, 127.0.0.1]\n")
	stop := startDaemon(t, p)
	local := unixClient(p.Socket())

	var ra api.RemoteAccess
	if code := doJSON(t, local, http.MethodGet, "/v1/system/remote", "", nil, &ra); code != http.StatusOK {
		t.Fatalf("remote access: %d", code)
	}
	if !ra.Tls.Enabled || ra.Tls.Listen == nil || *ra.Tls.Listen != "127.0.0.1:"+port || ra.Tls.CaSha256 == nil ||
		ra.Tls.ServerNotAfter == nil || ra.Tls.Custom || ra.Tls.Names == nil || len(*ra.Tls.Names) != 2 {
		t.Fatalf("remote access %+v", ra.Tls)
	}

	var b api.TLSClientBundle
	if code := doJSON(t, local, http.MethodPost, "/v1/system/remote/tls-clients", "", api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeRun}, &b); code != http.StatusCreated {
		t.Fatalf("create a TLS client: %d", code)
	}
	if b.Host != "tcp://localhost:"+port {
		t.Errorf("bundle host %q", b.Host)
	}
	data, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := client.ParseTLSBundle(data)
	if err != nil {
		t.Fatalf("ParseTLSBundle: %v", err)
	}
	cfg, err := client.TLSBundleConfig(parsed)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	c, err := client.New(b.Host, client.WithTLSConfig(cfg), client.WithToken(b.Token.Value))
	if err != nil {
		t.Fatal(err)
	}
	info, err := c.SystemInfo(ctx)
	if err != nil {
		t.Fatalf("SystemInfo over TLS: %v", err)
	}
	if info.Client == nil || info.Client.Transport != api.ClientAccessTransportTLS || info.Client.Scope != api.TokenScopeRun ||
		info.Client.TokenId == nil || *info.Client.TokenId != b.Token.Token.Id {
		t.Errorf("client %+v, want the tls transport and the token of the bundle", info.Client)
	}
	// The certificate needs a token.
	noToken, err := client.New(b.Host, client.WithTLSConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}
	_, err = noToken.SystemInfo(ctx)
	var ce *client.Error
	if !errors.As(err, &ce) || ce.Status != http.StatusUnauthorized {
		t.Errorf("SystemInfo with no token: %v, want 401", err)
	}

	checkNoPrivateKeys(t, p.RemoteTLSDir())

	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !logHas(t, p.DaemonLog(), "the TLS listener listens", "") {
		t.Error("the log has no line for the TLS listener")
	}
	logText, err := os.ReadFile(p.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{b.Token.Value, "PRIVATE KEY", strings.TrimSpace(b.KeyPem)} {
		if strings.Contains(string(logText), secret) {
			t.Errorf("the log has secret data %.20q", secret)
		}
	}
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 2*time.Second); err == nil {
		conn.Close()
		t.Error("the TLS listener still accepts after the stop")
	}
}

// TestTLSListenerDaemonOwnClientCA checks that a daemon with your own
// client CA answers 409 to a request for a client bundle.
func TestTLSListenerDaemonOwnClientCA(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	caFile := p.ConfigDir + "/client-ca.pem"
	if err := os.WriteFile(caFile, testCertPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(freePort(t))
	writeTestSettings(t, p.SettingsFile(), "remote:\n  tls:\n    listen: 127.0.0.1:"+port+"\n    client_ca_file: "+caFile+"\n")
	startDaemon(t, p)
	local := unixClient(p.Socket())
	var ra api.RemoteAccess
	if code := doJSON(t, local, http.MethodGet, "/v1/system/remote", "", nil, &ra); code != http.StatusOK || !ra.Tls.Enabled || !ra.Tls.Custom {
		t.Fatalf("remote access %d %+v", code, ra.Tls)
	}
	req, _ := json.Marshal(api.TLSClientCreate{Name: "laptop", Scope: api.TokenScopeRead})
	resp, err := local.Post("http://sandpitd/v1/system/remote/tls-clients", "application/json", bytes.NewReader(req))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var e api.Error
	if err := json.NewDecoder(resp.Body).Decode(&e); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusConflict || e.Code != "conflict" || !strings.Contains(e.Message, "client_ca_file") || e.Hint == nil {
		t.Errorf("answer %d %+v", resp.StatusCode, e)
	}
}

// TestHTTPListenerDaemon checks the HTTP listener of a daemon: its state in
// GET /v1/system/remote, a request with no token, a client with a token, and
// a request from a web page.
func TestHTTPListenerDaemon(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	addr := "127.0.0.1:" + strconv.Itoa(freePort(t))
	writeTestSettings(t, p.SettingsFile(), "remote:\n  http:\n    listen: "+addr+"\n")
	stop := startDaemon(t, p)
	local := unixClient(p.Socket())

	var ra api.RemoteAccess
	if code := doJSON(t, local, http.MethodGet, "/v1/system/remote", "", nil, &ra); code != http.StatusOK {
		t.Fatalf("remote access: %d", code)
	}
	if ra.Http == nil || !ra.Http.Enabled || ra.Http.Listen == nil || *ra.Http.Listen != addr || ra.Tls.Enabled {
		t.Fatalf("remote access %+v", ra)
	}
	var created api.TokenCreated
	if code := doJSON(t, local, http.MethodPost, "/v1/tokens", "", api.TokenCreate{Name: "phone", Scope: api.TokenScopeRead}, &created); code != http.StatusCreated {
		t.Fatalf("create token: %d", code)
	}

	get := func(token string, hdr ...string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/v1/system/info", nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	if code, _ := get(""); code != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", code)
	}
	if code, _ := get(created.Value, "Origin", "http://"+addr); code != http.StatusForbidden {
		t.Errorf("a request from a web page: %d, want 403", code)
	}
	code, body := get(created.Value)
	var info api.SystemInfo
	if code != http.StatusOK || json.Unmarshal(body, &info) != nil {
		t.Fatalf("with a token: %d %s", code, body)
	}
	if info.Client == nil || info.Client.Transport != api.ClientAccessTransportHTTP || info.Client.Scope != api.TokenScopeRead {
		t.Errorf("client %+v, want the http transport and the read scope", info.Client)
	}

	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !logHas(t, p.DaemonLog(), "the HTTP listener listens", "") {
		t.Error("the log has no line for the HTTP listener")
	}
	logText, err := os.ReadFile(p.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logText), created.Value) {
		t.Error("the log has the token value")
	}
	if conn, err := net.DialTimeout("tcp", addr, 2*time.Second); err == nil {
		conn.Close()
		t.Error("the HTTP listener still accepts after the stop")
	}
}

// TestHTTPListenerPortInUse checks that a daemon starts when another program
// has the port of the HTTP listener. The listener is then off.
func TestHTTPListenerPortInUse(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	writeTestSettings(t, p.SettingsFile(), "remote:\n  http:\n    listen: "+ln.Addr().String()+"\n")
	stop := startDaemon(t, p)
	var ra api.RemoteAccess
	if code := doJSON(t, unixClient(p.Socket()), http.MethodGet, "/v1/system/remote", "", nil, &ra); code != http.StatusOK || ra.Http == nil || ra.Http.Enabled || ra.Http.Listen != nil {
		t.Errorf("remote access %d %+v", code, ra.Http)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !logHas(t, p.DaemonLog(), "the HTTP listener does not start; HTTP access to the daemon does not work until a restart", "") {
		t.Error("the log has no error for the HTTP listener")
	}
}
