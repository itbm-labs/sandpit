// Package helperproto is the protocol between the daemon and the jailed
// helper (sandpit-vmm) of a sandbox.
//
// The helper listens on a Unix socket in the runtime folder of the sandbox
// (helper.sock). The daemon connects to it, also again after a daemon
// restart. The helper accepts only the same user (peer credentials), and
// keeps one session: a new session replaces the old one.
//
// After the connection opens, the helper writes a Hello and the daemon
// writes a HelloAck, each as a frame. Then both sides run a yamux session on
// the connection. The daemon is the yamux client and the helper is the yamux
// server. The Hello names the features of the helper. The Hello of a
// microVM helper also has FeatureVM and the Backend "libkrun" (Linux),
// "vz" (macOS) or "openvmm" (Windows). The microVM driver refuses a helper
// with another Backend.
//
// Streams:
//
//   - The helper opens one stream for each guest TCP connection (type "tcp")
//     and each DNS query (type "dns"). The stream starts with a StreamHeader
//     frame.
//   - For "tcp", the stream then carries the raw bytes of the guest
//     connection in both directions. The helper has already completed the
//     TCP handshake with the guest.
//   - For "dns", the helper writes one frame with the DNS message, and the
//     daemon writes one frame with the answer, then closes the stream. An
//     empty answer frame means "drop the query".
//   - With FeatureDropReport, the helper opens a stream of the type "drop"
//     for packets of the guest that it dropped: UDP other than DNS, and
//     ICMP echo requests. The stream has only the header.
//   - The daemon opens a "control" stream for each control request. It
//     writes one ControlRequest frame and reads one ControlResponse frame.
//
// A frame is a 4-byte big-endian length and the payload. Headers, Hello and
// control messages are JSON. A frame larger than MaxFrame is an error.
package helperproto

import (
	"io"
	"net"
	"net/netip"
	"time"
)

// Version is the protocol version.
const Version = 1

// MaxFrame is the largest frame. The data from the helper comes from the
// guest network, so the daemon treats it as untrusted.
const MaxFrame = 64 << 10

// Stream types.
const (
	TypeTCP     = "tcp"
	TypeDNS     = "dns"
	TypeControl = "control"
	TypeDrop    = "drop"
)

// Hello is the first frame from the helper.
type Hello struct {
	Version   int    `json:"version"`
	SandboxID string `json:"sandbox_id"`
	HelperPID int    `json:"helper_pid"`
	GuestPID  int    `json:"guest_pid,omitempty"`
	// Features are the features of the helper. Server adds the features
	// of the protocol to the features that the caller gives, for example
	// FeatureVM.
	Features []string `json:"features,omitempty"`
	// Backend is the kind of helper: "gvisor", "libkrun", "vz" or
	// "openvmm". An older gVisor helper sends no Backend. The daemon
	// refuses a helper whose Backend is not the backend of the sandbox.
	Backend string `json:"backend,omitempty"`
}

// HelloAck is the answer of the daemon.
type HelloAck struct {
	Version int    `json:"version"`
	Error   string `json:"error,omitempty"`
	// Features are the features of the daemon.
	Features []string `json:"features,omitempty"`
}

// Features of the protocol. A session uses a feature only when the Hello
// and the HelloAck both name it, so that a daemon and a helper of other
// versions still work together.
const (
	// FeatureHalfClose: a yamux close of a stream is a half-close with no
	// time limit. The side that closes first can still read, as long as
	// the other side sends. Each side ends its streams itself: the daemon
	// closes a stream when its handler ends, and then reads it until the
	// helper ends it; the helper ends a guest connection when the guest
	// closes it, when the daemon no longer reads it, or when the guest is
	// idle after the daemon closed its side. With no such feature, yamux
	// resets a stream 5 minutes after the first close (StreamCloseTimeout),
	// also while data still flows.
	FeatureHalfClose = "half-close"
	// FeatureDropReport: the daemon takes streams of the type TypeDrop.
	FeatureDropReport = "drop-report"
	// FeatureVM: the helper starts the guest as a microVM, not as a gVisor
	// sandbox. The helper is the VMM.
	FeatureVM = "vm"
)

// StreamHeader is the first frame of a stream.
type StreamHeader struct {
	Type string `json:"type"`
	// Src is the guest address and port.
	Src netip.AddrPort `json:"src"`
	// Dst is the destination that the guest asked for.
	Dst netip.AddrPort `json:"dst"`
	// Transport is "udp" or "tcp" for a DNS query, and "udp" or "icmp" for
	// dropped packets.
	Transport string `json:"transport,omitempty"`
	// Count is the number of dropped packets since the last report for the
	// destination, for TypeDrop.
	Count uint64 `json:"count,omitempty"`
}

// Control operations.
const (
	OpStatus   = "status"
	OpStats    = "stats"
	OpShutdown = "shutdown"
	// OpReviewRefresh makes the kernel forget the names that the review
	// overlay of a gVisor sandbox keeps and that no program uses. The
	// sandbox then sees the files that a host program replaced, made or
	// removed. The answer is not OK for a sandbox with no review overlay,
	// and from an older helper.
	OpReviewRefresh = "review-refresh"
)

// ReviewRefreshTimeout limits the time of one OpReviewRefresh in the helper.
// It is long, because a sync of the host can hold the overlay while it
// writes much data to a slow disk.
const ReviewRefreshTimeout = 2 * time.Minute

// ControlRequest is a control request from the daemon.
type ControlRequest struct {
	Op string `json:"op"`
	// TimeoutMS is the time that the guest gets to stop, for OpShutdown.
	// For all operations, the daemon waits this time longer for the answer.
	TimeoutMS int `json:"timeout_ms,omitempty"`
}

