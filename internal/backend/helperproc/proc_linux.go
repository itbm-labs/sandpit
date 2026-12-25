package helperproc

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// IsHelper tells if pid is a running "sandpit-vmm <subcommand> --config
// <config>" process, for example "sandpit-vmm gvisor --config vmm.json".
// It protects against a PID that the system used again. It does not check
// the name of the program (the first argument). A zombie process is not
// running.
func IsHelper(pid int, subcommand, config string) bool {
	c, ok := helperConfig(pid, subcommand)
	return ok && c == config
}

// helperConfig returns the config argument of the running "sandpit-vmm
// <subcommand> --config <config>" process pid. It returns false when pid is
// no such process.
func helperConfig(pid int, subcommand string) (string, bool) {
	if pid <= 1 {
		return "", false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return "", false
	}
	config, ok := helperArg(strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00"), subcommand)
	if !ok {
		return "", false
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	i := bytes.LastIndexByte(stat, ')')
	if i < 0 || i+2 >= len(stat) {
		return "", false
	}
	state := stat[i+2]
	return config, state != 'Z' && state != 'X'
}

// DialUnixNoFollow connects to the Unix socket at p. It refuses a symbolic
// link and anything that is not a socket: it opens the socket file with
// O_PATH and O_NOFOLLOW and connects through /proc/self/fd.
func DialUnixNoFollow(ctx context.Context, p string) (net.Conn, error) {
	fd, err := unix.Open(p, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, fmt.Errorf("%s is not a socket", p)
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", "/proc/self/fd/"+strconv.Itoa(fd))
}
