// Package client is the Go SDK of the sandpitd API.
//
// The package wraps the generated client in package api. It adds the
// transport (a Unix socket, or a named pipe on Windows), typed errors,
// helpers for long operations, the attach WebSocket, the event stream and
// file copy.
//
// Make a client with New. An empty host selects the socket of the local
// daemon. Each helper method returns an *Error when the daemon sends an
// error answer. An *UnreachableError tells that the client cannot connect to
// the daemon. The client talks only to a daemon of the same OS user (or
// root): it checks the peer credentials of the socket, and a process of
// another user on the socket is a *ForeignDaemonError. On Windows, the
// process on the named pipe must also have all the access of the user, so
// a jailed process of the user cannot act as the daemon.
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
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/itbm/sandpit/internal/paths"
	"github.com/itbm/sandpit/internal/peercred"
	"github.com/itbm/sandpit/internal/version"
	"github.com/itbm/sandpit/internal/winsec"
	"github.com/itbm/sandpit/pkg/api"
)

// ErrRemoteHost is returned for an ssh:// or tcp:// host. Remote daemons come
// in phase 4.
var ErrRemoteHost = errors.New("remote daemons (ssh:// and tcp://) come in phase 4")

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
)

// ErrUnreachable is the error that an UnreachableError matches with
// errors.Is.
var ErrUnreachable = errors.New("the Sandpit daemon is not reachable")

// UnreachableError tells that the client cannot connect to the daemon.
type UnreachableError struct {
	// Socket is the path of the API socket, or the name of the named pipe
	// on Windows.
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

// errNoPipe tells that the named pipe of the daemon does not exist, which
// means that no daemon listens on it. Only the dial on Windows gives it.
var errNoPipe = errors.New("the named pipe does not exist")

func causeText(err error) string {
	switch {
	// On Windows, syscall.ENOENT is ERROR_FILE_NOT_FOUND, which the dial
	// of a missing pipe also gives, so check for a pipe first.
	case errors.Is(err, errNoPipe):
		return errNoPipe.Error()
	case errors.Is(err, syscall.ENOENT):
		return "the socket does not exist"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.EACCES):
		return "permission denied"
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Err.Error()
	}
	return err.Error()
}

// IsNotFound tells if err is an API error with the code not_found.
func IsNotFound(err error) bool { return hasCode(err, CodeNotFound) }

// IsConflict tells if err is an API error with the code conflict.
func IsConflict(err error) bool { return hasCode(err, CodeConflict) }

// IsNotImplemented tells if err is an API error with the code
// not_implemented. The daemon sends it for a feature of a later phase.
func IsNotImplemented(err error) bool { return hasCode(err, CodeNotImplemented) }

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

// baseURL is the URL of the API. The transport ignores the host name.
const baseURL = "http://sandpitd"

// dialTimeout limits the connection to the daemon.
const dialTimeout = 5 * time.Second

// Client is a client of the sandpitd API. It is safe for concurrent use.
type Client struct {
	api       *api.ClientWithResponses
	hc        *http.Client
	socket    string
	userAgent string
	pollMin   time.Duration
	pollMax   time.Duration
}

// Option changes a Client.
type Option func(*Client)

// WithHTTPClient sets the HTTP client. Its transport must send each request
// to the daemon. Use it for tests or for a special transport. The client
// must have no Timeout, because streams and WebSockets stay open.
func WithHTTPClient(hc *http.Client) Option { return func(c *Client) { c.hc = hc } }