// ControlResponse is the answer of the helper.
type ControlResponse struct {
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
	State     string `json:"state,omitempty"` // "running" or "stopped"
	GuestPID  int    `json:"guest_pid,omitempty"`
	StartedAt int64  `json:"started_at,omitempty"` // Unix seconds
	// Counters for OpStats.
	TCPFlows     uint64 `json:"tcp_flows,omitempty"`
	DNSQueries   uint64 `json:"dns_queries,omitempty"`
	UDPDropped   uint64 `json:"udp_dropped,omitempty"`
	ICMPDropped  uint64 `json:"icmp_dropped,omitempty"`
	OtherDropped uint64 `json:"other_dropped,omitempty"`
	// MemoryBytes is the memory that the sandbox uses on the host, for
	// OpStats. Zero means that the helper does not know it.
	MemoryBytes int64 `json:"memory_bytes,omitempty"`
	// MemorySource tells how the helper measured MemoryBytes:
	// MemorySourceCgroup, MemorySourcePSS or MemorySourceRSS.
	MemorySource string `json:"memory_source,omitempty"`
	// MemoryWorkingSet is the part of MemoryBytes that the kernel of the
	// host cannot free at once, for OpStats of the gVisor helper with
	// MemorySourceCgroup: MemoryBytes without the file cache that nobody
	// used for some time (inactive_file). Zero means that the helper does
	// not know it. An older helper does not send it.
	MemoryWorkingSet int64 `json:"memory_working_set,omitempty"`
	// CPUNanos is the CPU time in nanoseconds that the sandbox used on
	// the host since it started, for OpStats. Zero means that the helper
	// does not know it. An older helper does not send it.
	CPUNanos int64 `json:"cpu_nanos,omitempty"`
	// CPUSource tells how the helper measured CPUNanos: CPUSourceCgroup,
	// CPUSourceProc or CPUSourceRusage.
	CPUSource string `json:"cpu_source,omitempty"`
	// MemoryKills is the number of processes of the sandbox that the kernel
	// of the host killed because of the memory since the sandbox started,
	// for OpStats of the gVisor helper. MemoryKilledAt is the time of the
	// last one in Unix milliseconds, and MemoryKillReason is
	// MemoryKillLimit or MemoryKillHost. An older helper does not send
	// them.
	MemoryKills      int64  `json:"memory_kills,omitempty"`
	MemoryKilledAt   int64  `json:"memory_killed_at,omitempty"`
	MemoryKillReason string `json:"memory_kill_reason,omitempty"`
}

// Reasons of ControlResponse.MemoryKillReason. They are the same as in the
// file that tells why a sandbox stopped (vmmconf.StopInfo).
const (
	// MemoryKillLimit: the sandbox reached its own memory limit.
	MemoryKillLimit = "memory-limit"
	// MemoryKillHost: the host had no free memory.
	MemoryKillHost = "host-memory"
)

// Sources of ControlResponse.MemoryBytes.
const (
	// MemorySourceCgroup is memory.current of the cgroup of the sandbox.
	MemorySourceCgroup = "cgroup"
	// MemorySourcePSS is the sum of the proportional set sizes of the
	// sandbox processes.
	MemorySourcePSS = "pss"
	// MemorySourceRSS is the resident set size of the helper process.
	MemorySourceRSS = "rss"
)

// Sources of ControlResponse.CPUNanos.
const (
	// CPUSourceCgroup is the CPU time of the cgroup of the sandbox.
	CPUSourceCgroup = "cgroup"
	// CPUSourceProc is the sum of the user and system times of the
	// sandbox processes in /proc.
	CPUSourceProc = "proc"
	// CPUSourceRusage is the resource use of the helper process, which
	// runs the virtual CPUs of a microVM.
	CPUSourceRusage = "rusage"
)

// WriteFrame writes one frame.
func WriteFrame(w io.Writer, payload []byte) error { return writeFrame(w, payload) }

// ReadFrame reads one frame. It refuses frames larger than MaxFrame.
func ReadFrame(r io.Reader) ([]byte, error) { return readFrame(r) }

// WriteJSON writes v as a JSON frame.
func WriteJSON(w io.Writer, v any) error { return writeJSON(w, v) }

// ReadJSON reads a JSON frame into v. Unknown fields are allowed.
func ReadJSON(r io.Reader, v any) error { return readJSON(r, v) }

// Session is a yamux session with typed streams.
type Session struct{ impl *session }

// Client starts the daemon side on conn: it reads Hello, checks the version,
// writes HelloAck and starts yamux as client.
func Client(conn net.Conn) (*Session, Hello, error) { return client(conn) }

// Server starts the helper side on conn: it writes hello, reads HelloAck and
// starts yamux as server.
func Server(conn net.Conn, hello Hello) (*Session, error) { return server(conn, hello) }

// PeerHas tells if the other side of the session has the feature.
func (s *Session) PeerHas(feature string) bool { return hasFeature(s.impl.peer, feature) }

// Accept waits for the next stream that the peer opens, and reads its header.
func (s *Session) Accept() (StreamHeader, net.Conn, error) { return s.impl.accept() }

// Open opens a stream and writes its header.
func (s *Session) Open(h StreamHeader) (net.Conn, error) { return s.impl.open(h) }

// Control sends one control request on a new stream.
func (s *Session) Control(req ControlRequest) (ControlResponse, error) { return s.impl.control(req) }

// Close closes the session and the connection.
func (s *Session) Close() error { return s.impl.close() }

// Done is closed when the session ends.
func (s *Session) Done() <-chan struct{} { return s.impl.done() }
