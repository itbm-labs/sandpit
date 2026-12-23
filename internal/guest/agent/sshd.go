//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The SSH server of the guest (guestproto.OpSSHServe).
//
// The daemon sends one OpSSHServe call for each SSH connection. The call
// gives the private host key and the users. After the OK answer, the
// stream carries the bytes of the SSH connection in both directions, and
// the guest agent is the SSH server (golang.org/x/crypto/ssh). The server
// listens on no socket of the guest or of the host. Only the daemon can
// open a connection, so only a client that can use the daemon API can log
// in.
//
// Login: the server accepts the "none" method for the users of the
// request, and it offers no other method. The access check of the daemon
// API is the authentication. A user name that is not in the request gets
// a banner with the valid names, and the server closes the connection.
// The user Users[0] is the default user: the user of an exec with no user
// (the agent user, or the image user of an sbx@1 kit). The user root is
// root. Another name is the guest user with that name.
//
// Channels:
//
//   - session (sshd_session.go): a login shell, a command, or the sftp
//     subsystem (sftp.go), with or without a PTY.
//   - direct-tcpip (sshd_forward.go): a TCP connection to a loopback
//     address of the guest.
//
// The server refuses all other channel types, remote forwards
// (tcpip-forward), agent forwarding and X11.
//
// Limits: maxSSHConns open connections for each guest agent,
// maxSSHChannels open channels for each connection, sshHandshakeTimeout
// for the key exchange and the login, and sshMaxAuthTries login attempts.
// The end of the guest agent closes all connections.
//
// Request.SSH holds a private key. This file never puts it in a log or in
// an answer. The server never logs the data of a session, a command or an
// environment value.

const (
	// sshConnLimit is the default of maxSSHConns. It is the limit of the
	// daemon for each sandbox (sandbox.MaxSSHServerConns).
	sshConnLimit = 32
	// sshChannelLimit is the default of maxSSHChannels.
	sshChannelLimit = 64
	// sshMaxAuthTries is the largest number of failed login attempts on a
	// connection.
	sshMaxAuthTries = 3
	// sshServerVersion is the version string of the SSH server.
	sshServerVersion = "SSH-2.0-sandpit"
	// sshPermSpec is the key of the user spec in ssh.Permissions.
	sshPermSpec = "sandpit-user-spec"
)

// maxSSHConns is the largest number of open SSH connections of one guest
// agent, and maxSSHChannels the largest number of open channels of one
// connection. sshHandshakeTimeout limits the key exchange and the login.
// Tests change the values before the guest agent starts.
var (
	maxSSHConns         = sshConnLimit
	maxSSHChannels      = sshChannelLimit
	sshHandshakeTimeout = 30 * time.Second
)

func init() { registerFeature(guestproto.FeatureSSHServer) }

// sshServers holds the SSH server state of each running agent. Tests run
// more than one agent in a process.
var sshServers = struct {
	mu sync.Mutex
	m  map[*agent]*sshServer
}{m: make(map[*agent]*sshServer)}

// sshServer is the SSH server state of one agent.
type sshServer struct {
	// ctx is cancelled when the agent quits. Then the open connections
	// close.
	ctx      context.Context
	max      int
	limitLog rateLog
	seq      atomic.Uint64

	mu   sync.Mutex
	open int
}

// sshServer returns the SSH server state of the agent. It makes the
// state on the first call. When the agent quits, it removes the state.
func (a *agent) sshServer() *sshServer {
	sshServers.mu.Lock()
	defer sshServers.mu.Unlock()
	if s := sshServers.m[a]; s != nil {
		return s
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &sshServer{ctx: ctx, max: maxSSHConns}
	sshServers.m[a] = s
	go func() {
		<-a.quit
		cancel()
		sshServers.mu.Lock()
		if sshServers.m[a] == s {
			delete(sshServers.m, a)
		}
		sshServers.mu.Unlock()
	}()
	return s
}

// acquire counts one more open connection. It returns false when the
// limit is reached.
func (s *sshServer) acquire() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open >= s.max {
		return false
	}
	s.open++
	return true
}

// release counts one less open connection.
func (s *sshServer) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open--
}

// serveSSH handles guestproto.OpSSHServe. It returns when the SSH
// connection ends.
func (a *agent) serveSSH(req guestproto.Request, st net.Conn) {
	// Validate accepts a nil request and never quotes the key.
	if err := req.SSH.Validate(); err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	signer, err := ssh.ParsePrivateKey(req.SSH.HostKey)
	// From here, only the signer keeps the key.
	clear(req.SSH.HostKey)
	if err != nil {
		// The error of the parser can hold parts of the key, so the
		// answer does not quote it.
		_ = guestproto.WriteJSON(st, errResp("ssh server: the SSH server cannot use the host key"))
		return
	}
	srv := a.sshServer()
	if !srv.acquire() {
		srv.limitLog.printf(a.log, "ssh: %d connections are open; refused a new connection", srv.max)
		_ = guestproto.WriteJSON(st, errResp("the guest agent has %d open SSH connections, which is the limit", srv.max))
		return
	}
	defer srv.release()
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	c := &sshServerConn{
		a:           a,
		srv:         srv,
		id:          srv.seq.Add(1),
		users:       slices.Clone(req.SSH.Users),
		maxChannels: maxSSHChannels,
	}
	c.serve(st, signer)
}

// sshServerConn is one SSH connection.
type sshServerConn struct {
	a     *agent
	srv   *sshServer
	id    uint64
	users []string
	// spec is the user of the processes, for agent.resolveExec. The
	// login sets it.
	spec string

	maxChannels    int
	noMoreSessions atomic.Bool
	refuseLog      rateLog

	mu       sync.Mutex
	channels int
}

