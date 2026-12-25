//go:build linux

package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

const testShimURL = "https://claude.com/cai/oauth/authorize?code=true&client_id=x&state=abc"

// startBrowserGuest starts a guest with Config.Browser set, and waits for
// the boot steps. The guest root has a short path, because the path of a
// Unix socket has at most 107 bytes. prep can change the guest root before
// the guest starts.
func startBrowserGuest(t *testing.T, prep func(s sysRoot)) (*testGuest, sysRoot) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := sysRoot(dir)
	writeTestFile(t, s.path("/etc/passwd"), "root:x:0:0:root:/root:/bin/sh\n", 0o644)
	writeTestFile(t, s.path("/etc/group"), "root:x:0:\n", 0o644)
	if prep != nil {
		prep(s)
	}
	g := startGuest(t, guestproto.Config{Browser: true}, func(o *options) { o.root = s })
	waitBoot(t, g)
	return g, s
}

// setBrowserWaits changes the time limits of the BROWSER shim for one
// test. Call it before the guest starts.
func setBrowserWaits(t *testing.T, maxWait, wait time.Duration) {
	t.Helper()
	oldMax, oldWait := browserMaxWait, browserWait
	browserMaxWait, browserWait = maxWait, wait
	t.Cleanup(func() { browserMaxWait, browserWait = oldMax, oldWait })
}

