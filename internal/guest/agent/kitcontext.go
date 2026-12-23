//go:build linux

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/itbm/sandpit/internal/guestproto"
)

// The agent context and the skills of the kits (see
// guestproto/kitcontext.go). Two kit steps of OpKitStart apply them, after
// the kit files and before the startup hooks:
//
//   - agent-context puts the section of each profile (KitConfig.Profiles)
//     in its file. It keeps the other text of the file, its owner and its
//     mode. A new file belongs to the user of the workload, with mode
//     0644. A new folder of the path gets mode 0700. The guest agent
//     refuses a symbolic link in the path, a folder of another user than
//     the user of the workload or root, a file that is not a regular file,
//     a file of another user than the user of the workload or root, a
//     file of root with more than one link, and a file of more than
//     guestproto.MaxKitProfileBytes bytes.
//   - agent-skills shows each skill of the kit images (KitConfig.Skills)
//     at its target, with a symbolic link to its folder. It never runs or
//     reads a file of a skill. A link of an earlier start with the same
//     folder stays. When something else is at the target, a required
//     skill stops the start, and an optional skill is skipped. In a skill
//     folder where the backend mounted the skill store of the host
//     (KitConfig.SkillStores), the guest agent cannot add a link, because
//     the store is read-only. It makes a read-only view in
//     guestproto.KitDir instead: each entry of the store (bind mounts) and
//     the links of the skills. Then it puts the view over the skill
//     folder. The mount of the store hides the entries of the image in the
//     skill folder. A skill must not take the name of one of them either.
//     In a real kernel, the guest agent reads them through a bind mount
//     of the parent folder without its sub-mounts. gVisor mounts the store
//     in the host side of the sandbox, so that bind mount shows the store
//     again. For gVisor, the daemon reads the entries in the root file
//     system of the template instead.
//
// No log line or error holds a path, a section or a skill name: a path
// can hold a kit argument value. They give the number of the profile or
// the skill.

func init() {
	registerFeature(guestproto.FeatureKitContext)
	registerKitStep("agent-context", (*agent).kitContextStep)
	registerKitStep("agent-skills", (*agent).kitSkillsStep)
}

// maxStoreEntries is the largest number of entries of the skill store in
// the view of a skill folder. The view leaves out the other entries.
const maxStoreEntries = 1024

// Errors of a skill.
var (
	// errSkillTaken tells that something other than the link of the skill
	// is at its target. The daemon compares the end of the kit.start error
	// with this text, to tell the user about the conflict (kitSkillTaken
	// in internal/sandbox/kit_context.go). Do not change it on one side
	// only.
	errSkillTaken = errors.New("something else has the name of the skill in its skills folder")
	// errSkillNoSource tells that the image has no folder at the source
	// of the skill.
	errSkillNoSource = errors.New("the image has no folder for the skill")
)

// kitContextStep writes the profiles of kc.
func (a *agent) kitContextStep(kc *guestproto.KitConfig) error {
	if len(kc.Profiles) == 0 {
		return nil
	}
	u, err := a.workloadUser()
	if err != nil {
		return err
	}
	root := a.sys.path("/")
	for i, p := range kc.Profiles {
		changed, err := writeKitProfile(root, u.UID, u.GID, p)
		switch {
		case err != nil:
			a.log.printf("kit profile %d: %v", i, err)
			return fmt.Errorf("profile %d: %w", i, err)
		case changed:
			a.log.printf("kit profile %d: written", i)
		default:
			a.log.printf("kit profile %d: up to date", i)
		}
	}
	return nil
}

// writeKitProfile puts the section of p in its file below the folder root
// (a real path), for uid and gid. It returns false when the file has the
// section already.
func writeKitProfile(root string, uid, gid int, p guestproto.KitProfile) (bool, error) {
	dirfd, err := openKitDirPath(root, path.Dir(p.Path), uid, gid)
	if err != nil {
		return false, err
	}
	defer unix.Close(dirfd)
	name := path.Base(p.Path)
	old, st, exists, err := readKitProfile(dirfd, name, uid)
	if err != nil {
		return false, err
	}
	out, err := guestproto.SpliceKitProfile(old, p.Section)
	if err != nil {
		return false, err
	}
	if exists && bytes.Equal(out, old) {
		return false, nil
	}
	perm, owner, group := uint32(0o644), uid, gid
	if exists {
		perm, owner, group = st.Mode&0o777, int(st.Uid), int(st.Gid)
	}
	if _, err := writeKitFileAt(dirfd, name, out, perm, owner, group, false); err != nil {
		return false, err
	}
	return true, nil
}

