//go:build linux

package agent

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The fake Docker Engine of the dockerd@1 tests is the test binary with
// the name dockerd. These variables of its environment control it.
const (
	// fakeEngineSockEnv is the socket of the fake engine.
	fakeEngineSockEnv = "SANDPIT_TEST_ENGINE_SOCK"
	// fakeEngineDirEnv is the folder of its record: "starts" has one line
	// with the number of arguments for each start, and "pinged" is there
	// after the first GET /_ping.
	fakeEngineDirEnv = "SANDPIT_TEST_ENGINE_DIR"
	// fakeEngineModeEnv is "silent" for an engine that never answers, and
	// "exit-once" for an engine that exits at its first start.
	fakeEngineModeEnv = "SANDPIT_TEST_ENGINE_MODE"
)

func init() {
	if len(os.Args) > 0 && filepath.Base(os.Args[0]) == "dockerd" && os.Getenv(fakeEngineSockEnv) != "" {
		os.Exit(fakeEngine())
	}
}

// fakeEngine is the main function of the fake engine. Like dockerd, it
// makes its socket with the mode 0600, and answers GET /_ping with 200.
func fakeEngine() int {
	sock, dir, mode := os.Getenv(fakeEngineSockEnv), os.Getenv(fakeEngineDirEnv), os.Getenv(fakeEngineModeEnv)
	f, err := os.OpenFile(filepath.Join(dir, "starts"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return 1
	}
	_, _ = fmt.Fprintf(f, "%d\n", len(os.Args)-1)
	_ = f.Close()
	switch mode {
	case "silent":
		time.Sleep(time.Hour)
		return 0
	case "exit-once":
		if b, _ := os.ReadFile(filepath.Join(dir, "starts")); strings.Count(string(b), "\n") == 1 {
			return 3
		}
	}
	_ = os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return 1
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		return 1
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_ping", func(w http.ResponseWriter, _ *http.Request) {
		if f, err := os.OpenFile(filepath.Join(dir, "pinged"), os.O_WRONLY|os.O_CREATE, 0o644); err == nil {
			_ = f.Close()
		}
		_, _ = io.WriteString(w, "OK")
	})
	_ = http.Serve(l, mux)
	return 1
}

// engineTest is a guest of a kit sandbox with Docker on and the fake
// engine as the dockerd of the image PATH.
type engineTest struct {
	*testGuest
	dir  string // the record of the fake engine
	sock string // the Docker socket
	hook string // the folder of the startup hook
}

// startEngineGuest starts a kit guest with the engine setting kd and the
// fake engine in the mode. The startup hook writes "hook" to hook/order,
// after "pinged" when the engine answered before it.
func startEngineGuest(t *testing.T, kd *guestproto.KitDockerd, mode string, withDockerd bool) *engineTest {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if withDockerd {
		if err := os.Symlink(exe, filepath.Join(bin, "dockerd")); err != nil {
			t.Fatal(err)
		}
	}
	dir := sharedTestDir(t)
	sockDir, err := os.MkdirTemp("", "spe")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "docker.sock")
	m := sharedTestDir(t)
	cfg := guestproto.Config{
		Docker: true,
		Env:    map[string]string{fakeEngineSockEnv: sock, fakeEngineDirEnv: dir, fakeEngineModeEnv: mode},
		Kit: &guestproto.KitConfig{
			Dockerd: kd,
			Startup: []guestproto.KitHook{{
				Kit: "example.com/kit:1", User: kitHookUserForTest(), Env: []string{"D=" + dir, "M=" + m},
				Argv: []string{"/bin/sh", "-c", `{ test -e "$D/pinged" && echo pinged; echo hook; } >> "$M/order"`},
			}},
		},
	}
	g := startGuest(t, cfg, func(o *options) {
		// Only the test folder, so that a test never runs a dockerd of
		// the host.
		o.imageEnv = []string{"PATH=" + bin}
		o.dockerSock = sock
	})
	return &engineTest{testGuest: g, dir: dir, sock: sock, hook: m}
}

// starts returns the record of the starts of the fake engine.
func (g *engineTest) starts() string {
	b, err := os.ReadFile(filepath.Join(g.dir, "starts"))
	if err != nil && !os.IsNotExist(err) {
		g.t.Fatal(err)
	}
	return string(b)
}

