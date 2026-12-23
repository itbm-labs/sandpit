package gvisor

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// fakeScopes returns user scopes on fake cgroup and proc folders, as user
// 1000 with a working user manager.
func fakeScopes(t *testing.T) *userScopes {
	t.Helper()
	base := t.TempDir()
	s := &userScopes{
		uid:        1000,
		cgroupRoot: filepath.Join(base, "cgroup"),
		procRoot:   filepath.Join(base, "proc"),
		isCgroup2:  func(string) bool { return true },
		lookPath:   func(string) (string, error) { return "/usr/bin/busctl", nil },
		getenv: func(k string) string {
			if k == "DBUS_SESSION_BUS_ADDRESS" {
				return "unix:path=/run/user/1000/bus"
			}
			return ""
		},
		run: func(context.Context, string, ...string) ([]byte, error) { return nil, nil },
	}
	mustWrite(t, filepath.Join(s.managerCgroup(), "cgroup.controllers"), "cpuset cpu io memory pids\n")
	writeCgroup(t, s, os.Getpid(), s.managerPath()+"/app.slice/sandpitd.service")
	return s
}

func mustWrite(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeCgroup(t *testing.T, s *userScopes, pid int, cg string) {
	t.Helper()
	mustWrite(t, filepath.Join(s.procRoot, strconv.Itoa(pid), "cgroup"), "0::"+cg+"\n")
}

func TestScopeArgs(t *testing.T) {
	got := scopeArgs(testID, 4242, backend.Resources{CPUs: 2, MemoryBytes: 4 << 30})
	want := []string{
		"--user", "--quiet", "call",
		"org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager",
		"StartTransientUnit", "ssa(sv)a(sa(sv))", "sandpit-" + testID + "-4242.scope", "fail",
		"6",
		"Description", "s", "Sandpit sandbox " + testID,
		"PIDs", "au", "1", "4242",
		"CollectMode", "s", "inactive-or-failed",
		"TasksMax", "t", strconv.Itoa(vmmconf.PidsLimit),
		"MemoryMax", "t", strconv.FormatInt(4<<30, 10),
		"CPUQuotaPerSecUSec", "t", "2000000",
		"0",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("args\n got %q\nwant %q", got, want)
	}
	// No CPU or memory limit: only the process limit.
	got = scopeArgs(testID, 1, backend.Resources{})
	if got[10] != "4" || slices.Contains(got, "MemoryMax") || slices.Contains(got, "CPUQuotaPerSecUSec") {
		t.Fatalf("args with no limits %q", got)
	}
}

func TestScopesAvailable(t *testing.T) {
	ok := fakeScopes(t)
	if got, reason := ok.available(); !got {
		t.Fatalf("available: %s", reason)
	}
	tests := []struct {
		name   string
		change func(s *userScopes)
		want   string
	}{
		{"cgroup v1", func(s *userScopes) { s.isCgroup2 = func(string) bool { return false } }, "no cgroup v2"},
		{"no busctl", func(s *userScopes) {
			s.lookPath = func(string) (string, error) { return "", errors.New("not found") }
		}, "busctl"},
		{"no bus", func(s *userScopes) { s.getenv = func(string) string { return "" } }, "D-Bus user bus"},
		{"not under the user manager", func(s *userScopes) {
			writeCgroup(t, s, os.Getpid(), "/user.slice/user-1000.slice/session-3.scope")
		}, "does not run under the systemd user manager"},
		{"no manager cgroup", func(s *userScopes) { s.uid = 1001; writeCgroup(t, s, os.Getpid(), s.managerPath()) }, "has no cgroup"},
		{"no memory controller", func(s *userScopes) {
			mustWrite(t, filepath.Join(s.managerCgroup(), "cgroup.controllers"), "cpu pids\n")
		}, "memory"},
		{"no systemd on the bus", func(s *userScopes) {
			s.run = func(_ context.Context, _ string, args ...string) ([]byte, error) {
				if slices.Contains(args, "org.freedesktop.DBus.Peer") {
					return nil, errors.New("The name org.freedesktop.systemd1 was not provided by any .service files")
				}
				return nil, nil
			}
		}, "does not answer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := fakeScopes(t)
			tt.change(s)
			got, reason := s.available()
			if got || !strings.Contains(reason, tt.want) {
				t.Fatalf("available = %v, %q; want false with %q", got, reason, tt.want)
			}
		})
	}

	// XDG_RUNTIME_DIR with a bus socket is a user bus too.
	s := fakeScopes(t)
	dir := t.TempDir()
	s.getenv = func(k string) string {
		if k == "XDG_RUNTIME_DIR" {
			return dir
		}
		return ""
	}
	if s.hasUserBus() {
		t.Fatal("a folder with no bus socket has a user bus")
	}
	l := listenUnix(t, filepath.Join(dir, "bus"))
	defer l.Close()
	if !s.hasUserBus() {
		t.Fatal("no user bus with a bus socket")
	}
}

