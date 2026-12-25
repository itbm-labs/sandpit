//go:build unix

package installer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// system is this computer, for the tests that change it.
type system struct {
	t *testing.T
	s *server
	// uid and gid are the user of the script.
	uid, gid uint32
	name     string
	home     string
}

// newSystem skips the test outside the containers of
// scripts/test-installer.sh. The user "user" of these containers can use
// sudo with no password.
func newSystem(t *testing.T, name string) *system {
	t.Helper()
	if os.Getenv("SANDPIT_INSTALLER_SYSTEM") != "1" {
		t.Skip("SANDPIT_INSTALLER_SYSTEM is not 1: this test installs and removes packages")
	}
	u, err := user.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := strconv.ParseUint(u.Uid, 10, 32)
	gid, _ := strconv.ParseUint(u.Gid, 10, 32)
	return &system{t: t, s: newServer(t), uid: uint32(uid), gid: uint32(gid), name: name, home: u.HomeDir}
}

// run runs the script with the real tools of the system.
func (y *system) run(code int, want []string, args ...string) string {
	y.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", append([]string{"-s", "--"}, args...)...)
	cmd.Dir = y.home
	cmd.Env = []string{"HOME=" + y.home, "USER=" + y.name, "SHELL=/bin/sh", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"FAKE_LOG=/dev/null", "SANDPIT_INSTALL_URL=" + y.s.URL + "/releases", "no_proxy=127.0.0.1", "NO_PROXY=127.0.0.1"}
	cmd.Stdin = strings.NewReader(script(y.t))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Credential: &syscall.Credential{Uid: y.uid, Gid: y.gid}}
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		y.t.Fatalf("run the script: %v\n%s", err, out)
	}
	y.t.Logf("install.sh %q as %s:\n%s", args, y.name, out)
	if got := cmd.ProcessState.ExitCode(); got != code {
		y.t.Fatalf("exit code %d, want %d", got, code)
	}
	for _, w := range want {
		if !strings.Contains(string(out), w) {
			y.t.Fatalf("the output has no %q", w)
		}
	}
	return string(out)
}

func (y *system) version(program, want string) {
	y.t.Helper()
	out, err := exec.Command(program, "--version").Output()
	if err != nil || !strings.HasPrefix(string(out), "sandpit version "+want+" ") {
		y.t.Fatalf("%s --version: %q, %v; want %s", program, out, err, want)
	}
}

// packages adds the packages of SANDPIT_INSTALLER_PACKAGES to the releases.
// scripts/test-installer.sh made them with nfpm.
func (y *system) packages(t *testing.T, versions ...string) {
	t.Helper()
	dir := os.Getenv("SANDPIT_INSTALLER_PACKAGES")
	for _, v := range versions {
		y.s.release(t, v)
		files, err := filepath.Glob(filepath.Join(dir, v, "sandpit*"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no packages of %s in %q: %v", v, dir, err)
		}
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			y.s.set(v, filepath.Base(f), data)
		}
		y.s.checksums(v)
	}
}

// manager returns the package manager for which a release has packages, or
// an empty string.
func manager() string {
	data, _ := os.ReadFile("/etc/os-release")
	for l := range strings.Lines(string(data)) {
		k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
		if k != "ID" && k != "ID_LIKE" {
			continue
		}
		for _, id := range strings.Fields(strings.Trim(v, `"'`)) {
			switch id {
			case "debian", "ubuntu":
				return "apt-get"
			case "fedora", "rhel", "centos":
				return "dnf"
			}
		}
	}
	return ""
}

// TestSystemPackage installs, updates, downgrades and removes a real
// package with the package manager of the system.
func TestSystemPackage(t *testing.T) {
	for _, name := range []string{"user", "root"} {
		t.Run(name, func(t *testing.T) {
			y := newSystem(t, name)
			m := manager()
			if m == "" {
				t.Skip("a release has no package for this system")
			}
			sudo := "sudo "
			if name == "root" {
				sudo = ""
			}
			y.packages(t, "0.1.0", "0.2.0-rc.1")
			y.s.latest = "0.1.0"
			y.run(0, []string{"Running: " + sudo + m + " install -y ", "Sandpit 0.1.0 is installed.", "  sandpit setup"})
			y.version("/usr/bin/sandpit", "0.1.0")
			y.run(0, []string{"Sandpit 0.1.0 is installed already (/usr/bin/sandpit)."})
			y.run(0, []string{"Sandpit 0.2.0-rc.1 is installed."}, "--version", "0.2.0-rc.1")
			y.version("/usr/bin/sandpit", "0.2.0-rc.1")
			y.run(0, []string{"It is newer than the latest release"})
			y.run(0, []string{"Sandpit 0.1.0 is installed."}, "--version", "0.1.0")
			y.version("/usr/bin/sandpit", "0.1.0")
			y.run(0, []string{"Would run: " + sudo + m + " remove -y sandpit"}, "--uninstall", "--dry-run")
			y.version("/usr/bin/sandpit", "0.1.0")
			y.run(0, []string{"The programs of Sandpit are removed."}, "--uninstall")
			if _, err := os.Lstat("/usr/bin/sandpit"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("/usr/bin/sandpit after the removal: %v", err)
			}
			y.run(1, []string{"there is no Sandpit in"}, "--uninstall")
		})
	}
}

// loader is the program loader of glibc.
func loader() string {
	if runtime.GOARCH == "arm64" {
		return "/lib/ld-linux-aarch64.so.1"
	}
	return "/lib64/ld-linux-x86-64.so.2"
}

// TestSystemTarball installs the tarball with the real tools of the system.
func TestSystemTarball(t *testing.T) {
	for _, name := range []string{"user", "root"} {
		t.Run(name, func(t *testing.T) {
			y := newSystem(t, name)
			y.s.release(t, "0.1.0")
			if _, err := os.Stat(loader()); errors.Is(err, os.ErrNotExist) {
				// A system with musl. The script stops. For the rest of the
				// test, the system gets a loader: the made-up programs are
				// scripts and do not use it.
				y.run(1, []string{"need the GNU C library (glibc)", "Build Sandpit from source"})
				if err := os.MkdirAll(filepath.Dir(loader()), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(loader(), nil, 0o755); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(loader()) })
			}
			prefix := filepath.Join(y.home, ".local")
			var args []string
			if name == "root" {
				prefix = "/usr/local"
			}
			if manager() != "" {
				args = []string{"--prefix", prefix}
			}
			y.run(0, []string{fmt.Sprintf("Sandpit 0.1.0 is installed in %s/lib/sandpit.", prefix)}, args...)
			y.version(prefix+"/bin/sandpit", "0.1.0")
			y.s.release(t, "0.2.0")
			y.run(0, []string{"Sandpit 0.2.0 is installed in"}, args...)
			y.version(prefix+"/bin/sandpit", "0.2.0")
			y.version(prefix+"/lib/sandpit.old/sandpit", "0.1.0")
			y.run(0, []string{"The programs of Sandpit are removed."}, append(args, "--uninstall")...)
			for _, f := range []string{"bin/sandpit", "bin/git-remote-sandpit", "lib/sandpit", "lib/sandpit.old"} {
				if _, err := os.Lstat(filepath.Join(prefix, f)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s after the removal: %v", f, err)
				}
			}
		})
	}
}
