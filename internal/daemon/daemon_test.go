package daemon

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// testPaths sets the SANDPIT_*_DIR variables to temporary folders. The
// runtime folder has a short path, because a socket path must be short.
func testPaths(t *testing.T) paths.Paths {
	t.Helper()
	base := t.TempDir()
	run, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	t.Setenv("SANDPIT_CONFIG_DIR", filepath.Join(base, "config"))
	t.Setenv("SANDPIT_DATA_DIR", filepath.Join(base, "data"))
	t.Setenv("SANDPIT_STATE_DIR", filepath.Join(base, "state"))
	t.Setenv("SANDPIT_RUNTIME_DIR", run)
	p, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// useFileSecrets keeps the test away from the OS keychain and from the
// systemd-creds program of the host: the secret file is a plain file. An
// empty PATH hides systemd-creds. (On a busy host, a systemd-creds command
// can go over its time limit, and then the daemon does not start.)
func useFileSecrets(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	old := openSecrets
	openSecrets = func(o secrets.Options) (secrets.Store, error) {
		o.Backend = secrets.BackendFile
		return old(o)
	}
	t.Cleanup(func() { openSecrets = old })
}

// unixClient is a client for the API socket of a daemon. On Windows, sock is
// a named pipe.
func unixClient(sock string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialAPI(ctx, sock)
		},
	}, Timeout: 10 * time.Second}
}

// startDaemon runs the daemon until the test ends, and waits for its API.
func startDaemon(t *testing.T, p paths.Paths) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, Options{Paths: p, LogLevel: "debug"}) }()
	deadline := time.Now().Add(30 * time.Second)
	for !healthy(p.Socket()) {
		select {
		case err := <-done:
			cancel()
			t.Fatalf("the daemon stopped at start: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the daemon does not answer")
		}
		time.Sleep(20 * time.Millisecond)
	}
	var once bool
	var result error
	stop = func() error {
		if once {
			return result
		}
		once = true
		cancel()
		select {
		case result = <-done:
		case <-time.After(30 * time.Second):
			result = errors.New("the daemon does not stop")
		}
		return result
	}
	t.Cleanup(func() { _ = stop() })
	return stop
}

