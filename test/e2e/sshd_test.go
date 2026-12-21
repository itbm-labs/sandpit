//go:build e2e

package e2e

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// The SSH server of the tests of a remote daemon over SSH (docs/remote.md).
//
// StartSSHD starts the OpenSSH server of SANDPIT_E2E_SSHD on 127.0.0.1 for
// one daemon. It runs as the user of the tests, and it accepts only the
// keys of the test. A command over SSH gets the folders of the daemon
// (SANDPIT_CONFIG_DIR and the others) and the bin folder of the run in
// PATH, so "sandpit system dial-stdio" and "sandpit token create" on the
// server use the daemon of the test.
//
// The client side is an ssh wrapper with its own configuration file, key
// and known hosts file. The tests give the wrapper to the CLI with
// SANDPIT_SSH_COMMAND, so they never read or change the SSH files of the
// user. A test without SANDPIT_E2E_SSHD skips. When SANDPIT_E2E_SSHD is
// set but sshd or ssh does not work, the test skips, or fails with
// SANDPIT_E2E_REQUIRE=1.

// sshdStartTimeout is the time for sshd to listen after its start.
const sshdStartTimeout = 30 * time.Second

// sshdStopTimeout is the time for sshd to stop after SIGTERM.
const sshdStopTimeout = 10 * time.Second

// sshdMaxLog limits the part of the sshd log that a failed test shows.
const sshdMaxLog = 64 << 10

// SSHD is an OpenSSH server for one daemon.
type SSHD struct {
	// URL is the ssh:// URL of the daemon: ssh://USER@127.0.0.1:PORT. The
	// client reaches the remote socket of the daemon.
	URL string
	// User is the user name on the server: the user of the tests.
	User string
	// Port is the port of sshd on 127.0.0.1.
	Port int
	// Env sets SANDPIT_SSH_COMMAND to the ssh wrapper of the tests. Give
	// it to each CLI command that connects over SSH (RunOptions.Env).
	Env []string
	// UnknownKeyEnv is Env for a wrapper with an empty known hosts file:
	// ssh does not know the host key of the server.
	UnknownKeyEnv []string
	// RestrictedEnv is Env for a wrapper with a key that can only run
	// "sandpit system dial-stdio" (a forced command in authorized_keys).
	RestrictedEnv []string
	// SSH is the ssh wrapper of Env, for a test that runs ssh itself.
	SSH string

	logPath string
}

// sshdPrograms returns the sshd and ssh programs. The test skips when
// SANDPIT_E2E_SSHD is not set. When it is set but a program is missing,
// the test skips, or fails with SANDPIT_E2E_REQUIRE=1.
func sshdPrograms(t testing.TB) (sshd, sshClient string) {
	t.Helper()
	requireSuite(t)
	if runtime.GOOS == "windows" {
		t.Skip("the tests over SSH run on Linux and macOS: the harness has no sshd on Windows")
	}
	sshd = os.Getenv("SANDPIT_E2E_SSHD")
	if sshd == "" {
		t.Skip("SANDPIT_E2E_SSHD is not set: set it to the sshd program of OpenSSH, for example /usr/sbin/sshd, to run the tests over SSH")
	}
	missing := func(format string, args ...any) {
		t.Helper()
		if os.Getenv("SANDPIT_E2E_REQUIRE") == "1" {
			t.Fatalf(format+" (SANDPIT_E2E_REQUIRE=1 makes this a failure)", args...)
		}
		t.Skipf(format, args...)
	}
	if !filepath.IsAbs(sshd) {
		missing("SANDPIT_E2E_SSHD=%s is not an absolute path: sshd needs one", sshd)
	}
	if fi, err := os.Stat(sshd); err != nil || !isExecutableFile(fi) {
		missing("SANDPIT_E2E_SSHD=%s is not an executable file", sshd)
	}
	sshClient, err := exec.LookPath("ssh")
	if err != nil {
		missing("no ssh client in PATH: %v", err)
	}
	return sshd, sshClient
}