func TestScopePlace(t *testing.T) {
	s := fakeScopes(t)
	const pid = 4242
	writeCgroup(t, s, pid, s.managerPath()+"/app.slice/sandpitd.service")
	scope := s.managerPath() + "/sandpit-" + testID + "-4242.scope"
	var calls [][]string
	s.run = func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		// The user manager moves the process a short time later.
		go func() {
			time.Sleep(30 * time.Millisecond)
			writeCgroup(t, s, pid, scope)
		}()
		return nil, nil
	}
	r := backend.Resources{CPUs: 1, MemoryBytes: 1 << 30}
	cg, err := s.place(context.Background(), testID, pid, r)
	if err != nil || cg != scope {
		t.Fatalf("place = %q, %v", cg, err)
	}
	if len(calls) != 1 || calls[0][0] != "busctl" || !slices.Equal(calls[0][1:], scopeArgs(testID, pid, r)) {
		t.Fatalf("calls %q", calls)
	}

	// busctl fails.
	s.run = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("exit status 1: Access denied")
	}
	if _, err := s.place(context.Background(), testID, pid, r); err == nil || !strings.Contains(err.Error(), "Access denied") {
		t.Fatalf("place with a busctl error: %v", err)
	}

	// The process never moves.
	old := scopeTimeout
	scopeTimeout = 100 * time.Millisecond
	defer func() { scopeTimeout = old }()
	writeCgroup(t, s, pid, s.managerPath()+"/app.slice/sandpitd.service")
	s.run = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }
	if _, err := s.place(context.Background(), testID, pid, r); err == nil || !strings.Contains(err.Error(), "is not in the scope") {
		t.Fatalf("place with no move: %v", err)
	}

	// The process is gone.
	if _, err := s.place(context.Background(), testID, 99999999, r); err == nil {
		t.Fatal("place of a missing process succeeded")
	}
}

func TestScopeVerify(t *testing.T) {
	s := fakeScopes(t)
	cg := s.managerPath() + "/sandpit-x.scope"
	dir := filepath.Join(s.cgroupRoot, cg)
	r := backend.Resources{CPUs: 2, MemoryBytes: 1<<30 + 100}
	page := int64(os.Getpagesize())
	set := func(mem, cpu, pids string) {
		mustWrite(t, filepath.Join(dir, "memory.max"), mem+"\n")
		mustWrite(t, filepath.Join(dir, "cpu.max"), cpu+"\n")
		mustWrite(t, filepath.Join(dir, "pids.max"), pids+"\n")
	}
	pids := strconv.Itoa(vmmconf.PidsLimit)
	// The kernel rounds the memory limit down to a page.
	set(strconv.FormatInt((r.MemoryBytes/page)*page, 10), "200000 100000", pids)
	if err := s.verify(cg, r); err != nil {
		t.Fatalf("verify: %v", err)
	}
	tests := []struct {
		mem, cpu, pids string
		want           string
	}{
		{"max", "200000 100000", pids, "memory"},
		{strconv.FormatInt(r.MemoryBytes, 10), "max 100000", pids, "cpu"},
		{strconv.FormatInt(r.MemoryBytes, 10), "100000 100000", pids, "cpu"},
		{strconv.FormatInt(r.MemoryBytes, 10), "200000 100000", "max", "pids"},
	}
	for _, tt := range tests {
		set(tt.mem, tt.cpu, tt.pids)
		err := s.verify(cg, r)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("verify(%q, %q, %q) = %v; want an error with %q", tt.mem, tt.cpu, tt.pids, err, tt.want)
		}
	}
	// With no CPU or memory limit, only the process limit counts.
	set("max", "max 100000", pids)
	if err := s.verify(cg, backend.Resources{}); err != nil {
		t.Fatalf("verify with no limits: %v", err)
	}
	// A path with ".." stays in the cgroup root.
	if err := s.verify("/../../etc", backend.Resources{}); err == nil {
		t.Fatal("verify out of the cgroup root succeeded")
	}
}

