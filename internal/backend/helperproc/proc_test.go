//go:build linux || darwin

package helperproc

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestMain lets the test binary act as a fake helper process: with
// HELPERPROC_TEST_SLEEP set, it sleeps, so that its command line looks like
// "sandpit-vmm gvisor --config <file>".
func TestMain(m *testing.M) {
	if os.Getenv("HELPERPROC_TEST_SLEEP") == "1" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestIsHelper(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "vmm.json")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Args = []string{"sandpit-vmm", "gvisor", "--config", cfg}
	cmd.Env = append(os.Environ(), "HELPERPROC_TEST_SLEEP=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	pid := cmd.Process.Pid
	deadline := time.Now().Add(5 * time.Second)
	for !IsHelper(pid, "gvisor", cfg) {
		if time.Now().After(deadline) {
			t.Fatal("IsHelper does not find the fake helper")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if IsHelper(pid, "gvisor", cfg+".other") {
		t.Error("IsHelper accepted another config file")
	}
	if IsHelper(pid, "krun", cfg) {
		t.Error("IsHelper accepted another subcommand")
	}
	if IsHelper(os.Getpid(), "gvisor", cfg) {
		t.Error("IsHelper accepted the test process")
	}
	if IsHelper(1, "gvisor", cfg) || IsHelper(0, "gvisor", cfg) || IsHelper(-1, "gvisor", cfg) {
		t.Error("IsHelper accepted PID 1 or less")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if IsHelper(pid, "gvisor", cfg) {
		t.Error("IsHelper accepted a stopped process")
	}
}

func TestDialUnixNoFollow(t *testing.T) {
	// A short folder name: the path of a Unix socket has a small limit.
	dir, err := os.MkdirTemp("", "dial-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			// Wait for the client to close. On macOS, the check of the
			// peer name fails when the server closes first.
			go func() {
				defer c.Close()
				_, _ = c.Write([]byte("hi"))
				_, _ = c.Read(make([]byte, 1))
			}()
		}
	}()
	ctx := context.Background()
	c, err := DialUnixNoFollow(ctx, sock)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2)
	if _, err := c.Read(buf); err != nil || string(buf) != "hi" {
		t.Fatalf("read %q, %v", buf, err)
	}
	c.Close()
	link := filepath.Join(dir, "link")
	if err := os.Symlink(sock, link); err != nil {
		t.Fatal(err)
	}
	if _, err := DialUnixNoFollow(ctx, link); err == nil {
		t.Error("DialUnixNoFollow followed a link")
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DialUnixNoFollow(ctx, file); err == nil {
		t.Error("DialUnixNoFollow accepted a file")
	}
	if _, err := DialUnixNoFollow(ctx, filepath.Join(dir, "none")); err == nil {
		t.Error("DialUnixNoFollow accepted a missing file")
	}
}
