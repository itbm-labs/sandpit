package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
)

// The checks of the Git config files.
//
// With GuardConfig.RevertConfig, no dangerous value of the sandbox stays in a
// config file, also when the sandbox works against the guard:
//
//   - When GuardConfig.Keep has no room for a copy, the values go into a file
//     in the Git directory that Git does not use.
//   - A file that the guard cannot check or edit goes away as it is: a file of
//     more than maxConfigFile, a symbolic link in the place of the file, and a
//     file that editGitConfig cannot edit. The guard then writes the content of
//     the last good check again (configState.good).
//   - After an error, the guard does not note the file as checked, so it tries
//     again at each check. The alert for the error comes one time.

// Changes of a config file that are not a new value (Details["change"]).
const (
	changeSymlink = "symlink"
	changeLarge   = "large"
	// changeEdit: the file has a dangerous value that the guard cannot remove.
	changeEdit = "edit"
)

var (
	// errConfigLocked tells that Git holds the lock of a config file.
	errConfigLocked = errors.New("another Git process writes the config file")
	// errConfigAgain tells that the file changed during a check. The next
	// check looks at it again.
	errConfigAgain = errors.New("the config file changed during the check")
)

// configRead is a config file as the guard read it.
type configRead struct {
	fi fs.FileInfo // of Lstat
	// data is the content, or the first maxConfigFile bytes of a large file.
	data  []byte
	sum   [32]byte
	large bool
	// link is the target when the file is a symbolic link. The guard then
	// reads the target only inside the Git directory.
	link string
}

// goodConfig is a config file with no dangerous value that the guard does not
// accept. fi can be nil.
type goodConfig struct {
	fi   fs.FileInfo
	data []byte
	link string
}

type configState struct {
	sum     [32]byte
	read    bool
	symlink string
	large   bool
	// trusted are the dangerous variables of the snapshot, and the ones that
	// the user trusted later (trust).
	trusted []cfgEntry
	// known are the dangerous variables that the file had at the last check.
	// A variable that is not trusted and that comes back after it was removed
	// alerts again.
	known []cfgEntry
	// good is the file at the last check that found nothing. It is nil when
	// the guard does not trust the Git directory, and for a file of more than
	// maxGoodConfig.
	good *goodConfig
	// locked is the time of the first check that found the lock file of Git,
	// or zero.
	locked time.Time
	// failed has the keys and the changes that the guard could not undo, and
	// that it sent an alert for. The file is then not verified.
	failed map[string]bool
}

// note records the file c as checked.
func (st *configState) note(c configRead) {
	st.sum, st.read, st.symlink, st.large, st.locked, st.failed = c.sum, true, c.link, c.large, time.Time{}, nil
	st.known = dangerousEntries(c.data)
}

// noteGood keeps the file c for a restore.
func (st *configState) noteGood(c configRead) {
	st.good = nil
	switch {
	case c.link != "":
		st.good = &goodConfig{link: c.link}
	case !c.large && len(c.data) <= maxGoodConfig:
		st.good = &goodConfig{fi: c.fi, data: c.data}
	}
}

// change tells how the file c is not a file that the guard can check, or "".
func (st *configState) change(c configRead) string {
	switch {
	case c.link != "" && c.link != st.symlink:
		return changeSymlink
	case c.large && !st.large:
		return changeLarge
	}
	return ""
}

// checkConfigs finds each dangerous value in the config files that the file
// did not have at the last check and that is not trusted. With revert, it
// removes the value. Else, or when it cannot change the file, it only sends an
// alert.
func (d *dirGuard) checkConfigs(alert func(Alert), last bool) {
	for _, name := range configFiles {
		d.checkConfig(name, alert, last)
	}
}

