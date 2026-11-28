// Package peercred checks the peer credentials of Unix socket connections.
// The daemon, the helper and the guest socket servers accept only the same
// OS user.
package peercred

import (
	"errors"
	"fmt"
	"net"
)

// ErrWrongUser is returned for a peer that is another user.
var ErrWrongUser = errors.New("peer is another user")

// Cred is the identity of a peer process.
type Cred struct {
	PID int
	UID int
	GID int
}

// Get returns the credentials of the peer of a Unix socket connection.
func Get(c net.Conn) (Cred, error) { return get(c) }

// CheckSameUser returns an error unless the peer has the UID of this
// process. Root (UID 0) is always accepted.
func CheckSameUser(c net.Conn) error {
	cr, err := get(c)
	if err != nil {
		return err
	}
	if cr.UID != myUID() && cr.UID != 0 {
		return fmt.Errorf("%w: uid %d", ErrWrongUser, cr.UID)
	}
	return nil
}

// Listener wraps a Unix listener. Accept closes and skips connections from
// other users.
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
