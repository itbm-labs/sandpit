package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// envTestMain makes the test binary run the program instead of the
// tests, so that a test can start the program as a child process: for
// example as the ssh program of an ssh:// client.
const envTestMain = "SANDPIT_SDK_FAKE_TEST_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(envTestMain) == "1" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		code := dispatch(ctx, os.Args, os.Stdin, os.Stdout, os.Stderr, os.Getenv)
		stop()
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// syncBuffer is a bytes.Buffer that is safe for concurrent use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fakeRun is a fake daemon that runs in the test process.
type fakeRun struct {
	// lines holds the ready lines by name, and order holds their names.
	lines  map[string]string
	order  []string
	stderr *syncBuffer
	// stdin is the write end of the stdin of the fake.
	stdin *io.PipeWriter
}

// startFake runs the fake daemon with args until the end of the test, and
// reads its ready lines. It checks at the end that the fake stops with
// exit code 0 and removes its socket and its folder.
func startFake(t *testing.T, args ...string) *fakeRun {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	f := &fakeRun{lines: map[string]string{}, stderr: &syncBuffer{}, stdin: inW}
	ctx, cancel := context.WithCancel(context.Background())
	code := make(chan int, 1)
	go func() {
		code <- run(ctx, args, inR, outW, f.stderr)
		outW.Close()
	}()
	r := bufio.NewReader(outR)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			cancel()
			t.Fatalf("read the ready lines: %v; stderr %q", err, f.stderr.String())
		}
		name, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			cancel()
			t.Fatalf("bad ready line %q", line)
		}
		f.lines[name] = value
		f.order = append(f.order, name)
		if name == envHost {
			break
		}
	}
	go func() { _, _ = io.Copy(io.Discard, r) }()
	socket := f.lines[envSocket]
	t.Cleanup(func() {
		cancel()
		inW.Close()
		select {
		case c := <-code:
			if c != 0 {
				t.Errorf("exit code %d; stderr %q", c, f.stderr.String())
			}
		case <-time.After(10 * time.Second):
			t.Error("the fake did not stop")
		}
		if _, err := os.Stat(socket); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the socket is still there: %v", err)
		}
		// The fake removes its own folder. A --socket path can be in
		// another folder.
		var paths []string
		if !slices.Contains(args, "--socket") {
			paths = append(paths, socket)
		}
		for _, p := range append(paths, f.lines[envTokenFile], f.lines[envTLSBundle]) {
			if p == "" {
				continue
			}
			if _, err := os.Stat(filepath.Dir(p)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the folder of %s is still there: %v", p, err)
			}
		}
	})
	return f
}