func (d *dirGuard) checkConfig(name string, alert func(Alert), last bool) {
	st := d.configs[name]
	c, ok := readConfig(d.root, name)
	if !ok {
		// A file that comes back alerts again.
		*st = configState{trusted: st.trusted, good: st.good}
		return
	}
	if st.read && c.sum == st.sum && c.link == st.symlink && c.large == st.large {
		return
	}
	change, keys := st.change(c), d.newKeys(name, c)
	if d.canFix(st, c, change, keys) {
		// Git removes its lock within a moment. An older lock does not stop
		// the guard.
		force := last || !st.locked.IsZero() && time.Since(st.locked) >= configLockWait
		switch err := d.fixConfig(name, force, alert); {
		case errors.Is(err, errConfigLocked):
			// Check again when Git removes the lock, or at the next interval.
			if st.locked.IsZero() {
				st.locked = time.Now()
			}
		case errors.Is(err, errConfigAgain):
		case err != nil:
			d.configFailed(name, change, keys, err, alert)
		}
		return
	}
	st.note(c)
	switch {
	case change == "" && len(keys) == 0:
		if d.trusted {
			st.noteGood(c)
		}
	case change != "":
		alert(d.configChangeAlert(name, change))
		if change == changeLarge {
			st.failed = map[string]bool{change: true}
		}
	}
	for _, key := range keys {
		alert(ConfigFoundAlert(d.path, name, key))
	}
}

// canFix tells if fixConfig can undo the change of the file c. In a Git
// directory that the sandbox made, it leaves a symbolic link alone: some tools
// make a Git directory with such links.
func (d *dirGuard) canFix(st *configState, c configRead, change string, keys []string) bool {
	switch {
	case !d.revert:
		return false
	case change == changeSymlink:
		return d.trusted
	case change != "":
		return true
	}
	return len(keys) > 0 && c.link == ""
}

// configFailed sends the alerts for a file that the guard could not fix, one
// time for each change and key. The user must know that the file is dangerous.
func (d *dirGuard) configFailed(name, change string, keys []string, err error, alert func(Alert)) {
	st := d.configs[name]
	if st.failed == nil {
		st.failed = map[string]bool{}
	}
	send := func(what string, a Alert) {
		if st.failed[what] {
			return
		}
		st.failed[what] = true
		a.Message += fmt.Sprintf(" Sandpit could not undo the change (%v), and tries again.", err)
		a.Details["revert"] = "failed"
		alert(a)
	}
	if change != "" {
		send(change, d.configChangeAlert(name, change))
	}
	for i, key := range keys {
		if i == maxAlertsPerCheck {
			break
		}
		send(key, ConfigFoundAlert(d.path, name, key))
	}
}

// newKeys returns the dangerous keys of the config file c with a value that
// the guard does not accept. It leaves out a value that the file had at the last
// check, but not when the guard can remove it.
func (d *dirGuard) newKeys(name string, c configRead) []string {
	known := d.configs[name].known
	if d.revert && c.link == "" {
		known = nil
	}
	var keys []string
	have := map[string]bool{}
	for _, e := range dangerousEntries(c.data) {
		if !have[e.key] && !slices.Contains(known, e) && !d.accepts(name, e) {
			have[e.key] = true
			keys = append(keys, e.key)
		}
	}
	return keys
}

// ConfigFoundAlert is the alert for a dangerous value that stays in a config
// file of a Git directory. It has the command that removes the value.
func ConfigFoundAlert(gitDir, name, key string) Alert {
	file := filepath.Join(gitDir, name)
	return Alert{
		Kind: events.AlertGitConfig,
		Message: fmt.Sprintf("The Git config %s has a new value for %s. This key can run commands on the host, or make Git write files outside "+
			"the work tree, when you next use Git in this repository. Examine the file before you use Git.", file, key),
		Details: map[string]string{"git_dir": gitDir, "file": name, "key": key, "action": "found"},
	}
}

// ConfigLargeAlert is the alert for a config file of a Git directory that is
// too large for a check, and that stays in its place. Its action is "failed".
func ConfigLargeAlert(gitDir, name string) Alert {
	return Alert{
		Kind: events.AlertGitConfig,
		Message: fmt.Sprintf("Sandpit cannot check the Git config %s, because it is larger than %d MiB. It can have values that run commands on the host. "+
			"Examine the file before you use Git in this repository.", filepath.Join(gitDir, name), maxConfigFile>>20),
		Details: map[string]string{"git_dir": gitDir, "file": name, "change": changeLarge, "action": "failed"},
	}
}

// configChangeAlert is the alert for a file with a change that the guard did
// not undo.
func (d *dirGuard) configChangeAlert(name, change string) Alert {
	if change == changeLarge {
		return ConfigLargeAlert(d.path, name)
	}
	return Alert{
		Kind: events.AlertGitConfig,
		Message: fmt.Sprintf("The Git config %s is now a symbolic link. Git on the host reads the file that it points to. "+
			"Examine it before you use Git in this repository.", filepath.Join(d.path, name)),
		Details: map[string]string{"git_dir": d.path, "file": name, "change": change, "action": "found"},
	}
}

