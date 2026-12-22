package helperproc

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/itbm/sandpit/internal/winsec"
)

// IsHelper tells if pid is a running "sandpit-vmm <subcommand> --config
// <config>" process, for example "sandpit-vmm openvmm --config vmm.json".
// It reads the command line of the process (NtQueryInformationProcess)
// and splits it with the rules of CommandLineToArgvW. It protects against
// a process ID that Windows gave to a new process. It does not check the
// name of the program (the first argument); winjail.IsHelper also checks
// the program and the start time. A process that ended is not running,
// also when a handle keeps its process object.
func IsHelper(pid int, subcommand, config string) bool {
	if pid <= 0 || uint64(pid) > math.MaxUint32 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	if ev, err := windows.WaitForSingleObject(h, 0); err != nil || ev != uint32(windows.WAIT_TIMEOUT) {
		return false
	}
	line, err := commandLine(h)
	if err != nil {
		return false
	}
	args, err := windows.DecomposeCommandLine(line)
	if err != nil {
		return false
	}
	return matchHelperArgs(args, subcommand, config)
}

// maxCommandLine limits the buffer for the command line of a process.
// Windows limits a command line to 32767 UTF-16 code units; the buffer
// also holds the UNICODE_STRING header.
const maxCommandLine = 64<<10 + 64

// commandLine returns the command line of an open process. The handle
// needs PROCESS_QUERY_LIMITED_INFORMATION.
func commandLine(h windows.Handle) (string, error) {
	n := uint32(4 << 10)
	for {
		buf := make([]byte, n)
		var ret uint32
		err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &ret)
		if err == nil {
			return unicodeString(buf, ret)
		}
		grow := errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) || errors.Is(err, windows.STATUS_BUFFER_TOO_SMALL) ||
			errors.Is(err, windows.STATUS_BUFFER_OVERFLOW)
		if !grow || ret <= n || ret > maxCommandLine {
			return "", fmt.Errorf("read the command line of the process: %w", err)
		}
		n = ret
	}
}

// unicodeString reads the UNICODE_STRING at the start of buf, whose text
// must lie in the first ret bytes of buf.
func unicodeString(buf []byte, ret uint32) (string, error) {
	hdr := unsafe.Sizeof(windows.NTUnicodeString{})
	if uintptr(ret) < hdr || int(ret) > len(buf) {
		return "", errors.New("the command line of the process has a bad size")
	}
	us := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
	if us.Length == 0 {
		return "", nil
	}
	start := uintptr(unsafe.Pointer(&buf[0]))
	text := uintptr(unsafe.Pointer(us.Buffer))
	if us.Length%2 != 0 || text < start+hdr || text-start+uintptr(us.Length) > uintptr(ret) {
		return "", errors.New("the command line of the process is outside its buffer")
	}
	off := text - start
	u := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[off])), us.Length/2)
	return windows.UTF16ToString(u), nil
}

// ioReparseTagAFUnix is the reparse tag of an AF_UNIX socket file
// (IO_REPARSE_TAG_AF_UNIX).
const ioReparseTagAFUnix = 0x80000023

// fileAttributeTagInfo is FILE_ATTRIBUTE_TAG_INFO.
type fileAttributeTagInfo struct {
	FileAttributes uint32
	ReparseTag     uint32
}

// sioAFUnixGetPeerPID is SIO_AF_UNIX_GETPEERPID: the process ID of the
// peer of an AF_UNIX socket.
const sioAFUnixGetPeerPID = windows.IOC_OUT | windows.IOC_VENDOR | 256

// DialUnixNoFollow connects to the AF_UNIX socket at p. An AF_UNIX socket
// on Windows is a reparse point with the tag IO_REPARSE_TAG_AF_UNIX.
// DialUnixNoFollow refuses each other reparse point (a symbolic link or a
// junction), a folder and a regular file. The check of the file and the
// connection are two steps, so after the connection DialUnixNoFollow also
// checks that the peer process runs as this user. The helper runs with a
// restricted token of the same user, so a restricted peer passes.
//
// Limit: this does not prove that the peer is the helper of one sandbox.
// The helper names its sandbox in its hello, and the driver checks it.
func DialUnixNoFollow(ctx context.Context, p string) (net.Conn, error) {
	if err := checkSocketFile(p); err != nil {
		return nil, err
	}
	var dialer net.Dialer
	c, err := dialer.DialContext(ctx, "unix", p)
	if err != nil {
		return nil, err
	}
	if err := checkPeer(c, p); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// checkSocketFile checks that p is an AF_UNIX socket file. It does not
// follow a link at p.
func checkSocketFile(p string) error {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return &os.PathError{Op: "open", Path: p, Err: err}
	}
	h, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: p, Err: err}
	}
	defer windows.CloseHandle(h)
	var info fileAttributeTagInfo
	if err := windows.GetFileInformationByHandleEx(h, windows.FileAttributeTagInfo,
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return &os.PathError{Op: "stat", Path: p, Err: err}
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 || info.ReparseTag != ioReparseTagAFUnix ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return fmt.Errorf("%s is not a socket", p)
	}
	return nil
}

// checkPeer checks that the peer process of the AF_UNIX connection c runs
// as the user of this process.
func checkPeer(c net.Conn, p string) error {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("%s: not a Unix connection", p)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var pid uint32
	var ierr error
	if err := raw.Control(func(fd uintptr) {
		var n uint32
		ierr = windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0,
			(*byte)(unsafe.Pointer(&pid)), uint32(unsafe.Sizeof(pid)), &n, nil, 0)
		if ierr == nil && n != uint32(unsafe.Sizeof(pid)) {
			ierr = errors.New("short answer")
		}
	}); err != nil {
		return err
	}
	if ierr != nil {
		return fmt.Errorf("%s: read the peer process: %w", p, ierr)
	}
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		return err
	}
	info, err := winsec.TokenInfo(int(pid))
	if err != nil {
		return fmt.Errorf("%s: read the user of the peer process: %w", p, err)
	}
	if info.SID != sid {
		return fmt.Errorf("%s: the peer process (%d) runs as another user (SID %s)", p, pid, info.SID)
	}
	return nil
}
