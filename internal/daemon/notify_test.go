package daemon

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// With NOTIFY_SOCKET (systemd Type=notify), the daemon sends READY=1 when
// the API listens, and STOPPING=1 at the stop.
func TestNotifyReady(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	sock := filepath.Join(p.RuntimeDir, "notify.sock")
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, Options{Paths: p, NotifySocket: sock}) }()
	read := func() string {
		t.Helper()
		_ = ln.SetReadDeadline(time.Now().Add(30 * time.Second))
		b := make([]byte, 256)
		n, err := ln.Read(b)
		if err != nil {
			t.Fatalf("read the notification: %v", err)
		}
		return string(b[:n])
	}
	if got := read(); got != "READY=1" {
		t.Fatalf("first notification %q", got)
	}
	if !healthy(p.Socket()) {
		t.Error("READY=1 came before the API answers")
	}
	cancel()
	if got := read(); got != "STOPPING=1" {
		t.Errorf("notification at the stop %q", got)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSDNotifyForms(t *testing.T) {
	if err := sdNotify("", "READY=1"); err != nil {
		t.Errorf("no socket: %v", err)
	}
	if err := sdNotify("vsock:2:1234", "READY=1"); err != nil {
		t.Errorf("vsock: %v", err)
	}
	// An abstract socket name starts with "@".
	name := "@sandpit-test-" + strings.ReplaceAll(t.Name(), "/", "-") + "-" + time.Now().Format("150405.000000")
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: "\x00" + name[1:], Net: "unixgram"})
	if err != nil {
		t.Skipf("abstract sockets: %v", err)
	}
	defer ln.Close()
	if err := sdNotify(name, "READY=1"); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 64)
	_ = ln.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := ln.Read(b); err != nil || string(b[:n]) != "READY=1" {
		t.Fatalf("read %q, %v", b[:n], err)
	}
}

// The signals of Options.Signals reach the daemon, also a SIGHUP that came
// before the daemon was ready for it: it is a reload, not a stop.
func TestSignalsOption(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	sigs := make(chan os.Signal, 4)
	sigs <- syscall.SIGHUP
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, Options{Paths: p, Signals: sigs}) }()
	deadline := time.Now().Add(30 * time.Second)
	for {
		b, _ := os.ReadFile(p.DaemonLog())
		if strings.Contains(string(b), "policy reloaded") {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the daemon stopped: %v\n%s", err, b)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no reload:\n%s", b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !healthy(p.Socket()) {
		t.Fatal("the daemon does not answer after the reload")
	}
	sigs <- syscall.SIGTERM
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no stop on SIGTERM")
	}
}
