//go:build linux

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The configuration of the user for the agent (see
// guestproto/agentconfig.go).
//
// The boot step writeAgentConfig puts the text of the user in the
// instruction file and makes the links to the copy at
// guestproto.AgentConfigDir, before the agent session starts. It uses the
// functions of the kit profiles (kitcontext.go), so it follows no symbolic
// link and changes no file of another user. An error goes to the log, and
// the sandbox starts.

func init() { registerFeature(guestproto.FeatureAgentConfig) }

// writeAgentConfig applies Config.AgentConfig.
func (a *agent) writeAgentConfig() {
	c := a.cfg.AgentConfig
	if c == nil {
		return
	}
	u, err := a.sys.lookupUser(a.cfg.AgentUser)
	if err == nil {
		err = c.Validate()
	}
	if err != nil {
		a.log.printf("write the agent configuration of the user: %v", err)
		return
	}
	// The daemon leaves out the paths that are in a mount of the host. It
	// checks them with Config.AgentHome.
	home := path.Clean(u.Home)
	if !path.IsAbs(home) || home == "/" || home != path.Clean(a.cfg.AgentHome) {
		a.log.printf("write the agent configuration of the user: the home folder of the agent user %s is not %s", u.Name, a.cfg.AgentHome)
		return
	}
	root := a.sys.path("/")
	for _, f := range c.Files {
		if err := setConfigSection(root, u.UID, u.GID, path.Join(home, f.Path), f.Text); err != nil {
			a.log.printf("write the instructions of the user in ~/%s: %v", f.Path, err)
		}
	}
	want := make(map[string]bool, len(c.Links))
	for _, l := range c.Links {
		want[path.Join(home, l)] = true
	}
	for _, d := range c.Dirs {
		dirfd, err := openConfigDir(root, path.Join(home, d), u.UID)
		if err == nil && dirfd >= 0 {
			_, err = removeConfigLinks(dirfd, u.UID, path.Join(home, d), want, true)
		}
		if err != nil {
			a.log.printf("remove the old links in ~/%s: %v", d, err)
		}
	}
	made := 0
	for _, l := range c.Links {
		target := path.Join(guestproto.AgentConfigDir, l)
		if !a.sys.exists(target) {
			a.log.printf("link ~/%s: the sandbox has no copy of it", l)
			continue
		}
		switch err := linkConfig(root, u.UID, u.GID, path.Join(home, l), target); {
		case errors.Is(err, errSkillTaken):
			a.log.printf("link ~/%s: the sandbox has its own item with this name", l)
		case err != nil:
			a.log.printf("link ~/%s: %v", l, err)
		default:
			made++
		}
	}
	if made > 0 {
		a.log.printf("linked %d items of the agent configuration of the user", made)
	}
}

// linkConfig makes the link p to target below the folder root.
func linkConfig(root string, uid, gid int, p, target string) error {
	dirfd, err := openKitDirPath(root, path.Dir(p), uid, gid)
	if err != nil {
		return err
	}
	defer unix.Close(dirfd)
	return linkSkillAt(dirfd, path.Base(p), target, uid, gid)
}

// setConfigSection puts text in the instruction file p below the folder root
// as the section of the user. With no text, it removes the section, and the
// file when it has no other text.
func setConfigSection(root string, uid, gid int, p, text string) error {
	open := func() (int, error) { return openKitDirPath(root, path.Dir(p), uid, gid) }
	if text == "" {
		open = func() (int, error) { return openConfigDir(root, path.Dir(p), uid) }
	}
	dirfd, err := open()
	if err != nil || dirfd < 0 {
		return err
	}
	defer unix.Close(dirfd)
	name := path.Base(p)
	old, st, exists, err := readKitProfile(dirfd, name, uid)
	if err != nil {
		return err
	}
	var out []byte
	if text != "" {
		if out, err = guestproto.SpliceAgentConfig(old, text); err != nil {
			return err
		}
	} else {
		var found bool
		if out, found = guestproto.RemoveAgentConfig(old); !found {
			return nil
		}
		if len(bytes.TrimSpace(out)) == 0 {
			return unix.Unlinkat(dirfd, name, 0)
		}
	}
	if exists && bytes.Equal(out, old) {
		return nil
	}
	perm, owner, group := uint32(0o644), uid, gid
	if exists {
		perm, owner, group = st.Mode&0o777, int(st.Uid), int(st.Gid)
	}
	_, err = writeKitFileAt(dirfd, name, out, perm, owner, group, false)
	return err
}

// removeConfigLinks removes the links to guestproto.AgentConfigDir in the
// folder dirfd that are not in want, and closes dirfd. dir is the guest path
// of the folder, and want has guest paths. With deep, it does the same in the
// folders in dir, and removes such a folder when it is empty after that: it
// was the folder of a skill. It returns the number of links that it removed.
func removeConfigLinks(dirfd, uid int, dir string, want map[string]bool, deep bool) (int, error) {
	f := os.NewFile(uintptr(dirfd), dir)
	defer f.Close()
	removed := 0
	for {
		// The folder can have any number of entries: read them in parts.
		names, err := f.Readdirnames(256)
		for _, name := range names {
			p := path.Join(dir, name)
			var st unix.Stat_t
			if want[p] || unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
				continue
			}
			if st.Mode&unix.S_IFMT == unix.S_IFDIR && deep {
				sub, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
				if err != nil || checkAgentDirOwner(sub, uid) != nil {
					if err == nil {
						unix.Close(sub)
					}
					continue
				}
				if n, err := removeConfigLinks(sub, uid, p, want, false); err == nil && n > 0 {
					// It fails for a folder that has other files.
					_ = unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR)
				}
				continue
			}
			if st.Mode&unix.S_IFMT != unix.S_IFLNK {
				continue
			}
			buf := make([]byte, len(guestproto.AgentConfigDir)+1)
			n, err := unix.Readlinkat(dirfd, name, buf)
			if err != nil || !strings.HasPrefix(string(buf[:n]), guestproto.AgentConfigDir+"/") {
				continue
			}
			if err := unix.Unlinkat(dirfd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
				return removed, fmt.Errorf("remove a link: %w", err)
			}
			removed++
		}
		switch {
		case errors.Is(err, io.EOF), err == nil && len(names) == 0:
			return removed, nil
		case err != nil:
			return removed, fmt.Errorf("read the folder: %w", err)
		}
	}
}

// openConfigDir opens the guest folder dir below root as openKitDirPath
// does, but it makes no folder. It returns -1 and no error when a folder of
// the path does not exist.
func openConfigDir(root, dir string, uid int) (int, error) {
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