// configTakenAlert is the alert for a value that the guard removed. With the
// action "restored", the guard wrote the value of the snapshot again.
func (d *dirGuard) configTakenAlert(t *TakenFile) Alert {
	return Alert{
		Kind:    events.AlertGitConfig,
		Message: t.Message(),
		Details: map[string]string{"git_dir": d.path, "file": t.File, "key": t.Key, "action": t.Action},
		Taken:   t,
	}
}

// fixConfig undoes the change of a config file. It works on the file as it is
// under the lock of Git, not on the file of the check before.
func (d *dirGuard) fixConfig(name string, force bool, alert func(Alert)) error {
	l, err := lockConfig(d.root, name, force)
	if err != nil {
		return err
	}
	defer l.close()
	c, ok := readConfig(d.root, name)
	if !ok {
		return errConfigAgain
	}
	st := d.configs[name]
	change := st.change(c)
	switch {
	case change == "" && c.link != "", change == changeSymlink && !d.trusted:
		return errConfigAgain
	case change == "" && !c.large:
		if err := d.editConfig(l, name, c, alert); !errors.Is(err, errConfigEdit) {
			return err
		}
		change = changeEdit
	case change == "":
		change = changeEdit
	}
	return d.moveConfig(l, name, c, change, alert)
}

// editConfig removes each dangerous variable that the guard does not accept
// from the file c, and writes the trusted variables of its key again when they
// are gone. It keeps a copy of what it removes. The error is errConfigEdit when
// the file has a form that the guard cannot edit.
func (d *dirGuard) editConfig(l *configLock, name string, c configRead, alert func(Alert)) error {
	st := d.configs[name]
	bad := map[string][]cfgEntry{}
	var keys []string
	drop := func(e cfgEntry) bool { return isDangerous(e) && !d.accepts(name, e) }
	have := parseGitConfig(c.data)
	for _, e := range have {
		if drop(e) {
			if bad[e.key] == nil {
				keys = append(keys, e.key)
			}
			bad[e.key] = append(bad[e.key], e)
		}
	}
	if len(keys) == 0 {
		// The guard of another sandbox was first.
		return errConfigAgain
	}
	var add []cfgEntry
	restored := map[string]bool{}
	for _, e := range st.trusted {
		if bad[e.key] != nil && !slices.Contains(have, e) && !slices.Contains(add, e) {
			add = append(add, e)
			restored[e.key] = true
		}
	}
	data, err := editGitConfig(c.data, drop, add)
	if err != nil {
		return err
	}
	// The new file is complete before the copies, so that only the rename can
	// fail after them.
	if err := l.write(data, c.fi.Mode().Perm(), c.fi); err != nil {
		return err
	}
	var taken []*TakenFile
	var rest []cfgEntry // the values with no copy in the store
	for i, k := range keys {
		t := configTaken(d.path, name, k, bad[k])
		if uid, _, ok := fileOwner(c.fi); ok {
			t.UID = uid
		}
		if t.Action = actionRemoved; restored[k] {
			t.Action = actionRestored
		}
		kept := i < maxAlertsPerCheck && d.keep != nil && d.keep(t) == nil
		t.Content = nil
		if !kept {
			t.InGitDir = true
			rest = append(rest, bad[k]...)
		}
		if i < maxAlertsPerCheck {
			taken = append(taken, t)
		}
	}
	aside := ""
	if len(rest) > 0 {
		aside = asideName(name)
		if err := writeNew(d.root, aside, writeGitConfig(rest), 0o600); err != nil {
			return err
		}
		aside = filepath.Join(d.path, aside)
	}
	if err := l.commit(); err != nil {
		if aside != "" {
			_ = d.root.Remove(filepath.Base(aside))
		}
		return err
	}
	st.note(configRead{data: data, sum: sha256.Sum256(data)})
	if d.trusted {
		st.noteGood(configRead{fi: c.fi, data: data})
	}
	for _, t := range taken {
		if t.InGitDir {
			t.Copy = aside
		}
		alert(d.configTakenAlert(t))
	}
	if n := len(keys) - len(taken); n > 0 {
		alert(Alert{
			Kind: events.AlertGitConfig,
			Message: fmt.Sprintf("Sandpit also removed the values of %d more keys that can run commands from the Git config %s. They are now in %s, where Git does not use them.",
				n, filepath.Join(d.path, name), aside),
			Details: map[string]string{"git_dir": d.path, "file": name, "action": actionRemoved, "moved_to": aside},
		})
	}
	return nil
}

