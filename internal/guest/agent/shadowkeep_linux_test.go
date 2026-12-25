package agent

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// shadowKeepChildEnv tells TestShadowKeeper that it runs in its child process
// with its own mount namespace.
const shadowKeepChildEnv = "SANDPIT_TEST_SHADOW_KEEP_CHILD"

// TestShadowKeeper checks that the guest agent mounts a shadow again when
// the host replaces its path. internal/cover has the tests with FUSE.
func TestShadowKeeper(t *testing.T) {
	if os.Getenv(shadowKeepChildEnv) == "1" {
		shadowKeepChild(t)
		return
	}
	cmd := exec.Command("/proc/self/exe", "-test.run=^TestShadowKeeper$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), shadowKeepChildEnv+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		Pdeathsig:   syscall.SIGKILL,
	}
	out, err := cmd.CombinedOutput()
	if errors.Is(err, unix.EPERM) || errors.Is(err, unix.ENOSPC) {
		t.Skipf("cannot make a user namespace: %v", err)
	}
	if err != nil {
		t.Fatalf("the child failed: %v\n%s", err, out)
	}
}

func shadowKeepChild(t *testing.T) {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	host, ws := filepath.Join(root, "host"), filepath.Join(root, "home/me/app")
	env, mods := filepath.Join(ws, "config/.env"), filepath.Join(ws, "node_modules")
	for _, d := range []string{filepath.Join(host, "config"), filepath.Join(host, "node_modules"), ws, filepath.Join(root, "1")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(host, "config/.env"), "SECRET=1", 0o644)
	writeTestFile(t, filepath.Join(root, "0"), "", 0o644)
	bind := func(src, dst string) {
		t.Helper()
		if err := unix.Mount(src, dst, "", unix.MS_BIND, ""); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unix.Unmount(dst, unix.MNT_DETACH) })
	}
	bind(host, ws)
	// The mounts of stage 0.
	bind(filepath.Join(root, "0"), env)
	bind(filepath.Join(root, "1"), mods)
	log := &testWriter{}
	s := &vmBoot{log: newLogger(log), root: root, cfg: &guestproto.BootConfig{
		Shares: []guestproto.Share{{Tag: "m0", Path: "/home/me/app"}},
		Shadows: []guestproto.Shadow{
			{Index: 0, GuestPath: "/home/me/app/config/.env", File: true},
			{Index: 1, GuestPath: "/home/me/app/node_modules"},
			{Index: 2, GuestPath: "/opt/not-in-a-share"},
		},
	}}
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	defer unix.Close(p[0])
	k, err := s.shadowKeeper(p[0])
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	done := make(chan error, 1)
	go func() { done <- k.Run() }()
	for _, content := range []string{"SECRET=2", "SECRET=3"} {
		cmd := exec.Command("sh", "-ec", `umount -l "$1" "$2"; printf %s "$3" >"$4/.tmp"; mv "$4/.tmp" "$4/config/.env"`,
			"sh", env, mods, content, host)
		cmd.SysProcAttr = &syscall.SysProcAttr{Unshareflags: syscall.CLONE_NEWNS}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("replace the file: %v: %s", err, out)
		}
		if b, err := os.ReadFile(filepath.Join(host, "config/.env")); err != nil || string(b) != content && string(b) != "" {
			t.Fatalf("the file of the host = %q, %v", b, err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			b, err := os.ReadFile(env)
			if err == nil && len(b) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the sandbox still sees %q, %v\n%s", b, err, log.String())
			}
			time.Sleep(time.Millisecond)
		}
	}
	unix.Close(p[1])
	if err := <-done; err != nil {
		t.Error(err)
	}
	if !strings.Contains(log.String(), `"config/.env" was replaced on the host`) {
		t.Errorf("log:\n%s", log.String())
	}
	// With no shadow in a share, there is no keeper.
	s.cfg.Shadows = s.cfg.Shadows[2:]
	if k, err := s.shadowKeeper(-1); k != nil || err != nil {
		t.Errorf("a keeper for no path: %v, %v", k, err)
	}
}
