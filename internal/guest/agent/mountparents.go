//go:build linux

package agent

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

// bootMountParents gives the folders above the mounts of
// guestproto.Config.MountParents to the agent user. The backend makes a
// mount point, for example ~/.cache/pip, before the guest agent runs, and
// root then owns ~/.cache.
func (a *agent) bootMountParents() {
	if len(a.cfg.MountParents) == 0 || a.cfg.AgentUser == "root" {
		return
	}
	u, err := a.sys.lookupUser(a.cfg.AgentUser)
	if err != nil {
		a.log.printf("give the mount folders to the agent user: %v", err)
		return
	}
	for _, p := range a.cfg.MountParents {
		if err := a.sys.ownParents(u.Home, p, u.UID, u.GID); err != nil {
			a.log.printf("give the folders above %s to the agent user: %v", p, err)
		}
	}
}

// ownParents changes the owner of the folders between home and the mount
// point p that root owns. It changes nothing for a path that is not in home,
// it does not follow a symbolic link out of home, and it leaves the mount
// point itself as it is.
func (s sysRoot) ownParents(home, p string, uid, gid int) error {
	rel, ok := strings.CutPrefix(path.Clean(p), path.Clean(home)+"/")
	if !ok {
		return nil
	}
	root, err := os.OpenRoot(s.path(home))
	if err != nil {
		return err
	}
	defer root.Close()
	for i, c := range rel {
		if c != '/' {
			continue
		}
		dir := rel[:i]
		fi, err := root.Lstat(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil // The mount is not there.
		case err != nil:
			return err
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || !fi.IsDir() || st.Uid != 0 {
			continue
		}
		if err := root.Lchown(dir, uid, gid); err != nil {
			return err
		}
	}
	return nil
}
