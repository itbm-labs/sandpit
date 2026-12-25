package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/daemonlog"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// startableDaemon gives h a sandpitd that runs a fake daemon at the socket
// of the runtime folder. It returns the number of the starts.
func startableDaemon(t *testing.T, h *harness) (*fakeHost, func() int) {
	t.Helper()
	sock := noSocket(t, h)
	delete(h.env, envAutostart)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, daemonExe()), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	host := newFakeHost(t)
	p := host.probes(t)
	p.executable = func() (string, error) { return filepath.Join(bin, "sandpit"), nil }
	fakeStat, fakeRead := p.stat, p.readFile
	p.stat = func(name string) (os.FileInfo, error) {
		if filepath.Dir(name) == bin {
			return os.Stat(name)
		}
		return fakeStat(name)
	}
	p.readFile = func(name string) ([]byte, error) {
		if name == h.paths.PIDFile() {
			return os.ReadFile(name)
		}
		return fakeRead(name)
	}
	starts := 0
	p.start = func(c *exec.Cmd) error {
		starts++
		srv, err := clienttest.StartAt(sock)
		if err != nil {
			return err
		}
		t.Cleanup(srv.Close)
		// startDaemon waits for the process.
		*c = *exec.Command(os.Args[0])
		c.Env = append(os.Environ(), fakeDaemonEnv+"=1")
		if err := c.Start(); err != nil {
			return err
		}
		t.Cleanup(func() { _ = c.Process.Kill() })
		return nil
	}
	h.probes = p
	return host, func() int { return starts }
}

// sameVersion makes the version of the CLI the version of the fake daemon.
func sameVersion(t *testing.T) {
	t.Helper()
	old := version.Version
	version.Version = "0.1.0-fake"
	t.Cleanup(func() { version.Version = old })
}

// A command that needs the local daemon starts it, and says so in one line.
func TestAutostart(t *testing.T) {
	sameVersion(t)
	h := newHarness(t)
	_, starts := startableDaemon(t, h)
	// These commands tell the state, or work with no daemon.
	h.mustRun(0, "version")
	h.mustRun(0, "doctor")
	h.mustRun(125, "daemon", "status")
	h.mustRun(0, "__complete", "stop", "")
	h.mustRun(0, "daemon", "stop")
	h.mustRun(0, "ls", "--help")
	if n := starts(); n != 0 {
		t.Fatalf("%d starts", n)
	}
	for _, v := range []string{"0", "off", "FALSE", " no "} {
		h.env[envAutostart] = v
		h.mustRun(125, "ls")
		if starts() != 0 || !strings.Contains(h.errs(), "the socket does not exist") || !strings.Contains(h.errs(), "sandpit daemon start") {
			t.Errorf("with %s=%q: %d starts, %q", envAutostart, v, starts(), h.errs())
		}
	}
	delete(h.env, envAutostart)

	h.mustRun(0, "ls", "-q")
	if starts() != 1 || h.errs() != "" {
		t.Errorf("%d starts, stderr %q", starts(), h.errs())
	}
	h.mustRun(0, "ls")
	if starts() != 1 || h.errs() != "" {
		t.Errorf("the second command: %d starts, stderr %q", starts(), h.errs())
	}
}

func TestAutostartLine(t *testing.T) {
	sameVersion(t)
	h := newHarness(t)
	_, starts := startableDaemon(t, h)
	h.mustRun(0, "ls", "--format", "json")
	if starts() != 1 || h.errs() != "Starting the Sandpit daemon...\n" || h.out() != "[]\n" {
		t.Errorf("%d starts, stdout %q, stderr %q", starts(), h.out(), h.errs())
	}
}

// The installed service starts the daemon.
func TestAutostartService(t *testing.T) {
	sameVersion(t)
	h := newHarness(t)
	_, starts := startableDaemon(t, h)
	f := &fakeService{t: t, kind: service.KindLaunchd, installed: true, sock: h.paths.Socket()}
	useService(t, f)
	h.mustRun(0, "ls")
	if starts() != 0 || strings.Join(f.calls, ",") != "start" || h.errs() != "Starting the Sandpit daemon...\n" {
		t.Errorf("%d starts, calls %q, stderr %q", starts(), f.calls, h.errs())
	}
}