func TestRun(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	stop := startDaemon(t, p)

	// Health over the socket.
	c := unixClient(p.Socket())
	resp, err := c.Get("http://sandpitd/v1/system/health")
	if err != nil {
		t.Fatal(err)
	}
	var h struct{ Status string }
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil || resp.StatusCode != 200 || h.Status != "ok" {
		t.Errorf("health %d %+v %v", resp.StatusCode, h, err)
	}
	resp.Body.Close()

	// System info has the backend and the secret store.
	resp, err = c.Get("http://sandpitd/v1/system/info")
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		SecretStore    string `json:"secret_store"`
		DefaultBackend string `json:"default_backend"`
		Pid            int    `json:"pid"`
		Backends       []struct {
			Name string `json:"name"`
		} `json:"backends"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil || resp.StatusCode != 200 {
		t.Fatalf("info %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()
	// The daemon lists each backend of this OS (makeDrivers).
	drivers, err := makeDrivers(p, config.Defaults, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	// The default backend is the microVM backend of the OS, or gvisor on
	// Linux: the test has no VMM program there.
	wantBackend := map[string]string{"darwin": "vz", "windows": "openvmm"}[runtime.GOOS]
	if wantBackend == "" {
		wantBackend = "gvisor"
	}
	if info.SecretStore == "" || info.SecretStore == secrets.BackendKeychain || info.DefaultBackend != wantBackend || info.Pid != os.Getpid() || len(info.Backends) != len(drivers) {
		t.Errorf("info %+v", info)
	}

	// The socket has mode 0600, and the PID file has our PID.
	fi, err := os.Stat(p.Socket())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode %v", fi.Mode())
	}
	b, err := os.ReadFile(p.PIDFile())
	if err != nil || strings.TrimSpace(string(b)) != strconv.Itoa(os.Getpid()) {
		t.Errorf("PID file %q, %v", b, err)
	}
	// The log file is JSON lines with mode 0600.
	fi, err = os.Stat(p.DaemonLog())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("log file %v, %v", fi, err)
	}
	// The CA certificate is written.
	if _, err := os.Stat(p.CACertFile()); err != nil {
		t.Errorf("CA certificate: %v", err)
	}

	// A second daemon refuses to start.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	err = Run(ctx, Options{Paths: p})
	if err == nil || !strings.Contains(err.Error(), "another sandpitd") {
		t.Errorf("second daemon: %v", err)
	}
	// The first one still works.
	if !healthy(p.Socket()) {
		t.Error("the first daemon stopped answering")
	}

	// Stop on ctx end: the socket and the PID file go away.
	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if _, err := os.Lstat(p.Socket()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("socket after stop: %v", err)
	}
	if _, err := os.Lstat(p.PIDFile()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("PID file after stop: %v", err)
	}
	checkLog(t, p.DaemonLog())
}

// checkLog checks that each log line is JSON and that the log has the
// start and stop lines.
func checkLog(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var msgs []string
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var line map[string]any
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatalf("log line %q is not JSON", sc.Text())
		}
		msgs = append(msgs, fmt.Sprint(line["msg"]))
	}
	all := strings.Join(msgs, "|")
	for _, want := range []string{"sandpitd starts", "secret store is open", "the API listens", "api request", "sandpitd stopped"} {
		if !strings.Contains(all, want) {
			t.Errorf("the log has no %q line: %s", want, all)
		}
	}
}

func TestStaleSocketAndPID(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	// A stale socket and a PID file of a process that is gone.
	ln, err := net.Listen("unix", p.Socket())
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	if err := os.WriteFile(p.PIDFile(), []byte("999999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop := startDaemon(t, p)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestRefusesFileAtSocketPath(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.Socket(), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Run(context.Background(), Options{Paths: p})
	if err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Errorf("err %v", err)
	}
	if _, err := os.Stat(p.PIDFile()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("PID file after a failed start: %v", err)
	}
}

func TestSIGHUPReloads(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	stop := startDaemon(t, p)
	if err := os.WriteFile(p.PolicyFile(), []byte("default: deny-all\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.SettingsFile(), []byte("approvals:\n  enabled: true\n  timeout: 12s\nresources:\n  memroy: 8GiB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	raise(t, syscall.SIGHUP)
	c := unixClient(p.Socket())
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := c.Get("http://sandpitd/v1/policy")
		if err != nil {
			t.Fatal(err)
		}
		var pol struct {
			Default   string `json:"default"`
			Approvals struct {
				Enabled        bool `json:"enabled"`
				TimeoutSeconds int  `json:"timeout_seconds"`
			} `json:"approvals"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&pol)
		resp.Body.Close()
		if pol.Default == "deny-all" && pol.Approvals.Enabled && pol.Approvals.TimeoutSeconds == 12 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no reload: %+v", pol)
		}
		time.Sleep(20 * time.Millisecond)
	}
	log, err := os.ReadFile(p.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	if want := `line 5 has the unknown key \"resources.memroy\", which has no effect. Did you mean \"resources.memory\"?`; !strings.Contains(string(log), want) {
		t.Errorf("the log has no warning %s:\n%s", want, log)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestStopEndsEventStream(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	stop := startDaemon(t, p)
	c := unixClient(p.Socket())
	c.Timeout = 0
	resp, err := c.Get("http://sandpitd/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		close(done)
	}()
	start := time.Now()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > shutdownTimeout {
		t.Errorf("stop took %v", d)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("the event stream is still open")
	}
}

func TestBadLogLevel(t *testing.T) {
	p := testPaths(t)
	if err := Run(context.Background(), Options{Paths: p, LogLevel: "loud"}); err == nil {
		t.Error("no error for a bad log level")
	}
}

func TestBadSettings(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.SettingsFile(), []byte("backend: krun\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Run(context.Background(), Options{Paths: p})
	if err == nil || !strings.Contains(err.Error(), "settings") {
		t.Errorf("err %v", err)
	}
}

func TestHelpers(t *testing.T) {
	for in, want := range map[string]slog.Level{"": slog.LevelInfo, "DEBUG": slog.LevelDebug, "warn": slog.LevelWarn, "error": slog.LevelError} {
		if got, err := parseLevel(in); err != nil || got != want {
			t.Errorf("parseLevel(%q) = %v, %v", in, got, err)
		}
	}
	if got := redactURL("https://user:pw@hooks.example.com/check?token=abc"); got != "https://hooks.example.com/check" {
		t.Errorf("redactURL = %q", got)
	}
	if _, ok := unpacker(map[string]backend.Driver{}).(noUnpacker); !ok {
		t.Error("the unpacker of a host with no backend")
	}

	// Upstream proxy: the settings win over the environment.
	for _, k := range []string{"HTTPS_PROXY", "https_proxy"} {
		t.Setenv(k, "http://env-proxy:8080")
	}
	for _, k := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
	s := config.Settings{}
	fn, err := upstreamProxy(func() config.Settings { return s }, nil)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("https://api.example.com/")
	if got, err := fn(u); err != nil || got == nil || got.Host != "env-proxy:8080" {
		t.Errorf("env proxy %v, %v", got, err)
	}
	s.Network.UpstreamProxy = "http://corp:3128"
	if got, err := fn(u); err != nil || got == nil || got.Host != "corp:3128" {
		t.Errorf("settings proxy %v, %v", got, err)
	}
	if _, err := upstreamProxy(func() config.Settings {
		return config.Settings{Network: config.Network{UpstreamProxy: "ftp://x"}}
	}, nil); err == nil {
		t.Error("no error for a bad proxy URL")
	}

	// Upstream CA file.
	if _, _, err := upstreamRoots(filepath.Join(t.TempDir(), "missing.pem")); err == nil {
		t.Error("no error for a missing CA file")
	}
	bad := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(bad, []byte("not PEM"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := upstreamRoots(bad); err == nil {
		t.Error("no error for a CA file with no certificate")
	}
	if pool, guest, err := upstreamRoots(""); err != nil || pool == nil || guest != nil {
		t.Errorf("system roots %v, %q, %v", pool, guest, err)
	}

	// A good file: the guests get only the certificate blocks.
	certPEM := testCertPEM(t)
	mixed := filepath.Join(t.TempDir(), "corp.pem")
	data := append([]byte("comment\n-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"), certPEM...)
	if err := os.WriteFile(mixed, data, 0o600); err != nil {
		t.Fatal(err)
	}
	pool, guest, err := upstreamRoots(mixed)
	if err != nil || pool == nil {
		t.Fatalf("good CA file: %v", err)
	}
	if string(guest) != string(certPEM) {
		t.Errorf("guest PEM %q, want only the certificate %q", guest, certPEM)
	}
}

// testCertPEM returns a self-signed CA certificate as PEM.
func testCertPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "corp test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
