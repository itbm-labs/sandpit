//go:build !windows

package cli

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// The test binary is also a fake ssh program. SANDPIT_SSH_COMMAND names the
// test binary, and fakeSSHEnv selects what the fake ssh does.
const (
	fakeSSHEnv    = "SANDPIT_TEST_FAKE_SSH"
	fakeSSHLogEnv = "SANDPIT_TEST_FAKE_SSH_LOG"
)

func init() {
	if mode := os.Getenv(fakeSSHEnv); mode != "" {
		os.Exit(fakeSSHMain(mode, os.Args[1:]))
	}
}

// fakeSSHMain is the fake ssh program. It takes the arguments of the SDK
// and of host add: [-o OPTION]... [-p PORT] -- DEST WORD... The mode "cli"
// runs the sandpit CLI of this package with the words after "sandpit", as
// ssh runs the command on the server. The other modes give a known
// failure.
func fakeSSHMain(mode string, args []string) int {
	if p := os.Getenv(fakeSSHLogEnv); p != "" {
		if f, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600); err == nil {
			fmt.Fprintln(f, strings.Join(args, " "))
			f.Close()
		}
	}
	i := slices.Index(args, "--")
	if i < 0 || i+2 > len(args) {
		fmt.Fprintln(os.Stderr, "fake ssh: bad arguments")
		return 255
	}
	remote := args[i+2:]
	switch mode {
	case "cli":
		if len(remote) == 0 || remote[0] != "sandpit" {
			fmt.Fprintln(os.Stderr, "bash: line 1: "+strings.Join(remote, " ")+": command not found")
			return 127
		}
		return Run(Deps{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}, remote[1:])
	case "big":
		os.Stdout.Write(bytes.Repeat([]byte("x"), 70<<10))
		return 0
	case "empty":
		return 0
	case "badjson":
		fmt.Println("Welcome to the build server!")
		fmt.Println(`{"token": {"id": "x"}, "value": "sandpit_`)
		return 0
	case "fail":
		fmt.Fprintln(os.Stderr, "Error: another token has this name")
		fmt.Fprintln(os.Stderr, "Hint: Use another name, or revoke the token: sandpit token rm laptop-build")
		return 125
	case "denied":
		fmt.Fprintln(os.Stderr, "me@build: Permission denied (publickey).")
		return 255
	case "nosandpit":
		fmt.Fprintln(os.Stderr, "bash: line 1: sandpit: command not found")
		return 127
	}
	fmt.Fprintln(os.Stderr, "fake ssh: unknown mode "+mode)
	return 255
}

// fakeToken is a token of remoteFake.
type fakeToken struct {
	tok   api.Token
	value string
}

// fakeReq is a request that remoteFake got.
type fakeReq struct {
	Method, Path, Token string
	TLS                 bool
	Body                []byte
}

// remoteFake is a fake daemon for the remote features. It has the
// clienttest fake for the other endpoints, and its own API tokens, remote
// access and TLS client bundles. It listens on sandpitd.sock in a short
// runtime folder, and can also listen with TLS.
type remoteFake struct {
	*clienttest.Server
	dir    string
	socket string

	mu           sync.Mutex
	tokens       []*fakeToken
	reqs         []fakeReq
	requireToken bool
	remote       api.RemoteAccess
	ca           *testCA
	tlsHost      string
	serverSHA256 string
}