// The CLI starts only the daemon of this user on this computer.
func TestNoAutostart(t *testing.T) {
	h := newHarness(t)
	_, starts := startableDaemon(t, h)
	local := h.env["SANDPIT_HOST"]
	h.env["SANDPIT_HOST"] = "unix://" + filepath.Join(filepath.Dir(h.paths.Socket()), "other.sock")
	h.mustRun(125, "ls")
	h.env["SANDPIT_HOST"] = "ssh://127.0.0.1:1"
	h.env["SANDPIT_SSH_COMMAND"] = "/nonexistent/ssh"
	h.mustRun(125, "ls")
	if starts() != 0 {
		t.Errorf("a command for another daemon started the local daemon")
	}
	// With sudo, a new daemon would belong to root.
	h.env["SANDPIT_HOST"] = local
	h.env["SUDO_USER"] = "me"
	h.probes.uid = func() int { return 0 }
	h.mustRun(125, "ls")
	if starts() != 0 || !strings.Contains(h.errs(), "Run the command without sudo") {
		t.Errorf("with sudo: %d starts, %q", starts(), h.errs())
	}
	// No sandpitd to start.
	delete(h.env, "SUDO_USER")
	h.probes.uid = func() int { return 1000 }
	h.probes.executable = func() (string, error) { return "/nonexistent/sandpit", nil }
	h.mustRun(125, "ls")
	if !strings.Contains(h.errs(), "cannot find sandpitd") {
		t.Errorf("with no sandpitd: %q", h.errs())
	}
}

// hungDaemon listens on the socket of the local daemon and never answers.
func hungDaemon(t *testing.T, h *harness) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the API uses a named pipe on Windows")
	}
	old := answerWait
	answerWait = 300 * time.Millisecond
	t.Cleanup(func() { answerWait = old })
	ln, err := net.Listen("unix", noSocket(t, h))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
}