// browserAcceptStream makes an accept call, as the daemon does. The guest
// must answer at once.
func browserAcceptStream(t *testing.T, g *testGuest) net.Conn {
	t.Helper()
	st, resp, err := g.client.Stream(guestproto.Request{Op: guestproto.OpBrowserAccept})
	if err != nil || !resp.OK {
		t.Fatalf("browser accept: %+v, %v", resp, err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// readOpen reads the BrowserOpen frame of an accept stream.
func readOpen(t *testing.T, st net.Conn) guestproto.BrowserOpen {
	t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer st.SetReadDeadline(time.Time{})
	o, err := guestproto.ReadBrowserOpen(st)
	if err != nil {
		t.Fatalf("read the BrowserOpen frame: %v", err)
	}
	return o
}

// shimRun is a run of the shim in a goroutine.
type shimRun struct {
	code   chan int
	stdout bytes.Buffer
	stderr bytes.Buffer
}

// runTestShim runs the shim with the arguments against the socket.
func runTestShim(socket string, wait time.Duration, args ...string) *shimRun {
	r := &shimRun{code: make(chan int, 1)}
	go func() {
		r.code <- runShim(shimOptions{socket: socket, stdout: &r.stdout, stderr: &r.stderr, wait: wait}, args)
	}()
	return r
}

// wait returns the exit code of the shim.
func (r *shimRun) wait(t *testing.T) int {
	t.Helper()
	select {
	case code := <-r.code:
		return code
	case <-time.After(20 * time.Second):
		t.Fatal("the shim did not end")
		return -1
	}
}

// dialBrowser connects to the BROWSER socket of the guest, as a guest
// program does.
func dialBrowser(t *testing.T, s sysRoot) *net.UnixConn {
	t.Helper()
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: s.path(guestproto.BrowserSocket), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// readAnswer reads the answer line of the guest agent on a shim
// connection.
func readAnswer(t *testing.T, c net.Conn) guestproto.BrowserResult {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := readLine(c, maxShimReply)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	res, err := parseShimReply(line)
	if err != nil {
		t.Fatalf("parse the answer %q: %v", line, err)
	}
	return res
}

// The socket folder has mode 0755, the socket has mode 0666, and the shim
// is a link to the program of the guest agent. The hello answer lists the
// feature.
func TestBrowserSocket(t *testing.T) {
	g, s := startBrowserGuest(t, nil)
	for _, c := range []struct {
		path string
		typ  fs.FileMode
		perm fs.FileMode
	}{
		{guestproto.BrowserSocketDir, fs.ModeDir, 0o755},
		{guestproto.BrowserSocket, fs.ModeSocket, 0o666},
	} {
		fi, err := os.Lstat(s.path(c.path))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Type() != c.typ || fi.Mode().Perm() != c.perm {
			t.Errorf("%s has the mode %v, want %v with %v", c.path, fi.Mode(), c.typ, c.perm)
		}
		st := fi.Sys().(*syscall.Stat_t)
		if int(st.Uid) != os.Geteuid() {
			t.Errorf("%s belongs to UID %d, want %d", c.path, st.Uid, os.Geteuid())
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(s.path(guestproto.BrowserShim)); err != nil || target != exe {
		t.Errorf("the shim links to %q (%v), want %q", target, err, exe)
	}
	if resp := g.call(guestproto.Request{Op: guestproto.OpHello}); !slices.Contains(resp.Features, guestproto.FeatureBrowser) {
		t.Errorf("hello lists the features %q, want %q in them", resp.Features, guestproto.FeatureBrowser)
	}
	if !strings.Contains(g.log.String(), "the BROWSER shim is at "+guestproto.BrowserShim) {
		t.Errorf("the log does not tell the shim:\n%s", g.log.String())
	}
}

// A socket folder that exists, for example a tmpfs mount, gets mode 0755.
// A socket and a shim that an earlier boot left are replaced.
func TestBrowserSocketExists(t *testing.T) {
	_, s := startBrowserGuest(t, func(s sysRoot) {
		dir := s.path(guestproto.BrowserSocketDir)
		if err := os.MkdirAll(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o777); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", s.path(guestproto.BrowserSocket))
		if err != nil {
			t.Fatal(err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		ln.Close()
		writeTestFile(t, s.path(guestproto.BrowserShim), "old shim", 0o755)
	})
	fi, err := os.Lstat(s.path(guestproto.BrowserSocketDir))
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("the folder: %v, %v; want mode 0755", fi.Mode(), err)
	}
	if fi, err := os.Lstat(s.path(guestproto.BrowserShim)); err != nil || fi.Mode().Type() != fs.ModeSymlink {
		t.Fatalf("the shim is not a link: %v", err)
	}
	// The new socket works.
	c := dialBrowser(t, s)
	if _, err := io.WriteString(c, "bad\x01\n"); err != nil {
		t.Fatal(err)
	}
	if res := readAnswer(t, c); res.Opened || !strings.Contains(res.Message, "control character") {
		t.Fatalf("answer %+v", res)
	}
}

// A socket folder that is a symbolic link, and a socket path that is not a
// socket, stop the boot step. The other boot steps still run, and an
// accept call gets an error.
func TestBrowserSocketRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		prep func(t *testing.T, s sysRoot)
	}{
		{"folder is a link", func(t *testing.T, s sysRoot) {
			target := s.path("/elsewhere")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(s.path(guestproto.BrowserSocketDir)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, s.path(guestproto.BrowserSocketDir)); err != nil {
				t.Fatal(err)
			}
		}},
		{"socket is a file", func(t *testing.T, s sysRoot) {
			writeTestFile(t, s.path(guestproto.BrowserSocket), "file", 0o644)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, s := startBrowserGuest(t, func(s sysRoot) { tc.prep(t, s) })
			if !strings.Contains(g.log.String(), "make the BROWSER socket") {
				t.Errorf("the log has no error:\n%s", g.log.String())
			}
			if entries, _ := os.ReadDir(s.path("/elsewhere")); len(entries) != 0 {
				t.Errorf("the boot step wrote through the link: %v", entries)
			}
			resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpBrowserAccept})
			if err == nil || resp.OK || !strings.Contains(resp.Error, "could not make the BROWSER socket") {
				t.Errorf("accept: %+v, %v", resp, err)
			}
			if resp := g.call(guestproto.Request{Op: guestproto.OpHealth}); !resp.OK {
				t.Errorf("health: %+v", resp)
			}
		})
	}
}

// With Config.Browser off, the boot makes no BROWSER folder, and an accept
// call gets an error.
func TestBrowserOff(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	waitBoot(t, g)
	if _, err := os.Lstat(filepath.Join(g.root, guestproto.BrowserSocketDir)); err == nil {
		t.Error("the boot made the BROWSER folder with the shim off")
	}
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpBrowserAccept})
	if err == nil || resp.OK || resp.Error != "the BROWSER shim is off in this sandbox" {
		t.Errorf("accept: %+v, %v", resp, err)
	}
	if strings.Contains(g.log.String(), "BROWSER") {
		t.Errorf("the log tells about the BROWSER shim:\n%s", g.log.String())
	}
}

// The shim sends the URL, the daemon gets one BrowserOpen frame with the
// program that ran the shim, and the shim ends with the result of the
// daemon.
func TestBrowserOpen(t *testing.T) {
	g, s := startBrowserGuest(t, nil)
	sock := s.path(guestproto.BrowserSocket)

	// Opened: exit code 0 and no output.
	st := browserAcceptStream(t, g)
	run := runTestShim(sock, 10*time.Second, testShimURL)
	open := readOpen(t, st)
	if open.URL != testShimURL {
		t.Errorf("the URL is %q, want %q", open.URL, testShimURL)
	}
	// The shim runs in the test process, so the program is the parent of
	// the test process.
	if open.PID != os.Getppid() || open.Command != processCommand("/proc", os.Getppid()) {
		t.Errorf("the program is %d %q, want %d %q", open.PID, open.Command, os.Getppid(), processCommand("/proc", os.Getppid()))
	}
	if want := wantSSHUser(); open.User != want {
		t.Errorf("the user is %q, want %q", open.User, want)
	}
	if err := guestproto.WriteBrowserResult(st, guestproto.BrowserResult{Opened: true}); err != nil {
		t.Fatal(err)
	}
	if code := run.wait(t); code != 0 || run.stderr.Len() != 0 || run.stdout.Len() != 0 {
		t.Fatalf("the shim: exit code %d, stdout %q, stderr %q", code, run.stdout.String(), run.stderr.String())
	}

	// Not opened: exit code 1 with the message and the URL.
	st = browserAcceptStream(t, g)
	run = runTestShim(sock, 10*time.Second, testShimURL)
	readOpen(t, st)
	msg := "Open this URL in a browser on the host."
	if err := guestproto.WriteBrowserResult(st, guestproto.BrowserResult{Message: msg}); err != nil {
		t.Fatal(err)
	}
	if code := run.wait(t); code != 1 {
		t.Fatalf("the shim: exit code %d, want 1", code)
	}
	if want := "sandpit-browser: " + msg + "\n" + testShimURL + "\n"; run.stderr.String() != want {
		t.Errorf("stderr:\n%q\nwant\n%q", run.stderr.String(), want)
	}
	if strings.Contains(g.log.String(), "state=abc") {
		t.Errorf("the log has the URL:\n%s", g.log.String())
	}
}

// The daemon can open the accept call after the shim connects. The URLs
// go to the accept calls in their sequence.
func TestBrowserQueueOrder(t *testing.T) {
	g, s := startBrowserGuest(t, nil)
	var runs []*shimRun
	for i := range 3 {
		runs = append(runs, runTestShim(s.path(guestproto.BrowserSocket), 10*time.Second, testShimURL+"&n="+strconv.Itoa(i)))
		l := g.agent.browserListener()
		waitFor(t, "the URL in the queue", func() bool {
			l.mu.Lock()
			defer l.mu.Unlock()
			return len(l.waiting) == i+1
		})
	}
	for i, run := range runs {
		st := browserAcceptStream(t, g)
		if open := readOpen(t, st); !strings.HasSuffix(open.URL, "&n="+strconv.Itoa(i)) {
			t.Fatalf("accept %d got %q", i, open.URL)
		}
		if err := guestproto.WriteBrowserResult(st, guestproto.BrowserResult{Opened: true}); err != nil {
			t.Fatal(err)
		}
		if code := run.wait(t); code != 0 {
			t.Fatalf("shim %d: exit code %d: %s", i, code, run.stderr.String())
		}
	}
}

// At most browserQueue connections wait. A new connection then gets an
// answer at once. A connection that has not sent its URL counts too.
func TestBrowserQueueLimit(t *testing.T) {
	g, s := startBrowserGuest(t, nil)
	l := g.agent.browserListener()
	dialBrowser(t, s) // sends no URL
	for range browserQueue - 1 {
		c := dialBrowser(t, s)
		if _, err := io.WriteString(c, testShimURL+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "a full queue", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.pending == browserQueue && len(l.waiting) == browserQueue-1
	})
	c := dialBrowser(t, s)
	if res := readAnswer(t, c); res.Opened || res.Message != msgBrowserQueueFull {
		t.Fatalf("answer %+v, want %q", res, msgBrowserQueueFull)
	}
	run := runTestShim(s.path(guestproto.BrowserSocket), 10*time.Second, testShimURL)
	if code := run.wait(t); code != 1 || !strings.Contains(run.stderr.String(), msgBrowserQueueFull) {
		t.Fatalf("the shim: exit code %d, stderr %q", code, run.stderr.String())
	}
	// An accept call makes room for a new URL.
	st := browserAcceptStream(t, g)
	readOpen(t, st)
	waitFor(t, "room in the queue", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.pending == browserQueue-1
	})
	if !strings.Contains(g.log.String(), "refused a new URL") {
		t.Errorf("the log does not tell the refused URL:\n%s", g.log.String())
	}
}

