//go:build !linux && !darwin && !windows

package sshagent

import (
	"context"
	"errors"
	"net"
	"os"
)

// openNoWait is 0: fileOwner refuses all key files on this OS.
const openNoWait = 0

func fileOwner(os.FileInfo) (int, bool) { return 0, false }

// peerUID is implemented for Linux and macOS only.
func peerUID(*net.UnixConn) (int, error) {
	return 0, errors.New("peer credentials are not supported on this OS")
}

func runtimeDir() string { return os.Getenv("XDG_RUNTIME_DIR") }

var launchdSocket func(context.Context) (string, error)