func TestHungDaemon(t *testing.T) {
	h := newHarness(t)
	hungDaemon(t, h)
	delete(h.env, envAutostart)
	p := newFakeHost(t).probes(t)
	p.readFile = os.ReadFile
	h.probes = p
	if err := os.WriteFile(h.paths.PIDFile(), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pid := "(PID " + strconv.Itoa(os.Getpid()) + ")"
	for _, args := range [][]string{{"ls"}, {"stop", "x"}, {"daemon", "status"}, {"daemon", "start"}} {
		begin := time.Now()
		h.mustRun(125, args...)
		if !strings.Contains(h.errs(), "the daemon "+pid+" runs, but it did not answer within 300ms") || !strings.Contains(h.errs(), "sandpit daemon restart") {
			t.Errorf("%q: stderr %q", args, h.errs())
		}
		if d := time.Since(begin); d > 5*time.Second {
			t.Errorf("%q took %v", args, d)
		}
	}
	h.run("doctor")
	if !strings.Contains(h.out(), "fail  daemon") || !strings.Contains(h.out(), "runs with PID "+strconv.Itoa(os.Getpid())+", but it did not answer") {
		t.Errorf("doctor:\n%s", h.out())
	}
}

// A daemon that hangs does not act on SIGTERM. Stop ends it with SIGKILL.
func TestStopHungDaemon(t *testing.T) {
	h := newHarness(t)
	hungDaemon(t, h)
	old := hungStopWait
	hungStopWait = 300 * time.Millisecond
	t.Cleanup(func() { hungStopWait = old })
	p := newFakeHost(t).probes(t)
	p.readFile = func(name string) ([]byte, error) {
		if strings.HasPrefix(name, "/proc/") {
			return []byte("sandpitd\n"), nil
		}
		return os.ReadFile(name)
	}
	h.probes = p
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), fakeDaemonEnv+"=stubborn")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	// The process ignores SIGTERM now.
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	pid := strconv.Itoa(cmd.Process.Pid)
	if err := os.WriteFile(h.paths.PIDFile(), []byte(pid+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "daemon", "stop")
	if !strings.Contains(h.errs(), "The daemon (PID "+pid+") does not answer and does not stop. Ending it with SIGKILL...") ||
		!strings.Contains(h.errs(), "The daemon is stopped.") {
		t.Errorf("stderr %q", h.errs())
	}
	select {
	case err := <-waited:
		if err == nil || !strings.Contains(err.Error(), "killed") {
			t.Errorf("the process ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the process still runs")
	}
}

func TestDaemonRestart(t *testing.T) {
	sameVersion(t)
	h := newHarness(t)
	_, starts := startableDaemon(t, h)
	// With no daemon, restart starts one.
	h.mustRun(0, "daemon", "restart")
	if starts() != 1 || !strings.Contains(h.errs(), "The daemon does not run.\nStarting ") || !strings.Contains(h.errs(), "The daemon runs.\n") {
		t.Errorf("%d starts, stderr %q", starts(), h.errs())
	}
	h.mustRun(0, "daemon", "restart")
	if starts() != 2 || !strings.HasPrefix(h.errs(), "The daemon is stopped.\nStarting ") {
		t.Errorf("%d starts, stderr %q", starts(), h.errs())
	}
	h.mustRun(0, "ls")

	// The service manager restarts its daemon.
	h = newHarness(t)
	_, starts = startableDaemon(t, h)
	f := &fakeService{t: t, kind: service.KindLaunchd, installed: true, sock: h.paths.Socket()}
	useService(t, f)
	h.mustRun(0, "daemon", "restart")
	h.mustRun(0, "daemon", "restart")
	if starts() != 0 || strings.Join(f.calls, ",") != "start,stop,start" {
		t.Errorf("%d starts, calls %q, stderr %q", starts(), f.calls, h.errs())
	}
	// Another daemon.
	h.env["SANDPIT_HOST"] = "unix:///nonexistent/other.sock"
	h.mustRun(125, "daemon", "restart")
	if !strings.Contains(h.errs(), "sandpit daemon restart manages only the local daemon") {
		t.Errorf("stderr %q", h.errs())
	}
}

// The error of the daemon is in the message, also when a service manager
// runs it.
func TestDaemonStartReason(t *testing.T) {
	h := newHarness(t)
	noSocket(t, h)
	host := newFakeHost(t)
	h.probes = host.probes(t)
	f := &fakeService{t: t, kind: service.KindSystemd, installed: true, startErr: errors.New("systemctl --user start sandpitd failed: Job failed")}
	useService(t, f)
	// The daemon has its log file.
	if err := os.MkdirAll(h.paths.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	log := h.paths.DaemonLog()
	rec := func(msg, err string) string {
		b, _ := json.Marshal(map[string]string{"level": "ERROR", "msg": msg, "error": err})
		return string(b) + "\n"
	}
	if err := os.WriteFile(log, []byte(rec("sandpitd stops with an error", "an old error")), 0o600); err != nil {
		t.Fatal(err)
	}
	host.run = func(name string, args ...string) (string, error) {
		if name == "journalctl" && slices.Contains(args, "sandpitd.service") {
			return "Starting sandpitd...\nsandpitd: first\nsandpitd: runtime folder /x is a \x1b[1mlink\nFailed.\n", nil
		}
		return "", errors.New("unknown command")
	}
	h.mustRun(125, "daemon", "start")
	if !strings.Contains(h.errs(), `Error: sandpitd stopped at start: runtime folder /x is a \x1b[1mlink`) || !strings.Contains(h.errs(), "Hint: Look at the log: journalctl --user -u sandpitd") {
		t.Errorf("reason from the journal: %q", h.errs())
	}
	f.startErr = nil
	p := h.probes
	f.sock = filepath.Join(t.TempDir(), "none", "sock")
	f.startErr = errors.New("failed")
	p.run = func(string, ...string) (string, error) {
		return "", errors.New("no journal")
	}
	h.mustRun(125, "daemon", "start")
	if !strings.Contains(h.errs(), "Error: failed\n") || strings.Contains(h.errs(), "an old error") {
		t.Errorf("no reason: %q", h.errs())
	}
	if got := daemonErrorIn(rec("sandpitd stops with an error", "bad size") + rec("other", "x") + "{\"msg\n"); got != "bad size" {
		t.Errorf("the error of the JSON record is %q", got)
	}
	// A rotation at the start makes the log smaller.
	if got := lastDaemonError(log, 1<<20); got != "an old error" {
		t.Errorf("the error of a new log is %q", got)
	}
}

func TestDaemonStartLongRuntimeDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the API uses a named pipe on Windows")
	}
	h := newHarness(t)
	h.paths.RuntimeDir = "/tmp/" + strings.Repeat("r", 100)
	h.env["SANDPIT_HOST"] = "unix://" + h.paths.Socket()
	h.probes = newFakeHost(t).probes(t)
	const hint = "Set SANDPIT_RUNTIME_DIR to a folder with a shorter path"
	// The start of the daemon and the commands that need it.
	for _, args := range [][]string{{"daemon", "start"}, {"ls"}, {"stop", "box"}} {
		h.mustRun(125, args...)
		if !strings.Contains(h.errs(), "is too long") || !strings.Contains(h.errs(), "Hint: "+hint) || strings.Contains(h.errs(), "invalid argument") {
			t.Errorf("%q: stderr %q", args, h.errs())
		}
	}
	h.run("doctor")
	if out := h.out(); !strings.Contains(out, "is too long") || !strings.Contains(out, hint) || strings.Contains(out, "invalid argument") {
		t.Errorf("doctor: %q", out)
	}
}

