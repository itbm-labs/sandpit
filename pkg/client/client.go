// Package client is the Go SDK of the sandpitd API.
//
// The package wraps the generated client in package api. It adds the
// transports, typed errors, helpers for long operations, the attach
// WebSocket, the event stream and file copy.
//
// Make a client with New, or with NewFromEnv to read the SANDPIT_*
// variables. The host selects the transport:
//
//   - An empty host selects the socket of the local daemon: a Unix socket,
//     or a named pipe on Windows. "unix:///path" and "npipe:////./pipe/NAME"
//     select another local socket. On Windows, the path of a Unix socket can
//     have a drive: "unix:///C:/path" or "unix://C:\path".
//   - "ssh://[user@]host[:port][/socket]" runs the ssh program of the
//     system for each connection. On the server, ssh runs "sandpit system
//     dial-stdio", which connects to the remote socket of the daemon.
//   - "tcp://host:port" connects with mutual TLS 1.3. Give the client
//     certificate with WithTLSBundle or WithTLSConfig.
//   - "https://host[:port]" connects to the HTTP listener of the daemon
//     through a tunnel or a reverse proxy, which has the certificate. Give
//     the headers that this server needs with WithHeaders.
//     "http://127.0.0.1:port" connects to the HTTP listener on this
//     computer, or to an SSH tunnel to it.
//
// A remote daemon needs an API token: give it with WithToken. The client
// sends the token in the Authorization header of each request, also on the
// event stream and the WebSocket upgrade, and never in a URL.
//
// Each helper method returns an *Error when the daemon sends an error
// answer. An *UnreachableError tells that the client cannot connect to the
// daemon. On the local socket, the client talks only to a daemon of the
// same OS user (or root): it checks the peer credentials of the socket, and
// a process of another user on the socket is a *ForeignDaemonError. On
// Windows, the process on the named pipe must also have all the access of
// the user, so a jailed process of the user cannot act as the daemon. Over
// SSH and TLS, ssh and the TLS verification identify the server. An
// http:// host identifies no server: another program on this computer can
// take the port when the daemon does not run.
//
//	c, err := client.New("")              // the default local daemon
//	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Workspace: &dir})
//	op, err = c.Wait(ctx, op.Id)
//
// Data from a sandbox is not trusted. Use ExtractTar to write a tar stream
// from CopyFrom to a host folder, with ExtractOptions.Rename set to the
// expected top name. ExtractTar refuses entries that can write out of the
// target folder.
package client

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/neterr"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/peercred"
	"github.com/itbm-labs/sandpit/internal/termenv"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/internal/winsec"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// ErrRemoteHost tells that a host value has a scheme that the client does
// not know. New and SocketPath return an error that matches it with
// errors.Is. (The name is older than the transports of a remote daemon.)
var ErrRemoteHost = errors.New("unknown daemon host scheme; use unix://, npipe://, ssh://, tcp://, https:// or http://")

// errNoLocalSocket tells that a remote host has no local socket.
var errNoLocalSocket = errors.New("a remote daemon host (ssh://, tcp://, https:// or http://) has no local socket")

// Error is an API error.
type Error struct {
	Status  int
	Code    string
	Message string
	Hint    string
	// Reason is a stable detail code of the error (the Reason constants),
	// or "". For example, the code forbidden has the reason
	// insufficient_scope when the scope of the token is too low, and
	// org_locked when the organisation policy locks the change. Use the
	// reason in code, not the message.
	Reason string
}

func (e *Error) Error() string {
	if e.Hint != "" {
		return fmt.Sprintf("%s (%s)", e.Message, e.Hint)
	}
	return e.Message
}

// Error codes of the API.
const (
	CodeInvalid        = "invalid_argument"
	CodeNotFound       = "not_found"
	CodeConflict       = "conflict"
	CodeForbidden      = "forbidden"
	CodeNotImplemented = "not_implemented"
	CodeUnavailable    = "unavailable"
	CodeInternal       = "internal"
	// CodeUnauthenticated (HTTP 401) tells that the request has no token,
	// or a token that the daemon does not accept. The daemon asks for a
	// token on a remote connection, and when a local request sends one.
	CodeUnauthenticated = "unauthenticated"
	// CodeTooManyRequests (HTTP 429) tells that a limit of the daemon
	// refuses one more connection now, for example a fifth viewer of a
	// sandbox display. Close a connection and try again.
	CodeTooManyRequests = "too_many_requests"
)

// Reasons of the API errors (Error.Reason).
const (
	// ReasonInsufficientScope comes with the code forbidden: the scope of
	// the token is too low for the request.
	ReasonInsufficientScope = "insufficient_scope"
	// ReasonOrgLocked comes with the code forbidden: the organisation
	// policy locks the change.
	ReasonOrgLocked = "org_locked"
	// ReasonOrgPolicyInvalid tells that the organisation policy is not
	// valid or has expired, so the daemon refuses the request.
	ReasonOrgPolicyInvalid = "org_policy_invalid"
	// ReasonKitInvalid tells that a kit is not valid.
	ReasonKitInvalid = "kit_invalid"
	// ReasonKitTooLarge tells that a kit is larger than a limit of the
	// daemon.
	ReasonKitTooLarge = "kit_too_large"
	// ReasonKitCapabilityUnsupported tells that a kit needs a capability
	// type that the daemon does not support. The message names the type.
	ReasonKitCapabilityUnsupported = "kit_capability_unsupported"
	// ReasonKitApprovalRequired tells that the kits ask for more than
	// their grant, and the daemon cannot ask for an approval.
	ReasonKitApprovalRequired = "kit_approval_required"
	// ReasonKitCredentialMissing tells that a kit needs a credential that
	// has no secret.
	ReasonKitCredentialMissing = "kit_credential_missing"
	// ReasonDisplayOff comes with the code conflict: the sandbox has no
	// display. The display is fixed at create.
	ReasonDisplayOff = "display_off"
	// ReasonPortClosed comes with the code conflict: no server listens on
	// the port in the sandbox.
	ReasonPortClosed = "port_closed"
	// ReasonHostOnly comes with the code forbidden: only a client on the
	// computer of the daemon can change the setting.
	ReasonHostOnly = "host_only"
	// ReasonSensitiveFolder comes with the code forbidden: the workspace
	// or a mount is the home folder of the user, holds it, or has keys or
	// logins. A create with allow_sensitive_folders accepts it.
	ReasonSensitiveFolder = "sensitive_folder"
	// ReasonAgentRunning comes with the code conflict: the agent session
	// runs already, so a request cannot give it arguments.
	ReasonAgentRunning = "agent_running"
)

