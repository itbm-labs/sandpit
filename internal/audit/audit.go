// Package audit writes and reads the network decision log.
//
// Each record has the time, sandbox, host, IP address, port, path type,
// decision, rule ID, bytes and duration. Intercepted HTTP records also have
// the method, path and status, and MCP call records have the MCP server,
// tool and method. The log is a JSON lines file with size-based
// rotation. Each record is also sent on the event bus as a
// "network.decision" event. Records never contain header values or secrets.
package audit

import (
	"log/slog"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
)

// PathType is the path of a connection through the gateway.
type PathType string

// Path types.
const (
	PathForward     PathType = "forward"     // HTTP proxy (CONNECT or absolute URL)
	PathIntercepted PathType = "intercepted" // TLS decrypted for a binding or an HTTP rule
	PathTransparent PathType = "transparent" // no proxy settings; host from SNI or Host
	PathTCP         PathType = "tcp"         // raw TCP; host from the DNS map or the IP
	PathDNS         PathType = "dns"         // a DNS query
	PathMirror      PathType = "mirror"      // the registry mirror of the gateway
	PathMCP         PathType = "mcp"         // the MCP gateway of the sandbox
	PathHostPort    PathType = "host-port"   // a guest connection to a host port
	PathUDP         PathType = "udp"         // dropped UDP packets other than DNS
	PathICMP        PathType = "icmp"        // dropped ICMP echo requests (ping)
)

// Record kinds.
const (
	KindNetwork          = "network"
	KindCredentialMisuse = "credential-misuse"
	// KindMCPCall is a call to a tool or a method of an MCP server.
	KindMCPCall = "mcp-call"
)

// Record is one decision.
type Record struct {
	Time          time.Time `json:"time"`
	Sandbox       string    `json:"sandbox"`
	Host          string    `json:"host"`
	IP            string    `json:"ip,omitempty"`
	Port          uint16    `json:"port"`
	PathType      PathType  `json:"path_type"`
	Decision      string    `json:"decision"` // "allow" or "deny"
	RuleID        string    `json:"rule_id"`
	Reason        string    `json:"reason,omitempty"`
	Kind          string    `json:"kind,omitempty"`
	BytesSent     int64     `json:"bytes_sent"`
	BytesReceived int64     `json:"bytes_received"`
	DurationMS    int64     `json:"duration_ms"`
	Method        string    `json:"method,omitempty"`
	Path          string    `json:"path,omitempty"`
	Status        int       `json:"status,omitempty"`
	// Count is the number of records that this summary record stands for
	// (see Limiter). It is 0 in all other records. The host of a summary can
	// be ManyHosts.
	Count int `json:"count,omitempty"`
	// Since is the time of the first record that a summary record stands
	// for.
	Since time.Time `json:"since,omitzero"`
	// MCPServer, MCPTool and MCPMethod name the MCP server, the tool and
	// the JSON-RPC method of a KindMCPCall record. They never hold the
	// arguments or the result of a call.
	MCPServer string `json:"mcp_server,omitempty"`
	MCPTool   string `json:"mcp_tool,omitempty"`
	MCPMethod string `json:"mcp_method,omitempty"`
}

// Query selects records.
type Query struct {
	Sandbox  string
	Decision string
	Since    time.Time
	// Until selects the records at this time or before it. Zero selects
	// all.
	Until time.Time
	// Match selects the records for which it is true. Nil selects all.
	Match func(Record) bool
	// Limit is the maximum number of records, the newest ones. 0 means 100.
	Limit int
}

// Options configure a Log.
type Options struct {
	// Path is the JSON lines file.
	Path string
	// MaxBytes rotates the file at this size. The default is 64 MiB. The log
	// keeps one old file, Path + ".1".
	MaxBytes int64
	// Bus receives a TypeNetworkDecision event for each record. It can be nil.
	Bus *events.Bus
	// Logger gets a line when the log loses records, and a line when the
	// writes work again. It can be nil.
	Logger *slog.Logger
}

// Status tells if the log lost records since Open.
type Status struct {
	// Lost is the number of records that Write could not write.
	Lost int64
	// Failing is true when the write of the last record failed.
	Failing bool
	// Error is the last write error, and LastLost its time.
	Error    string
	LastLost time.Time
}

// Log is the audit log. It is safe for concurrent use.
type Log struct{ impl *log }

// Open opens or makes the log file with mode 0600.
func Open(opts Options) (*Log, error) { return open(opts) }

// Write adds a record. It sets Time if it is zero, and Kind if it is empty.
// It never blocks on the event bus. A record that it cannot write is lost:
// Status counts it, and the event bus still gets it.
func (l *Log) Write(r Record) { l.impl.write(r) }

// Status tells if the log lost records.
func (l *Log) Status() Status { return l.impl.getStatus() }

// Query returns the matching records, oldest first. It reads the current and
// the rotated file. The Limiters of the log first write their open summaries,
// so that the counts of the records are complete.
func (l *Log) Query(q Query) ([]Record, error) { return l.impl.query(q) }

// Close writes the open summaries of the Limiters, and closes the file.
func (l *Log) Close() error { return l.impl.close() }
