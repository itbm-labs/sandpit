//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/editor"
)

// The tests of sandpit editor with the OpenSSH client (docs/editors.md).
// sandpit editor setup writes the SSH host entries. ssh then connects to
// NAME.sandpit through the ProxyCommand "sandpit editor proxy NAME".
//
// ssh reads ~/.ssh/config of the home folder in the user database, not of
// $HOME. So the tests give the file of the daemon home with -F.
//
// Variables:
//
//   - SANDPIT_E2E_VSCODE: when it is 1, TestEditorVSCodeServer runs. It
//     downloads the VS Code server from the internet.
//   - SANDPIT_E2E_VSCODE_TEMPLATE: the template of TestEditorVSCodeServer.
//     The VS Code server needs glibc. The default is
//     defaultVSCodeTemplate.
//
// A missing ssh or sftp program makes the tests skip, unless
// SANDPIT_E2E_REQUIRE is 1.

// The VS Code server of TestEditorVSCodeServer, pinned by commit (VS Code
// 1.149.1) and by the SHA-256 of the download for each architecture.
const (
	vscodeCommit = "b26542a094470aaf60ce086474e7ff20588b3d0f"
	// defaultVSCodeTemplate is Debian 13 slim. The digest is the one of
	// the index, as for defaultDockerTemplate.
	defaultVSCodeTemplate = "debian:trixie-20261123-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0"
	// maxVSCodeDownload limits the size of the download.
	maxVSCodeDownload = 512 << 20
	// vscodeTimeout is the time for the download and for the start of the
	// server.
	vscodeTimeout = 10 * time.Minute
)

// vscodeServers maps GOARCH to the platform name of the VS Code server
// and the SHA-256 of its download.
var vscodeServers = map[string]struct{ platform, sha256 string }{
	"amd64": {"x64", "49be8d4b5a62cd6e43ad51a16900eecf90b630c02db79e467c88b44dff3a0ecd"},
	"arm64": {"arm64", "05ec8c43fe6e6f72f60443fbcddb4c17060ca1fc27da7cbfbc8db58337507829"},
}

// VSCodeTemplate returns the template of TestEditorVSCodeServer:
// SANDPIT_E2E_VSCODE_TEMPLATE, else defaultVSCodeTemplate.
func VSCodeTemplate() string { return envOr("SANDPIT_E2E_VSCODE_TEMPLATE", defaultVSCodeTemplate) }

// sshClient runs the OpenSSH programs ssh and sftp with the SSH
// configuration of a daemon home.
type sshClient struct {
	d          *Daemon
	ssh, sftp  string
	userConfig string
}

// requireSSHClient returns the OpenSSH client of the daemon. It skips the
// test when ssh or sftp is missing, or fails it with
// SANDPIT_E2E_REQUIRE=1.
func requireSSHClient(t testing.TB, d *Daemon) sshClient {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the editor tests use a shell script as the editor program")
	}
	c := sshClient{d: d, userConfig: filepath.Join(d.Home, ".ssh", "config")}
	for _, p := range []struct {
		name string
		dst  *string
	}{{"ssh", &c.ssh}, {"sftp", &c.sftp}} {
		path, err := exec.LookPath(p.name)
		if err != nil {
			msg := fmt.Sprintf("the test needs the OpenSSH client program %s", p.name)
			if os.Getenv("SANDPIT_E2E_REQUIRE") == "1" {
				t.Fatal(msg + " (SANDPIT_E2E_REQUIRE=1 makes this a failure)")
			}
			t.Skip(msg)
		}
		*p.dst = path
	}
	return c
}

// args returns the options of each ssh and sftp command: the SSH
// configuration of the daemon home, and no question.
func (c sshClient) args() []string {
	return []string{"-F", c.userConfig, "-o", "BatchMode=yes"}
}

