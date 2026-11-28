// Package guestproto is the protocol between the daemon and sandpit-init,
// the guest agent.
//
// The gVisor backend uses a Unix socket: sandpit-init listens on
// /run/sandpit/agent.sock in the guest, and the host sees this socket in the
// runtime folder of the sandbox. The microVM backends (phase 2) use vsock
// with the same protocol.
//
// The daemon runs a yamux client on the connection, and opens one stream for
// each call. The guest never opens a stream: the daemon ends the session
// when it does. A stream starts with a Request frame from the daemon and a
// Response frame from the guest. Some calls then carry more data:
//
//   - OpExecAttach: frames in both directions (see Frame types).
//   - OpFilesGet: a tar stream from the guest, then EOF.
//   - OpFilesPut: a tar stream from the daemon; the daemon closes its write
//     side, and the guest writes a second Response frame when it is done.
//
// A frame is a 4-byte big-endian length and the payload. Request and
// Response are JSON. All data from the guest is untrusted.
package guestproto

import (
	"io"
	"net"
)

// Version is the protocol version.
const Version = 1

// MaxFrame is the largest frame.
const MaxFrame = 1 << 20

// ListenPath is the guest path of the agent socket.
const ListenPath = "/run/sandpit/agent.sock"

// GuestDir is the read-only folder in the guest with the config and the CA
// certificate.
const GuestDir = "/.sandpit"

// ConfigPath is the guest path of the Config file.
const ConfigPath = GuestDir + "/config.json"

// CACertPath is the guest path of the Sandpit CA certificate.
const CACertPath = GuestDir + "/ca.pem"

// AgentExecID is the ID of the agent session.
const AgentExecID = "agent"

// Operations.
const (
	OpHello         = "hello"
	OpHealth        = "health"
	OpExecStart     = "exec.start"
	OpExecAttach    = "exec.attach"
	OpExecStatus    = "exec.status"
	OpExecSignal    = "exec.signal"
	OpExecResize    = "exec.resize"
	OpFilesGet      = "files.get"
	OpFilesPut      = "files.put"
	OpProcessLookup = "process.lookup"
	OpShutdown      = "shutdown"
)

// Config is the guest configuration. The backend writes it to ConfigPath
// as JSON before the guest starts.
type Config struct {
	SandboxID string `json:"sandbox_id"`
	Name      string `json:"name"`
	Hostname  string `json:"hostname"`
	// AgentUser is the non-root user that runs the agent, normally "agent".
	// sandpit-init makes the user if the template has no such user.
	AgentUser string `json:"agent_user"`
	AgentUID  int    `json:"agent_uid"`
	AgentGID  int    `json:"agent_gid"`
	AgentHome string `json:"agent_home"`
	// Workdir is where the agent starts.
	Workdir string `json:"workdir"`
	// AgentCommand is the agent start command and its arguments.
	AgentCommand []string `json:"agent_command"`
	// AgentAutostart starts the agent session at boot.
	AgentAutostart bool `json:"agent_autostart"`
	// Env is added to the environment of the agent and of each exec. It has
	// the credential placeholders, the proxy variables and the CA variables.
	Env map[string]string `json:"env"`
	// GitName and GitEmail come from the host Git configuration.
	GitName  string `json:"git_name,omitempty"`
	GitEmail string `json:"git_email,omitempty"`
	// Docker turns on lazy start of dockerd on the first use of
	// /var/run/docker.sock.
	Docker bool `json:"docker"`
	// DockerArgs are extra dockerd arguments for this backend.
	DockerArgs []string `json:"docker_args,omitempty"`
	// Sudo gives the agent user password-less sudo.
	Sudo bool `json:"sudo"`
}

