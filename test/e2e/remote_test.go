//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of a remote daemon (docs/remote.md): over SSH with the sshd of
// StartSSHD, over the remote socket, and over the TLS listener. A remote
// client is a CLI with its own folders and no daemon (newRemoteCLI), so it
// cannot use the local daemon by mistake. The server and the client are on
// the same computer, so a server path is also a path of the test.

// newRemoteCLI returns a CLI with its own folders and no daemon: the
// computer of a client. Run, RunWith and MustRun work. The methods that
// need a daemon of its own do not.
func newRemoteCLI(t testing.TB) *Daemon {
	t.Helper()
	requireSuite(t)
	c, err := newDaemon("cli-"+sanitize(t.Name()), WithoutTemplate())
	if err != nil {
		t.Fatalf("make the folders of a client CLI: %v", err)
	}
	t.Cleanup(func() { c.removeFolders(t.Logf) })
	return c
}

// remoteTLSSettings are the settings of a daemon with a TLS listener on
// 127.0.0.1:port. The server certificate has the name 127.0.0.1, so the
// client bundles have the host tcp://127.0.0.1:PORT.
func remoteTLSSettings(port int) map[string]any {
	return map[string]any{"remote": map[string]any{"tls": map[string]any{
		"listen": "127.0.0.1:" + strconv.Itoa(port),
		"names":  []any{"127.0.0.1"},
	}}}
}

// newTLSDaemon makes a daemon with a TLS listener, and returns it with the
// tcp:// URL of the listener.
func newTLSDaemon(t testing.TB, opts ...DaemonOption) (*Daemon, string) {
	t.Helper()
	port := freeHostPort(t, "127.0.0.1")
	d := NewDaemon(t, append(opts, WithSettings(remoteTLSSettings(port)))...)
	return d, fmt.Sprintf("tcp://127.0.0.1:%d", port)
}

// createBundle runs "sandpit system tls client create NAME --scope SCOPE"
// on the server d, and returns the path of the bundle file.
func createBundle(t testing.TB, d *Daemon, name, scope string, extra ...string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "sandpit-tls-"+name+".json")
	d.MustRun(t, append([]string{"system", "tls", "client", "create", name, "--scope", scope, "-o", file}, extra...)...)
	return file
}

// readBundle reads a client bundle file.
func readBundle(t testing.TB, file string) *api.TLSClientBundle {
	t.Helper()
	b, err := client.ParseTLSBundle([]byte(readFile(t, file)))
	if err != nil {
		t.Fatalf("read the client bundle %s: %v", file, err)
	}
	return b
}

// systemInfo runs "sandpit --format json system info" with the options o
// and args before it, and returns the result.
func systemInfo(t testing.TB, cli *Daemon, o RunOptions, args ...string) api.SystemInfo {
	t.Helper()
	r := cli.RunWith(t, o, append(args, "--format", "json", "system", "info")...)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	var info api.SystemInfo
	if err := json.Unmarshal([]byte(r.Stdout), &info); err != nil {
		t.Fatalf("read the output of system info: %v\n%s", err, r)
	}
	return info
}

// wantAccess checks the client access of a system info.
func wantAccess(t testing.TB, what string, info api.SystemInfo, scope api.TokenScope, transport api.ClientAccessTransport) {
	t.Helper()
	if info.Client == nil || info.Client.Scope != scope || info.Client.Transport != transport {
		t.Errorf("%s: client access %+v, want the %s scope over %s", what, info.Client, scope, transport)
	}
}

// tokenSecret returns the secret part of a token value.
func tokenSecret(t testing.TB, value string) string {
	t.Helper()
	if _, _, err := tokens.Parse(value); err != nil {
		t.Fatalf("the token value is not valid: %v", err)
	}
	return value[len(tokens.Prefix)+tokens.IDLength+1:]
}

// noSecretIn checks that no file in files holds one of secrets. A file
// that does not exist is not an error.
func noSecretIn(t testing.TB, files []string, secrets ...string) {
	t.Helper()
	for _, path := range files {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for i, s := range secrets {
			if s != "" && bytes.Contains(data, []byte(s)) {
				t.Errorf("%s holds secret %d", path, i)
			}
		}
	}
}