// ErrUnreachable is the error that an UnreachableError matches with
// errors.Is.
var ErrUnreachable = errors.New("the Sandpit daemon is not reachable")

// RequestError is a request to the daemon that got no complete answer, for
// example because the daemon stopped. Its text never has the URL of the
// request: the host of a local daemon and of a daemon over SSH is only a name
// for the transport.
type RequestError struct {
	// Host is the host of a remote daemon, as Client.Host gives it, or "" for
	// the local daemon.
	Host string
	Err  error
}

func (e *RequestError) Error() string {
	const prefix = "request to the Sandpit daemon failed: "
	if e.Lost() {
		return prefix + "the connection closed before the end of the answer"
	}
	text := e.Err.Error()
	var ue *url.Error
	if errors.As(e.Err, &ue) {
		text = strings.Replace(text, ue.Error(), ue.Err.Error(), 1)
	}
	return prefix + text
}

// Unwrap returns the error of the HTTP client.
func (e *RequestError) Unwrap() error { return e.Err }

// Lost tells if the connection broke after the client sent the request.
func (e *RequestError) Lost() bool { return retryable(e.Err) }

// UnreachableError tells that the client cannot connect to the daemon. When
// it wraps a GatewayError, a server in front of the daemon has no answer of
// the daemon. The daemon can then have the request, but this is rare.
type UnreachableError struct {
	// Socket is the path of the API socket, the name of the named pipe on
	// Windows, or the host of a remote daemon, for example
	// "ssh://me@server". The host has no password.
	Socket string
	Err    error
}

func (e *UnreachableError) Error() string {
	return fmt.Sprintf("cannot connect to the Sandpit daemon at %s: %v", e.Socket, causeText(e.Err))
}

// Unwrap returns the dial error.
func (e *UnreachableError) Unwrap() error { return e.Err }

// Is matches ErrUnreachable.
func (e *UnreachableError) Is(target error) bool { return target == ErrUnreachable }

// NotRunning tells if no daemon runs at the address: the socket or the
// named pipe does not exist, or it refuses the connection. For a remote
// daemon that the client reaches with ssh, it is always false.
func (e *UnreachableError) NotRunning() bool {
	var start *sshStartError
	var se *SSHError
	if errors.As(e.Err, &start) || errors.As(e.Err, &se) {
		return false
	}
	return errors.Is(e.Err, errNoPipe) || errors.Is(e.Err, syscall.ENOENT) || neterr.Is(e.Err, syscall.ECONNREFUSED)
}

// errNoPipe tells that the named pipe of the daemon does not exist, which
// means that no daemon listens on it. Only the dial on Windows gives it.
var errNoPipe = errors.New("the named pipe does not exist")

func causeText(err error) string {
	// The errors of the SSH transport have their own text: a missing ssh
	// program is not a missing socket.
	var start *sshStartError
	if errors.As(err, &start) {
		return start.Error()
	}
	var se *SSHError
	if errors.As(err, &se) {
		return se.Error()
	}
	var ge *GatewayError
	if errors.As(err, &ge) {
		return fmt.Sprintf("the server in front of it answered HTTP %d", ge.Status)
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "proxyconnect" {
		return "the HTTP proxy of this computer: " + causeText(op.Err)
	}
	switch {
	// On Windows, syscall.ENOENT is ERROR_FILE_NOT_FOUND, which the dial
	// of a missing pipe also gives, so check for a pipe first.
	case errors.Is(err, errNoPipe):
		return errNoPipe.Error()
	case errors.Is(err, syscall.ENOENT):
		return "the socket does not exist"
	case neterr.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case neterr.Is(err, syscall.EACCES):
		return "permission denied"
	}
	if errors.As(err, &op) && op.Err != nil {
		return op.Err.Error()
	}
	return err.Error()
}

// IsNotFound tells if err is an API error with the code not_found.
func IsNotFound(err error) bool { return hasCode(err, CodeNotFound) }

// noEndpoint starts the message of a daemon that does not have a call.
const noEndpoint = "no API endpoint "

// IsUnknownCall tells if err is the answer of an older daemon that does not
// have the call.
func IsUnknownCall(err error) bool {
	var e *Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Status {
	case http.StatusMethodNotAllowed:
		return true
	case http.StatusNotFound:
		return strings.HasPrefix(e.Message, noEndpoint)
	}
	return false
}

// unknownField comes before the name of a field that a daemon does not have,
// at the start of the message of its answer.
const unknownField = `bad JSON body: unknown field "`

// UnknownField returns the name of the field of the request that an older
// daemon does not have, for example "auto_remove", when err is the answer of
// such a daemon. Else it returns "".
func UnknownField(err error) string {
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		return ""
	}
	name, ok := strings.CutPrefix(e.Message, unknownField)
	if !ok {
		return ""
	}
	name, _, ok = strings.Cut(name, `"`)
	if !ok {
		return ""
	}
	return name
}

// IsConflict tells if err is an API error with the code conflict.
func IsConflict(err error) bool { return hasCode(err, CodeConflict) }

// IsNotImplemented tells if err is an API error with the code
// not_implemented. The daemon sends it for a feature that this version of
// the daemon does not have.
func IsNotImplemented(err error) bool { return hasCode(err, CodeNotImplemented) }

