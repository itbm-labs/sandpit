// Package peercred checks the peer credentials of local socket
// connections. The daemon, the helper and the guest socket servers accept
// only the same OS user.
//
// On Linux and macOS, a connection is a Unix socket connection. The peer
// must have the UID of this process, or be root.
//
// On Windows, a connection is a named pipe connection (the daemon API) or
// an AF_UNIX socket connection (the sockets of a sandbox). Get finds the
// process at the other end and reads its access token. CheckSameUser
// accepts only a peer with the user SID of this process that also has all
// the access of that user: its token is not restricted, it is not an
// AppContainer token, and its integrity level is Medium or higher
// (winsec.Info.CheckSameUser). So the jailed helper of a sandbox, which
// has a restricted token of the same user, cannot use the daemon API.
// CheckSameUserJailed accepts such a peer: the daemon uses it for the
// sockets of the helper.
//
// Limit on Windows: the check reads the token of the peer process by its
// process ID. A process of the same user that can open another process
// of the user (see package winjail) can act through that process.
package peercred

import (
	"errors"
	"fmt"
	"net"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// ErrWrongUser is returned for a peer that is another user.
var ErrWrongUser = errors.New("peer is another user")

// ErrLimitedPeer is returned on Windows for a peer of the same user with
// less access than the user: a restricted token, an AppContainer token or
// an integrity level below Medium.
var ErrLimitedPeer = errors.New("peer runs with less access than its user")

// Cred is the identity of a peer process.
type Cred struct {
	PID int
	// UID and GID are the user and the group of the peer. They are -1 on
	// Windows, which has no user IDs.
	UID int
	GID int
	// SID is the user SID of the peer on Windows. It is empty on other
	// systems.
	SID string
	// Restricted tells that the token of the peer has restricting SIDs
	// (Windows only).
	Restricted bool
	// AppContainer tells that the peer runs in an AppContainer (Windows
	// only).
	AppContainer bool
	// Integrity is the mandatory integrity level of the peer, for example
	// winsec.IntegrityMedium (Windows only).
	Integrity uint32
}

// Get returns the credentials of the peer of a connection: a Unix socket
// connection, or on Windows also a named pipe connection.
func Get(c net.Conn) (Cred, error) { return get(c) }

// CheckSameUser returns an error unless the peer is the user of this
// process. On Linux and macOS, root (UID 0) is always accepted. On
// Windows, the peer must also have all the access of the user (see the
// package documentation).
func CheckSameUser(c net.Conn) error {
	cr, err := get(c)
	if err != nil {
		return err
	}
	return checkCred(cr, false)
}

// CheckSameUser applies the rule of the function CheckSameUser to the
// credentials c, for example credentials from Get.
func (c Cred) CheckSameUser() error { return checkCred(c, false) }

// CheckSameUserJailed is CheckSameUser for a peer that can run in a jail
// of the same user, for example the helper of a sandbox. On Windows, it
// accepts a peer with the user SID of this process also when its token is
// restricted, is an AppContainer token or has a low integrity level. On
// Linux and macOS, it is the same as CheckSameUser.
func CheckSameUserJailed(c net.Conn) error {
	cr, err := get(c)
	if err != nil {
		return err
	}
	return checkCred(cr, true)
}

// currentSID returns the user SID of this process. Only Windows has one;
// peercred_windows.go sets it.
var currentSID = func() (string, error) { return "", errors.New("this system has no user SIDs") }

// checkCred applies the peer rule to cr. A peer with a SID (Windows) must
// have the SID of this process; jailed tells if the peer may also have less
// access than its user.
func checkCred(cr Cred, jailed bool) error {
	if cr.SID == "" {
		// On Windows, UID is -1 and each peer must have a SID. Fail
		// closed for a peer with neither.
		if cr.UID < 0 {
			return fmt.Errorf("%w: the peer has no user ID and no SID", ErrWrongUser)
		}
		if cr.UID != myUID() && cr.UID != 0 {
			return fmt.Errorf("%w: uid %d", ErrWrongUser, cr.UID)
		}
		return nil
	}
	sid, err := currentSID()
	if err != nil {
		return err
	}
	return checkSID(cr, sid, jailed)
}

// checkSID is the peer rule of Windows. sid is the user SID of this
// process. The errors wrap a *winsec.PeerError.
func checkSID(cr Cred, sid string, jailed bool) error {
	if sid == "" || cr.SID != sid {
		return fmt.Errorf("%w: %w", ErrWrongUser, &winsec.PeerError{SID: cr.SID, Reason: "belongs to another user"})
	}
	if jailed {
		return nil
	}
	info := winsec.Info{SID: cr.SID, Restricted: cr.Restricted, AppContainer: cr.AppContainer, Integrity: cr.Integrity}
	if err := info.CheckSameUser(sid); err != nil {
		return fmt.Errorf("%w: %w", ErrLimitedPeer, err)
	}
	return nil
}

// Listener wraps a Unix listener, or a named pipe listener on Windows.
// Accept closes and skips connections from other users. On Windows, it
// also skips connections from processes of the same user with less
// access (see CheckSameUser).
type Listener struct {
	net.Listener
	// OnReject is called for each rejected connection. It can be nil.
	OnReject func(error)
}

// Accept returns the next connection from the same user.
func (l *Listener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if err := CheckSameUser(c); err != nil {
			if l.OnReject != nil {
				l.OnReject(err)
			}
			c.Close()
			continue
		}
		return c, nil
	}
}