// A URL that no accept call takes in browserMaxWait gets an answer, and
// the shim ends with exit code 1 and the URL.
func TestBrowserNotTaken(t *testing.T) {
	setBrowserWaits(t, 200*time.Millisecond, time.Minute)
	g, s := startBrowserGuest(t, nil)
	run := runTestShim(s.path(guestproto.BrowserSocket), 10*time.Second, testShimURL)
	if code := run.wait(t); code != 1 {
		t.Fatalf("exit code %d, want 1", code)
	}
	if want := "sandpit-browser: " + msgBrowserNotTaken + "\n" + testShimURL + "\n"; run.stderr.String() != want {
		t.Errorf("stderr %q, want %q", run.stderr.String(), want)
	}
	l := g.agent.browserListener()
	l.mu.Lock()
	pending, waiting := l.pending, len(l.waiting)
	l.mu.Unlock()
	if pending != 0 || waiting != 0 {
		t.Errorf("the queue has %d connections and %d URLs after the answer", pending, waiting)
	}
}

// When the daemon ends the call after the BrowserOpen frame, or does not
// answer in time, the shim gets an answer and the URL does not go to
// another accept call.
func TestBrowserNoResult(t *testing.T) {
	setBrowserWaits(t, time.Minute, 2*time.Second)
	g, s := startBrowserGuest(t, nil)
	sock := s.path(guestproto.BrowserSocket)

	st := browserAcceptStream(t, g)
	run := runTestShim(sock, 10*time.Second, testShimURL)
	readOpen(t, st)
	st.Close()
	if code := run.wait(t); code != 1 || !strings.Contains(run.stderr.String(), msgBrowserNoAnswer) {
		t.Fatalf("closed call: exit code %d, stderr %q", code, run.stderr.String())
	}

	st = browserAcceptStream(t, g)
	run = runTestShim(sock, 10*time.Second, testShimURL)
	readOpen(t, st)
	if code := run.wait(t); code != 1 || !strings.Contains(run.stderr.String(), msgBrowserTimeout) {
		t.Fatalf("no answer: exit code %d, stderr %q", code, run.stderr.String())
	}

	// A bad result frame is no result.
	st = browserAcceptStream(t, g)
	run = runTestShim(sock, 10*time.Second, testShimURL)
	readOpen(t, st)
	if err := guestproto.WriteFrame(st, []byte(`{"opened":true,"message":"`+strings.Repeat("m", guestproto.MaxBrowserMessage+1)+`"}`)); err != nil {
		t.Fatal(err)
	}
	if code := run.wait(t); code != 1 || !strings.Contains(run.stderr.String(), msgBrowserNoAnswer) {
		t.Fatalf("bad frame: exit code %d, stderr %q", code, run.stderr.String())
	}
	if strings.Contains(g.log.String(), "state=abc") || strings.Contains(g.log.String(), "mmmm") {
		t.Errorf("the log has guest or daemon data:\n%s", g.log.String())
	}
}

