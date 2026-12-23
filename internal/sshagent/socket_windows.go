package sshagent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net"
	"os"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/peercred"
	"github.com/itbm-labs/sandpit/internal/winsec"
)

// openNoWait is 0: Windows has no FIFOs in the file system.
const openNoWait = 0

// fileOwner returns false: a Windows file has an owner SID, not a user ID.
// Thus Windows reads no public key files for a key selection, and a socket
// path fails the checks. Use the agent pipe and select keys by fingerprint
// or comment.
func fileOwner(os.FileInfo) (int, bool) { return 0, false }

// peerUID refuses each AF_UNIX agent socket: Windows has no user IDs.
func peerUID(*net.UnixConn) (int, error) {
	return 0, errors.New("Windows gives no user ID for a socket; use the agent pipe " + OpenSSHPipe)
}

// runtimeDir returns $XDG_RUNTIME_DIR, which Windows usually does not set.
func runtimeDir() string { return os.Getenv("XDG_RUNTIME_DIR") }

// launchdSocket is nil on Windows: there is no launchd.
var launchdSocket func(context.Context) (string, error)

// osCandidates are the entries of the discovery list that only Windows
// has. They come first.
var osCandidates = []Candidate{{Path: OpenSSHPipe, Source: SourceOpenSSH}}

// dialPipe connects to the agent pipe at path, and checks the process
// that serves it (checkPipeServer, or checkAgentService when the daemon
// may not read the token of the process).
func dialPipe(ctx context.Context, path string) (net.Conn, error) {
	c, err := winio.DialPipeAccessImpLevel(ctx, path, windows.GENERIC_READ|windows.GENERIC_WRITE, winio.PipeImpLevelIdentification)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, &SocketError{Path: path, Reason: "does not exist", Err: err}
		}
		return nil, &SocketError{Path: path, Reason: "does not answer (" + rootCause(err) + ")", Err: err}
	}
	if err := checkPipeConn(c); err != nil {
		c.Close()
		return nil, &SocketError{Path: path, Reason: "is served by a process that may not serve it: " + err.Error(), Err: err}
	}
	return c, nil
}

// checkPipeConn checks the server process of the pipe connection c.
func checkPipeConn(c net.Conn) error {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		return err
	}
	root, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		root = ""
	}
	cred, err := peercred.Get(c)
	if err != nil {
		// A user that is not an administrator usually may not read the
		// token of a LocalSystem process. Then the process must be the
		// ssh-agent service.
		pid, perr := pipeServerPID(c)
		if perr != nil {
			return err
		}
		svc, serr := queryAgentService()
		if serr == nil {
			serr = checkAgentService(svc, pid, root)
		}
		if serr != nil {
			return fmt.Errorf("%w; %v", err, serr)
		}
		return nil
	}
	info := winsec.Info{SID: cred.SID, Restricted: cred.Restricted, AppContainer: cred.AppContainer, Integrity: cred.Integrity}
	return checkPipeServer(info, sid, func() (string, error) { return winsec.ProcessImage(cred.PID) }, root)
}

// pipeServerPID returns the process ID of the server of the pipe
// connection c.
func pipeServerPID(c net.Conn) (int, error) {
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return 0, errors.New("not a named pipe connection")
	}
	var id uint32
	if err := windows.GetNamedPipeServerProcessId(windows.Handle(f.Fd()), &id); err != nil {
		return 0, err
	}
	if id == 0 || uint64(id) > math.MaxInt32 {
		return 0, fmt.Errorf("bad process ID %d", id)
	}
	return int(id), nil
}

// maxServiceConfig limits the buffer of QueryServiceConfig. Windows gives
// at most 8 KiB.
const maxServiceConfig = 64 << 10

// queryAgentService reads the state of the ssh-agent service from the
// service manager. It asks only for the access to read the state and the
// configuration, which an interactive user has.
func queryAgentService() (agentService, error) {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return agentService{}, fmt.Errorf("open the service manager: %w", err)
	}
	defer windows.CloseServiceHandle(m)
	name, err := windows.UTF16PtrFromString(openSSHService)
	if err != nil {
		return agentService{}, err
	}
	h, err := windows.OpenService(m, name, windows.SERVICE_QUERY_STATUS|windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		return agentService{}, fmt.Errorf("open the %s service: %w", openSSHService, err)
	}
	defer windows.CloseServiceHandle(h)

	var st windows.SERVICE_STATUS_PROCESS
	var need uint32
	if err := windows.QueryServiceStatusEx(h, windows.SC_STATUS_PROCESS_INFO, (*byte)(unsafe.Pointer(&st)), uint32(unsafe.Sizeof(st)), &need); err != nil {
		return agentService{}, fmt.Errorf("read the state of the %s service: %w", openSSHService, err)
	}
	s := agentService{Running: st.CurrentState == windows.SERVICE_RUNNING, PID: int(st.ProcessId)}

	n := uint32(1 << 10)
	for {
		// A []byte buffer of this size has the alignment of the struct.
		buf := make([]byte, n)
		cfg := (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buf[0]))
		err := windows.QueryServiceConfig(h, cfg, n, &need)
		if err == nil {
			s.BinaryPath = windows.UTF16PtrToString(cfg.BinaryPathName)
			s.StartName = windows.UTF16PtrToString(cfg.ServiceStartName)
			return s, nil
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || need <= n || need > maxServiceConfig {
			return agentService{}, fmt.Errorf("read the configuration of the %s service: %w", openSSHService, err)
		}
		n = need
	}
}