// remoteSandbox runs "sandpit run -d shell" with the template of the tests
// and no PATH through the CLI cli, with the options o and the args before
// it. It checks that the CLI made a mountless sandbox, and returns the
// name. The cleanup of the server daemon d removes it.
func remoteSandbox(t testing.TB, d, cli *Daemon, o RunOptions, args ...string) string {
	t.Helper()
	name := UniqueName("remote")
	r := cli.RunWith(t, o, append(args, "run", "-d", "shell", "--template", Template(), "--name", name)...)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	d.CleanupSandbox(t, name)
	if !strings.Contains(r.Stderr, "you gave no PATH, so the sandbox is mountless") {
		t.Errorf("run with no PATH on a remote host: no line about the mountless sandbox\n%s", r)
	}
	sb := d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	if sb.Mode != api.Mountless {
		t.Errorf("the sandbox of a remote run with no PATH has the mode %s, want mountless", sb.Mode)
	}
	return name
}

// TestRemoteSSH checks a remote daemon over SSH with the CLI of another
// computer: the errors with no token and with an unknown host key, host
// add, ls, run --detach with no PATH, exec, cp in both directions, attach
// in a terminal, policy log --follow, and a key that can only run
// dial-stdio.
func TestRemoteSSH(t *testing.T) {
	d := NewDaemon(t)
	s := StartSSHD(t, d)
	cli := newRemoteCLI(t)

	// The remote socket needs a token.
	r := s.Run(t, cli, "--host", s.URL, "ls")
	wantFail(t, r, 125, "this connection needs an API token", "Hint:")

	// ssh refuses a server with a host key that it does not know, and the
	// CLI tells what to do.
	r = cli.RunWith(t, RunOptions{Env: s.UnknownKeyEnv}, "--host", s.URL, "ls")
	wantFail(t, r, 125, "Host key verification failed", "check and accept its host key")

	// host add makes a run token on the server through ssh.
	r = s.MustRun(t, cli, "host", "add", "build", s.URL)
	if !strings.Contains(r.Stdout, "Saved host build: "+s.URL+" (access run over ssh, version ") {
		t.Errorf("host add over SSH:\n%s", r)
	}
	s.MustRun(t, cli, "--host", "build", "ls")
	wantAccess(t, "system info over SSH", systemInfo(t, cli, RunOptions{Env: s.Env}, "--host", "build"), api.TokenScopeRun, api.ClientAccessTransportSSH)

	// A run token with no roots makes a mountless sandbox. exec runs a
	// command in it.
	name := remoteSandbox(t, d, cli, RunOptions{Env: s.Env}, "--host", "build")
	r = s.MustRun(t, cli, "--host", "build", "exec", name, "--", "sh", "-c", "echo remote-$((6 * 7))")
	if strings.TrimSpace(r.Stdout) != "remote-42" {
		t.Errorf("exec over SSH: %q", r.Stdout)
	}

	// cp sends a file of the client to the sandbox, and back.
	local := t.TempDir()
	writeFile(t, filepath.Join(local, "in.txt"), "from the client\n")
	s.MustRun(t, cli, "--host", "build", "cp", filepath.Join(local, "in.txt"), name+":/tmp/in.txt")
	if out := s.MustRun(t, cli, "--host", "build", "exec", name, "--", "cat", "/tmp/in.txt").Stdout; out != "from the client\n" {
		t.Errorf("the file that cp sent over SSH: %q", out)
	}
	s.MustRun(t, cli, "--host", "build", "exec", name, "--", "sh", "-c", "echo from the sandbox > /tmp/out.txt")
	s.MustRun(t, cli, "--host", "build", "cp", name+":/tmp/out.txt", filepath.Join(local, "out.txt"))
	if got := readFile(t, filepath.Join(local, "out.txt")); got != "from the sandbox\n" {
		t.Errorf("the file that cp got over SSH: %q", got)
	}

	t.Run("attach", func(t *testing.T) {
		tm := cli.startTermEnv(t, s.Env, "--host", "build", "attach", name)
		tm.Expect("Press Ctrl-P Ctrl-Q to detach.", termTimeout)
		tm.Send("echo attached-$((6 * 7))\r")
		tm.Expect("attached-42", termTimeout)
		tm.Send(detachKeys)
		tm.Expect("Detached from "+name+".", termTimeout)
		if code := tm.Wait(time.Minute); code != 0 {
			t.Fatalf("attach over SSH: exit code %d after a detach; output:\n%q", code, tm.Output())
		}
	})

	t.Run("policy log follow", func(t *testing.T) {
		host := "remote-" + strings.TrimPrefix(UniqueName("x"), "x-") + ".example.com"
		followRecord(t, cli, s.Env, []string{"--host", "build"}, name, host, func() {
			d.Get(t, name, fetch{URL: "https://" + host + "/"})
		})
	})

	t.Run("forced command", func(t *testing.T) {
		// A key with command="sandpit system dial-stdio" reaches the
		// daemon, but it cannot make a token: add takes one on stdin.
		r := cli.RunWith(t, RunOptions{Env: s.RestrictedEnv}, "host", "add", "restricted-boot", s.URL)
		if r.Code == 0 {
			t.Errorf("host add made a token through a key that can only run dial-stdio\n%s", r)
		}
		value := strings.TrimSpace(d.MustRun(t, "token", "create", "restricted", "--scope", "read").Stdout)
		r = cli.RunWith(t, RunOptions{Env: s.RestrictedEnv, Stdin: strings.NewReader(value + "\n")}, "host", "add", "restricted", s.URL, "--token-stdin")
		if r.Code != 0 || !strings.Contains(r.Stdout, "access read over ssh") {
			t.Fatalf("host add --token-stdin with the restricted key:\n%s", r)
		}
		r = cli.RunWith(t, RunOptions{Env: s.RestrictedEnv}, "--host", "restricted", "ls", "-q")
		if r.Code != 0 || !strings.Contains(r.Stdout, name) {
			t.Errorf("ls with the restricted key:\n%s", r)
		}
	})

	// No log and no file of the client has the token of the host.
	list := d.MustRun(t, "--format", "json", "token", "ls").Stdout
	if strings.Contains(list, tokens.Prefix) {
		t.Errorf("token ls shows a token value:\n%s", list)
	}
	noTokenIn(t, cli.Paths.HostsFile(), d.LogPath, d.Paths.DaemonLog())
}

