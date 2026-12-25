package cover

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const nsEnv = "SANDPIT_COVER_TEST_NS"

// inNamespace runs the test t again in a new user and mount namespace. It
// returns true in the new process. In the first process, it gives the result
// of the other process and returns false.
func inNamespace(t *testing.T) bool {
	t.Helper()
	if os.Getenv(nsEnv) != "" {
		if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
			t.Fatal(err)
		}
		return true
	}
	cmd := exec.Command("/proc/self/exe", "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), nsEnv+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	out, err := cmd.CombinedOutput()
	if errors.Is(err, unix.EPERM) || errors.Is(err, unix.ENOSPC) {
		t.Skipf("cannot make a user namespace: %v", err)
	}
	switch {
	case err != nil:
		t.Errorf("%v\n%s", err, out)
	case strings.Contains(string(out), "--- SKIP"):
		t.Skipf("%s", out)
	default:
		t.Logf("%s", out)
	}
	return false
}

// fixture has a workspace, its shared mount, the mount of a second namespace
// (a slave of the shared mount) and the data of the shadows.
type fixture struct {
	t                 *testing.T
	ws, stage, gofer  string
	root              int
	envData, dirsData string
}

func newFixture(t *testing.T) *fixture {
	base := t.TempDir()
	f := &fixture{t: t, ws: filepath.Join(base, "ws"), stage: filepath.Join(base, "stage"), gofer: filepath.Join(base, "gofer"),
		envData: filepath.Join(base, "0"), dirsData: filepath.Join(base, "1")}
	for _, d := range []string{f.ws, f.stage, f.gofer, f.dirsData, filepath.Join(f.ws, "config"), filepath.Join(f.ws, "node_modules")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.write(f.envData, "")
	f.write(filepath.Join(f.dirsData, "guest"), "guest")
	f.write(filepath.Join(f.ws, "config/.env"), "SECRET=1")
	f.write(filepath.Join(f.ws, "node_modules/host"), "host")
	f.mount(f.ws, f.stage, unix.MS_BIND|unix.MS_REC)
	f.mount("", f.stage, unix.MS_SHARED|unix.MS_REC)
	f.mount(f.stage, f.gofer, unix.MS_BIND|unix.MS_REC)
	f.mount("", f.gofer, unix.MS_SLAVE|unix.MS_REC)
	root, err := unix.Open(f.stage, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.root = root
	t.Cleanup(func() {
		unix.Close(root)
		_ = unix.Unmount(f.gofer, unix.MNT_DETACH)
		_ = unix.Unmount(f.stage, unix.MNT_DETACH)
	})
	return f
}

func (f *fixture) mount(src, dst string, flags uintptr) {
	f.t.Helper()
	if err := unix.Mount(src, dst, "", flags, ""); err != nil {
		f.t.Fatalf("mount %s: %v", dst, err)
	}
}

func (f *fixture) write(p, s string) {
	f.t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// host runs a script in the workspace, as a program of the host. It runs in
// a mount namespace that does not have the shadows: in a namespace that has
// them, the kernel refuses to replace a mount point.
func (f *fixture) host(script string) {
	f.t.Helper()
	cmd := exec.Command("sh", "-ec", `umount -l "$1" "$2"; `+script, "sh", f.gofer, f.stage)
	cmd.Dir = f.ws
	cmd.SysProcAttr = &syscall.SysProcAttr{Unshareflags: syscall.CLONE_NEWNS}
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("%s: %v: %s", script, err, out)
	}
}

func (f *fixture) cover(item Item, src string) *Cover {
	f.t.Helper()
	c, err := New(f.root, item, src)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(c.Close)
	return c
}

// read returns the content of a file of the workspace in the second
// namespace, or "none".
func (f *fixture) read(rel string) string {
	b, err := os.ReadFile(filepath.Join(f.gofer, rel))
	if errors.Is(err, os.ErrNotExist) {
		return "none"
	}
	if err != nil {
		return err.Error()
	}
	return string(b)
}

func (f *fixture) want(rel, want string) {
	f.t.Helper()
	if got := f.read(rel); got != want {
		f.t.Errorf("%s = %q, want %q", rel, got, want)
	}
}

func ensure(t *testing.T, c *Cover, want State) {
	t.Helper()
	for _, reval := range []bool{false, true} {
		got, err := c.Ensure(reval, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("Ensure(%v) = %d, want %d", reval, got, want)
		}
		if want == Mounted {
			want = Kept
		}
	}
}

func TestCoverEnsure(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	f := newFixture(t)
	f.want("config/.env", "SECRET=1")
	env := f.cover(Item{Path: "config/.env", File: true}, f.envData)
	mods := f.cover(Item{Path: "node_modules"}, f.dirsData)
	ensure(t, env, Mounted)
	ensure(t, mods, Mounted)
	f.want("config/.env", "")
	f.want("node_modules/host", "none")
	f.want("node_modules/guest", "guest")

	// The sandbox writes to its own file, not to the file of the host.
	f.write(filepath.Join(f.gofer, "config/.env"), "OWN=1")
	if b, _ := os.ReadFile(filepath.Join(f.ws, "config/.env")); string(b) != "SECRET=1" {
		t.Errorf("the file of the host = %q", b)
	}

	// A host program replaces the file and the folder.
	f.host("echo -n SECRET=2 >.tmp; mv .tmp config/.env; rm -rf node_modules; mkdir node_modules; echo -n new >node_modules/host")
	f.want("config/.env", "SECRET=2") // This is the reason for the package.
	ensure(t, env, Mounted)
	ensure(t, mods, Mounted)
	f.want("config/.env", "OWN=1")
	f.want("node_modules/host", "none")
	f.want("node_modules/guest", "guest")

	// The host replaces the parent folder.
	f.host("mv config old; mkdir config; echo -n SECRET=3 >config/.env")
	ensure(t, env, Mounted)
	f.want("config/.env", "OWN=1")

	// The host deletes the file: the Cover makes nothing.
	f.host("rm config/.env")
	ensure(t, env, Missing)
	f.want("config/.env", "none")
	if _, err := os.Lstat(filepath.Join(f.ws, "config/.env")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Ensure made a file on the host: %v", err)
	}
	f.host("rm -rf config")
	ensure(t, env, Missing)
	f.host("mkdir config; echo -n SECRET=4 >config/.env")
	ensure(t, env, Mounted)
	f.want("config/.env", "OWN=1")
}

func TestCoverOtherType(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	f := newFixture(t)
	env := f.cover(Item{Path: "config/.env", File: true}, f.envData)
	mods := f.cover(Item{Path: "node_modules"}, f.dirsData)

	f.host("rm config/.env; mkdir config/.env; rm -rf node_modules; echo x >node_modules")
	if st, err := env.Ensure(false, nil); err == nil || !strings.Contains(err.Error(), "a folder is there now") {
		t.Errorf("file shadow on a folder: %d, %v", st, err)
	}
	if st, err := mods.Ensure(false, nil); err == nil || !strings.Contains(err.Error(), "no folder is there now") {
		t.Errorf("folder shadow on a file: %d, %v", st, err)
	}

	// A symbolic link in place of a folder of the path is not followed: the
	// mount would go to another path.
	f.host("rm -rf config; mkdir real; echo -n SECRET=5 >real/.env; ln -s real config")
	if st, err := env.Ensure(false, nil); err == nil || !strings.Contains(err.Error(), "config is not a folder now") {
		t.Errorf("a link in the path: %d, %v", st, err)
	}
	f.want("real/.env", "SECRET=5")

	// A symbolic link in place of the file: the mount goes over the link.
	f.host("rm config; mkdir config; ln -s ../real/.env config/.env")
	f.want("config/.env", "SECRET=5")
	ensure(t, env, Mounted)
	f.want("config/.env", "")
	f.want("real/.env", "SECRET=5")
}

func TestNewRefuses(t *testing.T) {
	for _, p := range []string{"", ".", "..", "../x", "/x", "a/../b", "a//b", "a/", "./a", "a\x00b", strings.Repeat("a/", maxParts) + "a"} {
		if c, err := New(-1, Item{Path: p}, "/"); err == nil {
			c.Close()
			t.Errorf("New(%q) gave no error", p)
		}
	}
	if !inNamespace(t) {
		return
	}
	f := newFixture(t)
	for _, c := range []struct {
		item Item
		src  string
	}{
		{Item{Path: "x", File: true}, f.dirsData},
		{Item{Path: "x"}, f.envData},
		{Item{Path: "x"}, filepath.Join(f.ws, "none")},
	} {
		if c, err := New(f.root, c.item, c.src); err == nil {
			c.Close()
			t.Errorf("New(%+v) gave no error", c)
		}
	}
}

func TestKeeper(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	for _, o := range []Options{
		{Watch: true},
		{Poll: 20 * time.Millisecond, Revalidate: true},
		// The change of the mount tree wakes the keeper.
		{},
	} {
		t.Run(fmt.Sprintf("watch=%v poll=%v", o.Watch, o.Poll), func(t *testing.T) {
			f := newFixture(t)
			covers := []*Cover{
				f.cover(Item{Path: "config/.env", File: true}, f.envData),
				f.cover(Item{Path: "node_modules"}, f.dirsData),
			}
			var p [2]int
			if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
				t.Fatal(err)
			}
			defer unix.Close(p[0])
			o.Stop, o.Log = p[0], t.Logf
			k, err := NewKeeper(covers, o)
			if err != nil {
				t.Fatal(err)
			}
			defer k.Close()
			if err := k.Look(); err != nil {
				t.Fatal(err)
			}
			f.want("config/.env", "")
			done := make(chan error, 1)
			go func() { done <- k.Run() }()

			hidden := func(what string) {
				t.Helper()
				deadline := time.Now().Add(10 * time.Second)
				for f.read("config/.env") != "" || f.read("node_modules/guest") != "guest" {
					if time.Now().After(deadline) {
						t.Fatalf("%s: the file is still visible: %q, %q", what, f.read("config/.env"), f.read("node_modules/guest"))
					}
					time.Sleep(time.Millisecond)
				}
			}
			for i := range 5 {
				f.host(fmt.Sprintf("echo -n SECRET=%d >.tmp; mv .tmp config/.env", i))
				hidden("a new file")
			}
			if o.Watch || o.Poll > 0 {
				// The path is not there for some time, so there is no mount
				// that the kernel removes when it comes back.
				f.host("rm -rf node_modules; mkdir node_modules")
				hidden("a new folder")
				f.host("rm -rf config")
				time.Sleep(50 * time.Millisecond)
				f.host("mkdir config; echo -n SECRET >config/.env")
				hidden("a new parent folder")
			}

			unix.Close(p[1])
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the keeper did not stop")
			}
		})
	}
}

// TestKeeperErrorOnce checks that an error that stays gives one log line.
func TestKeeperErrorOnce(t *testing.T) {
	if !inNamespace(t) {
		return
	}
	f := newFixture(t)
	f.host("rm config/.env; mkdir config/.env")
	var lines []string
	k, err := NewKeeper([]*Cover{f.cover(Item{Path: "config/.env", File: true}, f.envData)}, Options{Stop: -1,
		Log: func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }})
	if err != nil {
		t.Fatal(err)
	}
	defer k.Close()
	for range 3 {
		if err := k.Look(); err == nil {
			t.Error("no error")
		}
	}
	if len(lines) != 1 {
		t.Errorf("log = %q", lines)
	}
}
