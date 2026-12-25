//go:build linux

package agent

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const sampleTCP = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 11111 1 0000000000000000 100 0 0 10 0
   1: 0200A8C0:D431 0100A8C0:01BB 01 00000000:00000000 02:000A7B2C 00000000  1000        0 22222 2 0000000000000000 20 4 30 10 -1
   2: 0200A8C0:D432 0100A8C0:01BB 06 00000000:00000000 03:00001770 00000000     0        0 0 3 0000000000000000
   3: 0200A8C0:0BB8 0100A8C0:01BB 02 00000000:00000000 00:00000000 00000000  1001        0 33333 1 0000000000000000 100 0 0 10 0
garbage line
   4: zz:zz 0100A8C0:01BB 02 00000000:00000000 00:00000000 00000000  1001        0 44444 1
`

const sampleTCP6 = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0000000000000000FFFF00000200A8C0:9C40 0000000000000000FFFF00000100A8C0:0050 01 00000000:00000000 00:00000000 00000000  1000        0 55555 1 0000000000000000 20 4 0 10 -1
`

func TestParseProcNetTCP(t *testing.T) {
	socks := parseProcNetTCP([]byte(sampleTCP))
	if len(socks) != 4 {
		t.Fatalf("got %d sockets: %+v", len(socks), socks)
	}
	if s := socks[1]; s.localPort != 0xD431 || s.state != tcpEstablished || s.uid != 1000 || s.inode != 22222 {
		t.Fatalf("bad socket %+v", s)
	}
	six := parseProcNetTCP([]byte(sampleTCP6))
	if len(six) != 1 || six[0].localPort != 40000 || six[0].inode != 55555 {
		t.Fatalf("bad tcp6 %+v", six)
	}
	all := append(socks, six...)
	// Port 3000 has a listening socket and a connection: the connection wins.
	if s, ok := pickSocket(all, 3000); !ok || s.inode != 33333 {
		t.Fatalf("got %+v %v", s, ok)
	}
	// A TIME_WAIT socket has inode 0 and no process.
	if _, ok := pickSocket(all, 0xD432); ok {
		t.Fatal("found a socket with inode 0")
	}
	if s, ok := pickSocket(all, 40000); !ok || s.inode != 55555 {
		t.Fatalf("tcp6: %+v %v", s, ok)
	}
	if _, ok := pickSocket(all, 1); ok {
		t.Fatal("found a socket for an unknown port")
	}
}