// IsOldDaemon tells if err is the answer of a daemon that does not know the
// call (IsUnknownCall), a field (UnknownField) or the scope of an account,
// because the daemon is older than this client.
func IsOldDaemon(err error) bool {
	if IsUnknownCall(err) || UnknownField(err) != "" {
		return true
	}
	// A sandbox name has no "_", so only an older daemon takes the scope of
	// an account for the name of a sandbox.
	var e *Error
	return errors.As(err, &e) && e.Code == CodeNotFound && strings.HasPrefix(e.Message, `no sandbox "account_`)
}

// IsNoGroups tells if err is the answer of a daemon that has no groups of
// hosts to a new rule with the kind group. Such a daemon is older than this
// client.
func IsNoGroups(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == CodeInvalid &&
		(UnknownField(err) == "groups" || strings.HasPrefix(e.Message, "kind must be network or http, not"))
}

// IsUnauthenticated tells if err is an API error with the code
// unauthenticated (HTTP 401): the request needs a valid token.
func IsUnauthenticated(err error) bool { return hasCode(err, CodeUnauthenticated) }

// IsForbidden tells if err is an API error with the code forbidden (HTTP
// 403). Error.Reason tells why, for example ReasonInsufficientScope or
// ReasonOrgLocked.
func IsForbidden(err error) bool { return hasCode(err, CodeForbidden) }

func hasCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// baseURL is the URL of the API on a local socket and over SSH. The
// transport ignores the host name.
const baseURL = "http://sandpitd"

// dialTimeout limits the connection to the daemon.
const dialTimeout = 5 * time.Second

// Client is a client of the sandpitd API. It is safe for concurrent use.
type Client struct {
	api       *api.ClientWithResponses
	hc        *http.Client
	host      daemonHost
	socket    string
	base      string
	userAgent string
	// terminal is the Sandpit-Terminal header, or nil.
	terminal *string
	pollMin  time.Duration
	pollMax  time.Duration

	// The options of the transports and the token. New reads them.
	token      string
	tlsBundle  string
	tlsConfig  *tls.Config
	sshCommand string
	sshConns   int
	// headers are the extra headers, headersErr the error of their text, and
	// headersFrom the variable that they come from, or "".
	headers     http.Header
	headersErr  error
	headersFrom string
}

// Option changes a Client.
type Option func(*Client)

// WithHTTPClient sets the HTTP client. Its transport must send each request
// to the daemon. Use it for tests or for a special transport. The client
// must have no Timeout, because streams and WebSockets stay open. With
// WithToken, the client sends the token through this HTTP client too, but
// it does not change hc.
func WithHTTPClient(hc *http.Client) Option { return func(c *Client) { c.hc = hc } }

// WithUserAgent sets the User-Agent header.
func WithUserAgent(ua string) Option { return func(c *Client) { c.userAgent = ua } }

// WithTerminal tells the daemon about the terminal of the user. The agent
// session and each session with a terminal in a sandbox get the variables, so
// that their programs find the colours and the features of the terminal. The
// variables are COLORTERM, TERM_PROGRAM and TERM_PROGRAM_VERSION; the client
// ignores other names, and values that have other characters than letters,
// digits, spaces and "._+:/()-". The daemon of an earlier version ignores the
// variables.
//
// A program with its own terminal window gives the values of that terminal,
// for example {"COLORTERM": "truecolor"}. A command line program gives the
// values of its environment. An empty map that is not nil tells the daemon
// that the terminal has none of the variables, so that a sandbox does not use
// those of an earlier client. Use nil when there is no terminal.
func WithTerminal(env map[string]string) Option {
	return func(c *Client) {
		c.terminal = nil
		if h := termenv.Format(env); h != "" {
			c.terminal = &h
		}
	}
}

// WithPollInterval sets the first and the longest interval that Wait uses
// between two polls.
func WithPollInterval(first, longest time.Duration) Option {
	return func(c *Client) {
		if first > 0 {
			c.pollMin = first
		}
		if longest >= first && longest > 0 {
			c.pollMax = longest
		}
	}
}