// When the daemon ends an accept call before a URL comes, the URL goes to
// the next accept call.
func TestBrowserCallEndsBeforeURL(t *testing.T) {
	g, s := startBrowserGuest(t, nil)
	st := browserAcceptStream(t, g)
	st.Close()
	waittest.Gone(t, "agent.(*agent).browserAccept")
	run := runTestShim(s.path(guestproto.BrowserSocket), 10*time.Second, testShimURL)
	st = browserAcceptStream(t, g)
	if open := readOpen(t, st); open.URL != testShimURL {
		t.Fatalf("URL %q", open.URL)
	}
	if err := guestproto.WriteBrowserResult(st, guestproto.BrowserResult{Opened: true}); err != nil {
		t.Fatal(err)
	}
	if code := run.wait(t); code != 0 {
		t.Fatalf("exit code %d: %s", code, run.stderr.String())
	}
}

// A BrowserOpen frame that is not valid does not go to the daemon and does
// not go back to the queue. The shim gets an answer at once.
func TestBrowserBadFrame(t *testing.T) {
	g, s := startBrowserGuest(t, nil)
	sock := filepath.Join(s.path(guestproto.BrowserSocketDir), "bad.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	bad := newBrowserListener(ln, g.agent.log, func(*net.UnixConn) (guestproto.BrowserOpen, processTerminal) {
		return guestproto.BrowserOpen{Command: "a\x1bb"}, processTerminal{}
	})
	browsers.mu.Lock()
	old := browsers.m[g.agent]
	browsers.m[g.agent] = bad
	browsers.mu.Unlock()
	t.Cleanup(func() {
		browsers.mu.Lock()
		browsers.m[g.agent] = old
		browsers.mu.Unlock()
		bad.close()
	})
	go bad.acceptLoop()

	run := runTestShim(sock, 10*time.Second, testShimURL)
	st := browserAcceptStream(t, g)
	if code := run.wait(t); code != 1 || !strings.Contains(run.stderr.String(), msgBrowserBadFrame) {
		t.Fatalf("the shim: exit code %d, stderr %q", code, run.stderr.String())
	}
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := guestproto.ReadBrowserOpen(st); !errors.Is(err, io.EOF) {
		t.Errorf("the accept call got %v, want io.EOF", err)
	}
	bad.mu.Lock()
	pending, waiting := bad.pending, len(bad.waiting)
	bad.mu.Unlock()
	if pending != 0 || waiting != 0 {
		t.Errorf("the queue has %d connections and %d URLs", pending, waiting)
	}
}

