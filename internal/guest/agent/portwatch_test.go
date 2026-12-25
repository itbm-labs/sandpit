//go:build linux

package agent

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// fakeProc is a proc file system for the port scanner.
type fakeProc struct {
	t    *testing.T
	root string
	tcp  []string
	tcp6 []string
}

func newFakeProc(t *testing.T) *fakeProc {
	t.Helper()
	return &fakeProc{t: t, root: t.TempDir()}
}

// line returns a line of a socket table.
func procNetLine(addr string, port uint16, state byte, inode uint64) string {
	return fmt.Sprintf("   0: %s:%04X %s:0000 %02X 00000000:00000000 00:00000000 00000000  1000        0 %d 1 0000000000000000 100 0 0 10 0\n",
		addr, port, strings.Repeat("0", len(addr)), state, inode)
}

func (p *fakeProc) write() {
	p.t.Helper()
	head := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	writeTestFile(p.t, filepath.Join(p.root, "net/tcp"), head+strings.Join(p.tcp, ""), 0o644)
	writeTestFile(p.t, filepath.Join(p.root, "net/tcp6"), head+strings.Join(p.tcp6, ""), 0o644)
}

// process adds a process with the sockets inodes.
func (p *fakeProc) process(pid, pgid int, cmdline string, inodes ...uint64) {
	p.t.Helper()
	dir := filepath.Join(p.root, strconv.Itoa(pid))
	if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
		p.t.Fatal(err)
	}
	for i, inode := range inodes {
		if err := os.Symlink(fmt.Sprintf("socket:[%d]", inode), filepath.Join(dir, "fd", strconv.Itoa(i+3))); err != nil {
			p.t.Fatal(err)
		}
	}
	writeTestFile(p.t, filepath.Join(dir, "cmdline"), cmdline, 0o644)
	writeTestFile(p.t, filepath.Join(dir, "comm"), "comm\n", 0o644)
	writeTestFile(p.t, filepath.Join(dir, "stat"), fmt.Sprintf("%d (a) b) S 1 %d %d 0 -1", pid, pgid, pgid), 0o644)
}

// netns puts a process in a network namespace.
func (p *fakeProc) netns(pid, ns int) {
	p.t.Helper()
	dir := filepath.Join(p.root, strconv.Itoa(pid), "ns")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.Symlink(fmt.Sprintf("net:[%d]", ns), filepath.Join(dir, "net")); err != nil {
		p.t.Fatal(err)
	}
}

// The socket table of gVisor has the sockets of all network namespaces. A
// port of a container is not a port of the guest.
func TestPortScanNamespaces(t *testing.T) {
	p := newFakeProc(t)
	p.tcp = []string{
		procNetLine("00000000", 80, tcpListen, 10),   // in a container
		procNetLine("00000000", 8080, tcpListen, 11), // docker-proxy
		procNetLine("00000000", 5432, tcpListen, 12), // in a container, and a program of the guest
		procNetLine("00000000", 5432, tcpListen, 13),
		procNetLine("00000000", 9000, tcpListen, 14), // a container with the network of the guest
		procNetLine("00000000", 9001, tcpListen, 15), // a socket that went to a container
	}
	p.write()
	p.process(1, 1, "/.sandpit/sandpit-init\x00")
	p.netns(1, 2)
	p.process(20, 20, "nginx\x00", 10)
	p.netns(20, 17)
	p.process(21, 21, "postgres\x00", 12)
	p.netns(21, 18)
	p.process(22, 22, "server\x00", 15)
	p.netns(22, 18)
	p.process(30, 30, "/usr/bin/docker-proxy\x00", 11)
	p.netns(30, 2)
	p.process(31, 31, "socat\x00", 13)
	p.netns(31, 2)
	p.process(32, 32, "hostnet\x00", 14)
	p.netns(32, 2)
	p.process(33, 33, "inetd\x00", 15)
	p.netns(33, 2)
	s := &portScanner{procRoot: p.root, self: 1, agentPID: func() int { return 0 }}
	want := []guestproto.ListenPort{
		{Port: 5432, Process: "socat"}, {Port: 8080, Process: "docker-proxy"}, {Port: 9000, Process: "hostnet"}, {Port: 9001, Process: "inetd"},
	}
	for range 2 {
		list, err := s.scan()
		if err != nil || !slices.Equal(list.Ports, want) {
			t.Fatalf("scan: %v\n got %+v\nwant %+v", err, list, want)
		}
	}
}