// New returns a client for host.
//
// An empty host selects the socket of the local daemon (see package paths):
// a Unix socket, or a named pipe on Windows. The forms
// "unix:///path/to/sandpitd.sock" and "/path/to/sandpitd.sock" select a
// socket. On Windows, the forms "npipe:////./pipe/NAME" and
// "npipe://./pipe/NAME" select the named pipe \\.\pipe\NAME, and the path of
// a socket file can have a drive, as in "unix:///C:/path" or "unix://C:\path".
//
// The form "ssh://[user@]host[:port][/socket]" selects a remote daemon
// over SSH. For each connection, the client runs
//
//	ssh -o BatchMode=yes [-p PORT] -- [user@]host sandpit system dial-stdio [--socket PATH]
//
// with no shell, and sends HTTP over the stdin and the stdout of ssh. ssh
// cannot ask for a password, so use a key in the SSH agent or in the
// configuration of ssh. The client runs at most 4 ssh processes at a time.
// WithSSHCommand sets another ssh program. A user or a host that starts
// with "-" is refused, and the socket path must be an absolute path with
// only letters, digits and the characters "._/+,:=@-".
//
// The form "tcp://host:port" selects a remote daemon over mutual TLS 1.3.
// It needs WithTLSBundle or WithTLSConfig.
//
// The form "https://host[:port]" selects a remote daemon behind a tunnel or
// a reverse proxy that sends the requests to the HTTP listener of the
// daemon. The client checks the certificate with the CAs of the system, and
// uses the proxy of HTTPS_PROXY. It sends the token and the headers of
// WithHeaders only to this host, and follows no redirect. The form
// "http://127.0.0.1:port" (also "[::1]" or "localhost") selects the HTTP
// listener on this computer, or an SSH tunnel to it. Another address is
// refused, because plain HTTP has no encryption.
//
// A remote daemon refuses a request with no token: use WithToken. A host
// value with another scheme gives an error that matches ErrRemoteHost.
//
// New does not read SANDPIT_HOST or the other variables; NewFromEnv reads
// them. New does not connect to the daemon.
func New(host string, opts ...Option) (*Client, error) {
	h, err := parseHost(host)
	if err != nil {
		return nil, err
	}
	c := &Client{
		host:      h,
		base:      baseURL,
		userAgent: "sandpit-go/" + version.Version,
		pollMin:   50 * time.Millisecond,
		pollMax:   time.Second,
	}
	if h.kind == hostLocal {
		c.socket = h.socket
	}
	switch h.kind {
	case hostTCP:
		c.base = "https://" + h.addr()
	case hostHTTP:
		c.base = h.String()
	}
	for _, o := range opts {
		o(c)
	}
	token := c.token
	switch h.kind {
	case hostSSH:
		cmd := c.sshCommand
		if cmd == "" {
			cmd = defaultSSHCommand
		}
		if err := checkSSHCommand(cmd); err != nil {
			return nil, err
		}
		if c.hc == nil {
			c.hc = &http.Client{Transport: sshTransport(h, cmd, c.sshConns)}
		}
	case hostTCP:
		cfg, bundleToken, err := c.tlsClientConfig()
		if err != nil {
			return nil, err
		}
		if token == "" {
			token = bundleToken
		}
		if c.hc == nil {
			if cfg == nil {
				return nil, errors.New("a tcp:// daemon host needs a client certificate: use WithTLSBundle, WithTLSConfig or " + EnvTLSBundle)
			}
			c.hc = &http.Client{Transport: tlsTransport(h, cfg)}
		}
	case hostHTTP:
		headers, err := c.extraHeaders()
		if err != nil {
			return nil, err
		}
		if c.hc == nil {
			c.hc = &http.Client{Transport: httpTransport(h)}
		}
		c.hc = withGatewayClient(c.hc, h, headers)
	default:
		if c.hc == nil {
			c.hc = &http.Client{Transport: unixTransport(h.socket)}
		}
	}
	if token != "" {
		if err := checkToken(token); err != nil {
			return nil, err
		}
		c.hc = withTokenClient(c.hc, token, hostOfURL(c.base))
	}
	ua := c.userAgent
	ac, err := api.NewClientWithResponses(c.base,
		api.WithHTTPClient(c.hc),
		api.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
			if ua != "" {
				req.Header.Set("User-Agent", ua)
			}
			return nil
		}))
	if err != nil {
		return nil, err
	}
	c.api = ac
	return c, nil
}

// remoteSchemes start the host values of a remote daemon.
var remoteSchemes = []string{"ssh://", "tcp://", "https://", "http://"}

// IsRemoteHost tells if host selects a remote daemon: an ssh://, a tcp://,
// an https:// or an http:// host. It does not check the rest of the value.
// An http:// host is a remote daemon too, although its address is on this
// computer: an SSH tunnel can go to another computer, and the daemon treats
// each client of the HTTP listener as a remote client.
func IsRemoteHost(host string) bool {
	h := strings.TrimSpace(host)
	return slices.ContainsFunc(remoteSchemes, func(s string) bool { return strings.HasPrefix(h, s) })
}

// SocketPath returns the socket path for a host value as New reads it. For
// the local daemon (an empty host), it refuses a runtime folder that another
// user can own or change (*paths.UnsafeDirError), for example a
// /tmp/sandpit-<uid> that another user made first. For a named pipe host
// (Windows only), it returns the pipe name, for example
// \\.\pipe\sandpitd-S-1-5-21-1-2-3-1001-0123abcd. A remote host (see
// IsRemoteHost) has no local socket, so SocketPath returns an error for it.
func SocketPath(host string) (string, error) {
	h, err := parseHost(host)
	if err != nil {
		return "", err
	}
	if h.kind != hostLocal {
		return "", errNoLocalSocket
	}
	return h.socket, nil
}

// hostKind is the transport of a daemon host.
type hostKind uint8

const (
	hostLocal hostKind = iota // a Unix socket, or a named pipe on Windows
	hostSSH                   // ssh and sandpit system dial-stdio
	hostTCP                   // mutual TLS
	hostHTTP                  // the HTTP listener, with https:// or http://
)

// daemonHost is a host value that parseHost checked.
type daemonHost struct {
	kind hostKind
	// socket is the local socket path or pipe name (hostLocal), or the path
	// of the remote socket on the server (hostSSH; empty for the default).
	socket string
	// user is the SSH user, or empty for the default of ssh.
	user string
	// hostname is the server (hostSSH, hostTCP and hostHTTP), with no
	// brackets for an IPv6 address.
	hostname string
	// port is the port: empty for the default of ssh (hostSSH) and of
	// https:// (hostHTTP), and always set for hostTCP and for http://.
	port string
	// plain tells that a hostHTTP host has http://, not https://.
	plain bool
}

// scheme returns the scheme of a hostHTTP host.
func (h daemonHost) scheme() string {
	if h.plain {
		return "http://"
	}
	return "https://"
}

// Limits of the parts of a remote host value.
const (
	maxHostValue  = 2048
	maxHostname   = 253
	maxSSHUser    = 128
	maxRemotePath = 512
)

// String returns the normal form of the host value. It never has a
// password.
func (h daemonHost) String() string {
	switch h.kind {
	case hostSSH:
		s := "ssh://"
		if h.user != "" {
			s += h.user + "@"
		}
		s += urlHost(h.hostname, h.port)
		return s + h.socket
	case hostTCP:
		return "tcp://" + urlHost(h.hostname, h.port)
	case hostHTTP:
		return h.scheme() + urlHost(h.hostname, h.port)
	}
	if n := len(paths.PipePrefix); len(h.socket) > n && strings.EqualFold(h.socket[:n], paths.PipePrefix) {
		return "npipe:////./pipe/" + h.socket[n:]
	}
	return "unix://" + h.socket
}

// addr returns the network address of a tcp:// host.
func (h daemonHost) addr() string { return net.JoinHostPort(h.hostname, h.port) }