func TestDaemonStartRootWarning(t *testing.T) {
	sameVersion(t)
	h := newHarness(t)
	startableDaemon(t, h)
	h.probes.uid = func() int { return 0 }
	h.mustRun(0, "daemon", "start")
	if !strings.Contains(h.errs(), "Warning: the daemon runs as root. Run it as your own user") {
		t.Errorf("stderr %q", h.errs())
	}
	h.run("doctor")
	if !strings.Contains(h.out(), "warn  daemon user") {
		t.Errorf("doctor:\n%s", h.out())
	}
}

// After an update, the old daemon still runs. Each command tells it, but at
// most one time in a day.
func TestVersionWarning(t *testing.T) {
	const want = "Warning: the daemon is version 0.1.0-fake and the CLI is version 9.9.9. Restart the daemon: sandpit daemon restart. The sandboxes keep running.\n"
	old := version.Version
	t.Cleanup(func() { version.Version = old })
	h := newHarness(t)
	startableDaemon(t, h)
	version.Version = "0.1.0-fake"
	h.mustRun(0, "ls")
	h.mustRun(0, "ls")
	if h.errs() != "" {
		t.Errorf("the same version: %q", h.errs())
	}
	version.Version = "9.9.9"
	h.mustRun(0, "ls")
	if h.errs() != want {
		t.Errorf("stderr %q, want %q", h.errs(), want)
	}
	h.mustRun(0, "ls")
	if h.errs() != "" {
		t.Errorf("the second command: %q", h.errs())
	}
	// A day later.
	file := filepath.Join(h.paths.StateDir, "version-check.json")
	b, _ := json.Marshal(versionCheck{CLI: "9.9.9", Time: time.Now().Add(-25 * time.Hour)})
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "ls")
	if h.errs() != want {
		t.Errorf("a day later: %q", h.errs())
	}
	// These commands always tell it.
	for _, args := range [][]string{{"version"}, {"daemon", "status"}, {"daemon", "start"}} {
		h.mustRun(0, args...)
		if !strings.Contains(h.errs(), want) {
			t.Errorf("%q: %q", args, h.errs())
		}
	}
	h.run("doctor")
	if !strings.Contains(h.out(), "the CLI has version 9.9.9 and the daemon has version 0.1.0-fake") || !strings.Contains(h.out(), "Restart the daemon: sandpit daemon restart.") {
		t.Errorf("doctor:\n%s", h.out())
	}
}

// The probe tells a missing daemon, a stale socket and a daemon that hangs.
func TestProbeDaemonStates(t *testing.T) {
	h := newHarness(t)
	sock := noSocket(t, h)
	a := newApp(h.deps())
	c, err := a.client()
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, want daemonState) {
		t.Helper()
		if st, err := probeDaemon(t.Context(), c, 300*time.Millisecond); st != want || (err == nil) != (want == daemonRuns) {
			t.Errorf("%s: state %d, %v, want %d", what, st, err, want)
		}
	}
	check("no socket", daemonMissing)
	if runtime.GOOS == "windows" {
		return
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	check("a daemon that hangs", daemonHangs)
	ln.Close()
	check("a stale socket", daemonMissing)
	if err := os.Remove(sock); err != nil {
		t.Fatal(err)
	}
	ln, err = net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })}
	go srv.Serve(ln)
	defer srv.Close()
	check("a daemon with an error", daemonRefuses)
}