// command returns the command of prog with the environment of the daemon.
func (c sshClient) command(ctx context.Context, prog string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, prog, append(c.args(), args...)...)
	cmd.Env = c.d.Env()
	cmd.Dir = c.d.Home
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// run runs prog (ssh or sftp) and returns its result.
func (c sshClient) run(t testing.TB, prog string, args ...string) Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), cliTimeout)
	defer cancel()
	cmd := c.command(ctx, prog, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	r := Result{Args: append([]string{filepath.Base(prog)}, args...), Stdout: stdout.String(), Stderr: stderr.String(), Code: -1}
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		t.Fatalf("%s did not stop in %v: %s", filepath.Base(prog), cliTimeout, r)
	case err == nil:
		r.Code = 0
	case errors.As(err, &ee):
		r.Code = ee.ExitCode()
	default:
		t.Fatalf("run %s: %v", prog, err)
	}
	return r
}

// mustSSH runs ssh with args and fails the test when the exit code is not
// 0. It returns the output.
func (c sshClient) mustSSH(t testing.TB, args ...string) string {
	t.Helper()
	r := c.run(t, c.ssh, args...)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	return r.Stdout
}

// mustSFTP runs the sftp batch commands on host.
func (c sshClient) mustSFTP(t testing.TB, host string, commands ...string) {
	t.Helper()
	batch := filepath.Join(t.TempDir(), "batch")
	writeFile(t, batch, strings.Join(commands, "\n")+"\n")
	if r := c.run(t, c.sftp, "-b", batch, host); r.Code != 0 {
		t.Fatalf("%s", r)
	}
}

// forward starts ssh -N with the forward options in the background. The
// cleanup stops it.
func (c sshClient) forward(t testing.TB, host string, opts ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	args := append([]string{"-N", "-o", "ExitOnForwardFailure=yes"}, opts...)
	cmd := c.command(ctx, c.ssh, append(args, host)...)
	var stderr syncBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start ssh %v: %v", opts, err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if t.Failed() {
			t.Logf("stderr of ssh %v: %s", opts, stderr.String())
		}
	})
}

// dialForward connects to a forward on the host when it listens.
func dialForward(t testing.TB, dial func() (net.Conn, error)) net.Conn {
	t.Helper()
	var conn net.Conn
	Poll(t, portTimeout, "the forward of ssh", func() error {
		var err error
		conn, err = dial()
		return err
	})
	return conn
}

