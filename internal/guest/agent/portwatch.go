//go:build linux

package agent

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Listening ports.
//
// The daemon keeps one guestproto.OpPortWatch stream open while the sandbox
// runs. The guest agent sends the ports that programs of the guest listen
// on, and sends the list again when it changes.
//
// The kernel does not tell when a program starts to listen, so the guest
// agent reads /proc/net/tcp and /proc/net/tcp6 again and again. It keeps the
// cost near zero:
//
//   - It reads the files only while the stream is open.
//   - It waits portWatchActive between two reads while the guest has
//     output or requests, and portWatchIdle when there is none for
//     portWatchCalm. New output and a new request end the long wait: a
//     program that starts to listen mostly tells it on its output.
//   - It waits at least portWatchCostFactor times the duration of the last
//     read, for a guest with many connections.
//   - It looks for the program of a socket one time only, when the socket
//     is new. This takes longer than the read, for example with dockerd,
//     but the next read does not do it again. So the wait after it is only
//     portWatchLookupFactor times its duration, and a port that closes soon
//     does not stay in the list for a minute.
//
// The list has only the ports that a published port can reach: a socket on
// 127.0.0.1, on ::1 or on all addresses. It does not have the sockets of
// sandpit-init, for example the reverse ports of a kit, and not the VNC
// server of the display. A port that a container publishes is in the list:
// dockerd starts docker-proxy for it, and that program listens on the port.
//
// In Linux, a socket table has only the sockets of one network namespace. In
// gVisor, it has the sockets of all namespaces, also of the containers. So
// the guest agent leaves out a socket when all its programs are in another
// namespace: a published port cannot reach it.

const (
	// portWatchActive and portWatchIdle are the times between two reads.
	portWatchActive = 2 * time.Second
	portWatchIdle   = 10 * time.Second
	// portWatchCalm is the time with no output and no request after which
	// the guest is idle.
	portWatchCalm = time.Minute
	// portWatchCostFactor limits the CPU time of the reads to 1 percent.
	portWatchCostFactor = 100
	// portWatchLookupFactor limits the CPU time of the lookups of the
	// programs to 10 percent, for a guest that opens new sockets all the
	// time.
	portWatchLookupFactor = 10
	// maxProcNetTCP is the largest part of a socket table that the guest
	// agent reads. Linux gives the listening sockets first.
	maxProcNetTCP = 4 << 20
)

func init() { registerFeature(guestproto.FeaturePortWatch) }

// portOwner is the program of a listening socket.
type portOwner struct {
	process string
	// own: sandpit-init has the socket. agent: the agent session has it.
	// foreign: only programs in other network namespaces have it.
	own, agent, foreign bool
}

// portScanner reads the listening ports of the guest.
type portScanner struct {
	procRoot string
	// self is the PID of sandpit-init.
	self int
	// agentPID returns the PID of the agent session, or 0.
	agentPID func() int
	// hidden has ports that are not for the user.
	hidden []uint16
	// owners has the program of each socket of the last scan, by inode.
	owners map[uint64]portOwner
	// lookup is the time that the lookups of the programs took since the
	// caller set it to 0.
	lookup time.Duration
}

// portWatch handles guestproto.OpPortWatch. It returns when the daemon
// closes the stream, or when the guest shuts down.
func (a *agent) portWatch(st net.Conn) {
	s := &portScanner{procRoot: a.opts.procRoot, self: os.Getpid(), agentPID: a.agentPID}
	if d := a.displaySupervisor(); d != nil {
		if port, err := strconv.ParseUint(d.port, 10, 16); err == nil {
			s.hidden = append(s.hidden, uint16(port))
		}
	}
	last, err := s.scan()
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("read the socket table: %v", err))
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	if err := guestproto.WritePortList(st, last); err != nil {
		return
	}
	// The daemon writes nothing more. The read ends when it closes the
	// stream.
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_, _ = st.Read(make([]byte, 1))
	}()
	var (
		seen   = a.activity.Load()
		active = time.Now()
		least  = portWatchActive
		most   = portWatchActive
		busy   = func() bool { return a.activity.Load() != seen }
	)
	for portWatchPause(least, most, portWatchActive, busy, closed, a.quit) {
		start := time.Now()
		s.lookup = 0
		list, err := s.next(last)
		if err != nil {
			// The table was there at the first read, so this can end.
			a.log.printf("port watch: read the socket table: %v", err)
			return
		}
		cost := time.Since(start)
		if !list.Equal(last) {
			if err := guestproto.WritePortList(st, list); err != nil {
				if !errors.Is(err, net.ErrClosed) {
					a.log.printf("port watch: %v", err)
				}
				return
			}
			last, active = list, start
		}
		if n := a.activity.Load(); n != seen {
			seen, active = n, start
		}
		least, most = portWatchWait(start.Sub(active), cost-s.lookup, s.lookup)
	}
}

