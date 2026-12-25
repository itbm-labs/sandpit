//go:build linux

package agent

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// writeSeeds is the boot step of the seed files. It runs after the agent
// user is ready and before writeAgentFiles, so that the guest agent merges
// the MCP gateway entry into a settings file that comes from a seed. An
// error of one file goes to the log, and the other files are still written.
func (a *agent) writeSeeds() {
	if len(a.cfg.Seeds) == 0 {
		return
	}
	if err := guestproto.ValidateSeeds(a.cfg.Seeds); err != nil {
		a.log.printf("write the seed files: %v", err)
		return
	}
	agentFilesMu.Lock()
	defer agentFilesMu.Unlock()
	u, err := a.sys.lookupUser(a.cfg.AgentUser)
	if err == nil && (!path.IsAbs(u.Home) || path.Clean(u.Home) == "/") {
		err = fmt.Errorf("the agent user %s has no home folder", u.Name)
	}
	if err != nil {
		a.log.printf("write the seed files: %v", err)
		return
	}
	home := a.sys.path(path.Clean(u.Home))
	for _, f := range a.cfg.Seeds {
		written, err := writeSeed(home, u.UID, u.GID, f)
		switch {
		case err != nil:
			a.log.printf("write the seed file ~/%s: %v", f.Path, err)
		case written:
			a.log.printf("wrote the seed file ~/%s", f.Path)
		}
	}
}

// writeSeed writes the seed file f into the folder home (a real path). uid
// and gid are the agent user. f must be valid. It follows no symbolic link
// in the path. It returns false when it keeps a file that exists.
func writeSeed(home string, uid, gid int, f guestproto.SeedFile) (bool, error) {
	dirfd, err := openAgentHome(home, uid)
	if err != nil {
		return false, err
	}
	defer func() { unix.Close(dirfd) }()
	if dir := path.Dir(f.Path); dir != "." {
		names := strings.Split(dir, "/")
		for i, name := range names {
			next, err := openAgentDir(dirfd, name, uid, gid)
			if err != nil {
				return false, fmt.Errorf("~/%s: %w", strings.Join(names[:i+1], "/"), err)
			}
			unix.Close(dirfd)
			dirfd = next
		}
	}
	name := path.Base(f.Path)
	var st unix.Stat_t
	switch err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil && !f.Overwrite:
		return false, nil
	case err == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR:
		return false, errors.New("a folder has the path of the file")
	case err != nil && !errors.Is(err, unix.ENOENT):
		return false, fmt.Errorf("examine the file: %w", err)
	}
	perm := f.Mode
	if perm == 0 {
		perm = 0o600
	}
	return writeKitFileAt(dirfd, name, []byte(f.Content), perm, uid, gid, !f.Overwrite)
}
