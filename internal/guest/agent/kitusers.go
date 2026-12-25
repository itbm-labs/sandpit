//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The users of a kit (sbx@1 and lifecycle@1).
//
// With sbx@1 (guestproto.KitConfig.ImageUser), the user of the image
// config runs the workload, the hooks of guestproto.KitUserImage and the
// file writes. The guest agent finds that user in /etc/passwd of the image,
// as a container runtime does:
//
//   - A numeric user is a UID, also when a user has that number as its
//     name. A UID or GID of 4294967295 or more names no user.
//   - A ":group" part gives the GID in the place of the primary group of
//     /etc/passwd. A numeric group is a GID. A group name is found in
//     /etc/group. An empty group part changes nothing.
//   - A comment, a line that does not have seven fields, a line with no
//     name, a UID or GID that is not valid, and a home that is not an
//     absolute path are skipped.
//
// The guest agent does not make or change the image user, and it does not
// make the Sandpit agent user. The image user then has the place of the
// agent user: the execs with no user, the working folder, the Git identity
// and the agent files use it.

// maxAccountFile is the largest /etc/passwd or /etc/group that the guest
// agent reads for a kit.
const maxAccountFile = 4 << 20

// errNoImageUser is the error of an sbx@1 kit when the image config has no
// user.
var errNoImageUser = errors.New("the image config of the kit has no user")

// resolveImageUser finds the image user spec in the content of /etc/passwd
// and /etc/group. The error quotes only the spec, cut to a short length.
func resolveImageUser(passwd, group []byte, spec string) (userInfo, error) {
	if spec == "" {
		return userInfo{}, errNoImageUser
	}
	name, grp, _ := strings.Cut(spec, ":")
	notFound := fmt.Errorf("the image user %q is not a valid user of /etc/passwd", clipText(spec, 64))
	if name == "" {
		return userInfo{}, notFound
	}
	numeric := allDigits(name)
	wantUID, inRange := parseAccountID(name)
	if numeric && !inRange {
		return userInfo{}, notFound
	}
	for _, line := range strings.Split(string(passwd), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, ":")
		if len(f) != 7 {
			continue
		}
		if numeric {
			if id, ok := parseAccountID(f[2]); !ok || id != wantUID {
				continue
			}
		} else if f[0] != name {
			continue
		}
		uid, uidOK := parseAccountID(f[2])
		gid, gidOK := parseAccountID(f[3])
		if f[0] == "" || !uidOK || !gidOK || !strings.HasPrefix(f[5], "/") {
			continue
		}
		u := userInfo{Name: f[0], UID: int(uid), GID: int(gid), Home: f[5], Shell: f[6]}
		if u.Shell == "" {
			u.Shell = "/bin/sh"
		}
		if grp != "" {
			g, ok := lookupAccountGroup(group, grp)
			if !ok {
				return userInfo{}, fmt.Errorf("the group of the image user %q is not a valid group", clipText(spec, 64))
			}
			u.GID = int(g)
		}
		u.Groups = memberGroups(group, u.Name, u.GID)
		return u, nil
	}
	return userInfo{}, notFound
}

// lookupAccountGroup returns the GID of the group part of an image user: a
// number, or a group name of /etc/group.
func lookupAccountGroup(group []byte, want string) (int64, bool) {
	if allDigits(want) {
		return parseAccountID(want)
	}
	for _, line := range strings.Split(string(group), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, ":")
		if len(f) != 4 || f[0] != want {
			continue
		}
		if gid, ok := parseAccountID(f[2]); ok {
			return gid, true
		}
	}
	return 0, false
}

// memberGroups returns the supplementary groups of the user name: the
// valid groups of /etc/group that list the user as a member, other than
// the primary group gid. The result is sorted.
func memberGroups(group []byte, name string, gid int) []uint32 {
	seen := map[int64]bool{int64(gid): true}
	var out []uint32
	for _, line := range strings.Split(string(group), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, ":")
		if len(f) != 4 {
			continue
		}
		id, ok := parseAccountID(f[2])
		if !ok || seen[id] || !slices.Contains(strings.Split(f[3], ","), name) {
			continue
		}
		seen[id] = true
		out = append(out, uint32(id))
	}
	slices.Sort(out)
	return out
}

// allDigits tells if s is a number of ASCII digits.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseAccountID reads a UID or GID, as parseID does.
func parseAccountID(s string) (int64, bool) {
	id, ok := parseID(s)
	return int64(id), ok
}

// parseID reads a UID or GID. The value 4294967295 and larger values are
// not valid: the kernel uses 4294967295 for "no change". The guest agent
// runs only on 64-bit systems, so an int has space for each valid ID.
func parseID(s string) (int, bool) {
	if !allDigits(s) {
		return 0, false
	}
	id, err := strconv.Atoi(s)
	if err != nil || id >= math.MaxUint32 {
		return 0, false
	}
	return id, true
}

// clipText cuts s to at most n bytes for an error message, and replaces
// each byte that is not printable ASCII with '?'.
func clipText(s string, n int) string {
	if len(s) > n {
		s = s[:n] + "..."
	}
	b := []byte(s)
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	return string(b)
}

