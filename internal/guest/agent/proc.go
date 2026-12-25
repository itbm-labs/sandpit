//go:build linux

package agent

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// TCP states of /proc/net/tcp.
const (
	tcpEstablished = 0x01
	tcpSynSent     = 0x02
	tcpListen      = 0x0a
)

// maxCommandLen is the longest command text of a process lookup.
const maxCommandLen = 256

// tcpSocket is one line of /proc/net/tcp or /proc/net/tcp6.
type tcpSocket struct {
	localPort uint16
	// loopback tells that a connection to 127.0.0.1 or ::1 can get to the
	// local address.
	loopback bool
	state    uint8
	uid      int
	inode    uint64
}

// loopbackAddrs are the local addresses of a socket table that a connection
// to the loopback address of the guest can get to. The kernel writes an
// address as 32-bit numbers in the byte order of the CPU, which is
// little-endian on all CPUs that Sandpit supports.
var loopbackAddrs = map[string]bool{
	"00000000":                         true, // 0.0.0.0
	"0100007F":                         true, // 127.0.0.1
	"00000000000000000000000000000000": true, // ::
	"00000000000000000000000001000000": true, // ::1
	"0000000000000000FFFF000000000000": true, // ::ffff:0.0.0.0
	"0000000000000000FFFF00000100007F": true, // ::ffff:127.0.0.1
}

// parseProcNetTCP reads the lines of /proc/net/tcp or /proc/net/tcp6. It
// skips lines that it cannot read.
func parseProcNetTCP(data []byte) []tcpSocket {
	var out []tcpSocket
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 4096), 64<<10)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		// sl local_address rem_address st tx:rx tr:when retrnsmt uid timeout inode
		if len(f) < 10 || !strings.HasSuffix(f[0], ":") {
			continue
		}
		i := strings.LastIndexByte(f[1], ':')
		if i < 0 {
			continue
		}
		port, err := strconv.ParseUint(f[1][i+1:], 16, 16)
		if err != nil {
			continue
		}
		st, err := strconv.ParseUint(f[3], 16, 8)
		if err != nil {
			continue
		}
		uid, err := strconv.Atoi(f[7])
		if err != nil || uid < 0 {
			continue
		}
		inode, err := strconv.ParseUint(f[9], 10, 64)
		if err != nil {
			continue
		}
		out = append(out, tcpSocket{localPort: uint16(port), loopback: loopbackAddrs[strings.ToUpper(f[1][:i])], state: uint8(st), uid: uid, inode: inode})
	}
	return out
}

// pickSocket returns the best socket with the local port: a connection
// before a listening socket. A socket with inode 0 (for example TIME_WAIT)
// has no process.
func pickSocket(socks []tcpSocket, port uint16) (tcpSocket, bool) {
	best, rank := tcpSocket{}, -1
	for _, s := range socks {
		if s.localPort != port || s.inode == 0 {
			continue
		}
		r := 1
		switch s.state {
		case tcpEstablished, tcpSynSent:
			r = 3
		case tcpListen:
			r = 0
		}
		if r > rank {
			best, rank = s, r
		}
	}
	return best, rank >= 0
}

// lookupPortTries is the number of times that lookupPort reads the socket
// tables before it reports that no socket has the port.
const lookupPortTries = 3

// processInfo is the result of a process lookup.
type processInfo struct {
	PID     int
	Command string
	UID     int
}

// lookupPort finds the guest process that owns the TCP socket with the
// local port.
//
// The kernel makes the text of /proc/net/tcp in parts, one part for each
// read. When other sockets open or close between two parts, the text can
// leave out a socket that exists. Thus lookupPort reads the files again
// when it finds no socket, at most lookupPortTries times.
func lookupPort(procRoot string, port uint16) (processInfo, error) {
	var (
		sock tcpSocket
		ok   bool
	)
	for try := 0; try < lookupPortTries && !ok; try++ {
		var socks []tcpSocket
		for _, f := range []string{"net/tcp", "net/tcp6"} {
			data, err := readLimited(filepath.Join(procRoot, f), 64<<20)
			if err == nil {
				socks = append(socks, parseProcNetTCP(data)...)
			}
		}
		sock, ok = pickSocket(socks, port)
	}
	if !ok {
		return processInfo{}, fmt.Errorf("no TCP socket with local port %d", port)
	}
	pid, err := findSocketPID(procRoot, sock.inode)
	if err != nil {
		return processInfo{UID: sock.uid}, err
	}
	info := processInfo{PID: pid, UID: sock.uid, Command: processCommand(procRoot, pid)}
	if uid, ok := processUID(procRoot, pid); ok {
		info.UID = uid
	}
	return info, nil
}