// TestKitDockerdStart checks that kit.start starts the dockerd of the
// image PATH with no argument, waits until it answers GET /_ping before
// the startup hooks, and makes the socket usable by the user of the
// workload.
func TestKitDockerdStart(t *testing.T) {
	g := startEngineGuest(t, &guestproto.KitDockerd{AutoStart: true, WaitSec: 30}, "", true)
	if !slices.Contains(features(), guestproto.FeatureKitDockerd) {
		t.Errorf("features %q", features())
	}
	if _, err := os.Lstat(g.sock); err == nil {
		t.Error("the guest made the Docker socket before kit.start")
	}
	if g.starts() != "" {
		t.Errorf("the engine started before kit.start: %q", g.starts())
	}
	resp := g.kitCall(guestproto.OpKitStart)
	if !resp.OK {
		t.Fatalf("kit.start = %+v\n%s", resp, g.log.String())
	}
	if got := readTestFile(t, filepath.Join(g.hook, "order")); got != "pinged\nhook\n" {
		t.Errorf("the startup hook saw %q, want the engine before the hook", got)
	}
	if got := g.starts(); got != "0\n" {
		t.Errorf("the engine starts are %q, want one start with no argument", got)
	}
	fi, err := os.Lstat(g.sock)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	_, _, gid := agentUserForTest()
	if os.Geteuid() == 0 && (int(st.Gid) != gid || fi.Mode().Perm() != 0o660) {
		t.Errorf("the socket has the group %d and the mode %v, want %d and 0660", st.Gid, fi.Mode().Perm(), gid)
	}

	// A second kit.start in the same boot starts no second engine.
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
		t.Fatalf("second kit.start = %+v", resp)
	}
	if got := g.starts(); got != "0\n" {
		t.Errorf("the engine starts are %q after a second kit.start", got)
	}
	if log := g.log.String(); !strings.Contains(log, "dockerd@1: the Docker Engine answers") {
		t.Errorf("log:\n%s", log)
	}

	// A shutdown stops the engine.
	pid := g.agent.dockerSup().pidOf()
	g.stop()
	if err := syscall.Kill(pid, 0); err == nil {
		t.Errorf("the engine (pid %d) runs after the shutdown", pid)
	}
}

// TestKitDockerdRestart checks that the supervisor starts dockerd again
// when it exits, and that kit.start waits for the engine that answers.
func TestKitDockerdRestart(t *testing.T) {
	g := startEngineGuest(t, &guestproto.KitDockerd{AutoStart: true, WaitSec: 30}, "exit-once", true)
	resp := g.kitCall(guestproto.OpKitStart)
	if !resp.OK {
		t.Fatalf("kit.start = %+v\n%s", resp, g.log.String())
	}
	if got := g.starts(); got != "0\n0\n" {
		t.Errorf("the engine starts are %q, want two", got)
	}
	if got := readTestFile(t, filepath.Join(g.hook, "order")); got != "pinged\nhook\n" {
		t.Errorf("the startup hook saw %q", got)
	}
}

// TestKitDockerdNoAnswer checks that kit.start fails with the fixed text
// when the engine does not answer in the time limit, and that the startup
// hooks do not run.
func TestKitDockerdNoAnswer(t *testing.T) {
	g := startEngineGuest(t, &guestproto.KitDockerd{AutoStart: true, WaitSec: 1}, "silent", true)
	start := time.Now()
	resp := g.kitCall(guestproto.OpKitStart)
	if resp.OK || !strings.HasSuffix(resp.Error, guestproto.KitDockerdNoAnswer) {
		t.Fatalf("kit.start = %+v", resp)
	}
	if d := time.Since(start); d < time.Second || d > 20*time.Second {
		t.Errorf("kit.start took %v with a time limit of one second", d)
	}
	if _, err := os.Stat(filepath.Join(g.hook, "order")); err == nil {
		t.Error("a startup hook ran, but the engine did not answer")
	}
	if got := g.starts(); got != "0\n" {
		t.Errorf("the engine starts are %q", got)
	}
}

// TestKitDockerdNoEngine checks that the guest starts no engine without
// dockerd@1 or with autoStart false, also when the image has dockerd.
func TestKitDockerdNoEngine(t *testing.T) {
	for _, tt := range []struct {
		name string
		kd   *guestproto.KitDockerd
		log  string
	}{
		{"no dockerd@1", nil, "the kits do not ask for dockerd@1"},
		{"autoStart false", &guestproto.KitDockerd{}, "autoStart is false"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := startEngineGuest(t, tt.kd, "", true)
			if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
				t.Fatalf("kit.start = %+v", resp)
			}
			// Give a wrong start the time to show.
			time.Sleep(200 * time.Millisecond)
			if got := g.starts(); got != "" {
				t.Errorf("the engine started: %q", got)
			}
			if _, err := os.Lstat(g.sock); err == nil {
				t.Error("the guest has a Docker socket")
			}
			if got := readTestFile(t, filepath.Join(g.hook, "order")); got != "hook\n" {
				t.Errorf("the startup hook wrote %q", got)
			}
			if !strings.Contains(g.log.String(), tt.log) {
				t.Errorf("log:\n%s", g.log.String())
			}
		})
	}
}