// openKitDirPath opens the guest folder dir below root, and makes the
// folders that do not exist (openAgentDir).
func openKitDirPath(root, dir string, uid, gid int) (int, error) {
	if !path.IsAbs(dir) || path.Clean(dir) != dir {
		return -1, errors.New("the folder is not an absolute, clean path")
	}
	dirfd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open the root folder: %w", err)
	}
	if dir == "/" {
		return dirfd, nil
	}
	for _, name := range strings.Split(strings.TrimPrefix(dir, "/"), "/") {
		next, err := openAgentDir(dirfd, name, uid, gid)
		unix.Close(dirfd)
		if err != nil {
			return -1, fmt.Errorf("a folder of the path: %w", err)
		}
		dirfd = next
	}
	return dirfd, nil
}

// readKitProfile reads the profile file name in the folder dirfd. It
// returns the data, the status of the file, and whether the file exists.
func readKitProfile(dirfd int, name string, uid int) ([]byte, unix.Stat_t, bool, error) {
	var st unix.Stat_t
	switch err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case errors.Is(err, unix.ENOENT):
		return nil, st, false, nil
	case err != nil:
		return nil, st, false, fmt.Errorf("examine the file: %w", err)
	}
	if err := checkKitProfileStat(&st, uid); err != nil {
		return nil, st, false, err
	}
	// O_NONBLOCK and O_NOCTTY: see readAgentFile.
	fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ELOOP):
		return nil, st, false, errAgentFileLink
	case err != nil:
		return nil, st, false, fmt.Errorf("open the file: %w", err)
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, st, false, fmt.Errorf("examine the file: %w", err)
	}
	if err := checkKitProfileStat(&st, uid); err != nil {
		return nil, st, false, err
	}
	data, err := io.ReadAll(io.LimitReader(file, guestproto.MaxKitProfileBytes+1))
	if err != nil {
		return nil, st, false, fmt.Errorf("read the file: %w", err)
	}
	if len(data) > guestproto.MaxKitProfileBytes {
		return nil, st, false, guestproto.ErrKitProfileTooLarge
	}
	return data, st, true, nil
}

// checkKitProfileStat refuses a symbolic link, a file that is not a
// regular file, a file of another user than uid or root, a file of root
// with more than one link, and a file of more than
// guestproto.MaxKitProfileBytes bytes.
func checkKitProfileStat(st *unix.Stat_t, uid int) error {
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
	case unix.S_IFLNK:
		return errAgentFileLink
	default:
		return errAgentFileNotReg
	}
	switch {
	case int(st.Uid) != uid && st.Uid != 0:
		return errAgentFileOwner
	case st.Uid == 0 && uid != 0 && st.Nlink > 1:
		// A hard link that a user made to a file of root.
		return errors.New("the file of root has more than one link")
	case st.Size > guestproto.MaxKitProfileBytes:
		return guestproto.ErrKitProfileTooLarge
	}
	return nil
}

// kitSkillsStep shows the skills of kc.
func (a *agent) kitSkillsStep(kc *guestproto.KitConfig) error {
	if len(kc.Skills) == 0 {
		return nil
	}
	u, err := a.workloadUser()
	if err != nil {
		return err
	}
	root := a.sys.path("/")
	inStore := map[string][]int{}
	for i, s := range kc.Skills {
		dest := path.Dir(s.Target)
		if slices.Contains(kc.SkillStores, dest) {
			inStore[dest] = append(inStore[dest], i)
			continue
		}
		err := linkKitSkill(root, u.UID, u.GID, s, a.sys.path(s.Source))
		if err := a.skillResult(i, s, err); err != nil {
			return err
		}
	}
	for n, dest := range kc.SkillStores {
		idx := inStore[dest]
		if len(idx) == 0 {
			continue
		}
		skills := make([]guestproto.KitSkillMount, len(idx))
		for j, i := range idx {
			skills[j] = kc.Skills[i]
		}
		results, err := a.viewSkillStore(n, dest, skills)
		if err != nil {
			a.log.printf("kit skills folder %d: cannot make the view of the skill store: %v", n, err)
			return fmt.Errorf("skills folder %d: make the view of the skill store: %w", n, err)
		}
		for j, i := range idx {
			if err := a.skillResult(i, kc.Skills[i], results[j]); err != nil {
				return err
			}
		}
	}
	return nil
}