// socks5Connect connects to a guest address through the SOCKS5 proxy of
// ssh -D, with no authentication. It returns the TCP connection to the
// proxy, so that the caller can close the write side.
func socks5Connect(proxy string, ip net.IP, port int) (net.Conn, error) {
	c, err := net.DialTimeout("tcp", proxy, 10*time.Second)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (net.Conn, error) {
		c.Close()
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(sshTimeout))
	if _, err := c.Write([]byte{5, 1, 0}); err != nil {
		return fail(err)
	}
	var hello [2]byte
	if _, err := io.ReadFull(c, hello[:]); err != nil || hello != [2]byte{5, 0} {
		return fail(fmt.Errorf("SOCKS5 greeting: %v %v", hello, err))
	}
	req := append([]byte{5, 1, 0, 1}, ip.To4()...)
	req = append(req, byte(port>>8), byte(port))
	if _, err := c.Write(req); err != nil {
		return fail(err)
	}
	var head [4]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		return fail(err)
	}
	if head[0] != 5 || head[1] != 0 {
		return fail(fmt.Errorf("SOCKS5 connect: reply %d", head[1]))
	}
	var n int
	switch head[3] {
	case 1:
		n = 4
	case 4:
		n = 16
	case 3:
		var l [1]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return fail(err)
		}
		n = int(l[0])
	default:
		return fail(fmt.Errorf("SOCKS5 connect: address type %d", head[3]))
	}
	if _, err := io.ReadFull(c, make([]byte, n+2)); err != nil {
		return fail(err)
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

// fakeCodeProgram writes a program "code" in a new folder and puts the folder
// first in PATH. The program lists the SSH extension, and writes the
// arguments of an open to the returned file.
func fakeCodeProgram(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "opened")
	script := "#!/bin/sh\ncase \"$1\" in\n" +
		"--list-extensions) echo " + editor.Editors[0].RemoteExtension + "; exit 0 ;;\n" +
		"--folder-uri) printf '%s\\n' \"$2\" >> '" + log + "'; exit 0 ;;\n" +
		"esac\nexit 2\n"
	writeFile(t, filepath.Join(dir, "code"), script)
	if err := os.Chmod(filepath.Join(dir, "code"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// openedURIs returns the folder URIs that the fake code program got.
func openedURIs(t testing.TB, log string) []string {
	t.Helper()
	b, err := os.ReadFile(log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(b))
}

// TestEditorOpenSSH checks sandpit editor with the OpenSSH client: setup
// writes the entries and the Include line, then ssh runs commands with and
// without a PTY, sftp copies a file, and ssh -L and ssh -D forward to the
// guest loopback. The ProxyCommand starts a stopped sandbox. A new
// sandbox with the same name has a new host key, so ssh refuses it until
// setup runs again. editor open and the key e of the dashboard start the
// editor program with the folder URI.
func TestEditorOpenSSH(t *testing.T) {
	d := NewDaemon(t)
	c := requireSSHClient(t, d)
	codeLog := fakeCodeProgram(t)
	ws := NewWorkspace(t)
	sb := d.CreateShell(t, ws)
	name, alias := sb.Name, sb.Name+".sandpit"
	ep, err := d.Client().SandboxSSH(Context(t), name)
	if err != nil || ep.Workdir == nil {
		t.Fatalf("SandboxSSH: %+v, %v", ep, err)
	}

	// Setup writes the files of sandpit editor with mode 0600, and adds
	// the Include line at the top of ~/.ssh/config.
	r := d.MustRun(t, "editor", "setup", "--yes")
	if !strings.Contains(r.Stdout, alias) {
		t.Errorf("setup output has no %s:\n%s", alias, r)
	}
	files := editor.DefaultFiles(d.Paths)
	for _, f := range []string{files.Config, files.KnownHosts} {
		fi, err := os.Stat(f)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v; want mode 0600", f, err)
		}
	}
	if known := readFile(t, files.KnownHosts); !strings.Contains(known, alias+" "+ep.HostKey) {
		t.Errorf("known_hosts has no pinned key for %s:\n%s", alias, known)
	}
	if ok, err := editor.Included(c.userConfig, files); err != nil || !ok {
		t.Fatalf("%s has no Include line (%v):\n%s", c.userConfig, err, readFile(t, c.userConfig))
	}
	entry := readFile(t, files.Config)
	for _, s := range []string{"Host " + alias + "\n", "ForwardAgent no\n", "StrictHostKeyChecking yes\n", " editor proxy " + name + "\n"} {
		if !strings.Contains(entry, s) {
			t.Errorf("the SSH entry has no %q:\n%s", s, entry)
		}
	}

	// A command, a PTY and the user root.
	if out := c.mustSSH(t, alias, "--", "echo hi-$((6 * 7)); id -un; pwd"); out != "hi-42\n"+ep.User+"\n"+*ep.Workdir+"\n" {
		t.Errorf("ssh command output = %q", out)
	}
	if out := c.mustSSH(t, "-tt", alias, "--", "tty"); !strings.Contains(out, "/dev/pts/") {
		t.Errorf("ssh -tt tty = %q, want a /dev/pts/ device", out)
	}
	if out := c.mustSSH(t, "-l", "root", alias, "--", "id -u"); out != "0\n" {
		t.Errorf("ssh -l root id -u = %q, want 0", out)
	}

	// sftp puts a file and gets it back.
	t.Run("sftp", func(t *testing.T) {
		dir := t.TempDir()
		data := randomData(sshFileSize)
		local, back := filepath.Join(dir, "up.bin"), filepath.Join(dir, "back.bin")
		if err := os.WriteFile(local, data, 0o600); err != nil {
			t.Fatal(err)
		}
		c.mustSFTP(t, alias, "put "+local+" sftp-e2e.bin")
		sum := sha256.Sum256(data)
		if out := c.mustSSH(t, alias, "--", "sha256sum ~/sftp-e2e.bin | cut -d' ' -f1"); out != hex.EncodeToString(sum[:])+"\n" {
			t.Errorf("the guest file has the SHA-256 %q, want %x", out, sum)
		}
		c.mustSFTP(t, alias, "get sftp-e2e.bin "+back, "rm sftp-e2e.bin")
		if got, err := os.ReadFile(back); err != nil || !bytes.Equal(got, data) {
			t.Errorf("the file from sftp get has %d bytes (%v), want the same %d bytes", len(got), err, len(data))
		}
	})

	// ssh -L and ssh -D forward to portsrv on the guest loopback.
	t.Run("forward", func(t *testing.T) {
		d.startPortsrv(t, name, staticProgram(t, "portsrv"), fmt.Sprintf("echo=127.0.0.1:%d", guestEcho))
		lport := freePort(t)
		c.forward(t, alias, "-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", lport, guestEcho))
		echoCheck(t, dialForward(t, func() (net.Conn, error) {
			return net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(lport))), 10*time.Second)
		}), sshEchoSize)
		dport := freePort(t)
		c.forward(t, alias, "-D", fmt.Sprintf("127.0.0.1:%d", dport))
		proxy := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(dport)))
		echoCheck(t, dialForward(t, func() (net.Conn, error) {
			return socks5Connect(proxy, net.IPv4(127, 0, 0, 1), guestEcho)
		}), sshEchoSize)
		// The guest refuses a forward to an address that is not a
		// loopback address of the guest.
		if conn, err := socks5Connect(proxy, net.IPv4(10, 0, 0, 1), 80); err == nil {
			conn.Close()
			t.Error("ssh -D connected to 10.0.0.1:80 in the guest, want a refusal")
		}
	})

	// The ProxyCommand starts a stopped sandbox.
	d.MustRun(t, "stop", name)
	if out := c.mustSSH(t, alias, "--", "echo started"); out != "started\n" {
		t.Errorf("ssh to a stopped sandbox = %q", out)
	}
	if st := d.Inspect(t, name).State; st != "running" {
		t.Errorf("the sandbox is %s after ssh, want running", st)
	}

	// A new sandbox with the same name has a new host key: ssh refuses
	// it. Setup pins the new key.
	d.MustRun(t, "rm", "-f", name)
	d.Create(t, "shell", ws, "--name", name)
	if r := c.run(t, c.ssh, alias, "--", "true"); r.Code == 0 || !strings.Contains(r.Stderr, "Host key verification failed") {
		t.Errorf("ssh to the new sandbox with the old key: %s\nwant the host key check to fail", r)
	}
	d.MustRun(t, "editor", "setup", "--yes")
	if out := c.mustSSH(t, alias, "--", "echo new"); out != "new\n" {
		t.Errorf("ssh after setup = %q", out)
	}

	// editor open starts the editor with the folder URI. The policy must
	// allow the hosts of the server download, else open shows the
	// commands that allow them.
	code, _ := editor.Lookup("code")
	opened := 1
	r = d.MustRun(t, "editor", "open", name, "--editor", "code")
	if strings.Contains(r.Stderr, "Warning: the network policy of sandbox "+name) {
		for _, cmd := range editor.AllowCommands(name, code.ServerHosts) {
			if !strings.Contains(r.Stderr, cmd) {
				t.Errorf("the warning has no command %q:\n%s", cmd, r.Stderr)
			}
			d.MustRun(t, strings.Fields(strings.TrimPrefix(cmd, "sandpit "))...)
		}
		r = d.MustRun(t, "editor", "open", name, "--editor", "code")
		opened++
	}
	if strings.Contains(r.Stderr, "Warning:") {
		t.Errorf("editor open shows a warning when the policy allows the hosts:\n%s", r)
	}
	if want := "Opened " + name + " in VS Code. The SSH host is " + alias + "."; !strings.Contains(r.Stderr, want) {
		t.Errorf("editor open output has no %q:\n%s", want, r)
	}
	uri := "vscode-remote://ssh-remote+" + alias + *ep.Workdir
	// Each editor program writes its line after open ends, so wait for all.
	Poll(t, portTimeout, "the editor program", func() error {
		if got := openedURIs(t, codeLog); len(got) != opened || got[len(got)-1] != uri {
			return fmt.Errorf("opened %q, want %s %d times", got, uri, opened)
		}
		return nil
	})

	// The key e of the dashboard does the same.
	t.Run("tui", func(t *testing.T) {
		t.Setenv("NO_COLOR", "1")
		t.Setenv("TERM", "xterm-256color")
		tm := d.StartTerm(t, "tui", "--editor", "code")
		tm.Expect(name, termTimeout)
		tm.Send("/" + name + "\r")
		tm.Expect("1 shown", termTimeout)
		tm.Send("e")
		tm.Expect("Opened "+name+" in the editor.", termTimeout)
		tm.Send("q")
		if code := tm.Wait(termTimeout); code != 0 {
			t.Errorf("sandpit tui exit code %d, want 0", code)
		}
		Poll(t, portTimeout, "the editor program of the key e", func() error {
			if got := openedURIs(t, codeLog); len(got) != opened+1 || got[len(got)-1] != uri {
				return fmt.Errorf("opened %q, want %s once more", got, uri)
			}
			return nil
		})
	})
}

