package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/paths"
)

// fullDiskEnv is the folder of TestFullDiskHelper.
const fullDiskEnv = "SANDPIT_TEST_FULL_DISK"

// The daemon starts with a full disk, so that the user can remove sandboxes
// and templates with it. The test runs in a new mount namespace, with all
// folders of the daemon in one small file system.
func TestStartWithFullDisk(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestFullDiskHelper$", "-test.v")
	cmd.Env = append(os.Environ(), fullDiskEnv+"="+t.TempDir())
	attr := &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS, Pdeathsig: syscall.SIGKILL}
	if os.Geteuid() != 0 {
		attr.Cloneflags |= syscall.CLONE_NEWUSER
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}
	}
	cmd.SysProcAttr = attr
	out, err := cmd.CombinedOutput()
	switch {
	case errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSPC) || strings.Contains(string(out), "--- SKIP"):
		t.Skipf("this host cannot make a small file system for the test: %v\n%s", err, out)
	case err != nil:
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)
}

func TestFullDiskHelper(t *testing.T) {
	dir := os.Getenv(fullDiskEnv)
	if dir == "" {
		t.Skip("TestStartWithFullDisk runs this test")
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Skipf("make the mounts private: %v", err)
	}
	if err := unix.Mount("tmpfs", dir, "tmpfs", 0, "size=1m,mode=0700"); err != nil {
		t.Skipf("mount a small file system: %v", err)
	}
	useFileSecrets(t)
	p := paths.Paths{
		ConfigDir: filepath.Join(dir, "c"), DataDir: filepath.Join(dir, "d"),
		StateDir: filepath.Join(dir, "s"), RuntimeDir: filepath.Join(dir, "r"),
	}
	get := func(path string) string {
		t.Helper()
		resp, err := unixClient(p.Socket()).Get("http://sandpitd" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d %s %v", path, resp.StatusCode, b, err)
		}
		return string(b)
	}

	if err := startDaemon(t, p)(); err != nil {
		t.Fatalf("the first daemon: %v", err)
	}
	fillDisk(t, dir)
	stop := startDaemon(t, p)
	for _, path := range []string{"/v1/sandboxes", "/v1/templates", "/v1/system/df", "/v1/system/info"} {
		get(path)
	}
	if err := stop(); err != nil {
		t.Errorf("the daemon with the full disk: %v", err)
	}
	// A new install cannot make its files. The error tells the cause.
	n := paths.Paths{
		ConfigDir: filepath.Join(dir, "c2"), DataDir: filepath.Join(dir, "d2"),
		StateDir: filepath.Join(dir, "s2"), RuntimeDir: filepath.Join(dir, "r2"),
	}
	fillDisk(t, dir)
	if err := Run(context.Background(), Options{Paths: n}); err == nil || !strings.HasPrefix(err.Error(), diskspace.Message) {
		t.Errorf("the first start of a daemon with a full disk: %v", err)
	}
	if free := freeBlocks(t, dir); free > 4 {
		t.Errorf("the disk was not full in the test: %d free blocks", free)
	}

	// With free space, all files are there again.
	if err := os.Remove(filepath.Join(dir, "fill")); err != nil {
		t.Fatal(err)
	}
	if err := startDaemon(t, p)(); err != nil {
		t.Fatalf("the daemon after the clean-up: %v", err)
	}
}

// fillDisk uses all the free space of the file system of dir.
func fillDisk(t *testing.T, dir string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, "fill"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4096)
	for {
		if _, err := f.Write(buf); err != nil {
			if !errors.Is(err, syscall.ENOSPC) {
				t.Fatal(err)
			}
			return
		}
	}
}

func freeBlocks(t *testing.T, dir string) uint64 {
	t.Helper()
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		t.Fatal(fmt.Errorf("statfs: %w", err))
	}
	return st.Bfree
}
