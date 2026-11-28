//go:build linux

package main

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain runs main when the test binary is the daemon of a test.
func TestMain(m *testing.M) {
	if os.Getenv("SANDPITD_TEST_MAIN") == "1" {
		os.Args = []string{"sandpitd", "-log-level", "debug"}
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// A SIGHUP early in the start, before the daemon listens, is a reload and
// does not stop the daemon. (systemd sends the SIGHUP of a reload as soon
// as the process of a Type=simple service exists.)
func TestEarlySIGHUP(t *testing.T) {
	base := t.TempDir()
	run, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(run)
	if err := os.Chmod(run, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(run, "sandpitd.sock")
	// A socket that takes connections and never answers keeps the daemon
	// in the health check of another daemon (2 seconds), before it
	// listens.
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	defer ln.Close()
	checks := make(chan net.Conn, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			checks <- c
		}
	}()

	cmd := exec.Command(os.Args[0])
	cmd.Env = []string{
		"SANDPITD_TEST_MAIN=1",
		"HOME=" + base,
		// No PATH: no systemd-creds, so the secret store is a plain file.
		"PATH=" + t.TempDir(),
		"SANDPIT_CONFIG_DIR=" + filepath.Join(base, "config"),
		"SANDPIT_DATA_DIR=" + filepath.Join(base, "data"),
		"SANDPIT_STATE_DIR=" + filepath.Join(base, "state"),
		"SANDPIT_RUNTIME_DIR=" + run,
	}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer func() {
		_ = cmd.Process.Kill()
		<-exited
	}()
	// Send the SIGHUP when the health check connects. At that time, main
	// has called signal.Notify, and the daemon does not listen yet. Do not
	// use a fixed wait: a race build on a busy host can need more than a
	// second to get to main, and a SIGHUP before signal.Notify stops the
	// process.
	select {
	case c := <-checks:
		defer c.Close()
	case err := <-exited:
		exited <- err
		t.Fatalf("the daemon stopped before its health check: %v\n%s", err, out.String())
	case <-time.After(60 * time.Second):
		t.Fatalf("no health check on the socket:\n%s", out.String())
	}
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(base, "state", "sandpitd.log")
	deadline := time.Now().Add(30 * time.Second)
	for {
		select {
		case err := <-exited:
			exited <- err
			t.Fatalf("the daemon stopped after an early SIGHUP: %v\n%s", err, out.String())
		default:
		}
		b, _ := os.ReadFile(logPath)
		if strings.Contains(string(b), `"policy reloaded"`) && strings.Contains(string(b), `"the API listens"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no reload:\n%s\n%s", b, out.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		exited <- err
		var ee *exec.ExitError
		if err != nil && !errors.As(err, &ee) {
			t.Fatal(err)
		}
		if err != nil {
			t.Fatalf("exit after SIGTERM: %v\n%s", err, out.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no stop on SIGTERM")
	}
}
