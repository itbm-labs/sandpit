package daemon

import (
	"net"
	"strings"
	"time"
)

// notify sends a state, for example "READY=1", to systemd when the daemon
// runs as a service with Type=notify. It does nothing with no NOTIFY_SOCKET.
func (d *daemon) notify(state string) {
	if err := sdNotify(d.notifySocket, state); err != nil {
		d.log.Warn("tell systemd the state of the daemon", "state", state, "error", err)
	}
}

// sdNotify sends state to the notification socket of systemd. The socket is
// a path, or an abstract socket name that starts with "@". sdNotify ignores
// other forms (for example vsock:), which a user service does not get.
func sdNotify(socket, state string) error {
	if socket == "" || (socket[0] != '/' && socket[0] != '@') {
		return nil
	}
	if strings.HasPrefix(socket, "@") {
		socket = "\x00" + socket[1:]
	}
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err = c.Write([]byte(state))
	return err
}
