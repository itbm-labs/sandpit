package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the ssh mode: a fake ssh program for the tests of the
// ssh:// transport of the SDKs. For each connection, an SDK runs the ssh
// program with these arguments:
//
//	-o BatchMode=yes [-p PORT] -- [USER@]HOST sandpit system dial-stdio [--socket PATH]
//
// The fake checks the arguments, and connects its stdin and its stdout to
// the socket PATH, as "sandpit system dial-stdio" does on a server. With
// no --socket, it uses the socket in SANDPIT_SDK_FAKE_SOCKET. With no
// socket at all, it starts its own fake daemon with the test data, for
// this one connection only.
//
// Two variables change what the fake does:
//
//   - SANDPIT_SDK_FAKE_SSH_LOG is the path of a file. The fake adds its
//     arguments to the file as one JSON line, so that a test can check
//     them.
//   - SANDPIT_SDK_FAKE_SSH_MODE makes the fake fail as ssh or dial-stdio
//     fails: hostkey, denied and resolve (ssh exits with 255), notfound
//     (no sandpit on the server, exit code 127) and nodaemon (no daemon on
//     the server, exit code 1). The default, proxy, connects.

// The variables of the ssh mode.
const (
	envSSHLog  = "SANDPIT_SDK_FAKE_SSH_LOG"
	envSSHMode = "SANDPIT_SDK_FAKE_SSH_MODE"
)

// sshDialTimeout limits the connection to the socket.
const sshDialTimeout = 5 * time.Second

// noDaemonMessage starts the error of dial-stdio when no daemon listens on
// the socket, as in the CLI.
const noDaemonMessage = "cannot connect to the Sandpit daemon on this server"

// sshUsage tells the arguments that the ssh mode accepts.
const sshUsage = "-o BatchMode=yes [-p PORT] -- [USER@]HOST sandpit system dial-stdio [--socket PATH]"

// sshFailure is a failure of SANDPIT_SDK_FAKE_SSH_MODE: the stderr of ssh,
// which can have the destination, and the exit code.
type sshFailure struct {
	stderr func(dest string) string
	code   int
}

// sshFailures are the failures of SANDPIT_SDK_FAKE_SSH_MODE.
var sshFailures = map[string]sshFailure{
	"hostkey": {func(string) string { return "Host key verification failed.\r\n" }, 255},
	"denied": {func(dest string) string {
		return dest + ": Permission denied (publickey).\r\n"
	}, 255},
	"resolve": {func(dest string) string {
		host := dest
		if i := strings.LastIndexByte(dest, '@'); i >= 0 {
			host = dest[i+1:]
		}
		return "ssh: Could not resolve hostname " + host + ": Name or service not known\r\n"
	}, 255},
	"notfound": {func(string) string { return "bash: line 1: sandpit: command not found\n" }, 127},
	"nodaemon": {func(string) string {
		return noDaemonMessage + " (sandpitd-remote.sock: the socket does not exist); start it with: sandpit daemon start\n"
	}, 1},
}

// sshTarget is what the arguments of ssh select.
type sshTarget struct {
	// dest is [USER@]HOST.
	dest string
	// port is empty when the arguments have no -p.
	port string
	// socket is the value of --socket of dial-stdio, or "".
	socket string
}

