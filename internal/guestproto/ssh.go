package guestproto

import (
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// The SSH server of the guest agent.
//
// OpSSHServe: Request.SSH gives the host key and the users. After an OK
// Response frame, the stream carries the raw bytes of one SSH connection
// in both directions. The guest agent is the SSH server, and the daemon
// connects the stream to an SSH client. The stream ends when either side
// closes it. The guest answers OK false at once when it cannot serve the
// connection.
//
// The SFTP subsystem runs in a child process: the guest agent starts its
// own program with the program name SFTPServerName.
//
// Request.SSH holds a private key. The daemon and the guest agent never
// put it in a log, an event or an error. The String, GoString, Format and
// LogValue methods of SSHServe leave the key out.

// Operation, feature and names of the SSH server.
const (
	// OpSSHServe serves one SSH connection on the stream. Feature:
	// FeatureSSHServer.
	OpSSHServe = "ssh-server.serve"
	// FeatureSSHServer is the feature of OpSSHServe.
	FeatureSSHServer = "ssh-server"
	// SFTPServerName is the program name (argv[0]) of the SFTP child
	// process of the guest agent.
	SFTPServerName = "sandpit-sftp-server"
	// MaxSSHHostKey is the largest SSHServe.HostKey in bytes.
	MaxSSHHostKey = 8 << 10
	// MaxSSHUsers is the largest number of SSHServe.Users.
	MaxSSHUsers = 4
)

// maxSSHUser is the longest user name in bytes.
const maxSSHUser = 32

// SSHServe is the request of an OpSSHServe call.
type SSHServe struct {
	// HostKey is the private host key of the SSH server, as a PEM block,
	// for example an OpenSSH ed25519 key. It has at most MaxSSHHostKey
	// bytes.
	HostKey []byte `json:"host_key"`
	// Users are the guest users that the SSH client can log in as: 1 to
	// MaxSSHUsers names. Users[0] is the default user.
	Users []string `json:"users"`
}

// Validate checks an SSHServe: a host key of 1 to MaxSSHHostKey bytes that
// holds a PEM block of a private key, and 1 to MaxSSHUsers different user
// names of the form of a guest user name. The error never quotes the key.
func (s *SSHServe) Validate() error {
	if s == nil {
		return errors.New("ssh server: no request")
	}
	switch {
	case len(s.HostKey) == 0:
		return errors.New("ssh server: no host key")
	case len(s.HostKey) > MaxSSHHostKey:
		return fmt.Errorf("ssh server: the host key has %d bytes; the limit is %d", len(s.HostKey), MaxSSHHostKey)
	}
	if b, _ := pem.Decode(s.HostKey); b == nil || !strings.HasSuffix(b.Type, "PRIVATE KEY") {
		return errors.New("ssh server: the host key is not a PEM block of a private key")
	}
	if len(s.Users) == 0 || len(s.Users) > MaxSSHUsers {
		return fmt.Errorf("ssh server: %d users; give 1 to %d users", len(s.Users), MaxSSHUsers)
	}
	for i, u := range s.Users {
		if !validSSHUser(u) {
			return fmt.Errorf("ssh server: user %d is not a valid user name", i)
		}
		for j := range i {
			if s.Users[j] == u {
				return fmt.Errorf("ssh server: user %d is the same as user %d", i, j)
			}
		}
	}
	return nil
}

// String describes the request with no host key, so that a log line never
// shows the key.
func (s SSHServe) String() string {
	return fmt.Sprintf("SSHServe{users: %q, host key: %d bytes}", s.Users, len(s.HostKey))
}

// GoString returns the same text as String.
func (s SSHServe) GoString() string { return s.String() }

// Format writes the text of String for each verb, so that no fmt verb
// (for example %d or %#v) shows the host key.
func (s SSHServe) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// LogValue makes log/slog write the users and the size of the host key,
// but not the key. Without it, a JSON handler writes the key.
func (s SSHServe) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Any("users", s.Users),
		slog.Int("host_key_bytes", len(s.HostKey)),
	)
}

// validSSHUser tells if s has the form of a guest user name, as the guest
// agent accepts it: a lower-case letter or '_', then up to 31 lower-case
// letters, digits, '_', '.' and '-'.
func validSSHUser(s string) bool {
	if s == "" || len(s) > maxSSHUser {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c == '_':
		case i > 0 && (c >= '0' && c <= '9' || c == '.' || c == '-'):
		default:
			return false
		}
	}
	return true
}