func TestLookupPortFakeProc(t *testing.T) {
	proc := t.TempDir()
	writeTestFile(t, filepath.Join(proc, "net/tcp"), sampleTCP, 0o644)
	writeTestFile(t, filepath.Join(proc, "net/tcp6"), sampleTCP6, 0o644)
	for _, pid := range []string{"7", "42", "self"} {
		if err := os.MkdirAll(filepath.Join(proc, pid, "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink("socket:[99]", filepath.Join(proc, "7", "fd", "3"))
	_ = os.Symlink("socket:[22222]", filepath.Join(proc, "42", "fd", "5"))
	writeTestFile(t, filepath.Join(proc, "42", "cmdline"), "curl\x00-s\x00https://example.com/\x1b[2J\x00", 0o644)
	writeTestFile(t, filepath.Join(proc, "42", "status"), "Name:\tcurl\nUid:\t1000\t1000\t1000\t1000\n", 0o644)
	info, err := lookupPort(proc, 0xD431)
	if err != nil {
		t.Fatal(err)
	}
	if info.PID != 42 || info.UID != 1000 || info.Command != "curl -s https://example.com/?[2J" {
		t.Fatalf("got %+v", info)
	}
	if _, err := lookupPort(proc, 3000); err == nil {
		t.Fatal("found a process for a socket that no process has")
	}
}

func TestLookupPortReal(t *testing.T) {
	if _, err := os.Stat("/proc/net/tcp"); err != nil {
		t.Skip("no /proc/net/tcp")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	port := uint16(c.LocalAddr().(*net.TCPAddr).Port)
	info, err := lookupPort("/proc", port)
	if err != nil {
		t.Fatal(err)
	}
	if info.PID != os.Getpid() || info.UID != os.Getuid() {
		t.Fatalf("got %+v, want pid %d", info, os.Getpid())
	}
	if !strings.Contains(info.Command, filepath.Base(os.Args[0])) {
		t.Fatalf("command %q", info.Command)
	}
}

func TestCleanCommand(t *testing.T) {
	long := strings.Repeat("é", 200)
	got := cleanCommand(long)
	if len(got) > maxCommandLen || !strings.HasPrefix(long, got) {
		t.Fatalf("bad cut: %d bytes", len(got))
	}
	if got := cleanCommand("a\xffb\nc"); got != "a?b?c" {
		t.Fatalf("got %q", got)
	}
}

func FuzzParseProcNetTCP(f *testing.F) {
	f.Add([]byte(sampleTCP))
	f.Add([]byte(sampleTCP6))
	f.Add([]byte("0: :FFFFF 0 0 0 0 0 0 0 0\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		socks := parseProcNetTCP(data)
		for _, s := range socks {
			if _, ok := pickSocket(socks, s.localPort); !ok && s.inode != 0 {
				t.Fatalf("pickSocket lost %+v", s)
			}
		}
		_ = strconv.Itoa(len(socks))
	})
}

func TestParseProcStat(t *testing.T) {
	for _, tt := range []struct {
		in    string
		state byte
		pgid  int
		sid   int
		tty   bool
		ok    bool
	}{
		{"42 (sleep) S 1 42 42 0 -1 4194560 100", 'S', 42, 42, false, true},
		{"43 (a b) c) R 42 40 39 0", 'R', 40, 39, false, true},
		{"44 (zz) Z 1 44 44", 'Z', 44, 44, false, true},
		{"45 (x) S 1", 0, 0, 0, false, false},
		{"46 no-paren S 1 2 3", 0, 0, 0, false, false},
		{"47 (x) S 1 nan 3", 0, 0, 0, false, false},
		{"48 (bash) S 1 48 48 34816 48 4194560", 'S', 48, 48, true, true},
		{"49 (x) S 1 2", 0, 0, 0, false, false},
		{"50 (x) S 1 2 nan", 0, 0, 0, false, false},
	} {
		state, pgid, sid, tty, ok := parseProcStat([]byte(tt.in))
		if state != tt.state || pgid != tt.pgid || sid != tt.sid || tty != tt.tty || ok != tt.ok {
			t.Errorf("parseProcStat(%q) = %c, %d, %d, %v, %v", tt.in, state, pgid, sid, tty, ok)
		}
	}
}

func TestListProcsFakeProc(t *testing.T) {
	root := t.TempDir()
	for name, stat := range map[string]string{
		"1":  "1 (sandpit-init) S 0 1 1 0",
		"42": "42 (sleep) S 1 42 42 0",
		"43": "43 (zombie) Z 1 43 43 0",
		"44": "44 (sh) R 42 42 42 0",
		// Threads of the kernel of a microVM.
		"2":   "2 (kthreadd) S 0 0 0 0 -1 2129984 0 0",
		"17":  "17 (kworker/0:1-events) I 2 0 0 0 -1 69238880 0 0",
		"45":  "45 (bad",
		"46":  "46 (x) S 1 46 46 34816 46 4194560 0 0",
		"net": "",
	} {
		writeTestFile(t, filepath.Join(root, name, "stat"), stat, 0o644)
	}
	writeTestFile(t, filepath.Join(root, "uptime"), "1 1", 0o644)
	procs, err := listProcs(root)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]int{42: 42, 44: 42, 46: 46}
	if len(procs) != len(want) {
		t.Fatalf("got %+v, want %v", procs, want)
	}
	for _, p := range procs {
		if want[p.pid] != p.pgid {
			t.Errorf("got %+v, want %v", procs, want)
		}
	}
	if _, err := listProcs(filepath.Join(root, "none")); err == nil {
		t.Error("no error for a missing proc folder")
	}
}