// moveConfig renames the config file c, so that Git does not use it, and
// writes the last good file again.
func (d *dirGuard) moveConfig(l *configLock, name string, c configRead, change string, alert func(Alert)) error {
	st := d.configs[name]
	g := st.good
	if g != nil && g.link == "" {
		fi, mode := g.fi, fs.FileMode(0o644)
		if fi == nil && c.link == "" {
			fi = c.fi
		}
		if fi != nil {
			mode = fi.Mode().Perm()
		}
		if err := l.write(g.data, mode, fi); err != nil {
			return err
		}
	}
	aside := asideName(name)
	if err := d.root.Rename(name, aside); err != nil {
		return err
	}
	var err error
	switch {
	case g == nil:
	case g.link != "":
		err = d.root.Symlink(g.link, name)
	default:
		err = l.commit()
	}
	if err != nil {
		// Put the file back: the next check tries again.
		_ = d.root.Rename(aside, name)
		return err
	}
	*st = configState{trusted: st.trusted, good: g}
	if g != nil {
		if st.symlink = g.link; g.link == "" {
			st.note(configRead{data: g.data, sum: sha256.Sum256(g.data)})
		}
	}
	alert(d.configMovedAlert(name, change, filepath.Join(d.path, aside), g != nil))
	return nil
}

// configMovedAlert is the alert for a config file that the guard moved to
// aside. restored tells that the last good file is in its place.
func (d *dirGuard) configMovedAlert(name, change, aside string, restored bool) Alert {
	file := filepath.Join(d.path, name)
	msg := ""
	switch change {
	case changeSymlink:
		msg = fmt.Sprintf("The Git config %s became a symbolic link, so that Git reads another file.", file)
	case changeLarge:
		msg = fmt.Sprintf("The Git config %s became larger than %d MiB, so Sandpit cannot check it.", file, maxConfigFile>>20)
	default:
		msg = fmt.Sprintf("The Git config %s got a value that can run commands on the host, in a form that Sandpit cannot edit.", file)
	}
	msg += fmt.Sprintf(" Sandpit moved the file to %s, where Git does not use it", aside)
	if restored {
		msg += ", and wrote the content of the last check again. Examine the moved file before you copy a value from it."
	} else {
		msg += ". Git now uses its defaults for this repository. Examine the moved file before you put it back."
	}
	return Alert{
		Kind:    events.AlertGitConfig,
		Message: msg,
		Details: map[string]string{"git_dir": d.path, "file": name, "change": change, "action": "moved", "moved_to": aside},
	}
}

// ownWorktree tells if e is the core.worktree that Git gives a submodule:
// a path in a folder that the sandbox can write. Git sets it for each
// submodule, so it gives no alert.
func (d *dirGuard) ownWorktree(e cfgEntry) bool {
	if !d.submodule || e.key != "core.worktree" || e.value == "" {
		return false
	}
	p := e.value
	if !filepath.IsAbs(p) {
		p = filepath.Join(d.path, p)
	}
	p = filepath.Clean(p)
	for _, r := range d.roots {
		if _, ok := relIn(r, p); ok {
			return true
		}
	}
	return false
}

// accepts tells if the guard leaves the dangerous variable e of the config
// file name as it is: a value of the snapshot, also of the other config file
// (git sparse-checkout moves values between them), a value that only selects a
// common program, or the work tree of a submodule.
func (d *dirGuard) accepts(name string, e cfgEntry) bool {
	for _, st := range d.configs {
		if slices.Contains(st.trusted, e) {
			return true
		}
	}
	return isHarmless(e) || d.ownWorktree(e)
}

