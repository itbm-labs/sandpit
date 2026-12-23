//go:build darwin || windows

package plugin

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/backend/helperproc"
)

// dialEndpoint connects to the socket p below the folder dir. Each folder
// of the path must be a folder, not a symbolic link or a junction.
// helperproc.DialUnixNoFollow refuses a socket file that is a link or not
// a socket, and checks that the peer runs as the daemon user (macOS: or
// root).
func dialEndpoint(ctx context.Context, dir, p string) (net.Conn, error) {
	parts, err := relParts(dir, p)
	if err != nil {
		return nil, err
	}
	cur := dir
	for _, name := range parts[:len(parts)-1] {
		cur = filepath.Join(cur, name)
		fi, err := os.Lstat(cur)
		if err != nil {
			return nil, fmt.Errorf("check a folder of the socket path: %w", err)
		}
		if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("a folder of the socket path is not a folder")
		}
	}
	return helperproc.DialUnixNoFollow(ctx, p)
}

// processGone tells if the process pid ended. Only Linux has the check;
// the driver uses the exit state of go-plugin here.
func processGone(int) bool { return false }
