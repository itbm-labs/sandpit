//go:build desktope2e && linux

package e2e

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestDesktopNoSockets checks that the release build of the app opens no
// TCP or UDP socket: the app talks to the daemon on its Unix socket, and
// the page talks to Go through the asset server of Wails (a custom URL
// scheme), never through a network port. The check covers all processes
// of the app, also the web processes of WebKitGTK.
func TestDesktopNoSockets(t *testing.T) {
	f := newFake(t)
	a := StartApp(t, AppOptions{Program: releaseApp, Host: f.Host()})
	// The page loads, lists the sandboxes and reads the events.
	poll(t, appStartWait, "the app lists the sandboxes", func() error {
		if len(f.RequestsTo("GET", "/v1/sandboxes")) == 0 {
			return fmt.Errorf("no GET /v1/sandboxes yet")
		}
		if len(f.RequestsTo("GET", "/v1/events")) == 0 {
			return fmt.Errorf("no GET /v1/events yet")
		}
		return nil
	})
	time.Sleep(2 * time.Second)
	if !a.Running() {
		t.Fatalf("the app stopped:\n%s", a.Log())
	}
	checkNoInetSockets(t, a.PID)
}

// checkNoInetSockets fails the test when a process of the tree of pid has
// a TCP, UDP or raw IP socket.
func checkNoInetSockets(t testing.TB, pid int) {
	t.Helper()
	checkSocketProbe(t)
	procs := processTree(pid)
	if len(procs) < 2 {
		t.Logf("the app has no child processes: %v", procs)
	}
	for _, p := range procs {
		inet := inetSockets(p)
		for _, fd := range socketFDs(p) {
			if kind, ok := inet[fd]; ok {
				t.Errorf("process %d (%s) has a %s socket (inode %s)", p, comm(p), kind, fd)
			}
		}
	}
}

// checkSocketProbe makes sure that the socket check works on this host.
// It opens a TCP socket in the test process and finds it.
func checkSocketProbe(t testing.TB) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("open a test TCP socket: %v", err)
	}
	defer l.Close()
	inet := inetSockets(os.Getpid())
	for _, fd := range socketFDs(os.Getpid()) {
		if _, ok := inet[fd]; ok {
			return
		}
	}
	t.Fatal("the socket check finds no TCP socket of the test process")
}

// socketFDs returns the inodes of the sockets of a process.
func socketFDs(pid int) []string {
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		l, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if in, ok := strings.CutPrefix(l, "socket:["); ok {
			out = append(out, strings.TrimSuffix(in, "]"))
		}
	}
	return out
}

// inetSockets returns the inodes of the IP sockets in the network
// namespace of a process, with their kinds.
func inetSockets(pid int) map[string]string {
	out := map[string]string{}
	for _, kind := range []string{"tcp", "tcp6", "udp", "udp6", "udplite", "udplite6", "raw", "raw6"} {
		f, err := os.Open(fmt.Sprintf("/proc/%d/net/%s", pid, kind))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		first := true
		for sc.Scan() {
			if first {
				first = false
				continue
			}
			// The inode is the 10th field.
			fields := strings.Fields(sc.Text())
			if len(fields) < 10 {
				continue
			}
			if _, err := strconv.ParseUint(fields[9], 10, 64); err == nil && fields[9] != "0" {
				out[fields[9]] = kind
			}
		}
		f.Close()
	}
	return out
}

// comm returns the command name of a process.
func comm(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return "?"
	}
	return strings.TrimSpace(string(b))
}
