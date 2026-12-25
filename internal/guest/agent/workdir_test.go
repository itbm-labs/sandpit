//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestEnsureDir(t *testing.T) {
	root := t.TempDir()
	s := sysRoot(root)
	if err := os.Mkdir(s.path("/home"), 0o700); err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Getuid(), os.Getgid()
	n, err := s.ensureDir("/home/agent/workspace", uid, gid)
	if err != nil || n != 2 {
		t.Fatalf("ensureDir = %d, %v; want 2 new folders", n, err)
	}
	for _, p := range []string{"/home/agent", "/home/agent/workspace"} {
		fi, err := os.Stat(s.path(p))
		if err != nil || !fi.IsDir() {
			t.Fatalf("%s: %v", p, err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		if int(st.Uid) != uid || int(st.Gid) != gid {
			t.Errorf("%s belongs to %d:%d, want %d:%d", p, st.Uid, st.Gid, uid, gid)
		}
	}
	// A folder that exists does not change.
	if fi, _ := os.Stat(s.path("/home")); fi.Mode().Perm() != 0o700 {
		t.Errorf("the mode of /home changed to %v", fi.Mode().Perm())
	}
	if n, err := s.ensureDir("/home/agent/workspace/", uid, gid); err != nil || n != 0 {
		t.Errorf("second ensureDir = %d, %v; want 0, nil", n, err)
	}
	writeTestFile(t, s.path("/etc/file"), "x", 0o644)
	if _, err := s.ensureDir("/etc/file/sub", uid, gid); err == nil {
		t.Error("ensureDir below a file worked")
	}
	if _, err := s.ensureDir("relative/path", uid, gid); err == nil {
		t.Error("ensureDir of a relative path worked")
	}
}

func TestBootMakesWorkdir(t *testing.T) {
	g := startGuest(t, guestproto.Config{Workdir: "/home/agent/workspace"}, nil)
	// A call waits until the boot steps before Docker are done.
	g.call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID})
	fi, err := os.Stat(filepath.Join(g.root, "home", "agent", "workspace"))
	if err != nil || !fi.IsDir() {
		t.Fatalf("the working folder was not made: %v\nagent log:\n%s", err, g.log.String())
	}
	_, uid, _ := agentUserForTest()
	if st := fi.Sys().(*syscall.Stat_t); int(st.Uid) != uid {
		t.Errorf("the working folder belongs to UID %d, want %d", st.Uid, uid)
	}
}

// TestStartDirMade checks that the boot makes the start folder only when
// the daemon asks for it.
func TestStartDirMade(t *testing.T) {
	for _, makes := range []bool{true, false} {
		g := startGuest(t, guestproto.Config{Workdir: "/home/agent/workspace", StartDir: "/srv/tools", MakeStartDir: makes}, nil)
		g.call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID})
		fi, err := os.Stat(filepath.Join(g.root, "srv", "tools"))
		if got := err == nil && fi.IsDir(); got != makes {
			t.Errorf("make %v: the start folder exists: %v\nagent log:\n%s", makes, got, g.log.String())
		}
	}
}

// TestWorkdirOrder checks the folder of a command that gives none: the start
// folder, and the working folder when the start folder does not exist.
func TestWorkdirOrder(t *testing.T) {
	ws, home := t.TempDir(), t.TempDir()
	start := filepath.Join(ws, "packages")
	a := &agent{cfg: guestproto.Config{Workdir: ws, StartDir: start}}
	u := userInfo{Home: home}
	if d, err := a.workdir("", u); err != nil || d != ws {
		t.Errorf("no start folder: %q, %v; want %q", d, err, ws)
	}
	if err := os.Mkdir(start, 0o755); err != nil {
		t.Fatal(err)
	}
	if d, err := a.workdir("", u); err != nil || d != start {
		t.Errorf("a start folder: %q, %v; want %q", d, err, start)
	}
	if d, err := a.workdir(ws, u); err != nil || d != ws {
		t.Errorf("a folder of the request: %q, %v; want %q", d, err, ws)
	}
	a.cfg.Workdir, a.cfg.StartDir = "/nope", "/nope/sub"
	if d, err := a.workdir("", u); err != nil || d != home {
		t.Errorf("no folder: %q, %v; want the home %q", d, err, home)
	}
}
