//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/itbm/sandpit/internal/guestproto"
)

// The kit runtime of the guest (see guestproto/kit.go).
//
// This guest agent does not run kits yet: it registers no feature, and it
// answers guestproto.OpKitInstall and guestproto.OpKitStart with OK
// false. The daemon uses the operations only when guestproto.FeatureKit is
// in the hello answer. The boot makes guestproto.KitDir, and the folder
// stays empty.

// kitInstall handles guestproto.OpKitInstall.
func (a *agent) kitInstall(_ guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpKitInstall))
}

// kitStart handles guestproto.OpKitStart.
func (a *agent) kitStart(_ guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpKitStart))
}

// bootKitDir is the boot step of the kit folder. In the gVisor backend,
// guestproto.KitDir is a tmpfs. In a microVM, it is a folder in the /run
// tmpfs, and this step makes it.
func (a *agent) bootKitDir() {
	if err := makeKitDir(a.sys.path(guestproto.KitDir)); err != nil {
		a.log.printf("make the kit folder %s: %v", guestproto.KitDir, err)
	}
}

// makeKitDir makes the folder dir, or uses the folder that is there. It
// refuses a symbolic link. Then it sets the owner to the user of the guest
// agent and the mode to 0700, so that only root can open the folder.
func makeKitDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fd, err := openDirNoFollow(dir)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("examine %s: %w", dir, err)
	}
	if int(st.Uid) != os.Geteuid() || int(st.Gid) != os.Getegid() {
		if err := unix.Fchown(fd, os.Geteuid(), os.Getegid()); err != nil {
			return fmt.Errorf("set the owner of %s: %w", dir, err)
		}
	}
	if err := unix.Fchmod(fd, 0o700); err != nil {
		return fmt.Errorf("set the mode of %s: %w", dir, err)
	}
	return nil
}