func readLimited(p string, n int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, n))
}

// findSocketPID returns the lowest PID that has a file descriptor for the
// socket inode.
func findSocketPID(procRoot string, inode uint64) (int, error) {
	want := "socket:[" + strconv.FormatUint(inode, 10) + "]"
	for _, pid := range procPIDs(procRoot) {
		fdDir := filepath.Join(procRoot, strconv.Itoa(pid), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			if link, err := os.Readlink(filepath.Join(fdDir, fd.Name())); err == nil && link == want {
				return pid, nil
			}
		}
	}
	return 0, errors.New("no process has the socket")
}

// processCommand returns the command line of pid, with spaces between the
// arguments, cut to maxCommandLen bytes. Control characters become "?".
func processCommand(procRoot string, pid int) string {
	data, err := readLimited(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"), 8192)
	if err != nil {
		return ""
	}
	data = bytes.TrimRight(data, "\x00")
	if len(data) == 0 {
		comm, err := readLimited(filepath.Join(procRoot, strconv.Itoa(pid), "comm"), 64)
		if err != nil {
			return ""
		}
		data = []byte("[" + strings.TrimSpace(string(comm)) + "]")
	}
	return cleanCommand(string(bytes.ReplaceAll(data, []byte{0}, []byte{' '})))
}

func cleanCommand(s string) string {
	s = strings.ToValidUTF8(s, "?")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return '?'
		}
		return r
	}, s)
	if len(s) > maxCommandLen {
		cut := maxCommandLen
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return s
}

// processUID returns the real UID of pid from /proc/<pid>/status.
func processUID(procRoot string, pid int) (int, bool) {
	data, err := readLimited(filepath.Join(procRoot, strconv.Itoa(pid), "status"), 64<<10)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "Uid:"); ok {
			f := strings.Fields(rest)
			if len(f) > 0 {
				if uid, err := strconv.Atoi(f[0]); err == nil && uid >= 0 {
					return uid, true
				}
			}
		}
	}
	return 0, false
}

// procInfo is a process of the proc file system.
type procInfo struct {
	pid  int
	pgid int
	sid  int  // the session ID
	tty  bool // it has a controlling terminal
}

// listProcs returns the processes of the proc file system at root, but not
// PID 1, which is sandpit-init, not zombies, which have exited, and not the
// threads of the kernel of a microVM, which no signal can end.
func listProcs(root string) ([]procInfo, error) {
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []procInfo
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, e.Name(), "stat"))
		if err != nil {
			continue // the process exited
		}
		state, pgid, sid, tty, ok := parseProcStat(data)
		if !ok || state == 'Z' || state == 'X' || isKernelThread(data) {
			continue
		}
		out = append(out, procInfo{pid: pid, pgid: pgid, sid: sid, tty: tty})
	}
	return out, nil
}

// kernelThreadFlag is PF_KTHREAD of Linux, a bit of the field flags of
// /proc/PID/stat.
const kernelThreadFlag = 0x00200000

// isKernelThread tells if a /proc/PID/stat file is the one of a thread of the
// kernel, for example kthreadd or kworker/0:1.
func isKernelThread(data []byte) bool {
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return false
	}
	// state ppid pgrp session tty_nr tpgid flags ...
	f := bytes.Fields(data[i+1:])
	if len(f) < 7 {
		return false
	}
	flags, err := strconv.ParseUint(string(f[6]), 10, 32)
	return err == nil && flags&kernelThreadFlag != 0
}

// parseProcStat reads the state, the process group ID and the session ID of
// a /proc/PID/stat file, and tells if the process has a controlling
// terminal. The command name can hold any byte, also spaces and ')', so
// the fields start after the last ')'.
func parseProcStat(data []byte) (state byte, pgid, sid int, tty, ok bool) {
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return 0, 0, 0, false, false
	}
	// state ppid pgrp session tty_nr ...
	f := strings.Fields(string(data[i+1:]))
	if len(f) < 4 || len(f[0]) != 1 {
		return 0, 0, 0, false, false
	}
	pg, err := strconv.Atoi(f[2])
	if err != nil {
		return 0, 0, 0, false, false
	}
	s, err := strconv.Atoi(f[3])
	if err != nil {
		return 0, 0, 0, false, false
	}
	return f[0][0], pg, s, len(f) > 4 && f[4] != "0", true
}