// TestEditorVSCodeServer copies the VS Code server into a sandbox, as the
// setting remote.SSH.localServerDownload does: the host downloads it,
// sftp copies it into the sandbox, and ssh starts it. Then an HTTP request
// through ssh -L gets the commit of the server. It runs only with
// SANDPIT_E2E_VSCODE=1, because it downloads the server from the
// internet.
func TestEditorVSCodeServer(t *testing.T) {
	if os.Getenv("SANDPIT_E2E_VSCODE") != "1" {
		t.Skip("set SANDPIT_E2E_VSCODE=1 to run this test: it downloads the VS Code server from the internet")
	}
	srv, ok := vscodeServers[runtime.GOARCH]
	if !ok {
		t.Skipf("no pinned VS Code server for %s", runtime.GOARCH)
	}
	d := NewDaemon(t)
	c := requireSSHClient(t, d)

	// The host downloads the server and checks its SHA-256.
	tarball := filepath.Join(t.TempDir(), "vscode-server.tar.gz")
	url := "https://update.code.visualstudio.com/commit:" + vscodeCommit + "/server-linux-" + srv.platform + "/stable"
	if got := download(t, url, tarball); got != srv.sha256 {
		t.Fatalf("the VS Code server has the SHA-256 %s, want %s", got, srv.sha256)
	}

	tpl := VSCodeTemplate()
	d.PullTemplateRef(t, tpl)
	sb := d.Create(t, "shell", "--template", tpl, "--mode", "mountless", "--name", UniqueName("vsc"))
	alias := sb.Name + ".sandpit"
	d.MustRun(t, "editor", "setup", "--yes")

	// The layout of Remote - SSH: ~/.vscode-server/bin/COMMIT.
	c.mustSFTP(t, alias, "put "+tarball+" vscode-server.tar.gz")
	bin := "~/.vscode-server/bin/" + vscodeCommit
	c.mustSSH(t, alias, "--", "mkdir -p "+bin+" && tar -xzf ~/vscode-server.tar.gz -C "+bin+" --strip-components 1 && rm ~/vscode-server.tar.gz")
	c.mustSSH(t, alias, "--", "setsid nohup "+bin+"/bin/code-server --host 127.0.0.1 --port 0 --without-connection-token"+
		" --accept-server-license-terms --telemetry-level off >~/.vscode-server/e2e.log 2>&1 </dev/null &")
	listening := regexp.MustCompile(`(?i)listening on\D{0,32}(\d{2,5})`)
	var port string
	Poll(t, vscodeTimeout, "the VS Code server listens", func() error {
		out := c.mustSSH(t, alias, "--", "cat ~/.vscode-server/e2e.log")
		m := listening.FindStringSubmatch(out)
		if m == nil {
			return fmt.Errorf("log of the server: %q", out)
		}
		port = m[1]
		return nil
	})

	lport := freePort(t)
	c.forward(t, alias, "-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%s", lport, port))
	hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: nil}}
	versionURL := fmt.Sprintf("http://127.0.0.1:%d/version", lport)
	Poll(t, portTimeout, "the version of the VS Code server through ssh -L", func() error {
		resp, err := hc.Get(versionURL)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != vscodeCommit {
			return fmt.Errorf("GET /version: %s %q", resp.Status, body)
		}
		return nil
	})
}

// download writes the body of url to dst, and returns the SHA-256 of the
// body. It uses the proxy of the environment.
func download(t testing.TB, url, dst string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), vscodeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("download %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("download %s: %s", url, resp.Status)
	}
	f, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxVSCodeDownload+1))
	if err != nil {
		t.Fatalf("download %s: %v", url, err)
	}
	if n > maxVSCodeDownload {
		t.Fatalf("download %s: more than %d bytes", url, maxVSCodeDownload)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}
