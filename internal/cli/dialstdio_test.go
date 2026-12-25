//go:build !windows

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// healthRequest is one HTTP request that closes the connection after the
// answer.
const healthRequest = "GET /v1/system/health HTTP/1.1\r\nHost: sandpitd\r\nConnection: close\r\n\r\n"

// TestDialStdio checks that dial-stdio joins stdin and stdout to the
// socket of the daemon: an HTTP request on stdin gets its answer on
// stdout.
func TestDialStdio(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.stdin = strings.NewReader(healthRequest)
	rh.mustRun(0, "system", "dial-stdio", "--socket", rh.fake.socket)
	if !strings.HasPrefix(rh.out(), "HTTP/1.1 200 OK\r\n") || !strings.Contains(rh.out(), `"status":"ok"`) {
		t.Errorf("answer:\n%s", rh.out())
	}
	if reqs := rh.fake.requests("GET", "/v1/system/health"); len(reqs) != 1 {
		t.Errorf("requests: %+v", reqs)
	}
	// dial-stdio ignores --host: a remote host cannot chain to another
	// host.
	rh.stdin = strings.NewReader(healthRequest)
	rh.mustRun(0, "--host", "ssh://me@other", "system", "dial-stdio", "--socket", rh.fake.socket)
	if !strings.HasPrefix(rh.out(), "HTTP/1.1 200 OK") {
		t.Errorf("answer with --host:\n%s", rh.out())
	}
}

// TestDialStdioDefaultSocket checks the default socket: the remote socket,
// or the local socket when remote.ssh is off.
func TestDialStdioDefaultSocket(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	// The runtime folder of the CLI is the folder of the fake, whose
	// socket is the local socket (sandpitd.sock).
	rh.paths.RuntimeDir = rh.fake.dir
	rh.stdin = strings.NewReader(healthRequest)
	if code := rh.run("system", "dial-stdio"); code != 125 || !strings.Contains(rh.errs(), "sandpitd-remote.sock: the socket does not exist") {
		t.Errorf("remote socket: exit %d\n%s", code, rh.errs())
	}
	if err := os.MkdirAll(rh.paths.ConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rh.paths.SettingsFile(), []byte("remote:\n  ssh: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rh.stdin = strings.NewReader(healthRequest)
	rh.mustRun(0, "system", "dial-stdio")
	if !strings.HasPrefix(rh.out(), "HTTP/1.1 200 OK") {
		t.Errorf("local socket with remote.ssh off:\n%s", rh.out())
	}
}

// TestDialStdioRefuses checks that dial-stdio refuses a terminal, and that
// a missing daemon gives one line that a client can show.
func TestDialStdioRefuses(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.term.isTerm = true
	if code := rh.run("system", "dial-stdio", "--socket", rh.fake.socket); code != 125 || !strings.Contains(rh.errs(), "does not run in a terminal") || !strings.Contains(rh.errs(), "sandpit --host ssh://USER@SERVER") {
		t.Errorf("terminal: exit %d\n%s", code, rh.errs())
	}
	rh.term.isTerm = false
	sock := filepath.Join(rh.fake.dir, "none.sock")
	code := rh.run("system", "dial-stdio", "--socket", sock)
	lines := strings.Split(strings.TrimSpace(rh.errs()), "\n")
	if code != 125 || len(lines) != 1 || !strings.Contains(lines[0], noDaemonMessage+" ("+sock+": the socket does not exist); start it with: sandpit daemon start") {
		t.Errorf("no daemon: exit %d\n%s", code, rh.errs())
	}
	if code := rh.run("system", "dial-stdio", "extra"); code != 125 {
		t.Errorf("an argument: exit %d", code)
	}
}