// tokenValue matches an API token value (see package tokens).
var tokenValue = regexp.MustCompile(`sandpit_[a-z2-7]{16}_[A-Za-z0-9_-]{43}`)

// noTokenIn checks that no file in files holds an API token value. A file
// that does not exist is not an error.
func noTokenIn(t testing.TB, files ...string) {
	t.Helper()
	for _, path := range files {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range tokenValue.FindAll(data, -1) {
			if _, _, err := tokens.Parse(string(m)); err == nil {
				t.Errorf("%s holds an API token value", path)
				break
			}
		}
	}
}

// followRecord runs "sandpit policy log --follow --sandbox NAME" with the
// extra environment env and the args before it, and waits until it shows
// the deny record of a request to host. trigger makes the request; it runs
// again every 2 seconds, because the command can start to listen after the
// first request.
func followRecord(t testing.TB, cli *Daemon, env, args []string, name, host string, trigger func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := cli.Command(ctx, append(args, "--format", "json", "policy", "log", "--follow", "--sandbox", name)...)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	lines := make(chan string, 100)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	deadline := time.After(recordTimeout)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	trigger()
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("policy log --follow ended; stderr:\n%s", stderr.String())
			}
			var rec api.NetworkRecord
			if err := json.Unmarshal([]byte(l), &rec); err != nil {
				t.Fatalf("policy log --follow wrote a line that is not a JSON record: %v\n%s", err, l)
			}
			if rec.Host == host && rec.Decision == "deny" {
				return
			}
		case <-tick.C:
			trigger()
		case <-deadline:
			t.Fatalf("policy log --follow showed no deny record for %s in %v; stderr:\n%s", host, recordTimeout, stderr.String())
		}
	}
}

