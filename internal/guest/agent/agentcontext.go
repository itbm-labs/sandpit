//go:build linux

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The context of Sandpit for the agent (see guestproto/agentcontext.go).
// The boot step writeContext keeps the section of Sandpit in the
// instruction files of the agents, before the agent session starts. It uses
// the functions of the kit profiles (kitcontext.go), so it follows no
// symbolic link and changes no file of another user. An error goes to the
// log, and the sandbox starts: the agent can work without the section.

// writeContext applies Config.Context.
func (a *agent) writeContext() {
	if len(a.cfg.Context) == 0 {
		return
	}
	if err := guestproto.ValidateContext(a.cfg.Context); err != nil {
		a.log.printf("write the agent context: %v", err)
		return
	}
	u, err := a.sys.lookupUser(a.cfg.AgentUser)
	if err != nil {
		a.log.printf("write the agent context: %v", err)
		return
	}
	// The daemon leaves out the files that are in a mount of the host. It
	// checks them with Config.AgentHome, so no other home folder gets the
	// files.
	home := path.Clean(u.Home)
	if !path.IsAbs(home) || home == "/" || home != path.Clean(a.cfg.AgentHome) {
		a.log.printf("write the agent context: the home folder of the agent user %s is not %s", u.Name, a.cfg.AgentHome)
		return
	}
	root := a.sys.path("/")
	for _, f := range a.cfg.Context {
		p := path.Join(home, f.Path)
		if f.Section == "" {
			changed, err := removeKitProfile(root, u.UID, p)
			if err != nil {
				a.log.printf("remove the agent context from ~/%s: %v", f.Path, err)
			} else if changed {
				a.log.printf("removed the agent context from ~/%s", f.Path)
			}
			continue
		}
		changed, err := writeKitProfile(root, u.UID, u.GID, guestproto.KitProfile{Path: p, Section: f.Section})
		if err != nil {
			a.log.printf("write the agent context to ~/%s: %v", f.Path, err)
		} else if changed {
			a.log.printf("wrote the agent context to ~/%s", f.Path)
		}
	}
}

// removeKitProfile removes the section of Sandpit from the profile file p
// below the folder root, and the file when it has no other text. It
// returns false when there is nothing to remove. It makes no folder.
func removeKitProfile(root string, uid int, p string) (bool, error) {
	dirfd, err := openOldDirPath(root, path.Dir(p), uid)
	if err != nil || dirfd < 0 {
		return false, err
	}
	defer unix.Close(dirfd)
	name := path.Base(p)
	old, st, exists, err := readKitProfile(dirfd, name, uid)
	if err != nil || !exists {
		return false, err
	}
	out, found := guestproto.RemoveKitProfile(old)
	if !found {
		return false, nil
	}
	if len(bytes.TrimSpace(out)) == 0 {
		if err := unix.Unlinkat(dirfd, name, 0); err != nil {
			return false, fmt.Errorf("remove the file: %w", err)
		}
		return true, nil
	}
	if _, err := writeKitFileAt(dirfd, name, out, st.Mode&0o777, int(st.Uid), int(st.Gid), false); err != nil {
		return false, err
	}
	return true, nil
}

// openOldDirPath opens the guest folder dir below root as openKitDirPath,
// but it makes no folder. It returns -1 and no error when a folder of the
// path does not exist.
func openOldDirPath(root, dir string, uid int) (int, error) {
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	dirfd, err := unix.Open(root, flags, 0)
	if err != nil {
		return -1, fmt.Errorf("open the root folder: %w", err)
	}
	for _, name := range strings.Split(strings.Trim(dir, "/"), "/") {
		if name == "" {
			continue
		}
		next, err := unix.Openat(dirfd, name, flags, 0)
		unix.Close(dirfd)
		switch {
		case errors.Is(err, unix.ENOENT):
			return -1, nil
		case err != nil:
			return -1, fmt.Errorf("open a folder of the path: %w", err)
		}
		dirfd = next
		if err := checkAgentDirOwner(dirfd, uid); err != nil {
			unix.Close(dirfd)
			return -1, fmt.Errorf("a folder of the path: %w", err)
		}
	}
	return dirfd, nil
}
