package paths

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
)

// PipePrefix is the folder of the named pipes of the local computer on
// Windows.
const PipePrefix = `\\.\pipe\`

// PipeName returns the named pipe of the daemon API on Windows for the user
// with the SID sid and the runtime folder runtimeDir:
//
//	\\.\pipe\sandpitd-<sid>-<the first 8 hex digits of SHA-256(runtime folder)>
//
// The runtime folder goes into the hash in lower case, because Windows
// file names do not depend on case. So two daemons of one user with two
// runtime folders get two pipes, and the CLI finds the daemon of its
// runtime folder. The SID in the name tells which user the pipe is for. It
// is not a protection: the access list of the pipe and the peer check of
// each connection are.
func PipeName(sid, runtimeDir string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(runtimeDir))))
	return PipePrefix + "sandpitd-" + sid + "-" + hex.EncodeToString(sum[:4])
}

// The length limits of the runtime folder on Windows. The sockets of a
// sandbox (helper.sock, agent.sock and the vsock socket of the VMM) are
// AF_UNIX sockets in <runtime>\sb\<id>. An AF_UNIX socket path on Windows
// has at most 107 bytes: sun_path has 108 bytes with the closing zero
// byte.
const (
	// maxWindowsSocketPath is the largest length in bytes of an AF_UNIX
	// socket path on Windows.
	maxWindowsSocketPath = 107
	// sandboxSocketRoom is the room that the sandbox sockets need after
	// the runtime folder: \sb\, a sandbox ID of 12 hex digits, \ and a
	// socket name of up to 24 bytes. The path on macOS has the same length
	// (macRuntimeDir).
	sandboxSocketRoom = len(`\sb\`) + 12 + len(`\`) + 24
)

// windowsRuntimeDir returns the default runtime folder on Windows for the
// local application data folder local (%LOCALAPPDATA%):
// <local>\sandpit\run, or the shorter <local>\sp when the sandbox sockets
// in <local>\sandpit\run would be longer than an AF_UNIX socket path can
// be. A local folder that is too long even for <local>\sp keeps
// <local>\sp: the driver then refuses to start a sandbox with a clear
// error, and SANDPIT_RUNTIME_DIR can name a shorter folder.
func windowsRuntimeDir(local string) string {
	local = strings.TrimRight(local, `\/`)
	if run := local + `\sandpit\run`; len(run)+sandboxSocketRoom <= maxWindowsSocketPath {
		return run
	}
	return local + `\sp`
}