// logs reads the old files of the log too, and a terminal gets text.
func TestDaemonLogsRotatedAndText(t *testing.T) {
	t.Setenv("TZ", "UTC")
	h := newHarness(t)
	if err := os.MkdirAll(h.paths.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	log := h.paths.DaemonLog()
	const rec = `{"time":"2026-12-25T10:00:00Z","level":"WARN","msg":"the guest is slow","sandbox":"box","err":"a \u001b b"}` + "\n"
	for name, text := range map[string]string{log + ".2": "one\ntwo\n", log + ".1": "three\n", log: rec} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.mustRun(0, "daemon", "logs")
	if h.out() != "one\ntwo\nthree\n"+rec {
		t.Errorf("logs = %q", h.out())
	}
	h.mustRun(0, "daemon", "logs", "-n", "3")
	if h.out() != "two\nthree\n"+rec {
		t.Errorf("logs -n 3 = %q", h.out())
	}
	h.mustRun(0, "daemon", "logs", "-n", "1", "--format", "table")
	if !strings.HasSuffix(h.out(), `:00.000 WARN  the guest is slow sandbox=box err="a \x1b b"`+"\n") {
		t.Errorf("text = %q", h.out())
	}
	h.term.isTerm = true
	h.mustRun(0, "daemon", "logs", "-n", "1")
	if !strings.Contains(h.out(), "\x1b[33mWARN \x1b[0m") {
		t.Errorf("text in a terminal = %q", h.out())
	}
	h.env["NO_COLOR"] = "1"
	h.mustRun(0, "daemon", "logs", "-n", "1")
	if !strings.Contains(h.out(), " WARN  the guest is slow") {
		t.Errorf("text with no colour = %q", h.out())
	}
	h.mustRun(0, "daemon", "logs", "-n", "1", "--format", "json")
	if h.out() != rec {
		t.Errorf("logs --format json = %q", h.out())
	}
	h.term.isTerm = false

	// The daemon rotates the log while logs -f reads it.
	h.mustRun(0, "daemon", "logs", "--help")
	done := make(chan int, 1)
	go func() { done <- h.run("daemon", "logs", "-f", "-n", "1") }()
	waitUntil(t, "the last line", func() bool { return h.out() == rec })
	l, err := daemonlog.Open(log, 200)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.StartRotation()
	want := rec
	for i := range 6 {
		line := strings.Repeat(strconv.Itoa(i), 60) + "\n"
		if _, err := l.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
		want += line
		if i%2 == 1 {
			waitUntil(t, fmt.Sprintf("the new lines (%d)", i), func() bool { return h.out() == want })
		}
	}
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 0 {
		t.Errorf("logs -f: exit %d", code)
	}
}

// TestDoctorSettings checks the settings lines of doctor.
func TestDoctorSettings(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	h.mustRun(0, "doctor")
	if strings.Contains(h.out(), "  settings ") {
		t.Errorf("doctor has a settings line with no file:\n%s", h.out())
	}
	file := h.paths.SettingsFile()
	if err := os.MkdirAll(h.paths.ConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text string
		code int
		want []string
	}{
		{"backend: auto\n", 0, []string{"ok    settings "}},
		{"resources:\n  memroy: 8GiB\n  x: 1\n", 0, []string{
			"warn  settings ", file + `: line 2 has the unknown key "resources.memroy", which has no effect. Did you mean "resources.memory"?`,
			`line 3 has the unknown key "resources.x"`, "Hint: Correct the key, or remove it.",
		}},
		{"approvals:\n  timeout: 100h\n", 0, []string{
			"warn  settings ", file + ": approvals.timeout must be from 1s to 24h, not 100h", "Hint: Correct the value: sandpit settings edit",
		}},
		{"backend: krun\n", 1, []string{"fail  settings ", "the settings file has an error", "a new daemon does not start"}},
	} {
		if err := os.WriteFile(file, []byte(tc.text), 0o600); err != nil {
			t.Fatal(err)
		}
		h.mustRun(tc.code, "doctor")
		for _, w := range tc.want {
			if !strings.Contains(h.out(), w) {
				t.Errorf("doctor with %q has no %q:\n%s", tc.text, w, h.out())
			}
		}
	}
}