// parseSSHArgs checks the arguments that an SDK gives to ssh.
func parseSSHArgs(args []string) (sshTarget, error) {
	var t sshTarget
	if len(args) < 2 || args[0] != "-o" || args[1] != "BatchMode=yes" {
		return t, errors.New("the arguments do not start with -o BatchMode=yes")
	}
	args = args[2:]
	if len(args) > 0 && args[0] == "-p" {
		if len(args) < 2 || !validPort(args[1]) {
			return t, errors.New("-p needs a port from 1 to 65535")
		}
		t.port, args = args[1], args[2:]
	}
	if len(args) == 0 || args[0] != "--" {
		return t, errors.New("the argument -- does not come before the destination")
	}
	args = args[1:]
	if len(args) == 0 || !validDest(args[0]) {
		return t, errors.New("the destination is not [USER@]HOST, or the user or the host is empty or starts with -")
	}
	t.dest, args = args[0], args[1:]
	if len(args) < 3 || !slices.Equal(args[:3], []string{"sandpit", "system", "dial-stdio"}) {
		return t, errors.New("the command is not sandpit system dial-stdio")
	}
	switch rest := args[3:]; {
	case len(rest) == 0:
	case len(rest) == 2 && rest[0] == "--socket" && rest[1] != "":
		t.socket = rest[1]
	default:
		return t, errors.New("dial-stdio takes only --socket PATH")
	}
	return t, nil
}

// validPort tells if s is a port number from 1 to 65535, in digits only.
func validPort(s string) bool {
	if s == "" || strings.TrimLeft(s, "0123456789") != "" {
		return false
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

// validDest tells if s is [USER@]HOST with a user and a host that are not
// empty and do not start with "-".
func validDest(s string) bool {
	user, host, found := strings.Cut(s, "@")
	if !found {
		user, host = "", s
	} else if user == "" || strings.HasPrefix(user, "-") {
		return false
	}
	return host != "" && !strings.HasPrefix(host, "-") && !strings.Contains(host, "@")
}

// runSSH runs the ssh mode. It returns the exit code.
func runSSH(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if p := getenv(envSSHLog); p != "" {
		if err := logSSHArgs(p, args); err != nil {
			fmt.Fprintf(stderr, "sandpit-sdk-fake ssh: cannot write the argument log: %v\n", err)
			return 255
		}
	}
	t, err := parseSSHArgs(args)
	if err != nil {
		// ssh exits with 255 for bad arguments.
		fmt.Fprintf(stderr, "sandpit-sdk-fake ssh: %v; the arguments must be: %s\n", err, sshUsage)
		return 255
	}
	switch mode := getenv(envSSHMode); mode {
	case "", "proxy":
	default:
		f, ok := sshFailures[mode]
		if !ok {
			fmt.Fprintf(stderr, "sandpit-sdk-fake ssh: unknown %s %q; use proxy, hostkey, denied, resolve, notfound or nodaemon\n", envSSHMode, mode)
			return 2
		}
		fmt.Fprint(stderr, f.stderr(t.dest))
		return f.code
	}
	socket := t.socket
	if socket == "" {
		socket = getenv(envSocket)
	}
	if socket == "" {
		d, err := start(options{scope: api.TokenScopeAdmin, opPolls: 1}, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "%s: the fake cannot start its own fake daemon: %v\n", noDaemonMessage, err)
			return 1
		}
		defer d.close()
		socket = d.fake.Socket
	}
	return bridge(ctx, socket, stdin, stdout, stderr)
}

// logSSHArgs adds the arguments to the log file as one JSON line.
func logSSHArgs(path string, args []string) error {
	line, err := json.Marshal(args)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// bridge connects to the socket and copies the bytes between the socket
// and stdin and stdout, as dial-stdio does. At the end of stdin, it closes
// the write side of the connection. It returns when the fake daemon closes
// the connection, or when ctx ends.
func bridge(ctx context.Context, socket string, stdin io.Reader, stdout, stderr io.Writer) int {
	d := net.Dialer{Timeout: sshDialTimeout}
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		cause := err
		var op *net.OpError
		if errors.As(err, &op) && op.Err != nil {
			cause = op.Err
		}
		fmt.Fprintf(stderr, "%s (%s: %v); start it with: sandpit daemon start\n", noDaemonMessage, socket, cause)
		return 1
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	go func() {
		_, _ = io.Copy(conn, stdin)
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	// An error here means that the client or the fake daemon closed the
	// connection. Both are a normal end.
	_, _ = io.Copy(stdout, conn)
	return 0
}