// skillResult logs the result err of the skill i, and returns the error
// that stops the start: nil for a skill that shows or an optional skill
// that the guest agent skips.
func (a *agent) skillResult(i int, s guestproto.KitSkillMount, err error) error {
	switch {
	case err == nil:
		a.log.printf("kit skill %d: ready", i)
		return nil
	case s.Optional && (errors.Is(err, errSkillTaken) || errors.Is(err, errSkillNoSource)):
		a.log.printf("kit skill %d: skipped: %v", i, err)
		return nil
	default:
		a.log.printf("kit skill %d: %v", i, err)
		return fmt.Errorf("skill %d: %w", i, err)
	}
}

// linkKitSkill makes the link of the skill s below the folder root (a
// real path), for uid and gid. src is the real path of the source folder.
func linkKitSkill(root string, uid, gid int, s guestproto.KitSkillMount, src string) error {
	if !isKitSkillDir(src) {
		return errSkillNoSource
	}
	dirfd, err := openKitDirPath(root, path.Dir(s.Target), uid, gid)
	if err != nil {
		return err
	}
	defer unix.Close(dirfd)
	return linkSkillAt(dirfd, path.Base(s.Target), s.Source, uid, gid)
}

// isKitSkillDir tells if the real path p is a folder.
func isKitSkillDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// linkSkillAt makes the link name to target in the folder dirfd, for uid
// and gid. A link to target that is there stays.
func linkSkillAt(dirfd int, name, target string, uid, gid int) error {
	for range 2 {
		err := unix.Symlinkat(target, dirfd, name)
		if err == nil {
			if os.Geteuid() == 0 {
				if err := unix.Fchownat(dirfd, name, uid, gid, unix.AT_SYMLINK_NOFOLLOW); err != nil {
					return fmt.Errorf("set the owner of the link: %w", err)
				}
			}
			return nil
		}
		if !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("make the link: %w", err)
		}
		var st unix.Stat_t
		switch err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); {
		case errors.Is(err, unix.ENOENT):
			continue // It went: try again.
		case err != nil:
			return fmt.Errorf("examine the target: %w", err)
		case st.Mode&unix.S_IFMT != unix.S_IFLNK:
			return errSkillTaken
		}
		buf := make([]byte, len(target)+1)
		n, err := unix.Readlinkat(dirfd, name, buf)
		if err != nil {
			return fmt.Errorf("read the link: %w", err)
		}
		if n != len(target) || string(buf[:n]) != target {
			return errSkillTaken
		}
		return nil
	}
	return errors.New("the target changes while the guest agent makes the link")
}