// portWatchWait returns the shortest and the longest time until the next
// read. calm is the time with no activity in the guest, cost is the duration
// of the last read, and lookup the duration of its lookups of programs.
func portWatchWait(calm, cost, lookup time.Duration) (least, most time.Duration) {
	least = max(portWatchActive, min(cost*portWatchCostFactor+lookup*portWatchLookupFactor, time.Minute))
	if calm < portWatchCalm {
		return least, least
	}
	return least, max(least, portWatchIdle)
}

// portWatchPause waits for the time least, and then until busy returns
// true. It waits at most for the time most, and calls busy after each step.
// It returns false when closed or end closes.
func portWatchPause(least, most, step time.Duration, busy func() bool, closed, end <-chan struct{}) bool {
	for wait := least; ; wait = min(step, most) {
		select {
		case <-closed:
			return false
		case <-end:
			return false
		case <-time.After(wait):
		}
		if most -= wait; most <= 0 || busy() {
			return true
		}
	}
}

// agentPID returns the PID of the agent session, or 0 when it does not
// run.
func (a *agent) agentPID() int {
	s := a.execs.get(guestproto.AgentExecID)
	if s == nil {
		return 0
	}
	pid, running := s.runState()
	if !running {
		return 0
	}
	return pid
}

// next reads the ports after the list last. The kernel makes the text of a
// socket table in parts, and a part can leave out a socket that exists (see
// lookupPort). So next reads the table again before it drops a port.
func (s *portScanner) next(last guestproto.PortList) (guestproto.PortList, error) {
	list, err := s.scan()
	if err != nil || list.More {
		return list, err
	}
	for _, p := range last.Ports {
		if !slices.ContainsFunc(list.Ports, func(q guestproto.ListenPort) bool { return q.Port == p.Port }) {
			return s.scan()
		}
	}
	return list, nil
}

// scan reads the socket tables one time and returns the listening ports.
func (s *portScanner) scan() (guestproto.PortList, error) {
	var (
		socks []tcpSocket
		first error
		read  bool
	)
	for _, f := range []string{"net/tcp", "net/tcp6"} {
		data, err := readLimited(filepath.Join(s.procRoot, f), maxProcNetTCP)
		if err != nil {
			// A guest with no IPv6 has no tcp6 file.
			if first == nil {
				first = err
			}
			continue
		}
		read = true
		for _, sock := range parseProcNetTCP(data) {
			if sock.state == tcpListen && sock.loopback && sock.localPort != 0 && !slices.Contains(s.hidden, sock.localPort) {
				socks = append(socks, sock)
			}
		}
	}
	if !read {
		return guestproto.PortList{}, first
	}
	start := time.Now()
	owners := s.findOwners(socks)
	s.owners = owners
	s.lookup += time.Since(start)

	byPort := map[uint16]guestproto.ListenPort{}
	for _, sock := range socks {
		o := owners[sock.inode]
		if o.own || o.foreign {
			continue
		}
		p, ok := byPort[sock.localPort]
		if ok {
			// A program often has one socket for IPv4 and one for IPv6.
			// With two programs, the port is for the user when one of them
			// is not the agent.
			p.Agent = p.Agent && o.agent
			if p.Process == "" {
				p.Process = o.process
			}
		} else {
			p = guestproto.ListenPort{Port: sock.localPort, Process: o.process, Agent: o.agent}
		}
		byPort[sock.localPort] = p
	}
	list := guestproto.PortList{Ports: make([]guestproto.ListenPort, 0, len(byPort))}
	for _, p := range byPort {
		list.Ports = append(list.Ports, p)
	}
	slices.SortFunc(list.Ports, func(a, b guestproto.ListenPort) int { return int(a.Port) - int(b.Port) })
	if len(list.Ports) > guestproto.MaxPortList {
		list.Ports, list.More = list.Ports[:guestproto.MaxPortList], true
	}
	return list, nil
}

