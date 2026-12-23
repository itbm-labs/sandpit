package services

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// StreamDisplay is the name of the Wails stream of the display sessions.
// Package bridge serves it (bridge.DisplayHandler).
const StreamDisplay = "sandpit.display"

// Limits of the display sessions.
const (
	// MaxDisplays is the most display sessions that the app keeps open.
	// The daemon also limits each sandbox to 4 viewers.
	MaxDisplays = 8
	// DefaultDisplayClaimTimeout is how long a display session waits for
	// the page to open its stream. Then the app closes the connection.
	DefaultDisplayClaimTimeout = 15 * time.Second
	// displayDialTimeout is the longest time that Open waits for the
	// daemon.
	displayDialTimeout = 30 * time.Second
	// maxDisplayServer is the longest name of the display programs that
	// Status returns.
	maxDisplayServer = 64
	// maxDisplayError is the longest error text that Status returns.
	maxDisplayError = 500
)

// DisplayInfo tells the front end how to connect to a display session.
type DisplayInfo struct {
	// SessionID is the ID of the session in the app. The display stream
	// accepts it only once.
	SessionID string `json:"session_id"`
	// Sandbox is the sandbox of the session, as the front end gave it.
	Sandbox string `json:"sandbox"`
	// Stream is the name of the Wails stream to open for the session.
	Stream string `json:"stream"`
}

// DisplayConn is a display session that the display stream claimed.
type DisplayConn struct {
	// ID is the ID of the session.
	ID string
	// Sandbox is the sandbox of the session.
	Sandbox string
	// Conn carries the bytes of one RFB (VNC) connection to the VNC server
	// of the sandbox. Displays closes it when it removes the session.
	Conn net.Conn
}

// displaySession is a display session in the registry.
type displaySession struct {
	sandbox string
	conn    net.Conn
	claimed bool
	timer   *time.Timer
}

// Displays is the registry of the display sessions that DisplayService
// opened in this app run. Each session holds a connection to the VNC
// server of a sandbox. The display stream accepts only these sessions,
// and each session only once. A session that no stream claims within the
// claim timeout goes away. It is safe for concurrent use. It is not a
// bound service.
type Displays struct {
	mu sync.Mutex
	m  map[string]*displaySession
	// pending is the number of slots that reserve took for sessions that
	// Open makes now.
	pending int
	timeout time.Duration
}

// NewDisplays returns an empty registry. claimTimeout is how long a
// session waits for its stream; zero gives DefaultDisplayClaimTimeout.
func NewDisplays(claimTimeout time.Duration) *Displays {
	if claimTimeout <= 0 {
		claimTimeout = DefaultDisplayClaimTimeout
	}
	return &Displays{m: map[string]*displaySession{}, timeout: claimTimeout}
}

// reserve takes a slot for a session before Open connects to the daemon.
// It refuses more than MaxDisplays sessions.
func (d *Displays) reserve() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.m)+d.pending >= MaxDisplays {
		return errorf(CodeConflict, "the app has %d open displays; close a display first", MaxDisplays)
	}
	d.pending++
	return nil
}

// release gives back the slot that reserve took.
func (d *Displays) release() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pending--
}

// commit puts a session into the slot that reserve took. The session goes
// away when no stream claims it within the claim timeout.
func (d *Displays) commit(id, sandbox string, conn net.Conn) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pending--
	s := &displaySession{sandbox: sandbox, conn: conn}
	d.m[id] = s
	s.timer = time.AfterFunc(d.timeout, func() { d.expire(id, s) })
}

// expire removes a session that no stream claimed.
func (d *Displays) expire(id string, s *displaySession) {
	d.mu.Lock()
	cur, ok := d.m[id]
	if !ok || cur != s || s.claimed {
		d.mu.Unlock()
		return
	}
	delete(d.m, id)
	d.mu.Unlock()
	_ = s.conn.Close()
}

// Claim gives the connection of a session to the display stream. It
// returns false for an unknown session, and for a session that a stream
// claimed already.
func (d *Displays) Claim(id string) (DisplayConn, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.m[id]
	if !ok || s.claimed {
		return DisplayConn{}, false
	}
	s.claimed = true
	s.timer.Stop()
	return DisplayConn{ID: id, Sandbox: s.sandbox, Conn: s.conn}, true
}