// viewSkillStore puts a read-only view over the skill folder dest, where
// the backend mounted the skill store: the entries of the store and the
// links of skills. n numbers the folder. It returns the result of each
// skill, or an error that stops the start.
func (a *agent) viewSkillStore(n int, dest string, skills []guestproto.KitSkillMount) ([]error, error) {
	results := make([]error, len(skills))
	base := a.sys.path(path.Join(guestproto.KitDir, "skills"))
	if err := os.Mkdir(base, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("make the folder of the views: %w", err)
	}
	stage := path.Join(base, strconv.Itoa(n))
	if err := os.Mkdir(stage, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) && sameFile(stage, a.sys.path(dest)) {
			// The view of an earlier start of this boot is in place.
			return results, nil
		}
		if errors.Is(err, os.ErrExist) {
			return nil, errors.New("an earlier start of this boot did not complete the view")
		}
		return nil, fmt.Errorf("make the view: %w", err)
	}
	// Chmod: the umask can remove bits of the mode of Mkdir.
	if err := os.Chmod(stage, 0o755); err != nil {
		return nil, fmt.Errorf("set the mode of the view: %w", err)
	}
	stagefd, err := openDirNoFollow(stage)
	if err != nil {
		return nil, err
	}
	defer unix.Close(stagefd)
	u, err := a.workloadUser()
	if err != nil {
		return nil, err
	}
	// The folders of the path belong to the user or to root. The skill
	// folder is the mount of the store, which can belong to another user.
	parent, err := openKitDirPath(a.sys.path("/"), path.Dir(dest), u.UID, u.GID)
	if err != nil {
		return nil, err
	}
	destfd, err := unix.Openat(parent, path.Base(dest), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	unix.Close(parent)
	if err != nil {
		return nil, fmt.Errorf("open the skills folder: %w", err)
	}
	defer unix.Close(destfd)
	var destSt unix.Stat_t
	if err := unix.Fstat(destfd, &destSt); err != nil {
		return nil, fmt.Errorf("examine the skills folder: %w", err)
	}
	destPath := a.sys.path(dest)
	names, err := storeEntries(destfd)
	if err != nil {
		return nil, err
	}
	if len(names) == maxStoreEntries {
		a.log.printf("kit skills folder %d: the view has only the first %d entries of the skill store", n, maxStoreEntries)
	}
	for _, name := range names {
		if err := viewStoreEntry(destfd, destPath, stagefd, stage, name); err != nil {
			return nil, err
		}
	}
	hidden, err := imageEntries(base, n, path.Dir(destPath), path.Base(dest), &destSt)
	if err != nil {
		return nil, err
	}
	for j, s := range skills {
		name := path.Base(s.Target)
		if slices.Contains(names, name) || slices.Contains(hidden, name) {
			results[j] = errSkillTaken
			continue
		}
		if !isKitSkillDir(a.sys.path(s.Source)) {
			results[j] = errSkillNoSource
			continue
		}
		results[j] = linkSkillAt(stagefd, name, s.Source, u.UID, u.GID)
	}
	if err := mountView(stagefd, stage, destfd, destPath); err != nil {
		return nil, err
	}
	return results, nil
}

// imageEntries returns the names of at most maxStoreEntries entries of
// the image in the skills folder name of the real folder parent: the
// entries below the mount of the skill store. A bind mount of parent
// without its sub-mounts (no MS_REC) shows them in the folder
// base/N.image. store is the stat of the mount of the store, which must
// not show in the bind mount. A skills folder that is not in the image
// has no entries. Under gVisor, the bind mount can show the entries of
// the store with another inode: the names are then the names of the store,
// which the caller checks already, and the daemon checks the image.
func imageEntries(base string, n int, parent, name string, store *unix.Stat_t) ([]string, error) {
	under := path.Join(base, strconv.Itoa(n)+".image")
	if err := os.Mkdir(under, 0o700); err != nil {
		return nil, fmt.Errorf("make the folder of the image entries: %w", err)
	}
	defer os.Remove(under)
	var want unix.Stat_t
	if err := unix.Lstat(parent, &want); err != nil {
		return nil, fmt.Errorf("examine the parent of the skills folder: %w", err)
	}
	if want.Mode&unix.S_IFMT != unix.S_IFDIR {
		return nil, errors.New("the parent of the skills folder is not a folder")
	}
	if err := unix.Mount(parent, under, "", unix.MS_BIND, ""); err != nil {
		return nil, fmt.Errorf("mount the parent of the skills folder: %w", err)
	}
	defer func() { _ = unix.Unmount(under, unix.MNT_DETACH) }()
	// The mount must be the folder that the guest agent examined.
	var got unix.Stat_t
	if err := unix.Lstat(under, &got); err != nil || got.Dev != want.Dev || got.Ino != want.Ino {
		return nil, errors.New("the parent of the skills folder changed while the guest agent mounted it")
	}
	fd, err := unix.Open(under+"/"+name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open the skills folder of the image: %w", err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, fmt.Errorf("examine the skills folder of the image: %w", err)
	}
	if st.Dev == store.Dev && st.Ino == store.Ino {
		// The bind mount has the mount of the store: the kernel does not
		// give the folder below it.
		return nil, errors.New("the guest agent cannot read the skills folder of the image below the skill store")
	}
	return storeEntries(fd)
}