// WithUserAgent sets the User-Agent header.
func WithUserAgent(ua string) Option { return func(c *Client) { c.userAgent = ua } }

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
// "npipe://./pipe/NAME" select the named pipe \\.\pipe\NAME. The forms
// "ssh://..." and "tcp://..." return ErrRemoteHost. New does not read
// SANDPIT_HOST; the CLI reads it. New does not connect to the daemon.
func New(host string, opts ...Option) (*Client, error) {
	socket, err := SocketPath(host)
	if err != nil {
		return nil, err
	}
	c := &Client{
		socket:    socket,
		userAgent: "sandpit-go/" + version.Version,
		pollMin:   50 * time.Millisecond,
		pollMax:   time.Second,
	}
	for _, o := range opts {
		o(c)
	}
	if c.hc == nil {
		c.hc = &http.Client{Transport: unixTransport(socket)}
	}
	ua := c.userAgent
	ac, err := api.NewClientWithResponses(baseURL,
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

// SocketPath returns the socket path for a host value as New reads it. For
// the local daemon (an empty host), it refuses a runtime folder that another
// user can own or change (*paths.UnsafeDirError), for example a
// /tmp/sandpit-<uid> that another user made first. For a named pipe host
// (Windows only), it returns the pipe name, for example
// \\.\pipe\sandpitd-S-1-5-21-1-2-3-1001-0123abcd.
func SocketPath(host string) (string, error) {
	h := strings.TrimSpace(host)
	switch {
	case h == "":
		p, err := paths.Default()
		if err != nil {
			return "", err
		}
		if err := paths.CheckRuntimeDir(p.RuntimeDir); err != nil {
			return "", err
		}
		return p.Socket(), nil
	case strings.HasPrefix(h, "ssh://"), strings.HasPrefix(h, "tcp://"):
		return "", ErrRemoteHost
	case strings.HasPrefix(h, "unix://"):
		s := strings.TrimPrefix(h, "unix://")
		if s == "" || !strings.HasPrefix(s, "/") {
			return "", fmt.Errorf("bad host %q: use unix:///absolute/path", host)
		}
		return s, nil
	case strings.HasPrefix(h, "/"):
		return h, nil
	case strings.HasPrefix(h, "npipe://"):
		name, err := parsePipeHost(h)
		if err != nil {
			return "", fmt.Errorf("bad host %q: %w", host, err)
		}
		return pipeHost(host, name)
	}
	return "", fmt.Errorf("bad host %q: use unix:///path, npipe:////./pipe/NAME (Windows), ssh://user@host or tcp://host:port", host)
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
func (c *Client) HTTPClient() *http.Client { return c.hc }

// Socket returns the path of the API socket, or the name of the named pipe
// on Windows.
func (c *Client) Socket() string { return c.socket }

// transportErr wraps an error that has no HTTP answer.
func (c *Client) transportErr(err error) error {
	if err == nil {
		return nil
	}
	var u *UnreachableError
	if errors.As(err, &u) {
		return u
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("request to the Sandpit daemon failed: %w", err)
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
		e.Message = ae.Message
		if ae.Hint != nil {
			e.Hint = *ae.Hint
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
	msg := strings.TrimSpace(string(body))
	if len(msg) > 200 {
		msg = msg[:200]
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	e.Message = fmt.Sprintf("the daemon answered HTTP %d: %s", status, msg)
	return e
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
	e := &Error{Status: statusForCode(ae.Code), Code: ae.Code, Message: ae.Message}
	if ae.Hint != nil {
		e.Hint = *ae.Hint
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
// StopSandbox, CreateExec, CreatePolicyRule, PullTemplate,
// ApplySandboxChanges, StartSecretLogin, SubmitOperationCode, SaveTemplate,
// ShutdownDaemon, PullKit, InspectKit, RecreateSandbox, CheckImport,
// ApproveMCPServer, StartMCPLogin and ReloadOrgPolicy. These PUT calls send
// a key too: PutKitGrant, PutMCPServer, PutEventSinkCredential and
// SetSecretHelper. ImportTemplate, ImportSandbox, CreateToken and
// CreateTLSClient send no key. For 24 hours, the daemon answers the same
// key, method and path again with the first response, and it refuses the
// key for another request. So make a new context with a new key for each
// operation, and use the same key only to send the operation again after a
// network error. With no key in the context, the client makes a random key
// for each call, and uses it again only for its own retries.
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
// connection broke after the client sent the request.
func retryable(err error) bool {
	if err == nil {
		return false
	}
	var u *UnreachableError
	if errors.As(err, &u) {
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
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