// The guest agent refuses a bad URL line at once and does not queue it.
func TestBrowserBadLine(t *testing.T) {
	g, s := startBrowserGuest(t, nil)
	for _, tc := range []struct {
		name, data, want string
	}{
		{"control character", "https://a/\x1b[2J\n", "The URL has a control character."},
		{"bad UTF-8", "https://a/\xff\n", "The URL is not valid UTF-8."},
		{"empty", "\n", "The URL is empty."},
		{"too long", "https://a/" + strings.Repeat("x", guestproto.MaxBrowserURL) + "\n", "The URL is longer than 8192 bytes."},
		{"no end of line", "https://a/", "The shim sent no complete URL line."},
	} {
		c := dialBrowser(t, s)
		if _, err := io.WriteString(c, tc.data); err != nil {
			t.Fatal(err)
		}
		if tc.name == "no end of line" {
			_ = c.CloseWrite()
		}
		if res := readAnswer(t, c); res.Opened || res.Message != tc.want {
			t.Errorf("%s: answer %+v, want %q", tc.name, res, tc.want)
		}
	}
	l := g.agent.browserListener()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending != 0 || len(l.waiting) != 0 {
		t.Errorf("the queue has %d connections and %d URLs", l.pending, len(l.waiting))
	}
}

// At shutdown, the shims in the queue get an answer.
func TestBrowserShutdown(t *testing.T) {
	g, s := startBrowserGuest(t, nil)
	run := runTestShim(s.path(guestproto.BrowserSocket), 10*time.Second, testShimURL)
	l := g.agent.browserListener()
	waitFor(t, "the URL in the queue", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.waiting) == 1
	})
	g.stop()
	if code := run.wait(t); code != 1 || !strings.Contains(run.stderr.String(), msgBrowserShutdown) {
		t.Fatalf("exit code %d, stderr %q", code, run.stderr.String())
	}
}

// fakeShimServer answers each shim connection with fn.
func fakeShimServer(t *testing.T, fn func(c net.Conn, line string)) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		ln.Close()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer c.Close()
				line, _ := readLine(c, guestproto.MaxBrowserURL)
				fn(c, string(line))
			}()
		}
	}()
	return sock
}

