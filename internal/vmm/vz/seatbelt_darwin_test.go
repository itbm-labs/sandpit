//go:build darwin && cgo

package vz

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// envSeatbeltChild holds the test folder of TestSeatbeltChild. A Seatbelt
// profile cannot be removed, so the test applies it in a new process.
const envSeatbeltChild = "SANDPIT_TEST_SEATBELT_CHILD"

// TestSeatbelt applies the profile of the helper in a child process, and
// checks what the profile allows and refuses.
func TestSeatbelt(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSeatbeltChild$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), envSeatbeltChild+"="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestSeatbeltChild") {
		t.Fatalf("child: %v\n%s", err, out)
	}
}

func TestSeatbeltChild(t *testing.T) {
	dir := os.Getenv(envSeatbeltChild)
	if dir == "" {
		t.Skip("runs only in the child process of TestSeatbelt")
	}
	run := filepath.Join(dir, "run")
	secret := filepath.Join(dir, "secret")
	outside := filepath.Join(dir, "outside")
	for _, d := range []string{run, secret, outside} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{filepath.Join(run, "ok.txt"), filepath.Join(secret, "s.txt")} {
		if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The sockets of the helper exist before the profile.
	ln, err := net.Listen("unix", filepath.Join(run, "l.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	a, b, err := netSocketPair()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profile, err := seatbeltProfile(profileSpec{
		WriteDirs:    []string{run},
		DenyReadDirs: []string{secret},
		ReadDirs:     []string{run},
		ReadFiles:    []string{exe},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := applySeatbelt(profile); err != nil {
		t.Fatalf("%v\n%s", err, profile)
	}
	if err := applySeatbelt("(version 1)\n(deny"); err == nil {
		t.Error("a bad profile: no error")
	}

	// Allowed: files in the runtime folder, Unix sockets and the socket
	// pair.
	if err := os.WriteFile(filepath.Join(run, "new.txt"), []byte("x"), 0o600); err != nil {
		t.Errorf("write in the runtime folder: %v", err)
	}
	if _, err := os.ReadFile(filepath.Join(run, "ok.txt")); err != nil {
		t.Errorf("read in the runtime folder: %v", err)
	}
	if err := os.Remove(filepath.Join(run, "new.txt")); err != nil {
		t.Errorf("remove in the runtime folder: %v", err)
	}
	if _, err := unix.Write(a, make([]byte, 1514)); err != nil {
		t.Errorf("send on the socket pair: %v", err)
	} else if n, err := unix.Read(b, make([]byte, 2048)); err != nil || n != 1514 {
		t.Errorf("receive on the socket pair: %d %v", n, err)
	}
	go func() {
		if c, err := ln.Accept(); err == nil {
			c.Write([]byte("hi"))
			c.Close()
		}
	}()
	c, err := net.DialTimeout("unix", filepath.Join(run, "l.sock"), 5*time.Second)
	if err != nil {
		t.Errorf("connect to a Unix socket: %v", err)
	} else {
		buf := make([]byte, 2)
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Read(buf); err != nil || string(buf) != "hi" {
			t.Errorf("read from a Unix socket: %q %v", buf, err)
		}
		c.Close()
	}

	// Refused: writes out of the runtime folder, reads in the protected
	// folder, IP networks and new processes.
	if err := os.WriteFile(filepath.Join(outside, "new.txt"), []byte("x"), 0o600); err == nil {
		t.Error("write out of the runtime folder: no error")
	}
	if _, err := os.ReadFile(filepath.Join(secret, "s.txt")); err == nil {
		t.Error("read in the protected folder: no error")
	}
	if c, err := net.DialTimeout("tcp", tcp.Addr().String(), 5*time.Second); err == nil {
		c.Close()
		t.Error("TCP connection: no error")
	}
	if err := exec.Command("/usr/bin/true").Run(); err == nil {
		t.Error("a new process: no error")
	}
}