// Has tells if a session is in the registry.
func (d *Displays) Has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.m[id]
	return ok
}

// Len returns the number of open sessions.
func (d *Displays) Len() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.m)
}

// Remove removes a session and closes its connection. The stream of the
// session then ends. It tells if the session was in the registry.
func (d *Displays) Remove(id string) bool {
	d.mu.Lock()
	s, ok := d.m[id]
	delete(d.m, id)
	d.mu.Unlock()
	if !ok {
		return false
	}
	s.timer.Stop()
	_ = s.conn.Close()
	return true
}

// CloseAll removes all sessions and closes their connections.
func (d *Displays) CloseAll() {
	d.mu.Lock()
	all := d.m
	d.m = map[string]*displaySession{}
	d.mu.Unlock()
	for _, s := range all {
		s.timer.Stop()
		_ = s.conn.Close()
	}
}

// newDisplayID returns a random session ID of 32 hex digits.
func newDisplayID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "display-" + hex.EncodeToString(b[:])
}

// DisplayService shows the virtual display of a sandbox. The front end
// draws the screen with an RFB (VNC) client in the page, and sends the
// keyboard and mouse input of the user to the sandbox:
//
//  1. Status tells if the sandbox has a display, and if its VNC server is
//     ready.
//  2. Open connects to the VNC server of the sandbox through the daemon
//     (GET /v1/sandboxes/{id}/display/connect) and returns a session ID.
//  3. The page opens the stream StreamDisplay with the session ID. The
//     stream carries the bytes of the RFB connection. The page opens no
//     socket itself.
//
// The display gives the user the keyboard and the mouse of the apps in
// the sandbox. It never shares the clipboard or the screen of the host.
// The daemon needs the token scope run for a connection.
type DisplayService struct {
	d *Deps
}

// Status returns the display of a sandbox: the size, the state of its VNC
// server and the number of open viewers. A sandbox with no display gives
// enabled false and the state off. The texts of the daemon are cleaned.
func (s *DisplayService) Status(ctx context.Context, sandbox string) (*api.SandboxDisplay, error) {
	if err := checkID("sandbox", sandbox); err != nil {
		return nil, err
	}
	st, err := s.d.Client.SandboxDisplay(ctx, sandbox)
	if err != nil {
		return nil, err
	}
	out := *st
	out.Sandbox = cleanText(out.Sandbox, 256)
	if !out.State.Valid() {
		out.State = api.SandboxDisplayStateFailed
	}
	out.Viewers = max(out.Viewers, 0)
	out.Server = cleanOptional(out.Server, maxDisplayServer)
	out.Error = cleanOptional(out.Error, maxDisplayError)
	return &out, nil
}

// cleanOptional cleans an optional text. An empty text gives nil.
func cleanOptional(p *string, max int) *string {
	if p == nil {
		return nil
	}
	v := cleanText(*p, max)
	if v == "" {
		return nil
	}
	return &v
}

// Open connects to the display of a running sandbox and returns a session
// for the display stream. The page must open the stream within the claim
// timeout (15 seconds). The daemon refuses a sandbox with no display
// (conflict, reason display_off), a sandbox that does not run (conflict),
// a fifth viewer of a sandbox (too_many_requests) and a VNC server that is
// not ready (unavailable).
func (s *DisplayService) Open(ctx context.Context, sandbox string) (*DisplayInfo, error) {
	if err := checkID("sandbox", sandbox); err != nil {
		return nil, err
	}
	if err := s.d.Displays.reserve(); err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, displayDialTimeout)
	defer cancel()
	conn, err := s.d.Client.DialDisplay(dctx, sandbox)
	if err != nil {
		s.d.Displays.release()
		return nil, err
	}
	id := newDisplayID()
	s.d.Displays.commit(id, sandbox, conn)
	return &DisplayInfo{SessionID: id, Sandbox: sandbox, Stream: StreamDisplay}, nil
}

// Close ends a display session and closes its stream. Close of an unknown
// session does nothing.
func (s *DisplayService) Close(_ context.Context, sessionID string) error {
	if err := checkID("display session", sessionID); err != nil {
		return err
	}
	s.d.Displays.Remove(sessionID)
	return nil
}
