//go:build linux

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// db is a colon-separated database file such as /etc/passwd. It keeps the
// lines that it does not change as they are, also comments.
type db struct {
	lines []dbLine
}

type dbLine struct {
	raw    string
	fields []string // nil for a comment, an empty line or a short line
}

func parseDB(data []byte, nfields int) *db {
	d := &db{}
	text := string(data)
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return d
	}
	for _, line := range strings.Split(text, "\n") {
		l := dbLine{raw: line}
		if line != "" && !strings.HasPrefix(line, "#") {
			f := strings.Split(line, ":")
			if len(f) >= nfields && f[0] != "" {
				l.fields = f
			}
		}
		d.lines = append(d.lines, l)
	}
	return d
}

func (d *db) bytes() []byte {
	var b bytes.Buffer
	for _, l := range d.lines {
		if l.fields != nil {
			b.WriteString(strings.Join(l.fields, ":"))
		} else {
			b.WriteString(l.raw)
		}
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// find returns the index of the entry with the name, or -1.
func (d *db) find(name string) int {
	for i, l := range d.lines {
		if l.fields != nil && l.fields[0] == name {
			return i
		}
	}
	return -1
}

// findID returns the index of the first entry whose field col is id, or -1.
func (d *db) findID(col, id int) int {
	s := strconv.Itoa(id)
	for i, l := range d.lines {
		if l.fields != nil && len(l.fields) > col && l.fields[col] == s {
			return i
		}
	}
	return -1
}

func (d *db) insert(at int, fields []string) {
	if at < 0 || at > len(d.lines) {
		at = len(d.lines)
	}
	d.lines = slices.Insert(d.lines, at, dbLine{fields: fields})
}

// moveBefore moves the line at i to the place before the first other entry
// with the same ID in field col, so that a lookup by ID finds line i first.
// It returns the new index.
func (d *db) moveBefore(i, col int) int {
	id := d.lines[i].fields[col]
	for j := 0; j < i; j++ {
		if f := d.lines[j].fields; f != nil && len(f) > col && f[col] == id {
			l := d.lines[i]
			d.lines = slices.Delete(d.lines, i, i+1)
			d.lines = slices.Insert(d.lines, j, l)
			return j
		}
	}
	return i
}

// userInfo is a user from /etc/passwd.
type userInfo struct {
	Name   string
	UID    int
	GID    int
	Home   string
	Shell  string
	Groups []uint32 // supplementary groups, from /etc/group
}

var userNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}$`)

// lookupUser finds a user by name or UID, with an optional ":group" or
// ":gid" part. A numeric UID with no passwd entry is allowed, with GID 0
// and home "/", as other container runtimes do. An ID that does not fit the
// 32 bits of the kernel is an error: the kernel would take 4294967296 as
// root.
func (s sysRoot) lookupUser(spec string) (userInfo, error) {
	name, group, hasGroup := strings.Cut(spec, ":")
	if name == "" {
		return userInfo{}, errors.New("the user is empty")
	}
	passwd, _ := s.readFile("/etc/passwd")
	groups, _ := s.readFile("/etc/group")
	pdb := parseDB(passwd, 7)
	gdb := parseDB(groups, 4)

	var u userInfo
	idx := pdb.find(name)
	if idx < 0 {
		if uid, ok := parseID(name); ok {
			idx = pdb.findID(2, uid)
			if idx < 0 {
				u = userInfo{Name: name, UID: uid, GID: 0, Home: "/", Shell: "/bin/sh"}
			}
		} else {
			return userInfo{}, fmt.Errorf("unknown user %q", name)
		}
	}
	if idx >= 0 {
		f := pdb.lines[idx].fields
		uid, uidOK := parseID(f[2])
		gid, gidOK := parseID(f[3])
		if !uidOK || !gidOK {
			return userInfo{}, fmt.Errorf("bad passwd entry for user %q", f[0])
		}
		u = userInfo{Name: f[0], UID: uid, GID: gid, Home: f[5], Shell: f[6]}
		if u.Home == "" {
			u.Home = "/"
		}
		if u.Shell == "" {
			u.Shell = "/bin/sh"
		}
		// Supplementary groups: the groups that list the user as a member.
		seen := map[int]bool{gid: true}
		for _, l := range gdb.lines {
			if l.fields == nil {
				continue
			}
			gid, ok := parseID(l.fields[2])
			if !ok || seen[gid] {
				continue
			}
			if slices.Contains(strings.Split(l.fields[3], ","), u.Name) {
				seen[gid] = true
				u.Groups = append(u.Groups, uint32(gid))
			}
		}
	}
	if hasGroup {
		gid, ok := parseID(group)
		if !ok {
			gi := gdb.find(group)
			if gi < 0 {
				return userInfo{}, fmt.Errorf("unknown group %q", group)
			}
			gid, ok = parseID(gdb.lines[gi].fields[2])
			if !ok {
				return userInfo{}, fmt.Errorf("bad group entry for group %q", group)
			}
		}
		u.GID = gid
	}
	slices.Sort(u.Groups)
	return u, nil
}

// lookupGroupID returns the GID of the group name, or -1.
func (s sysRoot) lookupGroupID(name string) int {
	data, err := s.readFile("/etc/group")
	if err != nil {
		return -1
	}
	d := parseDB(data, 4)
	if i := d.find(name); i >= 0 {
		if gid, err := strconv.ParseUint(d.lines[i].fields[2], 10, 31); err == nil {
			return int(gid)
		}
	}
	return -1
}

// userName returns the name of uid, or the number as text.
func (s sysRoot) userName(uid int) string {
	data, _ := s.readFile("/etc/passwd")
	d := parseDB(data, 7)
	if i := d.findID(2, uid); i >= 0 {
		return d.lines[i].fields[0]
	}
	return strconv.Itoa(uid)
}

// agentUserSpec is the agent user that the boot step makes.
type agentUserSpec struct {
	Name string
	UID  int
	GID  int
	// Home is the home folder. Empty keeps the home of a user that exists,
	// and uses /home/<name> for a new user.
	Home string
	Sudo bool
}

// userChange is the result of ensureUser.
type userChange struct {
	Created bool
	OldUID  int
	OldGID  int
	Home    string
	Changed []string // the files that changed
}

// ensureUser makes or changes the agent user in /etc/passwd, /etc/group and
// /etc/shadow, with no dependency on useradd. It also adds the user to the
// group "docker" if that group exists.
func (s sysRoot) ensureUser(spec agentUserSpec) (userChange, error) {
	var res userChange
	if !userNameRE.MatchString(spec.Name) {
		return res, fmt.Errorf("bad agent user name %q", spec.Name)
	}
	if spec.UID <= 0 || spec.GID <= 0 {
		return res, fmt.Errorf("bad agent UID %d or GID %d", spec.UID, spec.GID)
	}
	passwdData, err := s.readFile("/etc/passwd")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return res, err
	}
	groupData, err := s.readFile("/etc/group")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return res, err
	}
	pdb := parseDB(passwdData, 7)
	gdb := parseDB(groupData, 4)
	pOld, gOld := string(pdb.bytes()), string(gdb.bytes())
	uid, gid := strconv.Itoa(spec.UID), strconv.Itoa(spec.GID)

	// The primary group has the name of the user.
	if gi := gdb.find(spec.Name); gi >= 0 {
		if gdb.lines[gi].fields[2] != gid {
			gdb.lines[gi].fields[2] = gid
			gdb.moveBefore(gi, 2)
		}
	} else {
		gdb.insert(gdb.findID(2, spec.GID), []string{spec.Name, "x", gid, ""})
	}
	if gi := gdb.find("docker"); gi >= 0 {
		f := gdb.lines[gi].fields
		members := strings.Split(f[3], ",")
		if f[3] == "" {
			members = nil
		}
		if !slices.Contains(members, spec.Name) {
			f[3] = strings.Join(append(members, spec.Name), ",")
		}
	}

	shell := "/bin/sh"
	if s.exists("/bin/bash") {
		shell = "/bin/bash"
	}
	res.OldUID, res.OldGID = -1, -1
	if pi := pdb.find(spec.Name); pi >= 0 {
		f := pdb.lines[pi].fields
		res.OldUID, _ = strconv.Atoi(f[2])
		res.OldGID, _ = strconv.Atoi(f[3])
		f[2], f[3] = uid, gid
		if spec.Home != "" {
			f[5] = spec.Home
		}
		if f[5] == "" {
			f[5] = "/home/" + spec.Name
		}
		if f[6] == "" {
			f[6] = shell
		}
		res.Home = f[5]
		if res.OldUID != spec.UID {
			pdb.moveBefore(pi, 2)
		}
	} else {
		home := spec.Home
		if home == "" {
			home = "/home/" + spec.Name
		}
		res.Home = home
		res.Created = true
		pdb.insert(pdb.findID(2, spec.UID), []string{spec.Name, "x", uid, gid, "Sandpit agent", home, shell})
	}

	if p := pdb.bytes(); string(p) != pOld {
		if err := writeFileKeep(s.path("/etc/passwd"), p, 0o644); err != nil {
			return res, fmt.Errorf("write /etc/passwd: %w", err)
		}
		res.Changed = append(res.Changed, "/etc/passwd")
	}
	if g := gdb.bytes(); string(g) != gOld {
		if err := writeFileKeep(s.path("/etc/group"), g, 0o644); err != nil {
			return res, fmt.Errorf("write /etc/group: %w", err)
		}
		res.Changed = append(res.Changed, "/etc/group")
	}

	// The shadow files get an entry with no valid password. The agent uses
	// sudo with NOPASSWD, so it needs no password.
	days := strconv.FormatInt(time.Now().Unix()/86400, 10)
	shadowFiles := []struct {
		path   string
		fields []string
		n      int
	}{
		{"/etc/shadow", []string{spec.Name, "*", days, "0", "99999", "7", "", "", ""}, 2},
		{"/etc/gshadow", []string{spec.Name, "!", "", ""}, 2},
	}
	for _, sf := range shadowFiles {
		data, err := s.readFile(sf.path)
		if err != nil {
			continue // the file is optional
		}
		d := parseDB(data, sf.n)
		if d.find(spec.Name) >= 0 {
			continue
		}
		d.insert(-1, sf.fields)
		if err := writeFileKeep(s.path(sf.path), d.bytes(), 0o640); err != nil {
			return res, fmt.Errorf("write %s: %w", sf.path, err)
		}
		res.Changed = append(res.Changed, sf.path)
	}
	return res, nil
}

// ensureHome makes the home folder if it does not exist, with the files of
// /etc/skel. If the UID or GID of the user changed, it changes the owner of
// the files in the home folder that have the old IDs. It does not go into
// other file systems, such as a workspace mount below the home folder.
func (s sysRoot) ensureHome(spec agentUserSpec, ch userChange, lg *logger) error {
	home := s.path(ch.Home)
	fi, err := os.Lstat(home)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(home), 0o755); err != nil {
			return err
		}
		if err := os.Mkdir(home, 0o755); err != nil {
			return err
		}
		if err := os.Lchown(home, spec.UID, spec.GID); err != nil {
			return err
		}
		if err := s.copySkel(home, spec.UID, spec.GID); err != nil {
			lg.printf("copy /etc/skel to %s: %v", ch.Home, err)
		}
		return nil
	case err != nil:
		return err
	case !fi.IsDir():
		return fmt.Errorf("the home %s is not a folder", ch.Home)
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	if st == nil {
		return nil
	}
	if ch.Created && st.Uid == 0 && ch.Home != "/" {
		// A template that has the home folder but no user: give the folder
		// itself to the new user.
		if err := os.Lchown(home, spec.UID, spec.GID); err != nil {
			return err
		}
	}
	if ch.OldUID < 0 || (ch.OldUID == spec.UID && ch.OldGID == spec.GID) || ch.Home == "/" {
		return nil
	}
	// The mount table has real paths.
	if real, err := realpath.Eval(home); err == nil {
		home = real
	}
	n, err := chownTree(home, ch.OldUID, ch.OldGID, spec.UID, spec.GID, s.mountPoints())
	lg.printf("changed the owner of %d files in %s from %d:%d to %d:%d", n, ch.Home, ch.OldUID, ch.OldGID, spec.UID, spec.GID)
	return err
}

// chownTree changes the owner of the files in dir that have the old IDs. It
// does not follow symbolic links, and it does not go into other file
// systems or into the mount points in skip.
//
// Only a folder on another device is another file system. In a microVM, the
// root is an overlay of two disks: its folders have the device of the
// overlay, and its files have another device.
func chownTree(dir string, oldUID, oldGID, newUID, newGID int, skip map[string]bool) (int, error) {
	top, err := os.Lstat(dir)
	if err != nil {
		return 0, err
	}
	topSt, ok := top.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, nil
	}
	n := 0
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // skip what we cannot read
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return nil
		}
		if d.IsDir() && p != dir && (st.Dev != topSt.Dev || skip[p]) {
			return filepath.SkipDir
		}
		if skip[p] && p != dir {
			return nil // a file that is a mount point
		}
		uid, gid := int(st.Uid), int(st.Gid)
		nu, ng := uid, gid
		if uid == oldUID {
			nu = newUID
		}
		if gid == oldGID {
			ng = newGID
		}
		if nu == uid && ng == gid {
			return nil
		}
		if err := os.Lchown(p, nu, ng); err == nil {
			n++
			// chown clears the set-user-ID and set-group-ID bits of a file.
			if fi.Mode()&(fs.ModeSetuid|fs.ModeSetgid) != 0 && fi.Mode().IsRegular() {
				_ = os.Chmod(p, fi.Mode())
			}
		}
		return nil
	})
	return n, err
}

// mountPoints returns the mount points from /proc/self/mountinfo, as real
// paths below the root.
func (s sysRoot) mountPoints() map[string]bool {
	m := map[string]bool{}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return m
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		mp := unescapeMountPath(f[4])
		if s != "" && s != "/" {
			if !strings.HasPrefix(mp, string(s)+"/") {
				continue
			}
		}
		m[mp] = true
	}
	return m
}

// unescapeMountPath decodes the octal escapes (such as \040) of mountinfo.
func unescapeMountPath(p string) string {
	if !strings.Contains(p, `\`) {
		return p
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] == '\\' && i+3 < len(p) {
			if v, err := strconv.ParseUint(p[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(p[i])
	}
	return b.String()
}

// copySkel copies the files of /etc/skel into a new home folder.
func (s sysRoot) copySkel(home string, uid, gid int) error {
	skel := s.path("/etc/skel")
	if fi, err := os.Stat(skel); err != nil || !fi.IsDir() {
		return nil
	}
	return filepath.WalkDir(skel, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == skel {
			return err
		}
		rel, err := filepath.Rel(skel, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(home, rel)
		fi, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if err := os.Mkdir(dst, fi.Mode().Perm()); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
		case fi.Mode()&fs.ModeSymlink != 0:
			t, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := os.Symlink(t, dst); err != nil {
				return err
			}
		case fi.Mode().IsRegular():
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
			if err != nil {
				return err
			}
			_, werr := f.Write(data)
			if cerr := f.Close(); werr == nil {
				werr = cerr
			}
			if werr != nil {
				return werr
			}
		default:
			return nil
		}
		return os.Lchown(dst, uid, gid)
	})
}

// sudoersFile is the sudo rule of the agent user.
const sudoersFile = "/etc/sudoers.d/sandpit-agent"

// ensureSudo writes or removes the sudo rule of the agent user.
func (s sysRoot) ensureSudo(name string, on bool) (bool, error) {
	p := s.path(sudoersFile)
	if !on {
		err := os.Remove(p)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	}
	if !s.isDir("/etc/sudoers.d") {
		return false, nil
	}
	want := "# Written by sandpit-init. The agent user has password-less sudo.\n" + name + " ALL=(ALL) NOPASSWD:ALL\n"
	if old, err := os.ReadFile(p); err == nil && string(old) == want {
		return false, nil
	}
	_ = os.Remove(p)
	if err := writeFileKeep(p, []byte(want), 0o440); err != nil {
		return false, err
	}
	// writeFileKeep keeps the mode of an old file; sudo needs 0440.
	if err := os.Chmod(p, 0o440); err != nil {
		return false, err
	}
	if os.Geteuid() == 0 {
		_ = os.Lchown(p, 0, 0)
	}
	return true, nil
}