func TestPortScan(t *testing.T) {
	p := newFakeProc(t)
	p.tcp = []string{
		procNetLine("00000000", 3000, tcpListen, 10),
		procNetLine("0100007F", 5173, tcpListen, 11),
		procNetLine("0100007F", 5173, tcpEstablished, 12),
		procNetLine("010011AC", 8080, tcpListen, 13), // 172.17.0.1
		procNetLine("0200007F", 8081, tcpListen, 14), // 127.0.0.2
		procNetLine("0100007F", 9000, tcpListen, 15), // sandpit-init
		procNetLine("0100007F", 5999, tcpListen, 16), // the display
		procNetLine("0100007F", 4096, tcpListen, 17), // the agent
		procNetLine("0100007F", 7000, tcpListen, 18), // no process
		"garbage\n",
	}
	p.tcp6 = []string{
		procNetLine("00000000000000000000000000000000", 3000, tcpListen, 20),
		procNetLine("00000000000000000000000001000000", 6006, tcpListen, 21),
		procNetLine("0000000000000000FFFF00000100007F", 6007, tcpListen, 22),
		procNetLine("000080FE00000000000000000100007F", 6008, tcpListen, 23), // fe80::
	}
	p.write()
	p.process(1, 1, "/.sandpit/sandpit-init\x00", 15)
	p.process(40, 40, "/usr/local/bin/claude\x00", 17)
	p.process(50, 50, "/usr/bin/node\x00server.js\x00", 10, 20)
	p.process(51, 50, "/usr/bin/worker\x00", 10)
	p.process(60, 60, "next-server (v15)\x1b\x00", 11)
	p.process(61, 61, "nginx: master process\x00", 21)
	p.process(62, 62, "", 22)
	s := &portScanner{procRoot: p.root, self: 1, agentPID: func() int { return 40 }, hidden: []uint16{5999}}
	want := []guestproto.ListenPort{
		{Port: 3000, Process: "node"},
		{Port: 4096, Process: "claude", Agent: true},
		{Port: 5173, Process: "next-server"},
		{Port: 6006, Process: "nginx"},
		{Port: 6007, Process: "comm"},
		{Port: 7000},
	}
	list, err := s.scan()
	if err != nil || list.More || !slices.Equal(list.Ports, want) {
		t.Fatalf("scan: %v\n got %+v\nwant %+v", err, list, want)
	}
	// The next scan reads no file descriptors for the sockets that it
	// knows.
	if err := os.RemoveAll(filepath.Join(p.root, "50")); err != nil {
		t.Fatal(err)
	}
	if list, err = s.scan(); err != nil || !slices.Equal(list.Ports, want) {
		t.Fatalf("second scan: %v, %+v", err, list)
	}

	// A guest with many ports.
	p.tcp = nil
	for i := range 200 {
		p.tcp = append(p.tcp, procNetLine("00000000", uint16(1000+i), tcpListen, uint64(1000+i)))
	}
	p.write()
	list, err = s.scan()
	if err != nil || !list.More || len(list.Ports) != guestproto.MaxPortList || list.Ports[0].Port != 1000 {
		t.Fatalf("many ports: %v, %+v", err, list)
	}

	// No IPv6, and then no table.
	if err := os.Remove(filepath.Join(p.root, "net/tcp6")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.scan(); err != nil {
		t.Fatalf("no tcp6: %v", err)
	}
	if err := os.Remove(filepath.Join(p.root, "net/tcp")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.scan(); err == nil {
		t.Fatal("no error with no socket table")
	}
}

func TestPortProcessName(t *testing.T) {
	p := newFakeProc(t)
	for i, tc := range []struct{ cmdline, want string }{
		{"/usr/bin/python3\x00-m\x00http.server\x00", "python3"},
		{"npm run dev\x00", "npm"},
		{strings.Repeat("é", 40) + "\x00", strings.Repeat("é", 16)},
		{"a\u202eb\x00", "a?b"},
		{"a\xff\x00", "a?"},
		{"/\x00", "comm"},
		{"", "comm"},
	} {
		p.process(100+i, 100+i, tc.cmdline)
		got := portProcessName(p.root, 100+i)
		if got != tc.want {
			t.Errorf("%q: %q, want %q", tc.cmdline, got, tc.want)
		}
		if err := guestproto.WritePortList(&strings.Builder{}, guestproto.PortList{Ports: []guestproto.ListenPort{{Port: 1, Process: got}}}); err != nil {
			t.Errorf("%q: %v", got, err)
		}
	}
}

func TestPortWatchWait(t *testing.T) {
	for _, tc := range []struct{ calm, cost, lookup, least, most time.Duration }{
		{0, 0, 0, portWatchActive, portWatchActive},
		{portWatchCalm - 1, time.Millisecond, 0, portWatchActive, portWatchActive},
		{portWatchCalm, time.Millisecond, 0, portWatchActive, portWatchIdle},
		{0, 50 * time.Millisecond, 0, 5 * time.Second, 5 * time.Second},
		{portWatchCalm, 50 * time.Millisecond, 0, 5 * time.Second, portWatchIdle},
		{0, time.Hour, 0, time.Minute, time.Minute},
		{portWatchCalm, time.Hour, 0, time.Minute, time.Minute},
		// A slow lookup of a program, for example of dockerd.
		{0, 5 * time.Millisecond, 400 * time.Millisecond, 4500 * time.Millisecond, 4500 * time.Millisecond},
		{0, 0, time.Hour, time.Minute, time.Minute},
	} {
		if least, most := portWatchWait(tc.calm, tc.cost, tc.lookup); least != tc.least || most != tc.most {
			t.Errorf("portWatchWait(%v, %v, %v) = %v, %v, want %v, %v", tc.calm, tc.cost, tc.lookup, least, most, tc.least, tc.most)
		}
	}
}

// Activity ends the long wait of a quiet guest, but not the shortest wait.
func TestPortWatchPause(t *testing.T) {
	const ms = time.Millisecond
	open := make(chan struct{})
	yes, no := func() bool { return true }, func() bool { return false }
	start := time.Now()
	if !portWatchPause(30*ms, 10*time.Minute, ms, yes, open, open) || time.Since(start) < 30*ms || time.Since(start) > 5*time.Minute {
		t.Errorf("with activity: %v", time.Since(start))
	}
	n := 0
	if !portWatchPause(ms, 10*time.Minute, ms, func() bool { n++; return n == 5 }, open, open) || n != 5 {
		t.Errorf("activity after some time: %d questions", n)
	}
	start = time.Now()
	if !portWatchPause(10*ms, 50*ms, 20*ms, no, open, open) || time.Since(start) < 50*ms {
		t.Errorf("with no activity: %v", time.Since(start))
	}
	shut := make(chan struct{})
	close(shut)
	if portWatchPause(time.Hour, time.Hour, time.Hour, no, shut, open) || portWatchPause(time.Hour, time.Hour, time.Hour, no, open, shut) {
		t.Error("the wait does not end with the stream or the guest")
	}
}

// The stream has the ports at its start, and a new list for each change.
func TestPortWatch(t *testing.T) {
	if _, err := os.Stat("/proc/net/tcp"); err != nil {
		t.Skip("no /proc/net/tcp")
	}
	p := newFakeProc(t)
	p.tcp = []string{procNetLine("0100007F", 3000, tcpListen, 10)}
	p.write()
	p.process(50, 50, "node\x00", 10)
	g := startGuest(t, guestproto.Config{}, func(o *options) { o.procRoot = p.root })
	st, resp, err := g.client.Stream(guestproto.Request{Op: guestproto.OpPortWatch})
	if err != nil {
		t.Fatalf("%v, %+v", err, resp)
	}
	defer st.Close()
	_ = st.SetReadDeadline(time.Now().Add(20 * time.Second))
	list, err := guestproto.ReadPortList(st)
	if err != nil || !slices.Equal(list.Ports, []guestproto.ListenPort{{Port: 3000, Process: "node"}}) {
		t.Fatalf("first list: %+v, %v", list, err)
	}
	p.tcp = append(p.tcp, procNetLine("00000000", 8000, tcpListen, 11))
	p.write()
	list, err = guestproto.ReadPortList(st)
	if err != nil || len(list.Ports) != 2 || list.Ports[1].Port != 8000 {
		t.Fatalf("second list: %+v, %v", list, err)
	}
	p.tcp = p.tcp[1:]
	p.write()
	list, err = guestproto.ReadPortList(st)
	if err != nil || len(list.Ports) != 1 || list.Ports[0].Port != 8000 {
		t.Fatalf("third list: %+v, %v", list, err)
	}
}

// The scanner finds a real socket of this process.
func TestPortScanReal(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	// The host of the test can have more ports than one list.
	s := &portScanner{procRoot: "/proc", self: -1, agentPID: func() int { return 0 }}
	data, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		t.Skip("no /proc/net/tcp")
	}
	for _, sock := range parseProcNetTCP(data) {
		if sock.state == tcpListen && sock.localPort != port {
			s.hidden = append(s.hidden, sock.localPort)
		}
	}
	list, err := s.scan()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list.Ports, func(p guestproto.ListenPort) bool { return p.Port == port })
	if i < 0 {
		t.Fatalf("no port %d in %+v", port, list)
	}
	if want := portProcessName("/proc", os.Getpid()); list.Ports[i].Process != want {
		t.Errorf("process %q, want %q", list.Ports[i].Process, want)
	}
}