// sameFile tells if the real paths a and b, without their last symbolic
// link, name the same file.
func sameFile(a, b string) bool {
	var sa, sb unix.Stat_t
	if unix.Lstat(a, &sa) != nil || unix.Lstat(b, &sb) != nil {
		return false
	}
	return sa.Dev == sb.Dev && sa.Ino == sb.Ino
}

// storeEntries returns the names of at most maxStoreEntries entries of the
// folder dirfd, sorted.
func storeEntries(dirfd int) ([]string, error) {
	fd, err := unix.Dup(dirfd)
	if err != nil {
		return nil, fmt.Errorf("read the skill store: %w", err)
	}
	f := os.NewFile(uintptr(fd), "store")
	defer f.Close()
	names, err := f.Readdirnames(maxStoreEntries)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read the skill store: %w", err)
	}
	slices.Sort(names)
	return names, nil
}

// viewStoreEntry puts the entry name of the store folder destfd (real path
// destPath) in the view stagefd (real path stage): a read-only bind mount
// of a folder or a file, or a copy of a symbolic link. It leaves out the
// other types.
func viewStoreEntry(destfd int, destPath string, stagefd int, stage, name string) error {
	var st unix.Stat_t
	if err := unix.Fstatat(destfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("examine an entry of the skill store: %w", err)
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		if err := unix.Mkdirat(stagefd, name, 0o755); err != nil {
			return fmt.Errorf("make a folder of the view: %w", err)
		}
	case unix.S_IFREG:
		fd, err := unix.Openat(stagefd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
		if err != nil {
			return fmt.Errorf("make a file of the view: %w", err)
		}
		unix.Close(fd)
	case unix.S_IFLNK:
		buf := make([]byte, unix.PathMax)
		n, err := unix.Readlinkat(destfd, name, buf)
		if err != nil {
			return fmt.Errorf("read a link of the skill store: %w", err)
		}
		if err := unix.Symlinkat(string(buf[:n]), stagefd, name); err != nil {
			return fmt.Errorf("make a link of the view: %w", err)
		}
		return nil
	default:
		return nil
	}
	src, dst := destPath+"/"+name, stage+"/"+name
	if err := unix.Mount(src, dst, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("mount an entry of the skill store in the view: %w", err)
	}
	// The mount must be the entry of the store that the guest agent
	// examined, and not something that a user put in the path.
	var got unix.Stat_t
	if err := unix.Fstatat(stagefd, name, &got, unix.AT_SYMLINK_NOFOLLOW); err != nil || got.Dev != st.Dev || got.Ino != st.Ino {
		_ = unix.Unmount(dst, unix.MNT_DETACH)
		return errors.New("an entry of the skill store changed while the guest agent mounted it")
	}
	if err := unix.Mount("", dst, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
		return fmt.Errorf("make an entry of the view read-only: %w", err)
	}
	return nil
}

// mountView puts the view stagefd (real path stage) over the skill folder
// destfd (real path destPath), read-only.
func mountView(stagefd int, stage string, destfd int, destPath string) error {
	var want, dest unix.Stat_t
	if err := unix.Fstat(stagefd, &want); err != nil {
		return fmt.Errorf("examine the view: %w", err)
	}
	if err := unix.Fstat(destfd, &dest); err != nil {
		return fmt.Errorf("examine the skills folder: %w", err)
	}
	// The path must name the folder that the guest agent opened.
	var now unix.Stat_t
	if err := unix.Lstat(destPath, &now); err != nil || now.Dev != dest.Dev || now.Ino != dest.Ino {
		return errors.New("the skills folder changed while the guest agent made its view")
	}
	if err := unix.Mount(stage, destPath, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("mount the view: %w", err)
	}
	if err := unix.Lstat(destPath, &now); err != nil || now.Dev != want.Dev || now.Ino != want.Ino {
		_ = unix.Unmount(destPath, unix.MNT_DETACH)
		return errors.New("the skills folder changed while the guest agent mounted its view")
	}
	if err := unix.Mount("", destPath, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
		_ = unix.Unmount(destPath, unix.MNT_DETACH)
		return fmt.Errorf("make the view read-only: %w", err)
	}
	return nil
}