// readConfig reads a config file in the Git directory. It reads only inside
// the root.
func readConfig(root *os.Root, name string) (c configRead, ok bool) {
	fi, err := root.Lstat(name)
	if err != nil {
		return c, false
	}
	c.fi = fi
	if fi.Mode()&fs.ModeSymlink != 0 {
		if c.link, _ = root.Readlink(name); c.link == "" {
			c.link = "?"
		}
	} else if !fi.Mode().IsRegular() {
		return c, false
	}
	// A link out of the Git directory cannot be read. Report the link.
	c.sum, ok = sha256.Sum256(nil), c.link != ""
	// A FIFO in the place of the file, or behind a link, must not stop the
	// guard.
	f, err := OpenRootFile(root, name)
	if err != nil {
		return c, ok
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return c, ok
	}
	data, err := io.ReadAll(io.LimitReader(f, maxConfigFile+1))
	if err != nil {
		return c, ok
	}
	if len(data) > maxConfigFile {
		data, c.large = data[:maxConfigFile], true
	}
	c.data, c.sum = data, sha256.Sum256(data)
	return c, true
}

// ConfigFile is a config file of a Git directory.
type ConfigFile struct {
	// Data is the content, or the first bytes of a Large file. When the file
	// is a symbolic link, it is the content of a target in the Git directory.
	Data []byte
	// SHA256 is the hash of Data. For a symbolic link, it is the hash of
	// "symlink", a NUL character, and Link.
	SHA256 string
	// Link is the target when the file is a symbolic link.
	Link string
	// Large tells that the file is too large for the guard.
	Large bool
}

// ReadConfigFile reads the config file name of the Git directory that is open
// as root. ok is false when there is no file, or when it is not a file that
// Git can read.
func ReadConfigFile(root *os.Root, name string) (c ConfigFile, ok bool) {
	r, ok := readConfig(root, name)
	if !ok {
		return c, false
	}
	c = ConfigFile{Data: r.data, SHA256: hex.EncodeToString(r.sum[:]), Link: r.link, Large: r.large}
	if c.Link != "" {
		c.SHA256 = hashText([]byte("symlink\x00" + c.Link))
	}
	return c, true
}

// OpenRootFile opens the file name in root to read. It does not wait when the
// file is a FIFO.
func OpenRootFile(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|noBlock, 0)
}

// configTaken makes the TakenFile of the values es of a config key.
func configTaken(gitDir, name, key string, es []cfgEntry) *TakenFile {
	c := writeGitConfig(es)
	return &TakenFile{GitDir: gitDir, File: name, Key: key, Mode: 0o600, Content: c, Size: int64(len(c)), SHA256: hashText(c), UID: -1}
}

// configLock is the lock file of a config file, as Git makes it, so that no
// Git process writes the config file at the same time. It gets the new content
// (write), and then the name of the config file (commit).
type configLock struct {
	root *os.Root
	f    *os.File
	// file is the config file, and name the lock file.
	file, name string
	done       bool
}

// lockConfig makes the lock file of a config file. When Git holds the lock, it
// returns errConfigLocked. With force, it uses another name and does not wait
// for Git.
func lockConfig(root *os.Root, file string, force bool) (*configLock, error) {
	name := file + ".lock"
	if force {
		name = asideName(file)
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil, errConfigLocked
	}
	if err != nil {
		return nil, err
	}
	return &configLock{root: root, f: f, file: file, name: name}, nil
}

// write writes the new content. fi is the Lstat of the old file, or nil: the
// new file gets its owner.
func (l *configLock) write(data []byte, mode fs.FileMode, fi fs.FileInfo) error {
	if _, err := l.f.Write(data); err != nil {
		return err
	}
	if err := l.f.Close(); err != nil {
		return err
	}
	if fi != nil {
		if uid, gid, ok := fileOwner(fi); ok {
			_ = l.root.Lchown(l.name, uid, gid)
		}
	}
	return l.root.Chmod(l.name, mode)
}

// commit renames the lock file to the config file, after write.
func (l *configLock) commit() error {
	err := l.root.Rename(l.name, l.file)
	l.done = err == nil
	return err
}

// close removes the lock file when there was no commit.
func (l *configLock) close() {
	l.f.Close()
	if !l.done {
		_ = l.root.Remove(l.name)
	}
}

// writeNew writes a new file. On an error, no file stays.
func writeNew(root *os.Root, name string, data []byte, mode fs.FileMode) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = root.Remove(name)
	}
	return err
}