// Request is the first frame of a stream.
type Request struct {
	Op string `json:"op"`

	// Exec fields.
	ExecID string            `json:"exec_id,omitempty"`
	Argv   []string          `json:"argv,omitempty"`
	Env    map[string]string `json:"env,omitempty"`
	Cwd    string            `json:"cwd,omitempty"`
	// User is a user name or a UID. Empty means the agent user.
	User   string `json:"user,omitempty"`
	TTY    bool   `json:"tty,omitempty"`
	Stdin  bool   `json:"stdin,omitempty"`
	Rows   int    `json:"rows,omitempty"`
	Cols   int    `json:"cols,omitempty"`
	Signal string `json:"signal,omitempty"`

	// File fields.
	Path        string `json:"path,omitempty"`
	FollowLinks bool   `json:"follow_links,omitempty"`

	// Process lookup fields.
	SrcPort uint16 `json:"src_port,omitempty"`

	// Shutdown fields.
	TimeoutMS int `json:"timeout_ms,omitempty"`
}

// Response is the answer of the guest.
type Response struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`

	// Hello and health.
	Version int    `json:"version,omitempty"`
	Uptime  int64  `json:"uptime_ms,omitempty"`
	Agent   string `json:"agent_version,omitempty"`

	// Exec status.
	Running  bool `json:"running,omitempty"`
	ExitCode *int `json:"exit_code,omitempty"`
	PID      int  `json:"pid,omitempty"`

	// Process lookup.
	Command string `json:"command,omitempty"`
	User    string `json:"user,omitempty"`
}

// Frame types of an attach stream. They are the same as the WebSocket
// frame types of GET /v1/execs/{id}/attach.
const (
	FrameStdin      byte = 0
	FrameStdout     byte = 1
	FrameStderr     byte = 2
	FrameResize     byte = 3 // JSON {"cols": N, "rows": N}
	FrameExit       byte = 4 // JSON {"exit_code": N}
	FrameCloseStdin byte = 5
	FrameSignal     byte = 6 // JSON {"signal": "SIGINT"}
)

// Resize is the payload of FrameResize.
type Resize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// Exit is the payload of FrameExit.
type Exit struct {
	ExitCode int `json:"exit_code"`
}

// Signal is the payload of FrameSignal.
type Signal struct {
	Signal string `json:"signal"`
}

// WriteFrame writes a length-prefixed frame.
func WriteFrame(w io.Writer, payload []byte) error { return writeFrame(w, payload) }

// ReadFrame reads a length-prefixed frame. It refuses frames larger than
// MaxFrame.
func ReadFrame(r io.Reader) ([]byte, error) { return readFrame(r) }

// WriteJSON writes v as a JSON frame.
func WriteJSON(w io.Writer, v any) error { return writeJSON(w, v) }

// ReadJSON reads a JSON frame into v.
func ReadJSON(r io.Reader, v any) error { return readJSON(r, v) }

// WriteTyped writes an attach frame: a frame whose payload is the type byte
// and the data.
func WriteTyped(w io.Writer, typ byte, data []byte) error { return writeTyped(w, typ, data) }

// ReadTyped reads an attach frame.
func ReadTyped(r io.Reader) (byte, []byte, error) { return readTyped(r) }

// Client is the daemon side. It is safe for concurrent use.
type Client struct{ impl *client }

// NewClient starts a yamux client on conn and checks OpHello.
func NewClient(conn net.Conn) (*Client, Response, error) { return newClient(conn) }

// Call sends a request on a new stream and reads the response. For calls
// that carry more data, use Stream.
func (c *Client) Call(req Request) (Response, error) { return c.impl.call(req) }

// Stream sends a request on a new stream, reads the response and returns the
// open stream for more data. The caller closes it. If the response has
// OK false, Stream closes the stream and returns an error.
func (c *Client) Stream(req Request) (net.Conn, Response, error) { return c.impl.stream(req) }

// Close closes the session.
func (c *Client) Close() error { return c.impl.close() }

// Done is closed when the session ends.
func (c *Client) Done() <-chan struct{} { return c.impl.done() }

// Handler serves requests in the guest. sandpit-init implements it.
type Handler interface {
	// Serve handles one stream. req is already read. The handler writes the
	// Response frame and any more data, and closes the stream.
	Serve(req Request, stream net.Conn)
}

// Serve runs a yamux server on conn and calls h for each stream.
func Serve(conn net.Conn, h Handler) error { return serve(conn, h) }
