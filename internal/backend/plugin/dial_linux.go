package plugin

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// dialEndpoint connects to the socket p below the folder dir. It opens
// dir and each folder of the path with O_NOFOLLOW, so a symbolic link
// that the guest or the plug-in made cannot lead out of dir. It refuses a
// file that is not a socket, and a socket that does not belong to the
// daemon user or to root. It connects through /proc/self/fd, so the check
// and the connection use the same file.
func dialEndpoint(ctx context.Context, dir, p string) (net.Conn, error) {
	parts, err := relParts(dir, p)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open the folder of the sandbox: %w", err)
	}
	for _, name := range parts[:len(parts)-1] {
		next, err := unix.Openat(fd, name, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return nil, fmt.Errorf("open a folder of the socket path: %w", err)
		}
		fd = next
	}
	sock, err := unix.Openat(fd, parts[len(parts)-1], unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	unix.Close(fd)
	if err != nil {
		return nil, fmt.Errorf("open the socket: %w", err)
	}
	defer unix.Close(sock)
	var st unix.Stat_t
	if err := unix.Fstat(sock, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, fmt.Errorf("the path is not a socket")
	}
	if uid := int(st.Uid); uid != os.Geteuid() && uid != 0 {
		return nil, fmt.Errorf("the socket belongs to the user %d", uid)
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", "/proc/self/fd/"+strconv.Itoa(sock))
}

// processGone tells if the process pid ended: it does not exist, or it is
// a zombie that its parent did not reap yet. go-plugin reaps the plug-in
// only after its pipes close, and a helper that kept the pipes open
// would delay that.
func processGone(pid int) bool {
	if pid <= 0 {
		return false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return os.IsNotExist(err)
	}
	// The state follows the command name, which is in parentheses and can
	// hold any byte.
	i := bytes.LastIndexByte(data, ')')
	if i < 0 || i+2 >= len(data) {
		return false
	}
	state := data[i+2]
	return state == 'Z' || state == 'X'
}