// TestKitDockerdNoProgram checks that kit.start fails when the PATH of
// the image has no dockerd.
func TestKitDockerdNoProgram(t *testing.T) {
	g := startEngineGuest(t, &guestproto.KitDockerd{AutoStart: true, WaitSec: 5}, "", false)
	resp := g.kitCall(guestproto.OpKitStart)
	if resp.OK || !strings.HasSuffix(resp.Error, "the kit step dockerd failed: dockerd@1: "+guestproto.KitDockerdNoProgram) {
		t.Fatalf("kit.start = %+v", resp)
	}
	if _, err := os.Stat(filepath.Join(g.hook, "order")); err == nil {
		t.Error("a startup hook ran")
	}
}

// listenTestSocket makes a Unix socket at p with the mode 0600.
func listenTestSocket(t *testing.T, p string) net.Listener {
	t.Helper()
	l, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	return l
}

// TestShareSocket checks that shareSocket gives the socket the group of
// the user and the mode 0660 only when the user cannot use it, and that
// it changes no other file.
func TestShareSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "sps")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "docker.sock")
	listenTestSocket(t, sock)

	// A user that is not the owner. As root, any group; else the group
	// of the test, which the owner can set.
	u := userInfo{UID: os.Getuid() + 4242, GID: os.Getgid()}
	if os.Geteuid() == 0 {
		u.GID = 4243
	}
	changed, err := shareSocket(sock, u)
	if err != nil || !changed {
		t.Fatalf("shareSocket = %v, %v", changed, err)
	}
	fi, err := os.Lstat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if st := fi.Sys().(*syscall.Stat_t); int(st.Gid) != u.GID || int(st.Uid) != os.Getuid() || fi.Mode().Perm() != 0o660 {
		t.Errorf("socket %d:%d %v, want %d:%d 0660", st.Uid, st.Gid, fi.Mode().Perm(), os.Getuid(), u.GID)
	}
	// Now the user can use it, so nothing changes.
	if changed, err := shareSocket(sock, u); err != nil || changed {
		t.Errorf("second shareSocket = %v, %v", changed, err)
	}

	// A symbolic link and a regular file stay as they are.
	file := filepath.Join(dir, "file")
	writeTestFile(t, file, "x", 0o600)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(sock, link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{file, link, filepath.Join(dir, "missing")} {
		if _, err := shareSocket(p, u); err == nil {
			t.Errorf("shareSocket(%s) changed a file that is not a socket", filepath.Base(p))
		}
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the regular file: %v, %v", fi, err)
	}
}

// TestSocketUsableBy checks the access rule of shareSocket.
func TestSocketUsableBy(t *testing.T) {
	st := func(uid, gid uint32, perm uint32) unix.Stat_t {
		return unix.Stat_t{Uid: uid, Gid: gid, Mode: unix.S_IFSOCK | perm}
	}
	u := userInfo{UID: 1000, GID: 1000, Groups: []uint32{998}}
	for _, tt := range []struct {
		name string
		st   unix.Stat_t
		u    userInfo
		want bool
	}{
		{"root", st(0, 0, 0o600), userInfo{}, true},
		{"root socket, other user", st(0, 0, 0o600), u, false},
		{"root group 0660", st(0, 0, 0o660), u, false},
		{"owner rw", st(1000, 0, 0o600), u, true},
		{"owner read only", st(1000, 0, 0o460), u, false},
		{"primary group", st(0, 1000, 0o660), u, true},
		{"other group", st(0, 998, 0o660), u, true},
		{"group read only", st(0, 1000, 0o640), u, false},
		{"other users", st(0, 0, 0o666), u, true},
		{"owner bits win", st(1000, 1000, 0o066), u, false},
	} {
		if got := socketUsableBy(tt.st, tt.u); got != tt.want {
			t.Errorf("%s: socketUsableBy = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// TestPingEngine checks that pingEngine takes only the status 200, and
// that it reads a bounded answer.
func TestPingEngine(t *testing.T) {
	dir, err := os.MkdirTemp("", "spp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	serve := func(name string, answer func(c net.Conn)) string {
		p := filepath.Join(dir, name)
		l := listenTestSocket(t, p)
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					buf := make([]byte, 4096)
					_, _ = c.Read(buf)
					answer(c)
				}()
			}
		}()
		return p
	}
	ok := serve("ok", func(c net.Conn) { _, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nOK") })
	fail := serve("fail", func(c net.Conn) {
		_, _ = io.WriteString(c, "HTTP/1.1 500 Internal Server Error\r\nContent-Length: 0\r\n\r\n")
	})
	junk := serve("junk", func(c net.Conn) { _, _ = io.WriteString(c, "not HTTP\r\n\r\n") })
	big := serve("big", func(c net.Conn) {
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nX-Big: "+strings.Repeat("a", 2*maxPingResponse)+"\r\n\r\n")
	})
	if !pingEngine(ok) {
		t.Error("an answer 200 is not OK")
	}
	for _, p := range []string{fail, junk, big, filepath.Join(dir, "missing")} {
		if pingEngine(p) {
			t.Errorf("%s: the ping is OK", filepath.Base(p))
		}
	}
}
