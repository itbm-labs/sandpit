//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of the SSH endpoint of a sandbox (docs/editors.md). The guest
// agent is the SSH server. The daemon carries each SSH connection over a
// WebSocket (client.DialSSH), and opens no TCP port.

const (
	// sshTimeout is the longest time of one SSH step: a handshake, a
	// command or a copy.
	sshTimeout = 2 * time.Minute
	// sshFileSize is the size of the file of the SFTP check.
	sshFileSize = 5 << 20
	// sshEchoSize is the size of the data of a direct-tcpip check.
	sshEchoSize = 1 << 20
)

// sshDialer opens SSH connections to one sandbox with the Go SSH client.
type sshDialer struct {
	c       *client.Client
	sandbox string
	hostKey ssh.PublicKey
}

// dial opens an SSH connection over client.DialSSH, checks the host key,
// and logs in as user. The client offers no authentication method, so it
// sends only the "none" method. banner, when it is not nil, gets the
// banner of the server.
func (s sshDialer) dial(ctx context.Context, user string, banner *string) (*ssh.Client, error) {
	conn, err := s.c.DialSSH(ctx, s.sandbox)
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ClientConfig{
		User:            user,
		HostKeyCallback: ssh.FixedHostKey(s.hostKey),
		BannerCallback: func(msg string) error {
			if banner != nil {
				*banner += msg
			}
			return nil
		},
	}
	// The handshake has a deadline. The connection after it has none.
	_ = conn.SetDeadline(time.Now().Add(sshTimeout))
	cc, chans, reqs, err := ssh.NewClientConn(conn, s.sandbox+".sandpit", cfg)
	if err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(cc, chans, reqs), nil
}

// mustDial is dial that fails the test on an error. The cleanup closes the
// client.
func (s sshDialer) mustDial(t testing.TB, user string) *ssh.Client {
	t.Helper()
	cl, err := s.dial(Context(t), user, nil)
	if err != nil {
		t.Fatalf("SSH login as %s to %s: %v", user, s.sandbox, err)
	}
	t.Cleanup(func() { cl.Close() })
	return cl
}

// sshRun runs cmd in a new session with stdin, and returns the output. It
// stops the session after sshTimeout.
func sshRun(cl *ssh.Client, cmd string, stdin io.Reader) (string, error) {
	sess, err := cl.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	sess.Stdin = stdin
	timer := time.AfterFunc(sshTimeout, func() { sess.Close() })
	defer timer.Stop()
	out, err := sess.Output(cmd)
	return string(out), err
}

// mustSSHRun is sshRun that fails the test on an error.
func mustSSHRun(t testing.TB, cl *ssh.Client, cmd string) string {
	t.Helper()
	out, err := sshRun(cl, cmd, nil)
	if err != nil {
		t.Fatalf("SSH command %q: %v\noutput: %q", cmd, err, out)
	}
	return out
}

// syncBuffer is a bytes.Buffer that is safe for concurrent use.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// waitFor waits until s has want, or fails the test after sshTimeout.
func (b *syncBuffer) waitFor(t testing.TB, want string) {
	t.Helper()
	Poll(t, sshTimeout, "the output has "+want, func() error {
		if !strings.Contains(b.String(), want) {
			return fmt.Errorf("output so far: %q", b.String())
		}
		return nil
	})
}

// echoCheck sends n random bytes through conn to the echo mode of portsrv,
// closes the write side, and checks that the same bytes come back.
func echoCheck(t testing.TB, conn net.Conn, n int) {
	t.Helper()
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(connTimeout))
	data := randomData(n)
	werr := make(chan error, 1)
	go func() {
		_, err := conn.Write(data)
		if err == nil {
			if cw, ok := conn.(interface{ CloseWrite() error }); ok {
				err = cw.CloseWrite()
			} else {
				err = errors.New("the connection has no CloseWrite")
			}
		}
		werr <- err
	}()
	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read the echo: %v (%d bytes)", err, len(got))
	}
	if err := <-werr; err != nil {
		t.Fatalf("write the data: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("the echo has %d bytes that differ from the %d bytes sent", len(got), n)
	}
}

// sshSessionEvents returns the ssh.session events of the sandbox with the
// ID id, by state.
func sshSessionEvents(l *eventLog, id string) (opened, closed []api.Event) {
	evs, _ := l.events()
	for _, ev := range evs {
		if ev.Type != "ssh.session" || ev.Data["sandbox"] != id {
			continue
		}
		switch ev.Data["state"] {
		case "opened":
			opened = append(opened, ev)
		case "closed":
			closed = append(closed, ev)
		}
	}
	return opened, closed
}