// sshArgs returns the arguments of ssh that run the words of remote on the
// server: -o BatchMode=yes [-p PORT] -- [user@]host remote...
func (h daemonHost) sshArgs(remote ...string) []string {
	args := []string{"-o", "BatchMode=yes"}
	if h.port != "" {
		args = append(args, "-p", h.port)
	}
	dest := h.hostname
	if h.user != "" {
		dest = h.user + "@" + dest
	}
	args = append(args, "--", dest)
	return append(args, remote...)
}

// dialStdioArgs returns the arguments of ssh for one connection to the
// daemon.
func (h daemonHost) dialStdioArgs() []string {
	remote := []string{"sandpit", "system", "dial-stdio"}
	if h.socket != "" {
		remote = append(remote, "--socket", h.socket)
	}
	return h.sshArgs(remote...)
}

// SSHCommandArgs returns the arguments that the client gives to ssh for an
// ssh:// host, with the words of remote as the command on the server:
//
//	-o BatchMode=yes [-p PORT] -- [user@]host remote...
//
// ssh joins the words with spaces, and a shell on the server reads them. So
// each word must be one or more letters, digits or the characters
// "._/+,:=@-", and must not start with "-" when it is the first word. Run
// the arguments with the path of ssh as an argument list, never with a
// shell.
func SSHCommandArgs(host string, remote ...string) ([]string, error) {
	h, err := parseHost(host)
	if err != nil {
		return nil, err
	}
	if h.kind != hostSSH {
		return nil, errors.New("not an ssh:// host")
	}
	if len(remote) == 0 || strings.HasPrefix(remote[0], "-") {
		return nil, errors.New("the remote command must start with a program name")
	}
	for _, w := range remote {
		if w == "" || !shellSafe(w) {
			return nil, errors.New("a word of the remote command has a character that a shell can change; use only letters, digits and ._/+,:=@-")
		}
	}
	return h.sshArgs(remote...), nil
}

// parseHost checks a host value, as New reads it.
func parseHost(host string) (daemonHost, error) {
	h := strings.TrimSpace(host)
	switch {
	case h == "":
		p, err := paths.Default()
		if err != nil {
			return daemonHost{}, err
		}
		if err := paths.CheckRuntimeDir(p.RuntimeDir); err != nil {
			return daemonHost{}, err
		}
		return daemonHost{kind: hostLocal, socket: p.Socket()}, nil
	case strings.HasPrefix(h, "ssh://"):
		return parseSSHHost(h)
	case strings.HasPrefix(h, "tcp://"):
		return parseTCPHost(h)
	case strings.HasPrefix(h, "https://"), strings.HasPrefix(h, "http://"):
		return parseHTTPHost(h)
	case strings.HasPrefix(h, "unix://"):
		s, ok := socketFile(strings.TrimPrefix(h, "unix://"), runtime.GOOS == "windows")
		if !ok {
			return daemonHost{}, fmt.Errorf("bad host %q: use unix:///absolute/path (on Windows also unix:///C:/path)", host)
		}
		return daemonHost{kind: hostLocal, socket: s}, nil
	case strings.HasPrefix(h, "npipe://"):
		name, err := parsePipeHost(h)
		if err != nil {
			return daemonHost{}, fmt.Errorf("bad host %q: %w", host, err)
		}
		s, err := pipeHost(host, name)
		if err != nil {
			return daemonHost{}, err
		}
		return daemonHost{kind: hostLocal, socket: s}, nil
	}
	if s, ok := socketFile(h, runtime.GOOS == "windows"); ok {
		return daemonHost{kind: hostLocal, socket: s}, nil
	}
	return daemonHost{}, fmt.Errorf("bad host %s: %w (unix:///path, npipe:////./pipe/NAME on Windows, ssh://[user@]host[:port][/socket], tcp://host:port, https://host[:port], http://127.0.0.1:port)", hostForMessage(h), ErrRemoteHost)
}