// startTermEnv is StartTerm with more environment variables, for example
// the ssh wrapper of StartSSHD. It also sets TERM, because the rootless
// script passes no TERM.
func (d *Daemon) startTermEnv(t testing.TB, env []string, args ...string) *Term {
	t.Helper()
	cmd := d.Command(context.Background(), args...)
	cmd.Env = append(cmd.Env, "TERM=xterm-256color")
	cmd.Env = append(cmd.Env, env...)
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 120})
	if errors.Is(err, pty.ErrUnsupported) {
		t.Skipf("the harness has no pseudo terminal on %s", runtime.GOOS)
	}
	if err != nil {
		t.Fatalf("start sandpit %s in a terminal: %v", strings.Join(args, " "), err)
	}
	tm := &Term{t: t, cmd: cmd, pty: f, read: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(tm.read)
		buf := make([]byte, 4096)
		for {
			n, err := f.Read(buf)
			if n > 0 {
				tm.mu.Lock()
				tm.out.Write(buf[:n])
				tm.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		tm.mu.Lock()
		tm.err = err
		tm.mu.Unlock()
		close(tm.done)
	}()
	t.Cleanup(func() {
		select {
		case <-tm.done:
		default:
			_ = cmd.Process.Kill()
			<-tm.done
		}
		f.Close()
	})
	return tm
}

// TestHostAddOverSSH checks the saved hosts over SSH: the scopes of the
// token that host add makes, a token with roots on stdin, paths on the
// server, a socket in the URL, host use, host rm and the errors of add.
func TestHostAddOverSSH(t *testing.T) {
	d := NewDaemon(t)
	s := StartSSHD(t, d)
	cli := newRemoteCLI(t)
	ws := NewWorkspace(t)

	// add makes a token on the server with the name of this computer, "-"
	// and the host name. The default scope is run.
	s.MustRun(t, cli, "host", "add", "build", s.URL)
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	var list api.TokenList
	if err := json.Unmarshal([]byte(d.MustRun(t, "--format", "json", "token", "ls").Stdout), &list); err != nil {
		t.Fatal(err)
	}
	var made *api.Token
	for i := range list.Items {
		if strings.HasSuffix(list.Items[i].Name, "-build") {
			made = &list.Items[i]
		}
	}
	// The CLI cuts the first label of a long host name.
	label := strings.ToLower(strings.SplitN(hostname, ".", 2)[0])
	if keep := tokens.MaxNameLength - len("-build"); len(label) > keep {
		label = strings.TrimRight(label[:keep], "-_")
	}
	if made == nil || made.Scope != api.TokenScopeRun || !strings.HasPrefix(made.Name, label) {
		t.Errorf("the token that host add made: %+v (host name %s)", made, hostname)
	}

	// A run token with no roots cannot use a folder of the server.
	r := s.Run(t, cli, "--host", "build", "create", "shell", ws, "--template", Template(), "--no-start")
	wantFail(t, r, 125, "the token has no roots")

	// --scope admin makes an admin token.
	r = s.MustRun(t, cli, "host", "add", "build-admin", s.URL, "--scope", "admin")
	if !strings.Contains(r.Stdout, "access admin over ssh") {
		t.Errorf("host add --scope admin:\n%s", r)
	}
	s.MustRun(t, cli, "--host", "build-admin", "token", "ls")
	wantFail(t, s.Run(t, cli, "--host", "build", "token", "ls"), 125, "needs the admin scope")

	// A token with roots, made on the server, goes in with --token-stdin.
	// The CLI takes the workspace as a path on the server.
	value := strings.TrimSpace(d.MustRun(t, "token", "create", "rooted", "--scope", "run", "--root", ws).Stdout)
	r = cli.RunWith(t, RunOptions{Env: s.Env, Stdin: strings.NewReader(value + "\n")}, "host", "add", "rooted", s.URL, "--token-stdin")
	if r.Code != 0 || !strings.Contains(r.Stdout, "Saved host rooted: "+s.URL+" (access run over ssh") {
		t.Fatalf("host add --token-stdin:\n%s", r)
	}
	name := UniqueName("rooted")
	r = s.Run(t, cli, "--host", "rooted", "--format", "json", "create", "shell", ws, "--template", Template(), "--name", name)
	if r.Code != 0 {
		t.Fatalf("create with a workspace in the roots: %s", r)
	}
	d.CleanupSandbox(t, name)
	var sb api.Sandbox
	if err := json.Unmarshal([]byte(r.Stdout), &sb); err != nil || str(sb.Workspace) != ws {
		t.Errorf("the sandbox of a remote create: %+v, %v; want the workspace %s", sb, err, ws)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	writeFile(t, filepath.Join(ws, "server.txt"), "on the server\n")
	if out := s.MustRun(t, cli, "--host", "rooted", "exec", name, "--", "cat", GuestPath(t, ws)+"/server.txt").Stdout; out != "on the server\n" {
		t.Errorf("the workspace of a remote sandbox: %q", out)
	}
	// A relative path is not a path on the server.
	r = s.Run(t, cli, "--host", "rooted", "create", "shell", "relative/path", "--template", Template(), "--no-start")
	if r.Code == 0 || !strings.Contains(r.Stderr, "is not an absolute path on the server") {
		t.Errorf("create with a relative path on a remote host:\n%s", r)
	}
	// A folder outside the roots.
	r = s.Run(t, cli, "--host", "rooted", "create", "shell", t.TempDir(), "--template", Template(), "--no-start")
	wantFail(t, r, 125, "is not in the roots of the token")

	// The URL can name the socket on the server.
	r = s.MustRun(t, cli, "host", "add", "build-socket", s.URL+d.Paths.RemoteSocket())
	if !strings.Contains(r.Stdout, "access run over ssh") {
		t.Errorf("host add with a socket in the URL:\n%s", r)
	}

	// host ls shows the hosts and never a token.
	r = cli.MustRun(t, "host", "ls")
	for _, h := range []string{"build", "build-admin", "rooted", "build-socket"} {
		if !strings.Contains(r.Stdout, h) {
			t.Errorf("host ls has no %s:\n%s", h, r.Stdout)
		}
	}
	if strings.Contains(r.Stdout, tokens.Prefix) {
		t.Errorf("host ls shows a token:\n%s", r.Stdout)
	}

	// host use makes a host the default.
	s.MustRun(t, cli, "host", "use", "build")
	wantAccess(t, "system info with the current host", systemInfo(t, cli, RunOptions{Env: s.Env}), api.TokenScopeRun, api.ClientAccessTransportSSH)
	s.MustRun(t, cli, "host", "use", "local")

	// add refuses a name that a saved host has.
	r = s.Run(t, cli, "host", "add", "build", s.URL)
	if r.Code == 0 || !strings.Contains(r.Stderr, "a saved host has the name build") {
		t.Errorf("host add with a name that is taken:\n%s", r)
	}

	// rm removes the host and tells that the token stays on the server.
	r = cli.MustRun(t, "host", "rm", "build")
	if !strings.Contains(r.Stderr, "stays valid on the server") {
		t.Errorf("host rm:\n%s", r)
	}
	r = s.Run(t, cli, "--host", "build", "ls")
	if r.Code == 0 {
		t.Errorf("ls with a removed host:\n%s", r)
	}

	noTokenIn(t, cli.Paths.HostsFile(), d.LogPath, d.Paths.DaemonLog())
	noSecretIn(t, []string{d.LogPath, d.Paths.DaemonLog(), d.Paths.TokensFile()}, tokenSecret(t, value))
}

// TestRemoteSocketNeedsToken checks the remote socket of a daemon: each
// request needs a token, a token has its scope, and with remote.ssh off
// the daemon has no remote socket.
func TestRemoteSocketNeedsToken(t *testing.T) {
	d := NewDaemon(t, WithoutTemplate())
	sock := d.Paths.RemoteSocket()
	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatalf("the daemon has no remote socket with the default settings: %v", err)
	}
	if fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("the remote socket has the mode %v, want a socket that only its user can use", fi.Mode())
	}
	host := hostURL(sock)
	ctx := Context(t)

	// No token: 401, with the SDK and with the CLI.
	c, err := client.New(host)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListSandboxes(ctx, nil); !client.IsUnauthenticated(err) {
		t.Errorf("list on the remote socket with no token: %v, want 401", err)
	}
	wantFail(t, d.Run(t, "--host", host, "ls"), 125, "this connection needs an API token", "sandpit token create")

	// A run token has the run scope over the remote socket.
	value := strings.TrimSpace(d.MustRun(t, "token", "create", "socket", "--scope", "run").Stdout)
	withToken := RunOptions{Env: []string{"SANDPIT_TOKEN=" + value}}
	wantAccess(t, "system info on the remote socket", systemInfo(t, d, withToken, "--host", host), api.TokenScopeRun, api.ClientAccessTransportSSH)
	wantFail(t, d.RunWith(t, withToken, "--host", host, "token", "ls"), 125, "needs the admin scope")

	// A wrong token: 401.
	wrong := value[:len(value)-4] + "AAAA"
	if wrong == value {
		wrong = value[:len(value)-4] + "BBBB"
	}
	wantFail(t, d.RunWith(t, RunOptions{Env: []string{"SANDPIT_TOKEN=" + wrong}}, "--host", host, "ls"), 125,
		"the token is not valid or revoked")

	// With remote.ssh off, the daemon removes the remote socket.
	d.WriteSettings(t, map[string]any{"remote": map[string]any{"ssh": false}})
	d.Restart(t)
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the remote socket with remote.ssh off: %v, want no socket", err)
	}
	noSecretIn(t, []string{d.LogPath, d.Paths.DaemonLog()}, tokenSecret(t, value))
}

