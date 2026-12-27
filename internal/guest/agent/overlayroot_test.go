//go:build linux

package agent

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// overlayRootEnv tells the child process of runOverlayRoot that it has its
// own mount namespace.
const overlayRootEnv = "SANDPIT_TEST_OVERLAY_ROOT"

// runOverlayRoot runs the test again in a child process with a new mount
// namespace, and with a new user namespace when the user is not root. It
// returns true in the child.
func runOverlayRoot(t *testing.T) bool {
	t.Helper()
	if os.Getenv(overlayRootEnv) == t.Name() {
		if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
			t.Skipf("make the mounts private: %v", err)
		}
		return true
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), overlayRootEnv+"="+t.Name())
	attr := &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS, Pdeathsig: syscall.SIGKILL}
	if os.Geteuid() != 0 {
		attr.Cloneflags |= syscall.CLONE_NEWUSER
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Geteuid(), Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getegid(), Size: 1}}
	}
	cmd.SysProcAttr = attr
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err != nil && !errors.As(err, &exit):
		t.Skipf("start the child in a new namespace: %v", err)
	case err != nil:
		t.Fatalf("the child failed: %v\n%s", err, out)
	case strings.Contains(string(out), "--- SKIP: "+t.Name()):
		t.Skipf("the child skipped:\n%s", out)
	}
	return false
}

// overlayRoot mounts a root folder as in a microVM: an overlay whose lower
// layer and upper layer are on two file systems. Files and folders of such
// an overlay have different device numbers. fill makes the lower layer, the
// disk of the image.
func overlayRoot(t *testing.T, fill func(image sysRoot)) sysRoot {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	image, disk, root := filepath.Join(d, "image"), filepath.Join(d, "disk"), filepath.Join(d, "root")
	mount := func(source, target, fstype, options string) {
		t.Helper()
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := unix.Mount(source, target, fstype, 0, options); err != nil {
			t.Skipf("mount %s with %q: %v", fstype, options, err)
		}
		t.Cleanup(func() { _ = unix.Unmount(target, unix.MNT_DETACH) })
	}
	mount("tmpfs", image, "tmpfs", "size=4m,mode=0755")
	mount("tmpfs", disk, "tmpfs", "size=4m,mode=0755")
	fill(sysRoot(image))
	upper, work := filepath.Join(disk, "upper"), filepath.Join(disk, "work")
	for _, p := range []string{upper, work} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	options := "lowerdir=" + image + ",upperdir=" + upper + ",workdir=" + work + ",xino=off"
	if os.Getuid() != 0 || !isInitialUserNS() {
		options += ",userxattr"
	}
	mount("overlay", root, "overlay", options)
	return sysRoot(root)
}

// isInitialUserNS tells if the process is in the first user namespace.
func isInitialUserNS() bool {
	data, err := os.ReadFile("/proc/self/uid_map")
	return err == nil && strings.Contains(string(data), "4294967295")
}

// A microVM on a host whose user does not have the UID of the agent user of
// the image: all files in the home folder get the new owner. A second boot
// with other IDs, as after a move to another host, changes them again.
func TestEnsureHomeOverlayRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the owner change needs root")
	}
	if !runOverlayRoot(t) {
		return
	}
	s := overlayRoot(t, func(image sysRoot) {
		writeTestFile(t, image.path("/etc/passwd"), "root:x:0:0:root:/root:/bin/sh\nagent:x:1000:1000::/home/agent:/bin/sh\n", 0o644)
		writeTestFile(t, image.path("/etc/group"), "root:x:0:\nagent:x:1000:\n", 0o644)
		writeTestFile(t, image.path("/home/agent/.bashrc"), "x", 0o644)
		writeTestFile(t, image.path("/home/agent/.config/tool/key"), "x", 0o600)
		writeTestFile(t, image.path("/home/agent/mounted"), "x", 0o644)
		err := filepath.WalkDir(image.path("/home/agent"), func(p string, _ os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return os.Lchown(p, 1000, 1000)
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	// A file of the host that is a mount in the home folder.
	host := filepath.Join(t.TempDir(), "host")
	writeTestFile(t, host, "x", 0o644)
	if err := os.Lchown(host, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(host, s.path("/home/agent/mounted"), "", unix.MS_BIND, ""); err != nil {
		t.Skipf("bind mount: %v", err)
	}
	defer unix.Unmount(s.path("/home/agent/mounted"), unix.MNT_DETACH)

	files := []string{"/home/agent", "/home/agent/.bashrc", "/home/agent/.config/tool", "/home/agent/.config/tool/key"}
	boot := func(uid, gid int) {
		t.Helper()
		spec := agentUserSpec{Name: "agent", UID: uid, GID: gid, Home: "/home/agent"}
		ch, err := s.ensureUser(spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ensureHome(spec, ch, newLogger(io.Discard)); err != nil {
			t.Fatal(err)
		}
		for _, p := range files {
			if u, g := testOwner(t, s.path(p)); u != uid || g != gid {
				t.Errorf("%s has the owner %d:%d, want %d:%d", p, u, g, uid, gid)
			}
		}
	}
	boot(501, 20)
	// The agent writes a private file on the first host.
	writeTestFile(t, s.path("/home/agent/.tool.json"), "x", 0o600)
	if err := os.Lchown(s.path("/home/agent/.tool.json"), 501, 20); err != nil {
		t.Fatal(err)
	}
	files = append(files, "/home/agent/.tool.json")
	boot(1000, 1000)
	boot(501, 20)
	if u, g := testOwner(t, host); u != 1000 || g != 1000 {
		t.Errorf("a mounted file of the host has the owner %d:%d now", u, g)
	}
}

// An image with a real /var/run folder: in a microVM, only /run is a tmpfs.
func TestCleanDockerStateOverlayRoot(t *testing.T) {
	if !runOverlayRoot(t) {
		return
	}
	s := overlayRoot(t, func(image sysRoot) {
		for _, p := range []string{"/run", "/var/run"} {
			if err := os.MkdirAll(image.path(p), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	})
	writeTestFile(t, s.path("/var/run/docker.pid"), "123", 0o644)
	log := &testWriter{}
	(&agent{sys: s, log: newLogger(log)}).cleanDockerState()
	if s.exists("/var/run/docker.pid") {
		t.Errorf("/var/run/docker.pid is still there: %s", log.String())
	}
}

func testOwner(t *testing.T, p string) (int, int) {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	return int(st.Uid), int(st.Gid)
}
