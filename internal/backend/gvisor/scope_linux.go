package gvisor

// Resource limits of rootless sandboxes.
//
// With no root, runsc cannot make cgroups, so it applies no CPU, memory or
// process limits. The systemd user manager can: systemd gives it a cgroup v2
// subtree for the user. For each rootless sandbox, the driver asks the user
// manager for a transient scope unit with the limits, as rootless Podman
// does, and moves the helper into the scope before the helper starts. The
// helper, runsc and all guest processes stay in the scope, so the kernel
// applies the limits to the whole sandbox. The scope is not part of the
// daemon unit, so a sandbox keeps its limits when the daemon restarts.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Variables, so that tests can change them.
var (
	scopeTimeout      = 10 * time.Second
	scopePollInterval = 20 * time.Millisecond
	procRoot          = "/proc"
)

// cpuPeriodUSec is the CPU quota period: a quota of one CPU is
// 1 000 000 microseconds of CPU time in each second.
const cpuPeriodUSec = 1_000_000

// userScopes makes the transient scope units of rootless sandboxes with
// busctl, the D-Bus tool of systemd.
type userScopes struct {
	uid        int
	cgroupRoot string
	procRoot   string
	isCgroup2  func(path string) bool
	lookPath   func(string) (string, error)
	getenv     func(string) string
	run        func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func newUserScopes() *userScopes {
	return &userScopes{
		uid:        os.Getuid(),
		cgroupRoot: cgroupRoot,
		procRoot:   procRoot,
		isCgroup2:  isCgroup2,
		lookPath:   exec.LookPath,
		getenv:     os.Getenv,
		run:        runCommand,
	}
}

func isCgroup2(path string) bool {
	var st unix.Statfs_t
	return unix.Statfs(path, &st) == nil && st.Type == unix.CGROUP2_SUPER_MAGIC
}

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = os.Environ()
	var stderr bytes.Buffer
	cmd.Stderr = &limitedBuffer{buf: &stderr, max: 4 << 10}
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return out, fmt.Errorf("%w: %s", err, msg)
		}
		return out, err
	}
	return out, nil
}

// managerPath is the cgroup path of the systemd user manager.
func (s *userScopes) managerPath() string {
	u := strconv.Itoa(s.uid)
	return "/user.slice/user-" + u + ".slice/user@" + u + ".service"
}

// managerCgroup is the cgroup folder of the systemd user manager.
func (s *userScopes) managerCgroup() string {
	return filepath.Join(s.cgroupRoot, s.managerPath())
}

// available tells if the driver can apply limits with user scopes. If not,
// the reason tells the user what to do.
func (s *userScopes) available() (bool, string) {
	if !s.isCgroup2(s.cgroupRoot) {
		return false, "the host has no cgroup v2 file system at " + s.cgroupRoot + " (cgroup v1 cannot give limits to a rootless sandbox)"
	}
	if _, err := s.lookPath("busctl"); err != nil {
		return false, "busctl of systemd is not installed"
	}
	if !s.hasUserBus() {
		return false, "the daemon cannot find the D-Bus user bus of the systemd user manager; start the daemon with \"systemctl --user start sandpitd\" (on Debian and Ubuntu, install the dbus-user-session package)"
	}
	self, err := s.cgroupOf(os.Getpid())
	if err != nil {
		return false, "the daemon cannot read its cgroup: " + err.Error()
	}
	if !strings.HasPrefix(self+"/", s.managerPath()+"/") {
		return false, "the daemon does not run under the systemd user manager (its cgroup is " + self + "); start it with \"systemctl --user start sandpitd\""
	}
	data, err := os.ReadFile(filepath.Join(s.managerCgroup(), "cgroup.controllers"))
	if err != nil {
		return false, "the systemd user manager has no cgroup at " + s.managerCgroup()
	}
	have := strings.Fields(string(data))
	var missing []string
	for _, c := range []string{"cpu", "memory", "pids"} {
		if !slices.Contains(have, c) {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		return false, "systemd does not delegate the " + strings.Join(missing, ", ") + " cgroup controllers to the user manager; see docs/troubleshooting.md"
	}
	// A user bus can be a session bus with no systemd on it, for example
	// one of dbus-launch.
	if err := s.pingManager(); err != nil {
		return false, "the systemd user manager does not answer on the D-Bus user bus (" + err.Error() + "); start the daemon with \"systemctl --user start sandpitd\""
	}
	return true, ""
}

// pingManager checks that the systemd user manager answers on the user bus.
func (s *userScopes) pingManager() error {
	ctx, cancel := context.WithTimeout(context.Background(), scopeTimeout)
	defer cancel()
	_, err := s.run(ctx, "busctl", "--user", "--quiet", "call",
		"org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.DBus.Peer", "Ping")
	return err
}

func (s *userScopes) hasUserBus() bool {
	if a := s.getenv("DBUS_SESSION_BUS_ADDRESS"); a != "" {
		return true
	}
	dir := s.getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		return false
	}
	fi, err := os.Stat(filepath.Join(dir, "bus"))
	return err == nil && fi.Mode()&os.ModeSocket != 0
}