// TestRemoteTLS checks a remote daemon over the TLS listener: client
// bundles, host add --bundle, SANDPIT_TLS_BUNDLE, doctor, scope errors, a
// client with no certificate, a certificate of another CA, a certificate
// with the token of another bundle, and a revoked token.
func TestRemoteTLS(t *testing.T) {
	d, host := newTLSDaemon(t)
	cli := newRemoteCLI(t)

	if r := d.MustRun(t, "system", "tls", "info"); !strings.Contains(r.Stdout, strings.TrimPrefix(host, "tcp://")) {
		t.Errorf("system tls info does not show the listener %s:\n%s", host, r)
	}

	// A bundle file has the mode 0600, and create never writes over it.
	runFile := createBundle(t, d, "laptop", "run")
	if fi, err := os.Stat(runFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the bundle file: %v, %v; want the mode 0600", fi, err)
	}
	if r := d.Run(t, "system", "tls", "client", "create", "laptop2", "--scope", "run", "-o", runFile); r.Code == 0 || !strings.Contains(r.Stderr, "exists") {
		t.Errorf("client create over a file that exists:\n%s", r)
	}
	b := readBundle(t, runFile)
	if b.Host != host || b.Token.Token.Scope != api.TokenScopeRun {
		t.Errorf("the bundle has the host %s and the scope %s, want %s and run", b.Host, b.Token.Token.Scope, host)
	}

	// host add --bundle reads the URL from the bundle.
	r := cli.MustRun(t, "host", "add", "lab", "--bundle", runFile)
	if !strings.Contains(r.Stdout, "Saved host lab: "+host+" (access run over tls") || !strings.Contains(r.Stdout, "Delete the file") {
		t.Errorf("host add --bundle:\n%s", r)
	}
	wantAccess(t, "system info over TLS", systemInfo(t, cli, RunOptions{}, "--host", "lab"), api.TokenScopeRun, api.ClientAccessTransportTLS)
	// SANDPIT_TLS_BUNDLE works with no saved host.
	wantAccess(t, "system info with SANDPIT_TLS_BUNDLE", systemInfo(t, cli, RunOptions{Env: []string{"SANDPIT_TLS_BUNDLE=" + runFile}}, "--host", host),
		api.TokenScopeRun, api.ClientAccessTransportTLS)

	// doctor checks the connection only.
	r = cli.MustRun(t, "--host", "lab", "doctor")
	for _, want := range []string{"TLS with a client certificate", "the run scope (token laptop)", "client certificate"} {
		if !strings.Contains(r.Stdout, want) {
			t.Errorf("doctor over TLS has no %q:\n%s", want, r)
		}
	}

	// The run token makes a mountless sandbox and runs a command in it.
	name := remoteSandbox(t, d, cli, RunOptions{}, "--host", "lab")
	if out := cli.MustRun(t, "--host", "lab", "exec", name, "--", "echo", "over-tls").Stdout; strings.TrimSpace(out) != "over-tls" {
		t.Errorf("exec over TLS: %q", out)
	}

	// Scope errors: the policy, the secrets and the tokens need admin.
	wantFail(t, cli.Run(t, "--host", "lab", "policy", "allow", "network", "example.org", "--sandbox", name), 125, "needs the admin scope")
	wantFail(t, cli.Run(t, "--host", "lab", "token", "ls"), 125, "needs the admin scope")

	// An admin bundle sets a secret from a file of the client. The value
	// goes to the server, and no log has it.
	admFile := createBundle(t, d, "ops", "admin")
	cli.MustRun(t, "host", "add", "ops", "--bundle", admFile)
	secretValue := "sk-ant-e2e-" + strings.TrimPrefix(UniqueName("x"), "x-")
	secretFile := filepath.Join(t.TempDir(), "anthropic.key")
	writeFile(t, secretFile, secretValue+"\n")
	cli.MustRun(t, "--host", "ops", "secret", "set", "anthropic", "--from-file", secretFile)
	if out := d.MustRun(t, "secret", "ls").Stdout; !strings.Contains(out, "anthropic") {
		t.Errorf("the secret that a client set over TLS is not on the server:\n%s", out)
	}
	if out := cli.MustRun(t, "--host", "ops", "token", "ls").Stdout; !strings.Contains(out, "laptop") || !strings.Contains(out, "ops") {
		t.Errorf("token ls over TLS:\n%s", out)
	}

	// The SDK with the bundle, then with changed certificates.
	ctx := Context(t)
	cfg, err := client.TLSBundleConfig(b)
	if err != nil {
		t.Fatal(err)
	}
	sdk := func(cfg *tls.Config, token string) error {
		c, err := client.New(host, client.WithTLSConfig(cfg), client.WithToken(token))
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.SystemInfo(ctx)
		return err
	}
	if err := sdk(cfg, b.Token.Value); err != nil {
		t.Fatalf("the SDK with the bundle: %v", err)
	}
	// The listener accepts only TLS 1.3 and a client certificate of its
	// own CA. The SDK refuses a configuration with no TLS 1.3 or with no
	// client certificate, so these requests use net/http.
	old := cfg.Clone()
	old.MaxVersion = tls.VersionTLS12
	if code, err := rawTLSStatus(host, old, b.Token.Value); err == nil {
		t.Errorf("the listener accepted TLS 1.2: status %d", code)
	}
	noCert := cfg.Clone()
	noCert.Certificates = nil
	if code, err := rawTLSStatus(host, noCert, b.Token.Value); err == nil {
		t.Errorf("the listener accepted a client with no certificate: status %d", code)
	}
	other := cfg.Clone()
	other.Certificates = []tls.Certificate{otherCAClientCert(t, b.Token.Token.Id)}
	if code, err := rawTLSStatus(host, other, b.Token.Value); err == nil {
		t.Errorf("the listener accepted a client certificate of another CA: status %d", code)
	}
	if code, err := rawTLSStatus(host, cfg, b.Token.Value); err != nil || code != http.StatusOK {
		t.Errorf("net/http with the bundle: status %d, %v; want 200", code, err)
	}
	// The certificate of the admin bundle with the token of the run
	// bundle: the token does not belong to the certificate.
	admCfg, err := client.TLSBundleConfig(readBundle(t, admFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := sdk(admCfg, b.Token.Value); !client.IsUnauthenticated(err) || !strings.Contains(err.Error(), "does not belong to the client certificate") {
		t.Errorf("a token with the certificate of another bundle: %v, want 401", err)
	}

	// A revoked token stops the bundle at once.
	d.MustRun(t, "token", "rm", "laptop")
	wantFail(t, cli.Run(t, "--host", "lab", "ls"), 125, "the token is not valid or revoked")

	noTokenIn(t, cli.Paths.HostsFile(), d.LogPath, d.Paths.DaemonLog())
	noSecretIn(t, []string{cli.Paths.HostsFile(), d.LogPath, d.Paths.DaemonLog(), d.Paths.TokensFile()},
		tokenSecret(t, b.Token.Value), b.KeyPem, secretValue)
}

// rawTLSStatus sends GET /v1/system/info to the TLS listener of host with
// the TLS configuration cfg and the token, with net/http and not the SDK.
// It returns the status code, or the error of the connection.
func rawTLSStatus(host string, cfg *tls.Config, token string) (int, error) {
	tr := &http.Transport{TLSClientConfig: cfg}
	defer tr.CloseIdleConnections()
	hc := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	req, err := http.NewRequest(http.MethodGet, "https://"+strings.TrimPrefix(host, "tcp://")+"/v1/system/info", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// otherCAClientCert makes a client certificate for the token ID id,
// signed by a new CA that the daemon does not know.
func otherCAClientCert(t testing.TB, id string) tls.Certificate {
	t.Helper()
	ca, caKey := newTestCA(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	uri, err := url.Parse("sandpit:token:" + id)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: randSerial(t),
		Subject:      pkix.Name{CommonName: "other-ca-client"},
		URIs:         []*url.URL{uri},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// TestTemplateImportRemote checks "sandpit template pull" of local files
// on a remote daemon over TLS: the CLI sends a Docker archive and an OCI
// layout of the client to the server. A run token must give the name of
// the template with --tag; an admin token can use the names in the image.
func TestTemplateImportRemote(t *testing.T) {
	d, _ := newTLSDaemon(t)
	cli := newRemoteCLI(t)
	cli.MustRun(t, "host", "add", "lab", "--bundle", createBundle(t, d, "laptop", "run"))
	cli.MustRun(t, "host", "add", "ops", "--bundle", createBundle(t, d, "ops", "admin"))

	ref, norm := d.saveRef(t, "remote-import")
	tag, err := name.NewTag(ref)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "image.tar")
	if err := tarball.WriteToFile(archive, tag, d.importSource(t, "remote-archive")); err != nil {
		t.Fatal(err)
	}
	pull := func(args ...string) Result {
		t.Helper()
		return cli.RunWith(t, RunOptions{Timeout: importTimeout}, append([]string{"--format", "json", "template", "pull"}, args...)...)
	}

	// A run token cannot use the names in the image.
	r := pull("--host", "lab", "docker-archive:"+archive)
	wantFail(t, r, 125, "needs the admin scope; the token has the run scope")
	d.noImportStages(t)

	// With --tag, a run token imports the archive of the client.
	r = pull("--host", "lab", "docker-archive:"+archive, "--tag", ref)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	if !strings.Contains(r.Stderr, "This computer sends the image to the server.") {
		t.Errorf("template pull of a local archive on a remote host:\n%s", r)
	}
	var tpl api.Template
	if err := json.Unmarshal([]byte(r.Stdout), &tpl); err != nil || tpl.Ref != norm {
		t.Errorf("the imported template: %+v, %v; want %s", tpl, err, norm)
	}
	d.noImportStages(t)
	d.Sh(t, d.runSaved(t, norm), "true")

	// An admin token imports an OCI layout folder of the client.
	ref2, norm2 := d.saveRef(t, "remote-layout")
	dir := filepath.Join(t.TempDir(), "layout")
	lp, err := layout.Write(dir, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	if err := lp.AppendImage(d.importSource(t, "remote-layout")); err != nil {
		t.Fatal(err)
	}
	if r := pull("--host", "ops", "oci-layout:"+dir, "--tag", ref2); r.Code != 0 {
		t.Fatalf("%s", r)
	}
	if d.findTemplate(t, norm2) == nil {
		t.Errorf("no template %s on the server after the import of a layout", norm2)
	}
	d.noImportStages(t)
}