// readAccountFile reads the file full, which is /etc/passwd or /etc/group
// of the guest (name), at most maxAccountFile bytes. A file that does not
// exist is empty.
func readAccountFile(full, name string) ([]byte, error) {
	// The image makes the file. O_NONBLOCK: a FIFO must not stop the open.
	f, err := os.OpenFile(full, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxAccountFile+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("read %s: %w", name, err)
	case len(data) > maxAccountFile:
		return nil, fmt.Errorf("%s has more than %d bytes", name, maxAccountFile)
	}
	return data, nil
}

// findImageUser finds the image user spec in the account files of the
// guest. path gives the path of a guest file.
func findImageUser(path func(string) string, spec string) (userInfo, error) {
	var files [2][]byte
	for i, name := range []string{"/etc/passwd", "/etc/group"} {
		data, err := readAccountFile(path(name), name)
		if err != nil {
			return userInfo{}, err
		}
		files[i] = data
	}
	return resolveImageUser(files[0], files[1], spec)
}

// lookupImageUser finds the image user of the kit config in the guest.
func (a *agent) lookupImageUser(spec string) (userInfo, error) {
	return findImageUser(a.sys.path, spec)
}

// kitBootUser is the part of the boot step of the agent user for a kit
// sandbox with sbx@1. It finds the image user and gives it the place of
// the agent user in the config, so that the next boot steps and the execs
// use it. It does not change /etc/passwd or /etc/group. It gives the image
// user the sudo rule of the agent user when Config.Sudo is set and the
// name is a valid sudo user name. It returns false when the sandbox has no
// such kit: then the normal step makes the agent user.
func (a *agent) kitBootUser() bool {
	kc := a.cfg.Kit
	if kc == nil || !kc.ImageUser {
		return false
	}
	a.kit.agentName = a.cfg.AgentUser
	u, err := a.lookupImageUser(kc.User)
	if err != nil {
		a.kit.userErr = err
		a.log.printf("the kit runs as the image user: %v", err)
		return true
	}
	a.kit.imageUser = &u
	a.cfg.AgentUser = u.Name + ":" + strconv.Itoa(u.GID)
	a.cfg.AgentUID, a.cfg.AgentGID, a.cfg.AgentHome = u.UID, u.GID, u.Home
	a.log.printf("the kit runs as the image user %s (%d:%d)", clipText(u.Name, 64), u.UID, u.GID)
	// The image names the home folder, but it can lack the folder. Make
	// it, as the agent user step does.
	if n, err := a.sys.ensureDir(u.Home, u.UID, u.GID); err != nil {
		a.log.printf("make the home folder of the image user: %v", err)
	} else if n > 0 {
		a.log.printf("made the home folder of the image user")
	}
	sudo := a.cfg.Sudo && u.UID != 0 && userNameRE.MatchString(u.Name)
	if changed, err := a.sys.ensureSudo(u.Name, sudo); err != nil {
		a.log.printf("write %s: %v", sudoersFile, err)
	} else if changed {
		a.log.printf("updated %s", sudoersFile)
	}
	return true
}

// imageUser returns the image user of an sbx@1 kit, or the error of the
// boot step.
func (a *agent) imageUser() (userInfo, error) {
	if a.kit.imageUser != nil {
		return *a.kit.imageUser, nil
	}
	if a.kit.userErr != nil {
		return userInfo{}, a.kit.userErr
	}
	return userInfo{}, errNoImageUser
}

// workloadUser returns the user of the workload and of the kit files: the
// image user with sbx@1, else the agent user.
func (a *agent) workloadUser() (userInfo, error) {
	if kc := a.cfg.Kit; kc != nil && kc.ImageUser {
		return a.imageUser()
	}
	return a.sys.lookupUser(a.cfg.AgentUser)
}

// kitHookUser returns the user of a hook:
//
//   - guestproto.KitUserRoot: root.
//   - guestproto.KitUserAgent: the agent user (uid 1000 in the platform
//     floor). With sbx@1, it is the user of the image with the name of
//     the agent user, else the image user.
//   - guestproto.KitUserImage: the image user with sbx@1, else the agent
//     user.
func (a *agent) kitHookUser(user string) (userInfo, error) {
	sbx := a.cfg.Kit != nil && a.cfg.Kit.ImageUser
	switch user {
	case guestproto.KitUserRoot:
		if u, err := a.sys.lookupUser("root"); err == nil && u.UID == 0 {
			return u, nil
		}
		return a.sys.lookupUser("0")
	case guestproto.KitUserAgent:
		if !sbx {
			return a.sys.lookupUser(a.cfg.AgentUser)
		}
		if name := a.kit.agentName; userNameRE.MatchString(name) && name != "root" {
			if u, err := a.lookupImageUser(name); err == nil {
				return u, nil
			}
		}
		return a.imageUser()
	case guestproto.KitUserImage:
		return a.workloadUser()
	}
	return userInfo{}, errors.New("the user of the hook is not the image user, agent or root")
}