// scopeName is the unit name of the scope of one helper process. The PID
// makes the name unique, because the user manager can keep the scope of a
// stopped helper for a short time.
func scopeName(id string, pid int) string {
	return "sandpit-" + id + "-" + strconv.Itoa(pid) + ".scope"
}

// scopeArgs are the busctl arguments that make the scope of pid.
func scopeArgs(id string, pid int, r backend.Resources) []string {
	props := [][]string{
		{"Description", "s", "Sandpit sandbox " + id},
		{"PIDs", "au", "1", strconv.Itoa(pid)},
		{"CollectMode", "s", "inactive-or-failed"},
		{"TasksMax", "t", strconv.Itoa(vmmconf.PidsLimit)},
	}
	if r.MemoryBytes > 0 {
		props = append(props, []string{"MemoryMax", "t", strconv.FormatInt(r.MemoryBytes, 10)})
	}
	if r.CPUs > 0 {
		props = append(props, []string{"CPUQuotaPerSecUSec", "t", strconv.FormatInt(int64(r.CPUs)*cpuPeriodUSec, 10)})
	}
	args := []string{
		"--user", "--quiet", "call",
		"org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager",
		"StartTransientUnit", "ssa(sv)a(sa(sv))", scopeName(id, pid), "fail",
		strconv.Itoa(len(props)),
	}
	for _, p := range props {
		args = append(args, p...)
	}
	return append(args, "0")
}

// place moves pid into a new scope with the limits r, and waits until the
// kernel shows the process in the scope. It returns the cgroup path of the
// scope, relative to the cgroup root.
func (s *userScopes) place(ctx context.Context, id string, pid int, r backend.Resources) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, scopeTimeout)
	defer cancel()
	if _, err := s.run(ctx, "busctl", scopeArgs(id, pid, r)...); err != nil {
		return "", fmt.Errorf("make the systemd scope: %w", err)
	}
	want := "/" + scopeName(id, pid)
	tick := time.NewTicker(scopePollInterval)
	defer tick.Stop()
	for {
		cg, err := s.cgroupOf(pid)
		if err != nil {
			return "", err
		}
		if strings.HasSuffix(cg, want) {
			return cg, nil
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("the helper is not in the scope %s after %s (its cgroup is %s)", scopeName(id, pid), scopeTimeout, cg)
		case <-tick.C:
		}
	}
}

// cgroupOf returns the cgroup v2 path of pid.
func (s *userScopes) cgroupOf(pid int) (string, error) {
	f, err := os.Open(filepath.Join(s.procRoot, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if p, ok := strings.CutPrefix(sc.Text(), "0::"); ok {
			return p, nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("process %d has no cgroup v2 path", pid)
}

// verify reads the limit files of the scope at cgroup path cg. It returns
// an error that names each limit that the kernel does not apply.
func (s *userScopes) verify(cg string, r backend.Resources) error {
	dir := filepath.Join(s.cgroupRoot, filepath.Clean("/"+cg))
	var bad []string
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	if r.MemoryBytes > 0 {
		// The kernel rounds memory.max down to a whole page.
		got, err := strconv.ParseInt(read("memory.max"), 10, 64)
		if err != nil || got > r.MemoryBytes || got < r.MemoryBytes-int64(os.Getpagesize()) {
			bad = append(bad, "memory")
		}
	}
	if r.CPUs > 0 {
		f := strings.Fields(read("cpu.max"))
		if len(f) != 2 || f[0] == "max" {
			bad = append(bad, "cpu")
		} else {
			quota, qerr := strconv.ParseInt(f[0], 10, 64)
			period, perr := strconv.ParseInt(f[1], 10, 64)
			if qerr != nil || perr != nil || period <= 0 || quota != int64(r.CPUs)*period {
				bad = append(bad, "cpu")
			}
		}
	}
	if read("pids.max") != strconv.Itoa(vmmconf.PidsLimit) {
		bad = append(bad, "pids")
	}
	if len(bad) > 0 {
		return errors.New("the kernel does not apply the " + strings.Join(bad, ", ") + " limits of the scope " + cg)
	}
	return nil
}
