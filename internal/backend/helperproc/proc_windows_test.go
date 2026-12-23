package helperproc

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary act as a fake helper process: with
// HELPERPROC_TEST_SLEEP set, it sleeps, so that its command line looks like
// "sandpit-vmm openvmm --config <file>".
func TestMain(m *testing.M) {
	if os.Getenv("HELPERPROC_TEST_SLEEP") == "1" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestIsHelperWindows(t *testing.T) {
	// A space in the path tests the quotes of the command line.
	cfg := filepath.Join(t.TempDir(), "run dir", "vmm.json")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "openvmm", "--config", cfg)
	cmd.Env = append(os.Environ(), "HELPERPROC_TEST_SLEEP=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	pid := cmd.Process.Pid
	if !IsHelper(pid, "openvmm", cfg) {
		t.Error("IsHelper of the fake helper is false")
	}
	if IsHelper(pid, "krun", cfg) || IsHelper(pid, "openvmm", cfg+"x") || IsHelper(0, "openvmm", cfg) || IsHelper(-1, "openvmm", cfg) {
		t.Error("IsHelper accepts another command line")
	}
	if IsHelper(os.Getpid(), "openvmm", cfg) {
		t.Error("IsHelper of the test process is true")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if IsHelper(pid, "openvmm", cfg) {
		t.Error("IsHelper of an ended process is true")
	}
}

func TestDialUnixNoFollowWindows(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "helper.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("no AF_UNIX sockets: %v", err)
	}
	defer ln.Close()
	// The server keeps its connections open: the check reads the process at
	// the other end, so that end must not close before the check.
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := DialUnixNoFollow(ctx, sock)
	if err != nil {
		t.Fatalf("dial the socket: %v", err)
	}
	c.Close()

	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DialUnixNoFollow(ctx, file); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Errorf("dial a file: %v", err)
	}
	if _, err := DialUnixNoFollow(ctx, dir); err == nil {
		t.Error("dial a folder")
	}
	if _, err := DialUnixNoFollow(ctx, filepath.Join(dir, "missing")); err == nil {
		t.Error("dial a missing path")
	}
	link := filepath.Join(dir, "link.sock")
	if err := os.Symlink(sock, link); err == nil {
		if _, err := DialUnixNoFollow(ctx, link); err == nil {
			t.Error("dial a symbolic link")
		}
	}
}
