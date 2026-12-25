//go:build dragonfly || freebsd || linux || netbsd || openbsd

package hostnotify

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// startBus starts a private D-Bus session bus and returns its address.
func startBus(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is not installed")
	}
	dir, err := os.MkdirTemp("", "nbus") // the path of a socket is short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	conf := filepath.Join(dir, "bus.conf")
	text := `<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig><type>session</type><listen>unix:path=` + filepath.Join(dir, "bus") + `</listen><auth>EXTERNAL</auth>
<policy context="default"><allow send_destination="*" eavesdrop="true"/><allow eavesdrop="true"/><allow own="*"/></policy></busconfig>`
	if err := os.WriteFile(conf, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--config-file="+conf, "--nofork", "--nopidfile", "--print-address=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("dbus-daemon printed no address: %v", err)
	}
	return strings.TrimSpace(line)
}

// fakeServer is a notification server.
type fakeServer struct {
	caps []string

	mu     sync.Mutex
	next   uint32
	shown  []string // "id|replaces|app|title|body"
	closed []uint32
}

func (s *fakeServer) GetCapabilities() ([]string, *dbus.Error) { return s.caps, nil }

func (s *fakeServer) Notify(app string, replaces uint32, _, title, body string, _ []string, _ map[string]dbus.Variant, _ int32) (uint32, *dbus.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	s.shown = append(s.shown, fmt.Sprintf("%d|%d|%s|%s|%s", s.next, replaces, app, title, body))
	return s.next, nil
}

func (s *fakeServer) CloseNotification(id uint32) *dbus.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = append(s.closed, id)
	return nil
}

func (s *fakeServer) state() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprint(s.shown, s.closed)
}

// startServer runs s on the bus. The returned function stops it.
func startServer(t *testing.T, addr string, s *fakeServer) func() {
	t.Helper()
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.Export(s, serverPath, serverName); err != nil {
		t.Fatal(err)
	}
	if r, err := conn.RequestName(serverName, dbus.NameFlagDoNotQueue); err != nil || r != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("own the name: %v, %v", r, err)
	}
	return func() { conn.Close() }
}

func TestDBusShowAndRemove(t *testing.T) {
	addr := startBus(t)
	ctx := context.Background()
	n := &dbusNotifier{address: func() string { return addr }}
	defer n.Close()

	if err := n.Check(ctx); err != errNoServer {
		t.Fatalf("check with no server: %v", err)
	}
	if err := n.Show(ctx, Notification{ID: "a", Title: "t"}); err != errNoServer {
		t.Fatalf("show with no server: %v", err)
	}

	s := &fakeServer{caps: []string{"body", "body-markup"}}
	stop := startServer(t, addr, s)
	if err := n.Check(ctx); err != nil {
		t.Fatal(err)
	}
	show := func(id, title, body string) {
		t.Helper()
		if err := n.Show(ctx, Notification{ID: id, Title: title, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	show("a", "box waits", `<a href="x">&</a>`)
	show("b", "other", "text")
	// The new notification of "a" does not hide in the old one.
	show("a", "box finished", "")
	if err := n.Remove(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := n.Remove(ctx, "unknown"); err != nil {
		t.Fatal(err)
	}
	const want = "[1|0|Sandpit|box waits|&lt;a href=\"x\"&gt;&amp;&lt;/a&gt; 2|0|Sandpit|other|text 3|0|Sandpit|box finished|] [1 2]"
	if got := s.state(); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if err := n.Show(ctx, Notification{ID: "c"}); err != errNoTitle {
		t.Errorf("no title: %v", err)
	}

	// A new server gives the same numbers again. The daemon must not close
	// a notification of another program there.
	stop()
	s2 := &fakeServer{caps: []string{"body"}}
	deadline := time.Now().Add(5 * time.Second)
	for n.Check(ctx) == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	startServer(t, addr, s2)
	if err := n.Remove(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	show("a", "again", "a < b")
	if got := s2.state(); got != "[1|0|Sandpit|again|a < b] []" {
		t.Fatalf("the new server got %s", got)
	}
}

// A bus that does not answer must not stop the daemon.
func TestDBusTimeout(t *testing.T) {
	dir, err := os.MkdirTemp("", "nbus")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "bus")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	n := &dbusNotifier{address: func() string { return "unix:path=" + sock }}
	defer n.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := n.Show(ctx, Notification{ID: "a", Title: "t"}); err == nil {
		t.Fatal("no error")
	}
	if d := time.Since(start); d > callTimeout {
		t.Fatalf("the call took %v", d)
	}
}

func TestSessionBusAddress(t *testing.T) {
	dir, err := os.MkdirTemp("", "nbus")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	for _, bad := range []string{"", "autolaunch:", "unixexec:path=/bin/sh", "tcp:host=example.com,port=1"} {
		t.Setenv("DBUS_SESSION_BUS_ADDRESS", bad)
		if got := sessionBusAddress(); got != "" && !strings.Contains(got, "/run/user/") {
			t.Errorf("%q gives %q", bad, got)
		}
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "bus"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if got := sessionBusAddress(); got != "unix:path="+dir+"/bus" {
		t.Errorf("got %q", got)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/x,guid=1")
	if got := sessionBusAddress(); got != "unix:path=/x,guid=1" {
		t.Errorf("got %q", got)
	}
}

func TestDBusNoBus(t *testing.T) {
	n := &dbusNotifier{address: func() string { return "" }}
	if err := n.Check(context.Background()); err != errNoBus {
		t.Errorf("check: %v", err)
	}
	if err := n.Remove(context.Background(), "a"); err != nil {
		t.Errorf("remove: %v", err)
	}
	n.Close()
	if err := n.Show(context.Background(), Notification{ID: "a", Title: "t"}); err == nil {
		t.Error("show after close")
	}
}