// newClient returns a client of host.
func newClient(t *testing.T, host string, opts ...client.Option) *client.Client {
	t.Helper()
	c, err := client.New(host, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// sandboxNames returns the names of the sandboxes, or fails the test.
func sandboxNames(t *testing.T, c *client.Client) []string {
	t.Helper()
	list, err := c.ListSandboxes(t.Context(), nil)
	if err != nil {
		t.Fatalf("list the sandboxes: %v", err)
	}
	var names []string
	for _, sb := range list {
		names = append(names, sb.Name)
	}
	return names
}

var fixtureNames = []string{nameClaude, nameCodex, nameShell}

// execOutput runs cmd in the sandbox sdk-claude, and returns the output
// and the exit code.
func execOutput(t *testing.T, c *client.Client, cmd ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	x, err := c.CreateExec(ctx, nameClaude, api.ExecCreate{Cmd: &cmd})
	if err != nil {
		t.Fatalf("create the exec: %v", err)
	}
	var out bytes.Buffer
	s, err := c.Attach(ctx, x.Id, client.AttachOptions{Stdin: strings.NewReader(""), Stdout: &out})
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	code, err := s.Wait()
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	return out.String(), code
}

func TestFakeUnixSocket(t *testing.T) {
	f := startFake(t)
	if want := []string{envSocket, envHost}; !slices.Equal(f.order, want) {
		t.Fatalf("ready lines %v, want %v", f.order, want)
	}
	socket := f.lines[envSocket]
	if f.lines[envHost] != "unix://"+socket {
		t.Errorf("host %q, socket %q", f.lines[envHost], socket)
	}
	if fi, err := os.Stat(filepath.Dir(socket)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("folder of the fake: %v, %v", fi, err)
	}
	c := newClient(t, f.lines[envHost])
	ctx := t.Context()
	if names := sandboxNames(t, c); !slices.Equal(names, fixtureNames) {
		t.Errorf("sandboxes %v, want %v", names, fixtureNames)
	}
	sb, err := c.GetSandbox(ctx, idClaude)
	if err != nil || sb.Name != nameClaude || !sb.CreatedAt.Equal(fixtureTime.Add(-2*time.Hour)) || sb.CpuUsageNs == nil {
		t.Errorf("sandbox %+v, %v", sb, err)
	}
	templates, err := c.ListTemplates(ctx)
	if err != nil || len(templates) != 3 {
		t.Errorf("templates %d, %v", len(templates), err)
	}
	secrets, err := c.ListSecrets(ctx)
	if err != nil || len(secrets) != 2 {
		t.Errorf("secrets %d, %v", len(secrets), err)
	}
	rules, err := c.ListPolicyRules(ctx, nil)
	if err != nil || len(rules) != 3 {
		t.Errorf("rules %d, %v", len(rules), err)
	}
	log, err := c.PolicyLog(ctx, nil)
	if err != nil || len(log) != 3 {
		t.Errorf("log %d records, %v", len(log), err)
	}
	rc, err := c.CopyFrom(ctx, nameClaude, fixtureFilePath, false)
	if err != nil {
		t.Fatalf("copy the test file: %v", err)
	}
	tr := tar.NewReader(rc)
	hdr, err := tr.Next()
	if err != nil || hdr.Name != fixtureFileName {
		t.Fatalf("tar entry %+v, %v", hdr, err)
	}
	data, _ := io.ReadAll(tr)
	rc.Close()
	if string(data) != fixtureFileText {
		t.Errorf("test file %q", data)
	}
	// As in the daemon, a sandbox that does not run gives no files.
	if _, err := c.CopyFrom(ctx, nameCodex, fixtureFilePath, false); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("copy from a stopped sandbox: %v", err)
	}
	if out, code := execOutput(t, c, "echo", "hello", "sdk"); out != "hello sdk\n" || code != 0 {
		t.Errorf("exec: %q, exit %d", out, code)
	}
	if _, code := execOutput(t, c, "exit", "3"); code != 3 {
		t.Errorf("exec exit 3: exit %d", code)
	}
	info, err := c.SystemInfo(ctx)
	if err != nil || info.Client == nil || info.Client.Transport != api.ClientAccessTransportLocal || info.Client.Scope != api.TokenScopeAdmin {
		t.Errorf("system info %+v, %v", info, err)
	}
	if apps, err := c.ListApprovals(ctx); err != nil || len(apps) != 0 {
		t.Errorf("approvals %v, %v", apps, err)
	}
}

func TestFakeSocketFlag(t *testing.T) {
	dir, err := os.MkdirTemp("", "spt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "x.sock")
	f := startFake(t, "--socket", sock)
	if f.lines[envSocket] != sock || f.lines[envHost] != "unix://"+sock {
		t.Errorf("lines %v", f.lines)
	}
	if names := sandboxNames(t, newClient(t, f.lines[envHost])); len(names) != 3 {
		t.Errorf("sandboxes %v", names)
	}
}

func TestFakeEventsAndApproval(t *testing.T) {
	f := startFake(t, "--events", "20ms", "--approval", "--op-polls", "2")
	c := newClient(t, f.lines[envHost])
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	apps, err := c.ListApprovals(ctx)
	if err != nil || len(apps) != 1 || apps[0].Id != approvalID || apps[0].Process == nil || !apps[0].ExpiresAt.After(time.Now()) {
		t.Fatalf("approvals %+v, %v", apps, err)
	}
	pol, err := c.GetPolicy(ctx)
	if err != nil || !pol.Approvals.Enabled {
		t.Errorf("policy %+v, %v", pol, err)
	}
	s, err := c.Events(ctx, client.EventFilter{Types: []string{"network.decision"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ev, err := s.Next()
	if err != nil || ev.Type != "network.decision" || ev.Data["host"] == nil || ev.Sandbox == nil || *ev.Sandbox != nameClaude {
		t.Errorf("event %+v, %v", ev, err)
	}
	// The op-polls flag: an operation finishes after two polls.
	op, err := c.StartSandbox(ctx, nameCodex)
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.GetOperation(ctx, op.Id)
	if err != nil || first.State == api.OperationStateSucceeded {
		t.Errorf("first poll %+v, %v", first, err)
	}
}

func TestFakeRequireToken(t *testing.T) {
	f := startFake(t, "--require-token", "--scope", "read")
	if want := []string{envSocket, envTokenFile, envHost}; !slices.Equal(f.order, want) {
		t.Fatalf("ready lines %v, want %v", f.order, want)
	}
	value := readTokenFile(t, f.lines[envTokenFile])
	ctx := t.Context()
	if _, err := newClient(t, f.lines[envHost]).ListSandboxes(ctx, nil); !client.IsUnauthenticated(err) {
		t.Errorf("no token: %v", err)
	}
	c := newClient(t, f.lines[envHost], client.WithToken(value))
	if names := sandboxNames(t, c); len(names) != 3 {
		t.Errorf("sandboxes %v", names)
	}
	if _, err := c.PutSecret(ctx, "user", "github", "value-of-the-test"); !client.IsForbidden(err) {
		t.Errorf("put a secret with the read scope: %v", err)
	}
	info, err := c.SystemInfo(ctx)
	if err != nil || info.Client == nil || info.Client.Scope != api.TokenScopeRead || info.Client.TokenName == nil || *info.Client.TokenName != fakeTokenName {
		t.Errorf("system info %+v, %v", info, err)
	}
}

// readTokenFile reads the token file of the fake, and checks its mode.
func readTokenFile(t *testing.T, path string) string {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode of %s: %v", path, fi.Mode())
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	value := strings.TrimSpace(string(b))
	if !strings.HasPrefix(value, "sandpit_") {
		t.Fatalf("the token file has no token")
	}
	return value
}

func TestFakeTLS(t *testing.T) {
	f := startFake(t, "--tls", "127.0.0.1:0", "--events", "20ms")
	if want := []string{envSocket, envTokenFile, envTLSBundle, envHost}; !slices.Equal(f.order, want) {
		t.Fatalf("ready lines %v, want %v", f.order, want)
	}
	host := f.lines[envHost]
	if !strings.HasPrefix(host, "tcp://127.0.0.1:") {
		t.Fatalf("host %q", host)
	}
	bundlePath := f.lines[envTLSBundle]
	data, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(bundlePath); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode of the bundle: %v, %v", fi, err)
	}
	b, err := client.ParseTLSBundle(data)
	if err != nil {
		t.Fatalf("parse the bundle: %v", err)
	}
	if b.Host != host || b.Token.Value != readTokenFile(t, f.lines[envTokenFile]) || b.Token.Token.Scope != api.TokenScopeAdmin {
		t.Errorf("bundle host %q, token %+v", b.Host, b.Token.Token)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	c := newClient(t, host, client.WithTLSBundle(bundlePath))
	info, err := c.SystemInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cl := info.Client; cl == nil || cl.Transport != api.ClientAccessTransportTLS || cl.CertificateSubject == nil ||
		*cl.CertificateSubject != "CN="+fakeTokenName || cl.TokenId == nil || *cl.TokenId != b.Token.Token.Id {
		t.Errorf("client access %+v", info.Client)
	}
	if names := sandboxNames(t, c); !slices.Equal(names, fixtureNames) {
		t.Errorf("sandboxes %v", names)
	}
	// An event stream and a WebSocket stream pass the TLS listener.
	s, err := c.Events(ctx, client.EventFilter{Types: []string{"network.decision"}})
	if err != nil {
		t.Fatal(err)
	}
	if ev, err := s.Next(); err != nil || ev.Type != "network.decision" {
		t.Errorf("event %+v, %v", ev, err)
	}
	s.Close()
	if out, code := execOutput(t, c, "echo", "over", "tls"); out != "over tls\n" || code != 0 {
		t.Errorf("exec: %q, exit %d", out, code)
	}

	t.Run("another token", func(t *testing.T) {
		other, err := c.CreateToken(ctx, api.TokenCreate{Name: "other", Scope: api.TokenScopeAdmin})
		if err != nil {
			t.Fatal(err)
		}
		c2 := newClient(t, host, client.WithTLSBundle(bundlePath), client.WithToken(other.Value))
		_, err = c2.ListSandboxes(ctx, nil)
		if !client.IsUnauthenticated(err) || !strings.Contains(err.Error(), "does not belong to the client certificate") {
			t.Errorf("token of another certificate: %v", err)
		}
	})
	t.Run("no token", func(t *testing.T) {
		cfg, err := client.TLSBundleConfig(b)
		if err != nil {
			t.Fatal(err)
		}
		c3 := newClient(t, host, client.WithTLSConfig(cfg))
		if _, err := c3.ListSandboxes(ctx, nil); !client.IsUnauthenticated(err) {
			t.Errorf("no token: %v", err)
		}
	})
	t.Run("socket needs a token", func(t *testing.T) {
		_, err := newClient(t, "unix://"+f.lines[envSocket]).ListSandboxes(ctx, nil)
		if !client.IsUnauthenticated(err) {
			t.Errorf("socket with no token: %v", err)
		}
	})
	t.Run("handshake", func(t *testing.T) {
		addr := strings.TrimPrefix(host, "tcp://")
		cfg, err := client.TLSBundleConfig(b)
		if err != nil {
			t.Fatal(err)
		}
		old := cfg.Clone()
		old.MinVersion, old.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
		if conn, err := tls.Dial("tcp", addr, old); err == nil {
			conn.Close()
			t.Error("a TLS 1.2 handshake passed")
		}
		noCert := &tls.Config{RootCAs: cfg.RootCAs, MinVersion: tls.VersionTLS13, ServerName: "127.0.0.1"}
		if conn, err := tls.Dial("tcp", addr, noCert); err == nil {
			// In TLS 1.3, the client sees the refusal of the server at the
			// first read.
			_, err = conn.Read(make([]byte, 1))
			conn.Close()
			if err == nil {
				t.Error("a connection with no client certificate passed")
			}
		}
	})
}

func TestFakeTLSLocalhost(t *testing.T) {
	f := startFake(t, "--tls", "localhost:0")
	c := newClient(t, f.lines[envHost], client.WithTLSBundle(f.lines[envTLSBundle]))
	if names := sandboxNames(t, c); len(names) != 3 {
		t.Errorf("sandboxes %v", names)
	}
}

func TestCertTokenID(t *testing.T) {
	ca, err := newTestCA(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	certPEM, _, err := ca.clientCert("abcdefghijklmnop", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cert := parseCertPEM(t, certPEM)
	if id, found, valid := certTokenID(cert); id != "abcdefghijklmnop" || !found || !valid {
		t.Errorf("certTokenID = %q, %v, %v", id, found, valid)
	}
	if !slices.Contains(cert.ExtKeyUsage, x509.ExtKeyUsageClientAuth) {
		t.Errorf("the client certificate has no client authentication usage")
	}
	two := *cert
	two.URIs = append(slices.Clone(cert.URIs), cert.URIs[0])
	if _, found, valid := certTokenID(&two); !found || valid {
		t.Errorf("two URIs: found %v, valid %v", found, valid)
	}
	u := *cert.URIs[0]
	u.Opaque = "token:ABCDEFGHIJKLMNOP"
	bad := *cert
	bad.URIs = []*url.URL{&u}
	if _, found, valid := certTokenID(&bad); !found || valid {
		t.Errorf("upper-case ID: found %v, valid %v", found, valid)
	}
	none := *cert
	none.URIs = nil
	if _, found, valid := certTokenID(&none); found || !valid {
		t.Errorf("no URI: found %v, valid %v", found, valid)
	}
}

// parseCertPEM parses one PEM certificate.
func parseCertPEM(t *testing.T, data []byte) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatal("not a PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestStopOnEOF(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	code := make(chan int, 1)
	go func() {
		code <- run(context.Background(), []string{"--stop-on-eof"}, inR, outW, io.Discard)
		outW.Close()
	}()
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	inW.Close()
	select {
	case c := <-code:
		if c != 0 {
			t.Errorf("exit code %d", c)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the fake did not stop at the end of stdin")
	}
}

func TestFlags(t *testing.T) {
	var stderr bytes.Buffer
	if c := run(t.Context(), []string{"--help"}, nil, io.Discard, &stderr); c != 0 || !strings.Contains(stderr.String(), "Usage: sandpit-sdk-fake") {
		t.Errorf("--help: exit %d, %q", c, stderr.String())
	}
	for _, args := range [][]string{
		{"--nope"}, {"extra"}, {"--events", "-1s"}, {"--drop-events", "-1"}, {"--op-polls", "0"},
		{"--scope", "root"}, {"--tls", "0.0.0.0:0"}, {"--tls", "192.0.2.1:0"}, {"--tls", "example.com:0"},
		{"--tls", "127.0.0.1"}, {"--tls", "127.0.0.1:70000"}, {"--socket", "/" + strings.Repeat("a", maxSocketPath)},
	} {
		stderr.Reset()
		if c := run(t.Context(), args, nil, io.Discard, &stderr); c != 2 || stderr.Len() == 0 {
			t.Errorf("%v: exit %d, %q", args, c, stderr.String())
		}
	}
}

func TestIsSSHName(t *testing.T) {
	for name, want := range map[string]bool{
		"ssh": true, "/usr/bin/ssh": true, "SSH.EXE": true, "./ssh.exe": true,
		"sandpit-sdk-fake": false, "/tmp/ssh/fake": false, "sshd": false, "": false,
	} {
		if got := isSSHName(name); got != want {
			t.Errorf("isSSHName(%q) = %v", name, got)
		}
	}
}

func TestParseSSHArgs(t *testing.T) {
	base := []string{"-o", "BatchMode=yes"}
	cmd := []string{"sandpit", "system", "dial-stdio"}
	join := func(parts ...[]string) []string { return slices.Concat(parts...) }
	good := []struct {
		args []string
		want sshTarget
	}{
		{join(base, []string{"--", "host"}, cmd), sshTarget{dest: "host"}},
		{join(base, []string{"-p", "2222", "--", "me@host"}, cmd, []string{"--socket", "/run/s.sock"}),
			sshTarget{dest: "me@host", port: "2222", socket: "/run/s.sock"}},
	}
	for _, g := range good {
		got, err := parseSSHArgs(g.args)
		if err != nil || got != g.want {
			t.Errorf("parseSSHArgs(%q) = %+v, %v", g.args, got, err)
		}
	}
	bad := [][]string{
		nil,
		join([]string{"-o", "BatchMode=no", "--", "host"}, cmd),
		join(base, []string{"host"}, cmd),
		join(base, []string{"-p", "0", "--", "host"}, cmd),
		join(base, []string{"-p", "+22", "--", "host"}, cmd),
		join(base, []string{"-p"}),
		join(base, []string{"--", "-oProxyCommand=x"}, cmd),
		join(base, []string{"--", "-me@host"}, cmd),
		join(base, []string{"--", "@host"}, cmd),
		join(base, []string{"--", "me@"}, cmd),
		join(base, []string{"--", "a@b@c"}, cmd),
		join(base, []string{"--", "host", "sandpit", "system"}),
		join(base, []string{"--", "host", "sh", "-c", "x"}),
		join(base, []string{"--", "host"}, cmd, []string{"--socket"}),
		join(base, []string{"--", "host"}, cmd, []string{"--socket", ""}),
		join(base, []string{"--", "host"}, cmd, []string{"--other", "x"}),
	}
	for _, args := range bad {
		if got, err := parseSSHArgs(args); err == nil {
			t.Errorf("parseSSHArgs(%q) = %+v, no error", args, got)
		}
	}
}

func TestRunSSHErrors(t *testing.T) {
	good := []string{"-o", "BatchMode=yes", "--", "me@fake.example", "sandpit", "system", "dial-stdio", "--socket", "/nonexistent/d.sock"}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	cases := []struct {
		name string
		args []string
		env  map[string]string
		code int
		want string
	}{
		{"bad arguments", []string{"-o", "BatchMode=yes", "host"}, nil, 255, "the arguments must be: " + sshUsage},
		{"unknown mode", good, map[string]string{envSSHMode: "nope"}, 2, "unknown " + envSSHMode},
		{"hostkey", good, map[string]string{envSSHMode: "hostkey"}, 255, "Host key verification failed."},
		{"denied", good, map[string]string{envSSHMode: "denied"}, 255, "me@fake.example: Permission denied (publickey)."},
		{"resolve", good, map[string]string{envSSHMode: "resolve"}, 255, "Could not resolve hostname fake.example:"},
		{"notfound", good, map[string]string{envSSHMode: "notfound"}, 127, "sandpit: command not found"},
		{"nodaemon mode", good, map[string]string{envSSHMode: "nodaemon"}, 1, noDaemonMessage},
		{"no socket", good, nil, 1, noDaemonMessage + " (/nonexistent/d.sock: "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := runSSH(t.Context(), c.args, strings.NewReader(""), io.Discard, &stderr, env(c.env))
			if code != c.code || !strings.Contains(stderr.String(), c.want) {
				t.Errorf("exit %d, stderr %q; want %d, %q", code, stderr.String(), c.code, c.want)
			}
		})
	}
	t.Run("log", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "ssh.log")
		for range 2 {
			runSSH(t.Context(), good, strings.NewReader(""), io.Discard, io.Discard, env(map[string]string{envSSHLog: log, envSSHMode: "hostkey"}))
		}
		lines := readSSHLog(t, log)
		if len(lines) != 2 || !slices.Equal(lines[0], good) {
			t.Errorf("log %q", lines)
		}
	})
}

// readSSHLog reads the argument log of the ssh mode.
func readSSHLog(t *testing.T, path string) [][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var args []string
		if err := json.Unmarshal([]byte(line), &args); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, args)
	}
	return out
}

// sshLink makes a link named ssh to the test binary, and makes the test
// binary run the program. It returns the path of the link.
func sshLink(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the test needs a symbolic link")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "ssh")
	if err := os.Symlink(exe, link); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	t.Setenv(envTestMain, "1")
	return link
}

func TestSSHTransport(t *testing.T) {
	link := sshLink(t)
	f := startFake(t)
	socket := f.lines[envSocket]
	log := filepath.Join(t.TempDir(), "ssh.log")
	t.Setenv(envSSHLog, log)
	t.Setenv(envSocket, "")
	t.Setenv(envSSHMode, "")

	c := newClient(t, "ssh://sdk@fakehost:2222"+socket, client.WithSSHCommand(link))
	if names := sandboxNames(t, c); !slices.Equal(names, fixtureNames) {
		t.Errorf("sandboxes %v", names)
	}
	if out, code := execOutput(t, c, "echo", "over", "ssh"); out != "over ssh\n" || code != 0 {
		t.Errorf("exec: %q, exit %d", out, code)
	}
	want := []string{"-o", "BatchMode=yes", "-p", "2222", "--", "sdk@fakehost", "sandpit", "system", "dial-stdio", "--socket", socket}
	lines := readSSHLog(t, log)
	if len(lines) == 0 || !slices.Equal(lines[0], want) {
		t.Errorf("ssh arguments %q, want %q", lines, want)
	}

	t.Run("socket from the environment", func(t *testing.T) {
		t.Setenv(envSocket, socket)
		// A change in the fake shows that the client uses the same fake.
		if _, err := newClient(t, f.lines[envHost]).PutSecret(t.Context(), "user", "openai", "value-of-the-test"); err != nil {
			t.Fatal(err)
		}
		c := newClient(t, "ssh://fakehost", client.WithSSHCommand(link))
		if secrets, err := c.ListSecrets(t.Context()); err != nil || len(secrets) != 3 {
			t.Errorf("secrets %d, %v", len(secrets), err)
		}
	})
	t.Run("own fake", func(t *testing.T) {
		c := newClient(t, "ssh://fakehost", client.WithSSHCommand(link))
		if names := sandboxNames(t, c); !slices.Equal(names, fixtureNames) {
			t.Errorf("sandboxes %v", names)
		}
	})
	t.Run("host key", func(t *testing.T) {
		t.Setenv(envSSHMode, "hostkey")
		c := newClient(t, "ssh://fakehost", client.WithSSHCommand(link))
		_, err := c.ListSandboxes(t.Context(), nil)
		var se *client.SSHError
		if !errors.As(err, &se) || se.ExitCode != 255 || !strings.Contains(se.Stderr, "Host key verification failed") {
			t.Errorf("error %v", err)
		}
	})
}
