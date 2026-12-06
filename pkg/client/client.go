// Package client is the Go SDK of the sandpitd API.
//
// The package wraps the generated client in package api. It adds the Unix
// socket transport, typed errors, helpers for long operations, the attach
// WebSocket, the event stream and file copy.
//
// Make a client with New. An empty host selects the socket of the local
// daemon. Each helper method returns an *Error when the daemon sends an
// error answer. An *UnreachableError tells that the client cannot connect to
// the daemon. The client talks only to a daemon of the same OS user (or
// root): it checks the peer credentials of the socket, and a process of
// another user on the socket is a *ForeignDaemonError.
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
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/itbm/sandpit/internal/paths"
	"github.com/itbm/sandpit/internal/peercred"
	"github.com/itbm/sandpit/internal/version"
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
)

// ErrUnreachable is the error that an UnreachableError matches with
// errors.Is.
var ErrUnreachable = errors.New("the Sandpit daemon is not reachable")

// UnreachableError tells that the client cannot connect to the daemon.
type UnreachableError struct {
	// Socket is the path of the API socket.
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

func causeText(err error) string {
	switch {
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

func hasCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

// baseURL is the URL of the API. The transport ignores the host name.
const baseURL = "http://sandpitd"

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
// An empty host selects the socket of the local daemon (see package paths).
// The forms "unix:///path/to/sandpitd.sock" and "/path/to/sandpitd.sock"
// select a socket. The forms "ssh://..." and "tcp://..." return
// ErrRemoteHost. New does not read SANDPIT_HOST; the CLI reads it.
// New does not connect to the daemon.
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
// /tmp/sandpit-<uid> that another user made first.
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
	}
	return "", fmt.Errorf("bad host %q: use unix:///path, ssh://user@host or tcp://host:port", host)
}

// ForeignDaemonError tells that the process that listens on the socket is
// another user, so it is not your daemon. The client sends it nothing.
type ForeignDaemonError struct {
	// UID and PID are the peer credentials of the process on the socket.
	UID int
	PID int
}

func (e *ForeignDaemonError) Error() string {
	return fmt.Sprintf("the process on the socket is another user (uid %d, PID %d), not your daemon", e.UID, e.PID)
}

// checkDaemonPeer checks the peer credentials of the process that listens
// on the socket: the daemon of this user, or root. A socket of another user
// can be an impostor that takes the secrets and the commands.
func checkDaemonPeer(c net.Conn) error {
	cr, err := peercred.Get(c)
	if err != nil {
		return fmt.Errorf("check the owner of the daemon socket: %w", err)
	}
	if cr.UID != os.Getuid() && cr.UID != 0 {
		return &ForeignDaemonError{UID: cr.UID, PID: cr.PID}
	}
	return nil
}

func unixTransport(socket string) *http.Transport {
	d := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := d.DialContext(ctx, "unix", socket)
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

// Socket returns the path of the API socket.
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
	case http.StatusForbidden, http.StatusUnauthorized:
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
	if e.Message == "" {
		e.Message = "the operation failed"
	}
	return e
}

type idempotencyKeyCtx struct{}

// WithIdempotencyKey returns a context that sets the Idempotency-Key header
// of each POST that uses this context, or a context made from it:
// CreateSandbox, StartSandbox, StopSandbox, CreateExec, CreatePolicyRule,
// PullTemplate, ApplySandboxChanges, StartSecretLogin, SubmitOperationCode,
// SaveTemplate and ShutdownDaemon. For 24 hours, the daemon answers the same key, method
// and path again with the first response, and it refuses the key for
// another request. So make a new context with a new key for each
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