// eventNumber returns a number of the data of an event, or 0.
func eventNumber(ev api.Event, key string) float64 {
	n, _ := ev.Data[key].(float64)
	return n
}

// TestSSHEndpoint checks the SSH endpoint of a sandbox with the Go SSH
// client over client.DialSSH: the endpoint data, the host key, the users,
// commands with and without a PTY, SFTP, direct-tcpip to the guest
// loopback, the refused requests, the limit of connections, the
// ssh.session events, and the end of the connections at a stop.
func TestSSHEndpoint(t *testing.T) {
	d := Shared(t)
	evlog := collectEvents(t, d, "ssh.session")
	sb := d.CreateShell(t, NewWorkspace(t))
	ctx := Context(t)
	c := d.Client()

	// The endpoint: the users, the pinned host key and the working folder.
	ep, err := c.SandboxSSH(ctx, sb.Name)
	if err != nil {
		t.Fatalf("SandboxSSH: %v", err)
	}
	if ep.Sandbox != sb.Name || !ep.Running || ep.User == "" || len(ep.Users) == 0 || ep.Users[0] != ep.User || !slices.Contains(ep.Users, "root") {
		t.Fatalf("SSH endpoint = %+v, want the sandbox %s, running, the default user first and root", ep, sb.Name)
	}
	hostKey, _, _, _, err := ssh.ParseAuthorizedKey([]byte(ep.HostKey))
	if err != nil {
		t.Fatalf("parse the host key %q: %v", ep.HostKey, err)
	}
	if hostKey.Type() != ssh.KeyAlgoED25519 || ssh.FingerprintSHA256(hostKey) != ep.HostKeyFingerprint {
		t.Errorf("host key %s %s, fingerprint %s; want ed25519 and its SHA-256 fingerprint",
			hostKey.Type(), ssh.FingerprintSHA256(hostKey), ep.HostKeyFingerprint)
	}
	if ep.Workdir == nil || *ep.Workdir == "" {
		t.Fatalf("SSH endpoint has no workdir: %+v", ep)
	}
	workdir := *ep.Workdir
	if again, err := c.SandboxSSH(ctx, sb.Id); err != nil || again.HostKey != ep.HostKey {
		t.Errorf("SandboxSSH by ID: %v; the host key must stay the same", err)
	}
	s := sshDialer{c: c, sandbox: sb.Name, hostKey: hostKey}

	// Another host key fails the handshake.
	otherPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ssh.NewPublicKey(otherPub)
	if err != nil {
		t.Fatal(err)
	}
	if cl, err := (sshDialer{c: c, sandbox: sb.Name, hostKey: other}).dial(ctx, ep.User, nil); err == nil {
		cl.Close()
		t.Fatal("the handshake passed with another host key")
	}

	// A command of the default user, in the working folder. The markers
	// go through the session only: no event and no log line may have
	// them.
	marker := "ssh-e2e-out-" + randomHex(8)
	input := "ssh-e2e-in-" + randomHex(8)
	cl := s.mustDial(t, ep.User)
	out := mustSSHRun(t, cl, "echo "+marker+"; id -un; pwd")
	if want := marker + "\n" + ep.User + "\n" + workdir + "\n"; out != want {
		t.Errorf("command output = %q, want %q", out, want)
	}
	if out, err := sshRun(cl, "cat", strings.NewReader(input)); err != nil || out != input {
		t.Errorf("cat = %q, %v; want the input %q", out, err, input)
	}
	_, err = sshRun(cl, "exit 7", nil)
	var exitErr *ssh.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitStatus() != 7 {
		t.Errorf("exit 7 gave %v, want the exit status 7", err)
	}

	// The session takes LANG from an env request, and refuses another
	// variable.
	sess, err := cl.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Setenv("LANG", "C.UTF-8"); err != nil {
		t.Errorf("env LANG: %v", err)
	}
	if err := sess.Setenv("SANDPIT_E2E_SECRET", "x"); err == nil {
		t.Error("the session took the variable SANDPIT_E2E_SECRET")
	}
	envOut, err := sess.Output(`printf '%s|%s' "$LANG" "$SSH_CONNECTION"`)
	sess.Close()
	if err != nil || string(envOut) != "C.UTF-8|127.0.0.1 0 127.0.0.1 22" {
		t.Errorf("environment = %q, %v; want LANG and SSH_CONNECTION", envOut, err)
	}

	// A PTY with a size, and a window change.
	t.Run("pty", func(t *testing.T) {
		sess, err := cl.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer sess.Close()
		if err := sess.RequestPty("xterm-256color", 40, 120, ssh.TerminalModes{ssh.ECHO: 0}); err != nil {
			t.Fatalf("pty-req: %v", err)
		}
		var ptyOut syncBuffer
		sess.Stdout = &ptyOut
		in, err := sess.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := sess.Start(`tty; stty size; read line; stty size`); err != nil {
			t.Fatal(err)
		}
		ptyOut.waitFor(t, "40 120")
		if !strings.Contains(ptyOut.String(), "/dev/pts/") {
			t.Errorf("tty output = %q, want a /dev/pts/ device", ptyOut.String())
		}
		if err := sess.WindowChange(50, 100); err != nil {
			t.Fatalf("window-change: %v", err)
		}
		if _, err := io.WriteString(in, "next\r"); err != nil {
			t.Fatal(err)
		}
		ptyOut.waitFor(t, "50 100")
		if err := sess.Wait(); err != nil {
			t.Errorf("the PTY session ended with %v; output %q", err, ptyOut.String())
		}
	})

	// The user root, and a user that the server does not know.
	t.Run("users", func(t *testing.T) {
		root := s.mustDial(t, "root")
		if out := mustSSHRun(t, root, "id -u"); out != "0\n" {
			t.Errorf("id -u as root = %q, want 0", out)
		}
		var banner string
		if cl, err := s.dial(ctx, "nosuch-e2e-user", &banner); err == nil {
			cl.Close()
			t.Fatal("the login as an unknown user passed")
		}
		if !strings.Contains(banner, "Log in as one of these users: "+strings.Join(ep.Users, ", ")) || strings.Contains(banner, "nosuch-e2e-user") {
			t.Errorf("banner = %q, want the valid users and not the name of the client", banner)
		}
	})

	// SFTP: a 5 MiB file goes in and comes back. It belongs to the
	// default user, in the home folder.
	t.Run("sftp", func(t *testing.T) {
		sc, err := sftp.NewClient(cl)
		if err != nil {
			t.Fatalf("start SFTP: %v", err)
		}
		defer sc.Close()
		home, err := sc.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.TrimSpace(mustSSHRun(t, cl, `printf '%s' "$HOME"`)); home != want {
			t.Errorf("the SFTP folder is %q, want the home folder %q", home, want)
		}
		data := randomData(sshFileSize)
		p := path.Join(home, "sftp-e2e-"+randomHex(4)+".bin")
		f, err := sc.Create(p)
		if err != nil {
			t.Fatalf("create %s: %v", p, err)
		}
		if _, err := f.Write(data); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		sum := fmt.Sprintf("%x", sha256.Sum256(data))
		if out := mustSSHRun(t, cl, "sha256sum "+p+"; stat -c %U "+p); out != sum+"  "+p+"\n"+ep.User+"\n" {
			t.Errorf("the guest has %q, want the SHA-256 %s and the owner %s", out, sum, ep.User)
		}
		r, err := sc.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		back, err := io.ReadAll(r)
		r.Close()
		if err != nil || !bytes.Equal(back, data) {
			t.Errorf("read back %d bytes (%v), want the same %d bytes", len(back), err, len(data))
		}
		if err := sc.Remove(p); err != nil {
			t.Errorf("remove %s: %v", p, err)
		}
	})

	// direct-tcpip goes to the loopback addresses of the guest only. The
	// server refuses a remote forward.
	t.Run("forward", func(t *testing.T) {
		d.startPortsrv(t, sb.Name, staticProgram(t, "portsrv"), fmt.Sprintf("echo=127.0.0.1:%d", guestEcho))
		for _, host := range []string{"127.0.0.1", "localhost"} {
			conn, err := cl.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(guestEcho)))
			if err != nil {
				t.Fatalf("direct-tcpip to %s: %v", host, err)
			}
			echoCheck(t, conn, sshEchoSize)
		}
		for _, addr := range []string{"10.0.0.1:80", "example.com:443", "169.254.169.254:80"} {
			if conn, err := cl.Dial("tcp", addr); err == nil {
				conn.Close()
				t.Errorf("direct-tcpip to %s passed, want a refusal", addr)
			}
		}
		if ln, err := cl.Listen("tcp", "127.0.0.1:0"); err == nil {
			ln.Close()
			t.Error("the server took a remote forward")
		}
	})

	// The events: each connection opens and closes, with byte counts
	// and no content. Neither an event nor the daemon log has a marker.
	cl.Close()
	Poll(t, portTimeout, "the ssh.session events of the closed connections", func() error {
		opened, closed := sshSessionEvents(evlog, sb.Id)
		if len(opened) < 4 || len(closed) != len(opened) {
			return fmt.Errorf("%d opened and %d closed", len(opened), len(closed))
		}
		return nil
	})
	opened, closed := sshSessionEvents(evlog, sb.Id)
	sessions := map[any]bool{}
	for _, ev := range opened {
		if ev.Sandbox == nil || *ev.Sandbox != sb.Name || ev.Data["session"] == "" {
			t.Errorf("opened event %+v, want the sandbox name and a session", ev)
		}
		sessions[ev.Data["session"]] = true
	}
	bigIn := false
	for _, ev := range closed {
		if !sessions[ev.Data["session"]] {
			t.Errorf("closed event %+v has no opened event", ev)
		}
		if eventNumber(ev, "duration_ms") <= 0 || eventNumber(ev, "bytes_out") <= 0 {
			t.Errorf("closed event %+v, want a duration and the bytes from the sandbox", ev)
		}
		bigIn = bigIn || eventNumber(ev, "bytes_in") > sshFileSize
	}
	if !bigIn {
		t.Error("no closed event counts the bytes of the SFTP file")
	}
	_, raw := evlog.events()
	logData, err := os.ReadFile(d.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{marker, input} {
		if strings.Contains(strings.Join(raw, "\n"), m) {
			t.Errorf("an ssh.session event has the session data %q", m)
		}
		if bytes.Contains(logData, []byte(m)) {
			t.Errorf("the daemon log has the session data %q", m)
		}
	}

	// The limit: 32 open connections. The 33rd gets the code
	// unavailable. A connection with no handshake counts too.
	t.Run("limit", func(t *testing.T) {
		var conns []net.Conn
		defer func() {
			for _, c := range conns {
				c.Close()
			}
		}()
		for len(conns) < 40 {
			conn, err := c.DialSSH(ctx, sb.Name)
			if err != nil {
				var apiErr *client.Error
				if !errors.As(err, &apiErr) || apiErr.Code != client.CodeUnavailable || apiErr.Status != 503 {
					t.Fatalf("connection %d: %v, want the code unavailable (HTTP 503)", len(conns)+1, err)
				}
				break
			}
			conns = append(conns, conn)
		}
		if len(conns) != 32 {
			t.Fatalf("%d connections opened, want 32", len(conns))
		}
	})

	// A stop closes the open connections with the error "the sandbox
	// stopped". A sandbox that does not run gives the code conflict.
	t.Run("stop", func(t *testing.T) {
		var live *ssh.Client
		Poll(t, portTimeout, "a connection after the limit test", func() error {
			var err error
			live, err = s.dial(ctx, ep.User, nil)
			return err
		})
		defer live.Close()
		sess, err := live.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		if err := sess.Start("sleep 600"); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- live.Wait() }()
		d.MustRun(t, "stop", sb.Name)
		select {
		case <-done:
		case <-time.After(portTimeout):
			t.Fatal("the SSH connection stayed open after the stop")
		}
		Poll(t, portTimeout, "the closed event of the stop", func() error {
			_, closed := sshSessionEvents(evlog, sb.Id)
			for _, ev := range closed {
				if ev.Data["error"] == "the sandbox stopped" {
					return nil
				}
			}
			return fmt.Errorf("%d closed events, none with the error of a stop", len(closed))
		})
		if conn, err := c.DialSSH(ctx, sb.Name); err == nil || !client.IsConflict(err) {
			if conn != nil {
				conn.Close()
			}
			t.Errorf("DialSSH to a stopped sandbox: %v, want the code conflict", err)
		}
		if after, err := c.SandboxSSH(ctx, sb.Name); err != nil || after.Running || after.HostKey != ep.HostKey {
			t.Errorf("SandboxSSH of a stopped sandbox = %+v, %v; want running false and the same host key", after, err)
		}
	})
}