// The exit codes of the shim: 0 when the host opened the URL, 1 when it
// did not or on an error, and 2 for a usage error.
func TestShimExitCodes(t *testing.T) {
	reply := func(s string) func(net.Conn, string) {
		return func(c net.Conn, _ string) { _, _ = io.WriteString(c, s) }
	}
	var gotLine string
	var mu sync.Mutex
	for _, tc := range []struct {
		name       string
		server     func(net.Conn, string)
		args       []string
		wait       time.Duration
		code       int
		stdout     string
		stderr     string
		noURLWrite bool
	}{
		{name: "opened", server: func(c net.Conn, line string) {
			mu.Lock()
			gotLine = line
			mu.Unlock()
			_, _ = io.WriteString(c, `{"opened":true}`+"\n")
		}, args: []string{testShimURL}, code: 0},
		{name: "opened after --", server: reply(`{"opened":true}` + "\n"), args: []string{"--", testShimURL}, code: 0},
		{name: "not opened", server: reply(`{"opened":false,"message":"The policy denies claude.com."}` + "\n"), args: []string{testShimURL}, code: 1,
			stderr: "sandpit-browser: The policy denies claude.com.\n" + testShimURL + "\n"},
		{name: "message with control characters", server: reply(`{"message":"a\u001b[2Jb\u0007c\u202ed"}` + "\n"), args: []string{testShimURL}, code: 1,
			stderr: "sandpit-browser: a?[2Jb?c?d\n" + testShimURL + "\n"},
		{name: "no message", server: reply(`{"opened":false}` + "\n"), args: []string{testShimURL}, code: 1,
			stderr: "sandpit-browser: Sandpit did not open the URL.\n" + testShimURL + "\n"},
		{name: "bad answer", server: reply("not json\n"), args: []string{testShimURL}, code: 1,
			stderr: "sandpit-browser: Sandpit sent an answer that is not valid.\n" + testShimURL + "\n"},
		{name: "null answer", server: reply("null\n"), args: []string{testShimURL}, code: 1,
			stderr: "sandpit-browser: Sandpit sent an answer that is not valid.\n" + testShimURL + "\n"},
		{name: "no answer", server: reply(""), args: []string{testShimURL}, code: 1,
			stderr: "sandpit-browser: Sandpit ended the connection with no answer.\n" + testShimURL + "\n"},
		{name: "answer too long", server: reply(strings.Repeat("x", maxShimReply+10)), args: []string{testShimURL}, code: 1,
			stderr: "sandpit-browser: Sandpit ended the connection with no answer.\n" + testShimURL + "\n"},
		{name: "timeout", server: func(c net.Conn, _ string) { time.Sleep(time.Second) }, args: []string{testShimURL}, wait: 200 * time.Millisecond, code: 1,
			stderr: "sandpit-browser: Sandpit did not answer in 200ms.\n" + testShimURL + "\n"},
		{name: "control character in the URL", args: []string{"https://a/\x1b[2Jsecret"}, code: 1,
			stderr: "sandpit-browser: The URL has a control character.\n", noURLWrite: true},
		{name: "URL too long", args: []string{"https://a/" + strings.Repeat("x", guestproto.MaxBrowserURL)}, code: 1,
			stderr: "sandpit-browser: The URL is longer than 8192 bytes.\n", noURLWrite: true},
		{name: "empty URL", args: []string{""}, code: 1, stderr: "sandpit-browser: The URL is empty.\n", noURLWrite: true},
		{name: "no URL", args: nil, code: 2, stderr: shimUsage},
		{name: "two URLs", args: []string{testShimURL, testShimURL}, code: 2, stderr: shimUsage},
		{name: "only --", args: []string{"--"}, code: 2, stderr: shimUsage},
		{name: "help", args: []string{"--help"}, code: 0, stdout: shimUsage},
		{name: "short help", args: []string{"-h"}, code: 0, stdout: shimUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sock := filepath.Join(t.TempDir(), "none.sock")
			if tc.server != nil {
				sock = fakeShimServer(t, tc.server)
			}
			wait := tc.wait
			if wait == 0 {
				wait = 10 * time.Second
			}
			run := runTestShim(sock, wait, tc.args...)
			if code := run.wait(t); code != tc.code {
				t.Errorf("exit code %d, want %d (stderr %q)", code, tc.code, run.stderr.String())
			}
			if run.stdout.String() != tc.stdout {
				t.Errorf("stdout %q, want %q", run.stdout.String(), tc.stdout)
			}
			if run.stderr.String() != tc.stderr {
				t.Errorf("stderr %q, want %q", run.stderr.String(), tc.stderr)
			}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if gotLine != testShimURL {
		t.Errorf("the shim sent %q, want %q", gotLine, testShimURL)
	}

	// No socket: exit code 1 with the URL, so that the user can open it.
	sock := filepath.Join(t.TempDir(), "none.sock")
	run := runTestShim(sock, 10*time.Second, testShimURL)
	if code := run.wait(t); code != 1 || run.stderr.String() != "sandpit-browser: Cannot connect to Sandpit at "+sock+".\n"+testShimURL+"\n" {
		t.Errorf("no socket: exit code %d, stderr %q", code, run.stderr.String())
	}
}

// socketPair returns the two ends of a connected Unix stream socket.
func socketPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	var conns [2]net.Conn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "socketpair")
		c, err := net.FileConn(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		conns[i] = c
	}
	return conns[0], conns[1]
}