// StartSSHD starts sshd for the daemon d, with new host and client keys,
// an sshd_config and an ssh_config in a temporary folder. The cleanup
// stops sshd. When the test failed, it writes the sshd log to the test
// log.
func StartSSHD(t testing.TB, d *Daemon) *SSHD {
	t.Helper()
	sshdPath, sshPath := sshdPrograms(t)
	u, err := user.Current()
	if err != nil {
		t.Fatalf("find the user of the tests: %v", err)
	}
	dir := t.TempDir()
	hostKey := filepath.Join(dir, "host_ed25519")
	hostPub := writeSSHKey(t, hostKey)
	clientKey := filepath.Join(dir, "client_ed25519")
	clientPub := writeSSHKey(t, clientKey)
	restrictedKey := filepath.Join(dir, "restricted_ed25519")
	restrictedPub := writeSSHKey(t, restrictedKey)

	// The restricted key can only run dial-stdio, as docs/remote.md
	// shows. The other key runs any command, as a login of the user.
	authorized := filepath.Join(dir, "authorized_keys")
	writeFile(t, authorized, string(ssh.MarshalAuthorizedKey(clientPub))+
		`command="sandpit system dial-stdio",restrict `+string(ssh.MarshalAuthorizedKey(restrictedPub)))

	s := &SSHD{User: u.Username, logPath: filepath.Join(dir, "sshd.log")}
	var p *sshdProcess
	for attempt := 1; ; attempt++ {
		s.Port = freeHostPort(t, "127.0.0.1")
		cfg := filepath.Join(dir, "sshd_config")
		writeFile(t, cfg, sshdConfig(t, d, s, hostKey, authorized))
		checkSSHDConfig(t, sshdPath, cfg)
		p, err = startSSHD(sshdPath, cfg, s.logPath, s.Port)
		if err == nil {
			break
		}
		// Another program can take the port before sshd listens.
		if attempt == 3 {
			t.Fatalf("start sshd: %v\nsshd log:\n%s", err, s.log())
		}
	}
	t.Cleanup(func() {
		p.stop(t)
		if t.Failed() {
			t.Logf("log of sshd (%s):\n%s", s.logPath, s.log())
		}
	})

	known := filepath.Join(dir, "known_hosts")
	writeFile(t, known, fmt.Sprintf("[127.0.0.1]:%d %s", s.Port, ssh.MarshalAuthorizedKey(hostPub)))
	empty := filepath.Join(dir, "known_hosts_empty")
	writeFile(t, empty, "")
	s.SSH = writeSSHWrapper(t, dir, "ssh", sshPath, clientKey, known, s.User)
	s.Env = []string{"SANDPIT_SSH_COMMAND=" + s.SSH}
	s.UnknownKeyEnv = []string{"SANDPIT_SSH_COMMAND=" + writeSSHWrapper(t, dir, "ssh-unknown-key", sshPath, clientKey, empty, s.User)}
	s.RestrictedEnv = []string{"SANDPIT_SSH_COMMAND=" + writeSSHWrapper(t, dir, "ssh-restricted", sshPath, restrictedKey, known, s.User)}
	s.URL = fmt.Sprintf("ssh://%s@127.0.0.1:%d", s.User, s.Port)
	return s
}

// Run runs the sandpit CLI of cli with the ssh wrapper of s.
func (s *SSHD) Run(t testing.TB, cli *Daemon, args ...string) Result {
	t.Helper()
	return cli.RunWith(t, RunOptions{Env: s.Env}, args...)
}

// MustRun is Run, and fails the test when the exit code is not 0.
func (s *SSHD) MustRun(t testing.TB, cli *Daemon, args ...string) Result {
	t.Helper()
	r := s.Run(t, cli, args...)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	return r
}

// log returns the end of the sshd log.
func (s *SSHD) log() string {
	data, err := os.ReadFile(s.logPath)
	if err != nil {
		return fmt.Sprintf("(cannot read the log: %v)", err)
	}
	if len(data) > sshdMaxLog {
		data = data[len(data)-sshdMaxLog:]
	}
	return string(data)
}