// socketFile checks the path of a socket file and returns it. The path is
// absolute: it starts with "/". On Windows (windows is true), it can also
// be a path with a drive, as C:\path, C:/path or the URL form /C:/path.
// Each of them gives C:\path. The parser is portable, so each system can
// test it.
func socketFile(s string, windows bool) (string, bool) {
	if windows {
		if d := strings.TrimPrefix(s, "/"); hasDrive(d) {
			return strings.ReplaceAll(d, "/", `\`), true
		}
	}
	return s, strings.HasPrefix(s, "/")
}

// hasDrive tells if s starts with a drive and a separator, as C:\ or C:/.
func hasDrive(s string) bool {
	return len(s) >= 3 && s[1] == ':' && (s[2] == '\\' || s[2] == '/') &&
		('a' <= s[0] && s[0] <= 'z' || 'A' <= s[0] && s[0] <= 'Z')
}

// hostError is an error about a remote host value. The message has the
// host only in its normal form, with no password.
func hostError(scheme, format string, args ...any) error {
	return fmt.Errorf("bad %s host: %s", scheme, fmt.Sprintf(format, args...))
}

// parseRemoteURL parses the URL of a remote host. It refuses the parts
// that no remote host has. The errors never have the value, because it can
// have a password.
func parseRemoteURL(h, scheme, form string) (*url.URL, error) {
	if len(h) > maxHostValue {
		return nil, hostError(scheme, "the value is longer than %d bytes", maxHostValue)
	}
	for _, r := range h {
		if r <= ' ' || r == 0x7f || r > unicode.MaxASCII {
			return nil, hostError(scheme, "the value must have only visible ASCII characters; use %s", form)
		}
	}
	u, err := url.Parse(h)
	if err != nil || u.Opaque != "" {
		return nil, hostError(scheme, "the value is not a valid URL; use %s", form)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(h, "?#") {
		return nil, hostError(scheme, "the value must not have a query or a fragment; use %s", form)
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, hostError(scheme, "the value has no host name; use %s", form)
	}
	if strings.HasSuffix(u.Host, ":") {
		return nil, hostError(scheme, "the port is empty; use %s", form)
	}
	return u, nil
}

// parseSSHHost reads ssh://[user@]host[:port][/socket].
func parseSSHHost(h string) (daemonHost, error) {
	const form = "ssh://[user@]host[:port][/socket]"
	u, err := parseRemoteURL(h, "ssh://", form)
	if err != nil {
		return daemonHost{}, err
	}
	out := daemonHost{kind: hostSSH}
	if u.User != nil {
		if _, ok := u.User.Password(); ok {
			return daemonHost{}, hostError("ssh://", "the value must not have a password; ssh uses your SSH key")
		}
		out.user = u.User.Username()
		if !validSSHUser(out.user) {
			return daemonHost{}, hostError("ssh://", "the user must be 1 to %d letters, digits or ._+- characters, and must not start with -", maxSSHUser)
		}
	}
	if out.hostname, err = checkHostname(u, "ssh://"); err != nil {
		return daemonHost{}, err
	}
	if out.port = u.Port(); out.port != "" && !validPort(out.port) {
		return daemonHost{}, hostError("ssh://", "the port must be a number from 1 to 65535")
	}
	if p := u.Path; p != "" && p != "/" {
		if !validRemotePath(p) {
			return daemonHost{}, hostError("ssh://", "the socket must be an absolute path of at most %d bytes with only letters, digits and ._/+,:=@- characters", maxRemotePath)
		}
		out.socket = p
	}
	return out, nil
}

// parseTCPHost reads tcp://host:port.
func parseTCPHost(h string) (daemonHost, error) {
	const form = "tcp://host:port"
	u, err := parseRemoteURL(h, "tcp://", form)
	if err != nil {
		return daemonHost{}, err
	}
	if u.User != nil {
		return daemonHost{}, hostError("tcp://", "the value must not have a user; the client certificate and the token identify you")
	}
	if u.Path != "" && u.Path != "/" {
		return daemonHost{}, hostError("tcp://", "the value must not have a path; use %s", form)
	}
	out := daemonHost{kind: hostTCP}
	if out.hostname, err = checkHostname(u, "tcp://"); err != nil {
		return daemonHost{}, err
	}
	out.port = u.Port()
	if out.port == "" {
		return daemonHost{}, hostError("tcp://", "the value has no port; use %s", form)
	}
	if !validPort(out.port) {
		return daemonHost{}, hostError("tcp://", "the port must be a number from 1 to 65535")
	}
	return out, nil
}

// checkHostname checks the host name of a remote host: a DNS name, a name
// from the configuration of ssh, an IPv4 address or an IPv6 address in
// brackets. A name that starts with "-" is refused, because ssh can read it
// as an option.
func checkHostname(u *url.URL, scheme string) (string, error) {
	name := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		a, err := netip.ParseAddr(name)
		if err != nil || !a.Is6() || a.Zone() != "" {
			return "", hostError(scheme, "the address in brackets must be an IPv6 address with no zone")
		}
		return name, nil
	}
	if len(name) > maxHostname || name[0] == '-' || name[0] == '.' {
		return "", hostError(scheme, "the host name must be 1 to %d letters, digits or ._- characters, and must not start with - or .", maxHostname)
	}
	for i := 0; i < len(name); i++ {
		b := name[i]
		if !isAlnum(b) && b != '.' && b != '-' && b != '_' {
			return "", hostError(scheme, "the host name must be 1 to %d letters, digits or ._- characters, and must not start with - or .", maxHostname)
		}
	}
	return name, nil
}

func validSSHUser(s string) bool {
	if s == "" || len(s) > maxSSHUser || s[0] == '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !isAlnum(b) && b != '.' && b != '_' && b != '-' && b != '+' {
			return false
		}
	}
	return true
}

func validPort(s string) bool {
	if s == "" || len(s) > 5 || s[0] == '0' {
		return false
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

// validRemotePath checks the path of the remote socket. ssh gives it to a
// shell on the server, so it has only characters that a shell does not
// change.
func validRemotePath(p string) bool {
	return strings.HasPrefix(p, "/") && len(p) <= maxRemotePath && shellSafe(p)
}

// shellSafe tells if a shell on the server reads s as one word with no
// change: letters, digits and ._/+,:=@- only.
func shellSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !isAlnum(b) && !strings.ContainsRune("._/+,:=@-", rune(b)) {
			return false
		}
	}
	return true
}

func isAlnum(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

// urlHost returns host[:port], with brackets for an IPv6 address.
func urlHost(host, port string) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port == "" {
		return host
	}
	return host + ":" + port
}

// hostOfURL returns the host part of an http or https URL.
func hostOfURL(u string) string {
	_, rest, _ := strings.Cut(u, "://")
	return rest
}

// hostForMessage quotes a host value of an unknown form for an error
// message. A value with an "@" can have a password, so the message leaves
// it out.
func hostForMessage(h string) string {
	if strings.Contains(h, "@") {
		return "value"
	}
	return fmt.Sprintf("%q", cleanText(h, 200))
}

// maxPipeName is the longest named pipe name that Windows accepts, with
// the \\.\pipe\ part.
const maxPipeName = 256

// parsePipeHost reads a named pipe host of the local computer:
// npipe:////./pipe/NAME (the form of Docker) or npipe://./pipe/NAME. It
// returns the pipe name \\.\pipe\NAME. NAME must not be empty and must
// not have a slash, a backslash or a control character. A pipe on another
// computer is refused: the daemon refuses remote clients.
func parsePipeHost(h string) (string, error) {
	rest, ok := strings.CutPrefix(h, "npipe:")
	if !ok {
		return "", errors.New("not a named pipe host")
	}
	switch {
	case strings.HasPrefix(rest, "////./pipe/"):
		rest = strings.TrimPrefix(rest, "////./pipe/")
	case strings.HasPrefix(rest, "//./pipe/"):
		rest = strings.TrimPrefix(rest, "//./pipe/")
	default:
		return "", errors.New("use npipe:////./pipe/NAME or npipe://./pipe/NAME; only a pipe on this computer works")
	}
	if rest == "" {
		return "", errors.New("the pipe name is empty")
	}
	for _, r := range rest {
		if r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return "", errors.New("the pipe name must not have a slash, a backslash or a control character")
		}
	}
	name := paths.PipePrefix + rest
	if len(name) > maxPipeName {
		return "", fmt.Errorf("the pipe name is longer than %d characters", maxPipeName)
	}
	return name, nil
}

// ForeignDaemonError tells that the process that listens on the socket is
// another user, so it is not your daemon. On Windows, it can also be a
// process of your user with less access, for example a jailed process. The
// client sends it nothing.
type ForeignDaemonError struct {
	// UID and PID are the peer credentials of the process on the socket.
	// UID is -1 on Windows.
	UID int
	PID int
	// SID is the user SID of the process on Windows. It is empty on other
	// systems.
	SID string
	// Reason tells why the process is not your daemon on Windows, for
	// example "has a restricted token". It is empty on other systems.
	Reason string
}

func (e *ForeignDaemonError) Error() string {
	if e.SID != "" {
		reason := e.Reason
		if reason == "" {
			reason = "belongs to another user"
		}
		return fmt.Sprintf("the process at the daemon address %s (SID %s, PID %d), so it is not your daemon", reason, e.SID, e.PID)
	}
	return fmt.Sprintf("the process on the socket is another user (uid %d, PID %d), not your daemon", e.UID, e.PID)
}

// checkDaemonPeer checks the peer credentials of the process that listens
// on the socket: the daemon of this user, or root. A socket of another user
// can be an impostor that takes the secrets and the commands. On Windows,
// the process must have the SID of this user and all the access of the
// user (peercred.CheckSameUser).
func checkDaemonPeer(c net.Conn) error {
	cr, err := peercred.Get(c)
	if err != nil {
		return fmt.Errorf("check the owner of the daemon socket: %w", err)
	}
	if err := cr.CheckSameUser(); err != nil {
		fe := &ForeignDaemonError{UID: cr.UID, PID: cr.PID, SID: cr.SID}
		var pe *winsec.PeerError
		if errors.As(err, &pe) {
			fe.Reason = pe.Reason
		}
		return fe
	}
	return nil
}

// unixTransport is the transport to the daemon: a Unix socket, or a named
// pipe on Windows (dialDaemon). It checks the process at the other end of
// each new connection.
func unixTransport(socket string) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := dialDaemon(ctx, socket)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, &UnreachableError{Socket: socket, Err: err}
			}
			if err := checkDaemonPeer(conn); err != nil {
				conn.Close()
				return nil, &UnreachableError{Socket: socket, Err: err}
			}
			return conn, nil
		},
		DisableCompression:  true,
		MaxIdleConns:        8,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 0,
		ForceAttemptHTTP2:   false,
	}
}

// API returns the generated client. Use it for calls that have no helper.
func (c *Client) API() *api.ClientWithResponses { return c.api }

// HTTPClient returns the HTTP client that sends requests to the daemon.
// Build the URLs of the requests from BaseURL. With WithToken, the HTTP
// client adds the token to each request to that URL.
func (c *Client) HTTPClient() *http.Client { return c.hc }

// BaseURL returns the URL of the API, with no path: "http://sandpitd" for a
// local socket and over SSH (the transport ignores the host name), and
// "https://host:port" over TLS. For an https:// or an http:// host, it is
// Host.
func (c *Client) BaseURL() string { return c.base }

// Socket returns the path of the API socket, or the name of the named pipe
// on Windows. It returns "" for a remote host.
func (c *Client) Socket() string { return c.socket }

// Host returns the host of the daemon in its normal form, for example
// "unix:///run/user/1000/sandpit/sandpitd.sock", "ssh://me@server",
// "tcp://server:7443" or "https://sandpit.example.com". It never has a
// password.
func (c *Client) Host() string { return c.host.String() }

// Remote tells if the daemon is a remote daemon (see IsRemoteHost).
func (c *Client) Remote() bool { return c.host.kind != hostLocal }

// CloseIdleConnections closes the connections to the daemon that no
// request uses. For an ssh:// host, their ssh processes then stop. The
// client stays usable: a new request opens a new connection.
func (c *Client) CloseIdleConnections() { c.hc.CloseIdleConnections() }

// wsURL returns the WebSocket URL of an API path.
func (c *Client) wsURL(path string) string {
	if rest, ok := strings.CutPrefix(c.base, "https://"); ok {
		return "wss://" + rest + path
	}
	return "ws://" + strings.TrimPrefix(c.base, "http://") + path
}

// dialWebSocket opens a WebSocket on an API path.
//
// The client does not answer the pings of the daemon, which only keep a
// tunnel or a proxy open. The library sends the answer in Read, and it can
// send only when no Write is blocked. When a program in the sandbox reads its
// input slowly, a Write blocks for a long time, and the answer would then
// fail after 5 seconds and end the connection.
func (c *Client) dialWebSocket(ctx context.Context, path string) (*websocket.Conn, error) {
	hdr := http.Header{}
	if c.userAgent != "" {
		hdr.Set("User-Agent", c.userAgent)
	}
	conn, resp, err := websocket.Dial(ctx, c.wsURL(path), &websocket.DialOptions{
		HTTPClient:     c.hc,
		HTTPHeader:     hdr,
		OnPingReceived: func(context.Context, []byte) bool { return false },
	})
	if err != nil {
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, readError(resp)
		}
		return nil, c.transportErr(err)
	}
	return conn, nil
}

// transportErr wraps an error that has no HTTP answer.
func (c *Client) transportErr(err error) error {
	if err == nil {
		return nil
	}
	var u *UnreachableError
	if errors.As(err, &u) {
		return u
	}
	var ge *GatewayError
	if errors.As(err, &ge) {
		return ge
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	e := &RequestError{Err: err}
	if c.Remote() {
		e.Host = c.Host()
	}
	return e
}

// responseError makes an *Error from an answer that is not a success.
func responseError(resp *http.Response, body []byte) error {
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	e := &Error{Status: status}
	var ae api.Error
	if len(body) > 0 && json.Unmarshal(body, &ae) == nil && ae.Message != "" {
		e.Code = ae.Code
		e.Message = cleanMessage(ae.Message)
		if ae.Hint != nil {
			e.Hint = cleanMessage(*ae.Hint)
		}
		if ae.Reason != nil {
			e.Reason = *ae.Reason
		}
		return e
	}
	e.Code = codeForStatus(status)
	if status >= 200 && status < 300 {
		e.Code = CodeInternal
		e.Message = fmt.Sprintf("unexpected answer from the daemon (HTTP %d)", status)
		return e
	}
	msg := cleanText(string(body), 200)
	if msg == "" {
		msg = http.StatusText(status)
	}
	e.Message = fmt.Sprintf("the daemon answered HTTP %d: %s", status, msg)
	return e
}

// maxMessage limits the message and the hint of an API error.
const maxMessage = 4096

// cleanMessage cleans a message or a hint from the daemon. A remote daemon
// is not on this computer, so its text must not move the cursor or change
// the terminal: control characters other than newline and tab become
// spaces.
func cleanMessage(s string) string { return cleanLines(s, maxMessage) }

// cleanText cleans text from the daemon or from ssh for one line of a
// message: each control character and each character that changes the
// text direction becomes a space, and the text stops after max bytes with
// "...".
func cleanText(s string, max int) string {
	return strings.TrimSpace(clean(s, max, false))
}

// cleanLines is cleanText that keeps newlines and tabs.
func cleanLines(s string, max int) string {
	return strings.TrimSpace(clean(s, max, true))
}

func clean(s string, max int, lines bool) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		switch {
		case lines && (r == '\n' || r == '\t'):
		case r == utf8.RuneError && size <= 1, unicode.IsControl(r), r == '\u2028', r == '\u2029',
			unicode.Is(unicode.Bidi_Control, r):
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// readError reads a small error body and makes an *Error.
func readError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return responseError(resp, body)
}

func codeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return CodeInvalid
	case http.StatusUnauthorized:
		return CodeUnauthenticated
	case http.StatusForbidden:
		return CodeForbidden
	case http.StatusNotFound:
		return CodeNotFound
	case http.StatusConflict:
		return CodeConflict
	case http.StatusNotImplemented:
		return CodeNotImplemented
	case http.StatusServiceUnavailable:
		return CodeUnavailable
	}
	return CodeInternal
}

func statusForCode(code string) int {
	switch code {
	case CodeInvalid:
		return http.StatusBadRequest
	case CodeUnauthenticated:
		return http.StatusUnauthorized
	case CodeForbidden:
		return http.StatusForbidden
	case CodeNotFound:
		return http.StatusNotFound
	case CodeConflict:
		return http.StatusConflict
	case CodeNotImplemented:
		return http.StatusNotImplemented
	case CodeUnavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// fromAPIError converts an api.Error from an operation.
func fromAPIError(ae *api.Error) *Error {
	e := &Error{Status: statusForCode(ae.Code), Code: ae.Code, Message: cleanMessage(ae.Message)}
	if ae.Hint != nil {
		e.Hint = cleanMessage(*ae.Hint)
	}
	if ae.Reason != nil {
		e.Reason = *ae.Reason
	}
	if e.Message == "" {
		e.Message = "the operation failed"
	}
	return e
}

type idempotencyKeyCtx struct{}

// WithIdempotencyKey returns a context that sets the Idempotency-Key header
// of each call with a key that uses this context, or a context made from
// it. These POST calls send a key: CreateSandbox, StartSandbox,
// StopSandbox, RestartSandbox, CreateExec, CreatePolicyRule, PullTemplate,
// MakeAgentTemplate, ApplySandboxChanges, StartSecretLogin,
// SubmitOperationCode, SaveTemplate, ShutdownDaemon, PullKit, InspectKit,
// RecreateSandbox, CheckImport, ApproveMCPServer, StartMCPLogin,
// ReloadOrgPolicy, UpdateAgent, CreateCheckpoint, RestoreCheckpoint,
// ForkSandbox, CreateBranch, CreateTask, StopTask and PickTaskAttempt. These
// PUT calls send a key too: PutKitGrant, PutMCPServer, PutEventSinkCredential
// and SetSecretHelper. ImportTemplate, ImportSandbox, CreateToken and
// CreateTLSClient send no key. For 24 hours, the daemon answers the same key,
// method and path again with the first response, and it refuses the key for
// another request. So make a new context with a new key for each operation, and
// use the same key only to send the operation again after a network error. With
// no key in the context, the client makes a random key for each call, and uses
// it again only for its own retries.
func WithIdempotencyKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, idempotencyKeyCtx{}, key)
}

func idempotencyKey(ctx context.Context) string {
	if k, ok := ctx.Value(idempotencyKeyCtx{}).(string); ok && k != "" {
		return k
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// retryable tells if a POST can go again with the same Idempotency-Key: the
// connection broke after the client sent the request. The connection between
// the daemon and the server in front of it can break too. That server then
// answers with a status such as 502.
func retryable(err error) bool {
	if err == nil {
		return false
	}
	var ge *GatewayError
	if errors.As(err, &ge) {
		return ge.Status >= 500 && !ge.TimedOut()
	}
	var u *UnreachableError
	if errors.As(err, &u) {
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		neterr.Is(err, syscall.ECONNRESET, syscall.EPIPE)
}

// withRetry runs a POST that has an Idempotency-Key. If the connection
// breaks, it sends the request again with the same key, so the daemon does
// the work only once.
func withRetry[T any](ctx context.Context, fn func(key string) (T, error)) (T, error) {
	key := idempotencyKey(ctx)
	var (
		v   T
		err error
	)
	for attempt := 0; attempt < 3; attempt++ {
		v, err = fn(key)
		if !retryable(err) || ctx.Err() != nil {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 100 * time.Millisecond):
		}
	}
	return v, err
}
