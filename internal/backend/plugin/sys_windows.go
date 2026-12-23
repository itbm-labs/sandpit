package plugin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// allowTCP tells if the go-plugin handshake can give a TCP address.
// go-plugin has no Unix sockets on Windows: a plug-in serves on a TCP port
// of the loopback interface, and AutoMTLS protects the connection.
const allowTCP = true

// socketDirEnv is false: go-plugin does not use a socket folder on
// Windows.
const socketDirEnv = false

// maxSocketPath is the largest length in bytes of an AF_UNIX socket path.
// The driver does not use it on Windows, because the plug-in serves on
// TCP.
const maxSocketPath = 107

// lockStartThread is false: Windows has no parent-death signal.
const lockStartThread = false

// sysProcAttr puts the plug-in in its own process group, so that a CTRL+C
// of the console of the daemon does not reach it.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// baseEnv returns the clean environment of a plug-in: the system folders,
// the folders of the user and a PATH of the system folders.
func baseEnv() []string {
	var env []string
	for _, k := range []string{"SystemRoot", "SystemDrive", "windir", "TEMP", "TMP", "USERPROFILE", "LOCALAPPDATA", "ProgramData"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if root := os.Getenv("SystemRoot"); root != "" {
		sys32 := filepath.Join(root, "System32")
		env = append(env, "PATH="+strings.Join([]string{sys32, root, filepath.Join(sys32, "Wbem")}, ";"))
	}
	return env
}

// envKey returns the name of a variable for a comparison. Names on
// Windows are not case sensitive.
func envKey(k string) string { return strings.ToUpper(k) }

// executable tells if the file can run. Windows has no execute bit.
func executable(os.FileInfo) bool { return true }

// checkOwner is not used on Windows: the socket folder holds no socket.
func checkOwner(os.FileInfo) error { return nil }

// checkSocketFile is not used on Windows: the handshake gives a TCP
// address.
func checkSocketFile(string) error {
	return errors.New("the driver plug-in gave a Unix socket, which go-plugin does not use on Windows")
}