func TestLimitsPlacer(t *testing.T) {
	d := testDriver(t)
	spec := &backend.Spec{ID: testID, Resources: backend.Resources{CPUs: 1}}

	// Not available: no function, and the helper starts with no limits.
	d.scopes = fakeScopes(t)
	d.scopes.isCgroup2 = func(string) bool { return false }
	applied := true
	if f := d.limitsPlacer(context.Background(), spec, &applied); f != nil || applied {
		t.Fatalf("a placer with no cgroup v2 (applied %v)", applied)
	}

	// A failure to make the scope does not stop the helper, and the result
	// says that the limits do not apply.
	d.scopes = fakeScopes(t)
	d.scopes.run = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if slices.Contains(args, "StartTransientUnit") {
			return nil, errors.New("no")
		}
		return nil, nil
	}
	applied = true
	f := d.limitsPlacer(context.Background(), spec, &applied)
	if f == nil {
		t.Fatal("no placer")
	}
	if err := f(4242); err != nil || applied {
		t.Fatalf("placer = %v, applied %v; want no error and not applied", err, applied)
	}

	// A scope that the kernel does not limit: not applied either.
	d.scopes = fakeScopes(t)
	cg := d.scopes.managerPath() + "/" + scopeName(testID, 4242)
	writeCgroup(t, d.scopes, 4242, cg)
	mustWrite(t, filepath.Join(d.scopes.cgroupRoot, cg, "cpu.max"), "max 100000\n")
	mustWrite(t, filepath.Join(d.scopes.cgroupRoot, cg, "pids.max"), strconv.Itoa(vmmconf.PidsLimit)+"\n")
	applied = true
	if err := d.limitsPlacer(context.Background(), spec, &applied)(4242); err != nil || applied {
		t.Fatalf("placer with cpu.max max = %v, applied %v", err, applied)
	}
	// The limits apply.
	mustWrite(t, filepath.Join(d.scopes.cgroupRoot, cg, "cpu.max"), "100000 100000\n")
	if err := d.limitsPlacer(context.Background(), spec, &applied)(4242); err != nil || !applied {
		t.Fatalf("placer with the limits = %v, applied %v", err, applied)
	}
}

func listenUnix(t *testing.T, path string) net.Listener {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestLaunchBeforeRelease(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	var got int
	_, err = launch(sleep, launchOptions{args: []string{"30"}, beforeRelease: func(pid int) error {
		got = pid
		return errors.New("no scope")
	}})
	if err == nil || err.Error() != "no scope" {
		t.Fatalf("launch error %v", err)
	}
	// launch killed and reaped the child.
	if got == 0 || syscall.Kill(got, 0) == nil {
		t.Fatalf("child %d still runs", got)
	}

	cmd, err := launch(sleep, launchOptions{args: []string{"30"}, beforeRelease: func(pid int) error {
		got = pid
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if got != cmd.Process.Pid {
		t.Fatalf("beforeRelease got pid %d, want %d", got, cmd.Process.Pid)
	}
}