// findOwners returns the program of each socket. It takes the programs of
// the sockets that it knows from the last scan. For the other sockets, it
// reads the file descriptors of all processes one time.
func (s *portScanner) findOwners(socks []tcpSocket) map[uint64]portOwner {
	out := make(map[uint64]portOwner, len(socks))
	want := map[string]uint64{}
	for _, sock := range socks {
		if o, ok := s.owners[sock.inode]; ok {
			out[sock.inode] = o
			continue
		}
		out[sock.inode] = portOwner{}
		if sock.inode != 0 {
			want["socket:["+strconv.FormatUint(sock.inode, 10)+"]"] = sock.inode
		}
	}
	if len(want) == 0 {
		return out
	}
	agent := s.agentPID()
	ns := s.netns(s.self)
	for _, pid := range procPIDs(s.procRoot) {
		fdDir := filepath.Join(s.procRoot, strconv.Itoa(pid), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue // the process exited
		}
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			inode, ok := want[link]
			if !ok {
				continue
			}
			if pns := s.netns(pid); ns != "" && pns != "" && pns != ns {
				// Look for a program in this namespace.
				out[inode] = portOwner{foreign: true}
				continue
			}
			// The lowest PID is the parent of a server with workers.
			delete(want, link)
			out[inode] = portOwner{
				process: portProcessName(s.procRoot, pid),
				own:     pid == s.self,
				agent:   agent > 0 && processGroup(s.procRoot, pid) == agent,
			}
		}
		if len(want) == 0 {
			break
		}
	}
	return out
}

// procPIDs returns the PIDs of the proc file system at root, sorted.
func procPIDs(root string) []int {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var pids []int
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && pid > 0 {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	return pids
}

// processGroup returns the process group of pid, or 0. The agent session
// is the leader of its own process group. The shells of the agents put
// each command in another group, so a process of this group is the agent
// itself.
func processGroup(root string, pid int) int {
	data, err := readLimited(filepath.Join(root, strconv.Itoa(pid), "stat"), 4096)
	if err != nil {
		return 0
	}
	_, pgid, _, _, ok := parseProcStat(data)
	if !ok {
		return 0
	}
	return pgid
}

// netns returns the network namespace of a process, for example net:[2], or
// "" when the process ended.
func (s *portScanner) netns(pid int) string {
	link, err := os.Readlink(filepath.Join(s.procRoot, strconv.Itoa(pid), "ns", "net"))
	if err != nil {
		return ""
	}
	return link
}

// portProcessName returns the name of the program of pid for a PortList:
// the file name of the first argument, else the command name. A program can
// change both, so the name is only for the user to read.
func portProcessName(root string, pid int) string {
	data, _ := readLimited(filepath.Join(root, strconv.Itoa(pid), "cmdline"), 4096)
	name, _, _ := strings.Cut(string(data), "\x00")
	// A program that writes its title gives, for example,
	// "nginx: master process".
	if f := strings.Fields(name); len(f) > 0 {
		name = strings.TrimSuffix(filepath.Base(f[0]), ":")
	}
	if name == "" || name == "." || name == "/" {
		comm, _ := readLimited(filepath.Join(root, strconv.Itoa(pid), "comm"), 64)
		name = strings.TrimSpace(string(comm))
	}
	name = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(name, "?"))
	for len(name) > guestproto.MaxPortProcess {
		_, n := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-n]
	}
	return name
}
