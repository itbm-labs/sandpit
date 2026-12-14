//go:build unix

package plugin

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// allowTCP tells if the go-plugin handshake can give a TCP address. On
// Unix, a plug-in must serve on a Unix socket.
const allowTCP = false

// socketDirEnv tells if the driver gives the plug-in its socket folder
// (PLUGIN_UNIX_SOCKET_DIR).
const socketDirEnv = true

// basePath is the PATH of a plug-in.
const basePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// baseEnv returns the clean environment of a plug-in: a fixed PATH, and
// HOME, TMPDIR and XDG_RUNTIME_DIR of the daemon when they are set.
func baseEnv() []string {
	env := []string{"PATH=" + basePath}
	for _, k := range []string{"HOME", "TMPDIR", "XDG_RUNTIME_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// envKey returns the name of a variable for a comparison. Names on Unix
// are case sensitive.
func envKey(k string) string { return k }

// executable tells if the file has an execute permission.
func executable(fi os.FileInfo) bool { return fi.Mode().Perm()&0o111 != 0 }

// checkOwner checks that the file belongs to the daemon user or to root.
func checkOwner(fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot read the owner of the plug-in socket folder")
	}
	if uid := int(st.Uid); uid != os.Geteuid() && uid != 0 {
		return fmt.Errorf("the plug-in socket folder belongs to the user %d", uid)
	}
	return nil
}

// checkSocketFile checks the socket of the go-plugin handshake: it must be
// a socket, not a link, and belong to the daemon user or to root.
func checkSocketFile(p string) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return fmt.Errorf("check the socket of the plug-in: %w", err)
	}
	if fi.Mode().Type() != os.ModeSocket {
		return errors.New("the driver plug-in gave a path that is not a socket")
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cannot read the owner of the socket of the plug-in")
	}
	if uid := int(st.Uid); uid != os.Geteuid() && uid != 0 {
		return fmt.Errorf("the socket of the plug-in belongs to the user %d", uid)
	}
	return nil
}