func newRemoteFake(t *testing.T) *remoteFake {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &remoteFake{Server: clienttest.New(t), dir: dir, socket: filepath.Join(dir, "sandpitd.sock")}
	f.remote = api.RemoteAccess{Ssh: api.RemoteSSHAccess{Enabled: true, Socket: ptr(filepath.Join(dir, "sandpitd-remote.sock"))}}
	ln, err := net.Listen("unix", f.socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: f.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	return f
}

// host returns the unix:// host of the socket of the fake.
func (f *remoteFake) host() string { return "unix://" + f.socket }

// sshURL returns an ssh:// host whose remote socket is the socket of the
// fake.
func (f *remoteFake) sshURL() string { return "ssh://me@build.example" + f.socket }

func (f *remoteFake) handler() http.Handler {
	h := api.HandlerWithOptions(f, api.StdHTTPServerOptions{
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			fakeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		},
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(io.LimitReader(r.Body, 1<<20))
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		f.mu.Lock()
		f.reqs = append(f.reqs, fakeReq{Method: r.Method, Path: r.URL.Path, Token: tok, TLS: r.TLS != nil, Body: body})
		_, known := f.findValueLocked(tok)
		need := f.requireToken || r.TLS != nil
		f.mu.Unlock()
		if (tok != "" && !known) || (tok == "" && need) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="sandpit"`)
			fakeError(w, http.StatusUnauthorized, "unauthenticated", "the request needs a valid API token", "")
			return
		}
		h.ServeHTTP(w, r)
	})
}

// requests returns the requests to method and path.
func (f *remoteFake) requests(method, path string) []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeReq
	for _, r := range f.reqs {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func (f *remoteFake) findValueLocked(value string) (*fakeToken, bool) {
	for _, t := range f.tokens {
		if t.value == value {
			return t, true
		}
	}
	return nil, false
}

// addToken makes a token in the fake and returns it with its value.
func (f *remoteFake) addToken(name string, scope api.TokenScope, roots []string) (api.Token, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addTokenLocked(name, scope, roots)
}

func (f *remoteFake) addTokenLocked(name string, scope api.TokenScope, roots []string) (api.Token, string) {
	id, value := newTokenValue()
	tok := api.Token{Id: id, Name: name, Scope: scope, CreatedAt: time.Now().UTC().Truncate(time.Second)}
	if len(roots) > 0 {
		tok.Roots = &roots
	}
	f.tokens = append(f.tokens, &fakeToken{tok: tok, value: value})
	return tok, value
}

// tokenNames returns the names of the tokens of the fake.
func (f *remoteFake) tokenNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, t := range f.tokens {
		out = append(out, t.tok.Name)
	}
	return out
}

// newTokenValue returns a random token ID and value of the form of the
// daemon: sandpit_<16 base32>_<43 base64url>.
func newTokenValue() (id, value string) {
	b := make([]byte, 42)
	_, _ = rand.Read(b)
	id = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding).EncodeToString(b[:10])
	return id, "sandpit_" + id + "_" + base64.RawURLEncoding.EncodeToString(b[10:])
}

func fakeError(w http.ResponseWriter, status int, code, msg, hint string) {
	e := api.Error{Code: code, Message: msg}
	if hint != "" {
		e.Hint = &hint
	}
	fakeJSON(w, status, e)
}

func fakeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// GetSystemInfo implements api.ServerInterface. It adds the access of the
// client, as the daemon does.
func (f *remoteFake) GetSystemInfo(w http.ResponseWriter, r *http.Request) {
	f.Server.Lock()
	info := f.Server.Info
	f.Server.Unlock()
	info.DaemonId = ptr("d-fake")
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	ft, ok := f.findValueLocked(tok)
	f.mu.Unlock()
	ca := &api.ClientAccess{Scope: api.TokenScopeAdmin, Transport: api.ClientAccessTransportLocal}
	if ok {
		ca = &api.ClientAccess{Scope: ft.tok.Scope, Transport: api.ClientAccessTransportSSH, TokenId: &ft.tok.Id, TokenName: &ft.tok.Name}
	}
	if ok && r.TLS == nil && strings.Contains(r.RemoteAddr, ":") { // Not a Unix socket.
		ca.Transport = api.ClientAccessTransportHTTP
	}
	if r.TLS != nil {
		ca.Transport = api.ClientAccessTransportTLS
		if len(r.TLS.PeerCertificates) > 0 {
			ca.CertificateSubject = ptr(r.TLS.PeerCertificates[0].Subject.CommonName)
		}
	}
	info.Client = ca
	fakeJSON(w, http.StatusOK, info)
}

// ListTokens implements api.ServerInterface.
func (f *remoteFake) ListTokens(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	items := []api.Token{}
	for _, t := range f.tokens {
		items = append(items, t.tok)
	}
	fakeJSON(w, http.StatusOK, api.TokenList{Items: items})
}

// CreateToken implements api.ServerInterface.
func (f *remoteFake) CreateToken(w http.ResponseWriter, r *http.Request, _ api.CreateTokenParams) {
	var req api.TokenCreate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fakeError(w, http.StatusBadRequest, "invalid_argument", "bad body", "")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.tokens {
		if t.tok.Name == req.Name {
			fakeError(w, http.StatusConflict, "conflict", "another token has this name", "Use another name, or revoke the token: sandpit token rm "+req.Name)
			return
		}
	}
	tok, value := f.addTokenLocked(req.Name, req.Scope, strs(req.Roots))
	if req.ExpiresIn == nil || *req.ExpiresIn > 0 {
		d := 90 * 24 * time.Hour
		if req.ExpiresIn != nil {
			d = time.Duration(*req.ExpiresIn) * time.Second
		}
		exp := tok.CreatedAt.Add(d)
		tok.ExpiresAt = &exp
		f.tokens[len(f.tokens)-1].tok = tok
	}
	fakeJSON(w, http.StatusCreated, api.TokenCreated{Token: tok, Value: value})
}

// DeleteToken implements api.ServerInterface.
func (f *remoteFake) DeleteToken(w http.ResponseWriter, _ *http.Request, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.IndexFunc(f.tokens, func(t *fakeToken) bool { return t.tok.Id == id || t.tok.Name == id })
	if i < 0 {
		fakeError(w, http.StatusNotFound, "not_found", "no token has this ID or name", "List the tokens with: sandpit token ls")
		return
	}
	f.tokens = slices.Delete(f.tokens, i, i+1)
	w.WriteHeader(http.StatusNoContent)
}

// GetRemoteAccess implements api.ServerInterface.
func (f *remoteFake) GetRemoteAccess(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fakeJSON(w, http.StatusOK, f.remote)
}

// CreateTLSClient implements api.ServerInterface. It needs startTLS.
func (f *remoteFake) CreateTLSClient(w http.ResponseWriter, r *http.Request, _ api.CreateTLSClientParams) {
	var req api.TLSClientCreate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fakeError(w, http.StatusBadRequest, "invalid_argument", "bad body", "")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ca == nil {
		fakeError(w, http.StatusConflict, "conflict", "the TLS listener is off", "")
		return
	}
	tok, value := f.addTokenLocked(req.Name, req.Scope, strs(req.Roots))
	notAfter := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	certPEM, keyPEM := f.ca.issue(&x509.Certificate{
		Subject:     pkix.Name{CommonName: req.Name},
		URIs:        []*url.URL{{Scheme: "sandpit", Opaque: "token:" + tok.Id}},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		NotAfter:    notAfter,
	})
	fakeJSON(w, http.StatusCreated, api.TLSClientBundle{
		Format: api.TLSClientBundleFormatV1, Name: req.Name, Host: f.tlsHost, NotAfter: notAfter,
		CaPem: f.ca.pem, CertPem: certPEM, KeyPem: keyPEM, Token: api.TokenCreated{Token: tok, Value: value},
	})
}

// startTLS starts a TLS listener of the fake on 127.0.0.1, with a test CA
// for the server and the client certificates.
func (f *remoteFake) startTLS(t *testing.T) {
	t.Helper()
	ca := newTestCA(t)
	certPEM, keyPEM := ca.issue(&x509.Certificate{
		Subject:     pkix.Name{CommonName: "sandpitd"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		NotAfter:    time.Now().Add(48 * time.Hour),
	})
	cert, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS13,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: f.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	f.mu.Lock()
	f.ca = ca
	f.tlsHost = "tcp://" + ln.Addr().String()
	sum := ca.sha256()
	srvSum := sha256.Sum256(cert.Certificate[0])
	f.serverSHA256 = hex.EncodeToString(srvSum[:])
	f.remote.Tls = api.RemoteTLSAccess{Enabled: true, Listen: ptr(ln.Addr().String()), Names: &[]string{"127.0.0.1"},
		CaSha256: &sum, ServerFingerprint: ptr(f.serverSHA256)}
	f.mu.Unlock()
}

// testCA is a CA for the certificates of the tests.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  string
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Sandpit test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(72 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{cert: cert, key: key, pem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

func (ca *testCA) sha256() string {
	return fmt.Sprintf("%x", sha256.Sum256(ca.cert.Raw))
}

// issue signs a certificate from tmpl with a new key, and returns the
// certificate and the key in PEM.
func (ca *testCA) issue(tmpl *x509.Certificate) (certPEM, keyPEM string) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl.SerialNumber = serial
	tmpl.NotBefore = time.Now().Add(-time.Hour)
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		panic(err)
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}))
}

// remoteHarness is a harness whose CLI has a memory store for the
// credentials of the saved hosts, and the test binary as its ssh program.
type remoteHarness struct {
	*harness
	fake    *remoteFake
	secrets secrets.Store
	sshLog  string
}

func newRemoteHarness(t *testing.T, sshMode string) *remoteHarness {
	t.Helper()
	h := newHarness(t)
	f := newRemoteFake(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rh := &remoteHarness{harness: h, fake: f, secrets: secrets.NewMemory(), sshLog: filepath.Join(t.TempDir(), "ssh.log")}
	h.env[client.EnvSSHCommand] = exe
	// The fake ssh gets the environment of the process, not h.env. Its
	// local daemon is the fake.
	t.Setenv(fakeSSHEnv, sshMode)
	t.Setenv(fakeSSHLogEnv, rh.sshLog)
	t.Setenv("SANDPIT_RUNTIME_DIR", f.dir)
	t.Setenv("SANDPIT_CONFIG_DIR", filepath.Join(t.TempDir(), "server-config"))
	t.Setenv("SANDPIT_HOST", "")
	t.Setenv("SANDPIT_TOKEN", "")
	return rh
}

// run runs the CLI with the memory store of the host credentials.
func (rh *remoteHarness) run(args ...string) int {
	rh.t.Helper()
	rh.stdout.mu.Lock()
	rh.stdout.buf.Reset()
	rh.stdout.mu.Unlock()
	rh.stderr.mu.Lock()
	rh.stderr.buf.Reset()
	rh.stderr.mu.Unlock()
	d := rh.deps()
	d.HostSecrets = func(paths.Paths) (secrets.Store, error) { return rh.secrets, nil }
	a := newApp(d)
	root := a.rootCmd()
	root.SetArgs(args)
	return a.report(root.Execute())
}

func (rh *remoteHarness) mustRun(want int, args ...string) {
	rh.t.Helper()
	if got := rh.run(args...); got != want {
		rh.t.Fatalf("sandpit %s: exit %d, want %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), got, want, rh.out(), rh.errs())
	}
}

// store returns the store of the saved hosts of the CLI.
func (rh *remoteHarness) store() *hostcreds.Store {
	return hostcreds.New(rh.paths.HostsFile(), func() (secrets.Store, error) { return rh.secrets, nil })
}

// sshCalls returns the argument lines of the fake ssh.
func (rh *remoteHarness) sshCalls() []string {
	b, err := os.ReadFile(rh.sshLog)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// TestRemoteSSHHost checks --host ssh:// end to end: the SDK runs the fake
// ssh, the fake ssh runs "sandpit system dial-stdio", and dial-stdio joins
// the connection to the socket of the fake daemon. The token goes with
// each request.
func TestRemoteSSHHost(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	_, value := rh.fake.addToken("laptop-build", api.TokenScopeRun, nil)
	rh.fake.requireToken = true
	rh.env["SANDPIT_HOST"] = rh.fake.sshURL()
	rh.env[client.EnvToken] = value

	rh.mustRun(0, "system", "info")
	if !strings.Contains(rh.out(), "Access:") || !strings.Contains(rh.out(), "run over ssh (token laptop-build)") || !strings.Contains(rh.out(), "Daemon ID:") {
		t.Errorf("system info:\n%s", rh.out())
	}
	reqs := rh.fake.requests("GET", "/v1/system/info")
	if len(reqs) == 0 || reqs[len(reqs)-1].Token != value {
		t.Errorf("the request has no token: %+v", reqs)
	}
	calls := rh.sshCalls()
	want := "-o BatchMode=yes -- me@build.example sandpit system dial-stdio --socket " + rh.fake.socket
	if len(calls) == 0 || calls[0] != want {
		t.Errorf("ssh arguments %q, want %q", calls, want)
	}

	rh.mustRun(0, "daemon", "status")
	if !strings.Contains(rh.out(), "host "+rh.fake.sshURL()) || !strings.Contains(rh.out(), "Access: run over ssh") {
		t.Errorf("daemon status:\n%s", rh.out())
	}
	// Daemon start and stop manage only the local daemon.
	if code := rh.run("daemon", "start"); code != 125 || !strings.Contains(rh.errs(), "run the command on the server") {
		t.Errorf("daemon start on a remote host: exit %d\n%s", code, rh.errs())
	}
	if strings.Contains(rh.out()+rh.errs(), value) {
		t.Error("the output has the token value")
	}
}

// TestRemoteSSHErrors checks the messages and the hints of an ssh:// host
// that does not work.
func TestRemoteSSHErrors(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.fake.requireToken = true

	// No token: the daemon answers 401, and the hint tells how to give one.
	rh.env["SANDPIT_HOST"] = rh.fake.sshURL()
	if code := rh.run("ls"); code != 125 || !strings.Contains(rh.errs(), "needs a valid API token") || !strings.Contains(rh.errs(), "Hint: Give a valid token: save the host with sandpit host add NAME URL") {
		t.Errorf("no token: exit %d\n%s", code, rh.errs())
	}
	// No daemon on the server.
	rh.env["SANDPIT_HOST"] = "ssh://me@build.example" + rh.fake.dir + "/none.sock"
	if code := rh.run("ls"); code != 125 || !strings.Contains(rh.errs(), noDaemonMessage) || !strings.Contains(rh.errs(), "Hint: Start the daemon on the server") {
		t.Errorf("no daemon: exit %d\n%s", code, rh.errs())
	}

	rh.env["SANDPIT_HOST"] = rh.fake.sshURL()
	for _, tc := range []struct{ mode, msg, hint string }{
		{"denied", "Permission denied (publickey)", "Hint: Add your SSH key to the SSH agent"},
		{"nosandpit", "sandpit: command not found", "Hint: Install Sandpit on the server"},
	} {
		t.Setenv(fakeSSHEnv, tc.mode)
		if code := rh.run("ls"); code != 125 || !strings.Contains(rh.errs(), tc.msg) || !strings.Contains(rh.errs(), tc.hint) {
			t.Errorf("%s: exit %d\n%s", tc.mode, code, rh.errs())
		}
	}
	// No ssh program.
	rh.env[client.EnvSSHCommand] = filepath.Join(t.TempDir(), "no-ssh")
	if code := rh.run("ls"); code != 125 || !strings.Contains(rh.errs(), "cannot start the ssh program") || !strings.Contains(rh.errs(), "Hint: Install OpenSSH, or set SANDPIT_SSH_COMMAND") {
		t.Errorf("no ssh program: exit %d\n%s", code, rh.errs())
	}
	// A bad host value.
	rh.env["SANDPIT_HOST"] = "ssh://me:secret@build.example"
	if code := rh.run("ls"); code != 125 || strings.Contains(rh.errs(), "secret") {
		t.Errorf("host with a password: exit %d\n%s", code, rh.errs())
	}
}

// TestRemoteTargets checks the order of the daemon selection: --host, then
// SANDPIT_HOST, then the current host of "sandpit host use", with the
// saved credentials of a host name or of a URL.
func TestRemoteTargets(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	tok, value := rh.fake.addToken("laptop-build", api.TokenScopeRun, nil)
	rh.fake.requireToken = true
	if _, err := rh.store().Add(hostcreds.Host{Name: "build", URL: rh.fake.sshURL(), TokenID: tok.Id, TokenName: tok.Name, Scope: "run"},
		hostcreds.Credentials{Token: value}); err != nil {
		t.Fatal(err)
	}
	remoteCalls := func() int { return len(rh.fake.requests("GET", "/v1/system/info")) }
	localCalls := func() int { return len(rh.srv.RequestsTo("GET", "/v1/system/info")) }

	// A saved host name, with its token from the keychain.
	n := remoteCalls()
	rh.mustRun(0, "--host", "build", "system", "info")
	if remoteCalls() != n+1 || !strings.Contains(rh.out(), "run over ssh (token laptop-build)") {
		t.Fatalf("--host build:\n%s", rh.out())
	}
	// The URL of a saved host gets its token too.
	rh.mustRun(0, "--host", rh.fake.sshURL(), "system", "info")
	if remoteCalls() != n+2 {
		t.Errorf("--host URL did not use the remote daemon")
	}
	// SANDPIT_TLS_BUNDLE is only for a tcp:// host: an ssh:// host keeps
	// its saved token.
	rh.env[client.EnvTLSBundle] = filepath.Join(t.TempDir(), "other-bundle.json")
	rh.mustRun(0, "--host", "build", "system", "info")
	if reqs := rh.fake.requests("GET", "/v1/system/info"); len(reqs) != n+3 || reqs[len(reqs)-1].Token != value {
		t.Errorf("SANDPIT_TLS_BUNDLE removed the saved token of an ssh:// host")
	}
	delete(rh.env, client.EnvTLSBundle)
	n++
	// SANDPIT_HOST (the clienttest fake) comes before the current host.
	rh.mustRun(0, "host", "use", "build")
	l := localCalls()
	rh.mustRun(0, "system", "info")
	if localCalls() != l+1 {
		t.Errorf("SANDPIT_HOST did not come before the current host")
	}
	// With no --host and no SANDPIT_HOST, the current host.
	rh.env["SANDPIT_HOST"] = ""
	rh.mustRun(0, "system", "info")
	if remoteCalls() != n+3 {
		t.Errorf("the current host was not used")
	}
	// The name local is the local daemon, whatever the current host. In
	// this test, the local daemon is the fake (SANDPIT_RUNTIME_DIR), which
	// refuses a request with no token: the CLI sends no saved token to it,
	// and it runs no ssh.
	rh.env["SANDPIT_HOST"] = "local"
	calls := len(rh.sshCalls())
	if code := rh.run("system", "info"); code != 125 || len(rh.sshCalls()) != calls {
		t.Errorf("SANDPIT_HOST=local: exit %d, ssh calls %d, want %d\n%s", code, len(rh.sshCalls()), calls, rh.errs())
	}
	if reqs := rh.fake.requests("GET", "/v1/system/info"); reqs[len(reqs)-1].Token != "" {
		t.Error("SANDPIT_HOST=local sent the saved token")
	}
	// SANDPIT_TOKEN replaces the saved token.
	rh.env["SANDPIT_HOST"] = ""
	rh.env[client.EnvToken] = "sandpit_aaaaaaaaaaaaaaaa_" + strings.Repeat("A", 43)
	if code := rh.run("system", "info"); code != 125 || !strings.Contains(rh.errs(), "needs a valid API token") {
		t.Errorf("SANDPIT_TOKEN: exit %d\n%s", code, rh.errs())
	}
	delete(rh.env, client.EnvToken)
	// An unknown name.
	if code := rh.run("--host", "nope", "ls"); code != 125 || !strings.Contains(rh.errs(), `no saved host has the name "nope" (from --host)`) || !strings.Contains(rh.errs(), "sandpit host ls") {
		t.Errorf("unknown name: exit %d\n%s", code, rh.errs())
	}
	// The credentials are missing in the keychain.
	if err := rh.secrets.Delete(hostcreds.SecretScope, "build.token"); err != nil {
		t.Fatal(err)
	}
	if code := rh.run("ls"); code != 125 || !strings.Contains(rh.errs(), "sandpit host rm build") {
		t.Errorf("missing credentials: exit %d\n%s", code, rh.errs())
	}
	// SANDPIT_TOKEN replaces the saved token of an ssh:// host, so the CLI
	// does not need the keychain.
	rh.env[client.EnvToken] = value
	rh.mustRun(0, "system", "info")
	delete(rh.env, client.EnvToken)
	// A bad hosts file stops the commands that read it, with a hint.
	if err := os.WriteFile(rh.paths.HostsFile(), []byte("version: 9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := rh.run("ls"); code != 125 || !strings.Contains(rh.errs(), "is not valid") || !strings.Contains(rh.errs(), rh.paths.HostsFile()) {
		t.Errorf("bad hosts file: exit %d\n%s", code, rh.errs())
	}
	// --host local does not read the hosts file.
	rh.env["SANDPIT_HOST"] = ""
	if code := rh.run("--host", rh.srv.Host(), "ls"); code != 0 {
		t.Errorf("--host with a bad hosts file: exit %d\n%s", code, rh.errs())
	}
}

// TestRemoteAccessHints checks the hints of a 403 for a token with a scope
// that is too low.
func TestRemoteAccessHints(t *testing.T) {
	for _, tc := range []struct {
		err  *client.Error
		hint string
	}{
		{&client.Error{Code: client.CodeUnauthenticated, Message: "no token"}, "sandpit host add NAME URL"},
		{&client.Error{Code: client.CodeForbidden, Reason: client.ReasonInsufficientScope, Message: "low scope"}, "higher scope"},
		{&client.Error{Code: client.CodeForbidden, Reason: client.ReasonInsufficientScope, Message: "low scope", Hint: "the daemon hint"}, "the daemon hint"},
		{&client.Error{Code: client.CodeForbidden, Message: "locked"}, ""},
	} {
		_, _, hint := classify(tc.err)
		if tc.hint == "" && hint != "" || !strings.Contains(hint, tc.hint) {
			t.Errorf("%+v: hint %q, want %q", tc.err, hint, tc.hint)
		}
	}
	un := &client.UnreachableError{Socket: "tcp://lab:7443", Err: fmt.Errorf("connection refused")}
	if _, _, hint := classify(un); !strings.Contains(hint, "remote.tls.listen") {
		t.Errorf("tcp:// unreachable hint %q", hint)
	}
}