// serve runs the SSH protocol on st until the connection ends or the
// agent quits.
func (c *sshServerConn) serve(st net.Conn, signer ssh.Signer) {
	cfg := &ssh.ServerConfig{
		NoClientAuth:         true,
		NoClientAuthCallback: c.login,
		MaxAuthTries:         sshMaxAuthTries,
		ServerVersion:        sshServerVersion,
		BannerCallback:       c.banner,
	}
	cfg.AddHostKey(signer)
	_ = st.SetDeadline(time.Now().Add(sshHandshakeTimeout))
	sc, chans, reqs, err := ssh.NewServerConn(st, cfg)
	if err != nil {
		// The error can hold text of the client, so the log has none of
		// it.
		c.a.log.printf("ssh: connection %d ended before a login", c.id)
		return
	}
	_ = st.SetDeadline(time.Time{})
	defer sc.Close()
	stop := context.AfterFunc(c.srv.ctx, func() { _ = sc.Close() })
	defer stop()
	if sc.Permissions != nil {
		c.spec = sc.Permissions.Extensions[sshPermSpec]
	}
	c.a.log.printf("ssh: connection %d opened for the user %s", c.id, sc.User())

	go c.globalRequests(reqs)
	var wg sync.WaitGroup
	for nc := range chans {
		c.channel(nc, &wg)
	}
	// The connection ended. Its channels are closed, so the channel
	// handlers end.
	_ = sc.Close()
	wg.Wait()
	c.a.log.printf("ssh: connection %d closed", c.id)
}

// errSSHUser is the login error of a user name that is not valid.
var errSSHUser = errors.New("ssh: the user is not a user of this sandbox")

// login is the "none" login method. It accepts the users of the request
// whose guest user exists.
func (c *sshServerConn) login(cm ssh.ConnMetadata) (*ssh.Permissions, error) {
	name := cm.User()
	if !slices.Contains(c.users, name) {
		return nil, errSSHUser
	}
	spec, err := c.a.sshUserSpec(name, c.users[0])
	if err != nil {
		c.a.log.printf("ssh: connection %d: no guest user for the SSH user %s: %v", c.id, name, err)
		return nil, errSSHUser
	}
	return &ssh.Permissions{Extensions: map[string]string{sshPermSpec: spec}}, nil
}

// banner tells a client with a user name that is not valid which names
// it can use. The text never quotes the name of the client.
func (c *sshServerConn) banner(cm ssh.ConnMetadata) string {
	if slices.Contains(c.users, cm.User()) {
		return ""
	}
	return fmt.Sprintf("This sandbox has no SSH user with that name. Log in as one of these users: %s.\r\n",
		strings.Join(c.users, ", "))
}

// sshUserSpec returns the user spec of resolveExec for the SSH user name.
// def is the default SSH user (SSHServe.Users[0]).
func (a *agent) sshUserSpec(name, def string) (string, error) {
	switch {
	case name == "root":
		if u, err := a.sys.lookupUser("root"); err == nil && u.UID == 0 {
			return "root", nil
		}
		// An image with no root entry: UID 0 has a default entry.
		return "0", nil
	case name == def:
		// The agent user, or the image user of an sbx@1 kit, which
		// takes the place of the agent user.
		if _, err := a.sys.lookupUser(a.cfg.AgentUser); err != nil {
			return "", err
		}
		return a.cfg.AgentUser, nil
	default:
		if _, err := a.sys.lookupUser(name); err != nil {
			return "", err
		}
		return name, nil
	}
}

// globalRequests answers the global requests of the client. Only
// no-more-sessions@openssh.com succeeds. A remote forward (tcpip-forward,
// streamlocal-forward@openssh.com) fails, and so does a keepalive: for
// OpenSSH, each answer to a keepalive shows that the server is alive.
func (c *sshServerConn) globalRequests(reqs <-chan *ssh.Request) {
	for r := range reqs {
		ok := false
		if r.Type == "no-more-sessions@openssh.com" {
			c.noMoreSessions.Store(true)
			ok = true
		}
		if r.WantReply {
			_ = r.Reply(ok, nil)
		}
	}
}

// channel starts the handler of a new channel, or refuses the channel.
func (c *sshServerConn) channel(nc ssh.NewChannel, wg *sync.WaitGroup) {
	var handle func(ssh.NewChannel)
	switch nc.ChannelType() {
	case "session":
		if c.noMoreSessions.Load() {
			_ = nc.Reject(ssh.Prohibited, "the client asked for no more sessions")
			return
		}
		handle = c.session
	case "direct-tcpip":
		handle = c.directTCPIP
	case "direct-streamlocal@openssh.com":
		_ = nc.Reject(ssh.Prohibited, "the SSH server of the guest does not forward to Unix sockets")
		return
	case "x11", "auth-agent@openssh.com", "forwarded-tcpip", "forwarded-streamlocal@openssh.com":
		_ = nc.Reject(ssh.Prohibited, "the SSH server of the guest does not open this channel type")
		return
	default:
		_ = nc.Reject(ssh.UnknownChannelType, "the SSH server of the guest does not know this channel type")
		return
	}
	if !c.acquireChannel() {
		_ = nc.Reject(ssh.ResourceShortage,
			fmt.Sprintf("the connection has %d open channels, which is the limit", c.maxChannels))
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer c.releaseChannel()
		defer recoverLog(c.a.log, "ssh channel")
		handle(nc)
	}()
}

// acquireChannel counts one more open channel. It returns false when the
// limit is reached.
func (c *sshServerConn) acquireChannel() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.channels >= c.maxChannels {
		return false
	}
	c.channels++
	return true
}

// releaseChannel counts one less open channel.
func (c *sshServerConn) releaseChannel() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.channels--
}