// The guest agent can answer and close the connection before the shim
// writes the URL, for example when its queue is full. The shim then shows
// that answer, not a write error.
func TestShimAnswerBeforeWrite(t *testing.T) {
	shim, peer := socketPair(t)
	if _, err := io.WriteString(peer, `{"message":"`+msgBrowserQueueFull+`"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	peer.Close()
	_ = shim.SetDeadline(time.Now().Add(10 * time.Second))
	res, err := shimExchange(shim, testShimURL, 10*time.Second)
	if err != nil || res.Opened || res.Message != msgBrowserQueueFull {
		t.Fatalf("shimExchange = %+v, %v; want the message %q", res, err, msgBrowserQueueFull)
	}

	// With no answer, the write error stays.
	shim, peer = socketPair(t)
	peer.Close()
	if _, err := shimExchange(shim, testShimURL, 10*time.Second); err == nil || err.Error() != "cannot send the URL to Sandpit" {
		t.Fatalf("no answer: %v", err)
	}
}

// makeBrowserShim makes a link when the program of the guest agent is in
// the guest, and a copy when it is not. It replaces an old link or file,
// but not a folder.
func TestMakeBrowserShim(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(t.TempDir(), "sandpit-init")
	writeTestFile(t, prog, "#!/bin/sh\necho fake\n", 0o755)
	shim := filepath.Join(dir, filepath.Base(guestproto.BrowserShim))

	// The same file: a link.
	if err := makeBrowserShim(dir, prog, prog); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(shim); err != nil || target != prog {
		t.Fatalf("link %q, %v", target, err)
	}
	// The path in the guest is not the running program: a copy.
	other := filepath.Join(t.TempDir(), "other")
	writeTestFile(t, other, "other", 0o755)
	for _, exe := range []string{"", "relative/sandpit-init", other, "/no/such/file", filepath.Join(dir, "x")} {
		if err := makeBrowserShim(dir, exe, prog); err != nil {
			t.Fatalf("exe %q: %v", exe, err)
		}
		fi, err := os.Lstat(shim)
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o755 {
			t.Fatalf("exe %q: the shim is %v, %v; want a file with mode 0755", exe, fi.Mode(), err)
		}
		if data, _ := os.ReadFile(shim); string(data) != "#!/bin/sh\necho fake\n" {
			t.Fatalf("exe %q: the copy has %q", exe, data)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("the folder has %d entries, want only the shim", len(entries))
	}
	// The copy runs as the shim.
	out, err := exec.Command(shim).CombinedOutput()
	if err != nil || string(out) != "fake\n" {
		t.Errorf("run the copy: %q, %v", out, err)
	}
	// A folder in the place of the shim stays.
	if err := os.Remove(shim); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(shim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := makeBrowserShim(dir, prog, prog); err == nil {
		t.Error("makeBrowserShim replaced a folder")
	}
}

// The data of the BrowserOpen frame names the parent of the shim, and
// another program itself.
func TestBrowserPeerInfo(t *testing.T) {
	s := sysRoot(t.TempDir())
	writeTestFile(t, s.path("/etc/passwd"), "root:x:0:0:root:/root:/bin/sh\nagent:x:1000:1000::/home/agent:/bin/sh\n", 0o644)
	self := browserPeerInfo("/proc", s, "/no/shim", int32(os.Getpid()), 1000)
	if self.PID != os.Getppid() || self.User != "agent" || self.Command != processCommand("/proc", os.Getppid()) {
		t.Errorf("the shim process gives %+v, want the parent %d", self, os.Getppid())
	}
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	// The command line of a new process can be empty for a short time.
	waitFor(t, "the command line of sleep", func() bool { return processCommand("/proc", cmd.Process.Pid) == "sleep 30" })
	other := browserPeerInfo("/proc", s, "/no/shim", int32(cmd.Process.Pid), 0)
	if other.PID != cmd.Process.Pid || other.Command != "sleep 30" || other.User != "root" {
		t.Errorf("another program gives %+v", other)
	}
	// The shim file itself counts as the shim.
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	if info := browserPeerInfo("/proc", s, sleepPath, int32(cmd.Process.Pid), 0); info.PID != os.Getpid() {
		t.Errorf("a process of the shim file gives the PID %d, want its parent %d", info.PID, os.Getpid())
	}
	if info := browserPeerInfo("/proc", s, "/no/shim", 0, 4242); info.PID != 0 || info.Command != "" || info.User != "4242" {
		t.Errorf("no PID gives %+v", info)
	}
}

func TestParentPID(t *testing.T) {
	root := t.TempDir()
	for pid, stat := range map[string]string{
		"10": "10 (a) b) c) S 77 10 10 0 -1",
		"11": "11 (x) S",
		"12": "12 no parens 5",
		"13": "13 (y) S -4 1",
	} {
		writeTestFile(t, filepath.Join(root, pid, "stat"), stat, 0o644)
	}
	for pid, want := range map[int]int{10: 77, 11: 0, 12: 0, 13: 0, 14: 0} {
		if got := parentPID(root, pid); got != want {
			t.Errorf("parentPID(%d) = %d, want %d", pid, got, want)
		}
	}
}

func TestReadShimLine(t *testing.T) {
	for _, tc := range []struct {
		data string
		url  string
		ok   bool
	}{
		{testShimURL + "\n", testShimURL, true},
		{testShimURL + "\nmore data", testShimURL, true},
		{"https://a/" + strings.Repeat("x", guestproto.MaxBrowserURL-10) + "\n", "https://a/" + strings.Repeat("x", guestproto.MaxBrowserURL-10), true},
		{"https://a/" + strings.Repeat("x", guestproto.MaxBrowserURL-9) + "\n", "", false},
		{testShimURL, "", false},
		{"", "", false},
		{"\n", "", false},
		{"https://a/\r\n", "", false},
		{"https://a/\x00\n", "", false},
	} {
		u, err := readShimLine(strings.NewReader(tc.data))
		if (err == nil) != tc.ok || u != tc.url {
			t.Errorf("readShimLine(%.40q) = %q, %v; want %q, ok %v", tc.data, u, err, tc.url, tc.ok)
		}
	}
	// A slow writer: the line comes in many reads.
	r, w := io.Pipe()
	go func() {
		for _, b := range []byte(testShimURL + "\n") {
			_, _ = w.Write([]byte{b})
		}
		w.Close()
	}()
	if u, err := readShimLine(r); err != nil || u != testShimURL {
		t.Errorf("slow writer: %q, %v", u, err)
	}
}

func FuzzBrowserShimLine(f *testing.F) {
	f.Add([]byte(testShimURL + "\n"))
	f.Add([]byte("https://a/\x1b\n"))
	f.Add([]byte("\n\n"))
	f.Add([]byte(`{"opened":true,"message":"ok"}`))
	f.Add([]byte(`{"message":"a\u0000\u009b` + "\xff" + `"}`))
	f.Add([]byte("null"))
	f.Fuzz(func(t *testing.T, data []byte) {
		// The guest agent reads the line of the shim.
		u, err := readShimLine(bytes.NewReader(data))
		if err == nil {
			if guestproto.CheckBrowserURL(u) != nil {
				t.Fatalf("readShimLine took a bad URL %q", u)
			}
			if !bytes.HasPrefix(data, []byte(u+"\n")) {
				t.Fatalf("readShimLine returned %q, which is not the first line", u)
			}
		} else if len(data) >= 12 && bytes.Contains([]byte(err.Error()), data) {
			t.Fatalf("the error quotes the data: %v", err)
		}
		// The shim reads the answer line of the guest agent.
		res, err := parseShimReply(data)
		if err != nil {
			return
		}
		msg := cleanShimMessage(res.Message)
		if len(msg) > guestproto.MaxBrowserMessage || !utf8.ValidString(msg) {
			t.Fatalf("message of %d bytes: %q", len(msg), msg)
		}
		for _, r := range msg {
			if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Bidi_Control, r) {
				t.Fatalf("the message has a control character: %q", msg)
			}
		}
		// The guest agent writes answers that the shim reads back.
		b, err := json.Marshal(guestproto.BrowserResult{Opened: res.Opened, Message: msg})
		if err != nil {
			t.Fatal(err)
		}
		if again, err := parseShimReply(b); err != nil || again.Message != msg || again.Opened != res.Opened {
			t.Fatalf("round trip %+v, %v", again, err)
		}
	})
}