// sshdConfig returns the sshd_config of s. The server environment has the
// bin folder of the run first in PATH and the folders of the daemon d.
// sshd checks the host key and the keys of the test only: no password, no
// forwarding.
func sshdConfig(t testing.TB, d *Daemon, s *SSHD, hostKey, authorized string) string {
	t.Helper()
	env := []string{
		"PATH=" + suite.binDir + ":/usr/local/bin:/usr/bin:/bin",
		"SANDPIT_CONFIG_DIR=" + d.Paths.ConfigDir,
		"SANDPIT_DATA_DIR=" + d.Paths.DataDir,
		"SANDPIT_STATE_DIR=" + d.Paths.StateDir,
		"SANDPIT_RUNTIME_DIR=" + d.Paths.RuntimeDir,
	}
	var setenv []string
	for _, kv := range env {
		if strings.ContainsAny(kv, "\"\\\n") {
			t.Fatalf("the sshd environment %q has a character that sshd_config cannot hold", kv)
		}
		setenv = append(setenv, `"`+kv+`"`)
	}
	lines := []string{
		"Port " + strconv.Itoa(s.Port),
		"ListenAddress 127.0.0.1",
		"HostKey " + hostKey,
		"AuthorizedKeysFile " + authorized,
		"PidFile none",
		// The files are in a temporary folder of the test.
		"StrictModes no",
		"UsePAM no",
		"PubkeyAuthentication yes",
		"PasswordAuthentication no",
		"KbdInteractiveAuthentication no",
		"AuthenticationMethods publickey",
		"PermitRootLogin prohibit-password",
		"AllowUsers " + s.User,
		"PermitUserEnvironment no",
		"AllowTcpForwarding no",
		"AllowAgentForwarding no",
		"AllowStreamLocalForwarding no",
		"X11Forwarding no",
		"PermitTunnel no",
		"PrintMotd no",
		"UseDNS no",
		"LogLevel VERBOSE",
		"SetEnv " + strings.Join(setenv, " "),
	}
	for _, l := range lines {
		if strings.ContainsAny(l, "\n") {
			t.Fatalf("the sshd_config line %q has a line break", l)
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// privsepMessage starts the error of sshd -t when the folder of privilege
// separation is missing. An sshd that runs as root needs the folder. The
// package of OpenSSH makes it at boot, but a container can lack it.
const privsepMessage = "Missing privilege separation directory: "

// checkSSHDConfig runs "sshd -t" on the configuration file cfg. When sshd
// runs as root and the folder of privilege separation is missing, it makes
// the folder (mode 0755, as the package of OpenSSH does).
func checkSSHDConfig(t testing.TB, sshd, cfg string) {
	t.Helper()
	for range 2 {
		out, err := exec.Command(sshd, "-t", "-f", cfg).CombinedOutput()
		if err == nil {
			return
		}
		msg := strings.TrimSpace(string(out))
		dir, found := strings.CutPrefix(msg, privsepMessage)
		dir = strings.TrimSpace(dir)
		if !found || os.Geteuid() != 0 || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || strings.ContainsAny(dir, "\n") {
			t.Fatalf("sshd -t -f %s: %v\n%s", cfg, err, msg)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("make the folder of privilege separation of sshd: %v", err)
		}
	}
	t.Fatalf("sshd -t -f %s still fails after the folder of privilege separation was made", cfg)
}

// sshdProcess is a running sshd.
type sshdProcess struct {
	cmd    *exec.Cmd
	exited chan error // gets the result of cmd.Wait
}

// startSSHD starts sshd in the foreground mode (-D) with its log in
// logPath, and waits until it listens on port.
func startSSHD(sshd, cfg, logPath string, port int) (*sshdProcess, error) {
	logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()
	// -e writes the log to stderr. Each connection of sshd also writes
	// its log there.
	cmd := exec.Command(sshd, "-D", "-e", "-f", cfg)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &sshdProcess{cmd: cmd, exited: make(chan error, 1)}
	go func() { p.exited <- cmd.Wait() }()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	deadline := time.Now().Add(sshdStartTimeout)
	for {
		select {
		case err := <-p.exited:
			return nil, fmt.Errorf("sshd exited before it listened: %v", err)
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			conn.Close()
			return p, nil
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			<-p.exited
			return nil, fmt.Errorf("sshd does not listen on %s after %v", addr, sshdStartTimeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// stop stops sshd with SIGTERM, and kills it when it does not stop in
// time. The sessions that run stop with their clients.
func (p *sshdProcess) stop(t testing.TB) {
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.exited:
	case <-time.After(sshdStopTimeout):
		_ = p.cmd.Process.Kill()
		<-p.exited
		t.Errorf("sshd did not stop in %v after SIGTERM (now killed)", sshdStopTimeout)
	}
}

// writeSSHKey writes a new Ed25519 private key in the OpenSSH format to
// path (mode 0600), and returns its public key.
func writeSSHKey(t testing.TB, path string) ssh.PublicKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return sp
}

// writeSSHWrapper writes an ssh configuration file and a wrapper program
// in dir, both with the name prefix name, and returns the path of the
// wrapper. The wrapper runs ssh with the configuration file: the key, the
// known hosts file and the user of the test. SANDPIT_SSH_COMMAND takes one
// program and no arguments, so the wrapper gives -F to ssh.
func writeSSHWrapper(t testing.TB, dir, name, sshPath, key, known, userName string) string {
	t.Helper()
	cfg := filepath.Join(dir, name+"_config")
	writeFile(t, cfg, strings.Join([]string{
		"Host *",
		"  User " + userName,
		"  IdentityFile " + key,
		"  IdentitiesOnly yes",
		"  IdentityAgent none",
		"  UserKnownHostsFile " + known,
		"  GlobalKnownHostsFile /dev/null",
		"  StrictHostKeyChecking yes",
		"  UpdateHostKeys no",
		"  PasswordAuthentication no",
		"  KbdInteractiveAuthentication no",
		"  BatchMode yes",
		"  ConnectTimeout 20",
		"  LogLevel ERROR",
	}, "\n")+"\n")
	wrapper := filepath.Join(dir, name)
	script := "#!/bin/sh\nexec " + shQuote(sshPath) + " -F " + shQuote(cfg) + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

// shQuote quotes s for a POSIX shell.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
