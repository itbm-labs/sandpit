package paths

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/winsec"
)

// defaultPaths returns the folders of the user in %LOCALAPPDATA%\sandpit.
// The XDG variables do not apply on Windows. When the four SANDPIT_*_DIR
// variables are set, the local application data folder is not necessary.
// getenv reads the variables.
func defaultPaths(getenv func(string) string) (Paths, error) {
	p := Paths{
		ConfigDir:  getenv("SANDPIT_CONFIG_DIR"),
		DataDir:    getenv("SANDPIT_DATA_DIR"),
		StateDir:   getenv("SANDPIT_STATE_DIR"),
		RuntimeDir: getenv("SANDPIT_RUNTIME_DIR"),
	}
	if p.ConfigDir != "" && p.DataDir != "" && p.StateDir != "" && p.RuntimeDir != "" {
		return p, nil
	}
	local, err := localAppData()
	if err != nil {
		return Paths{}, err
	}
	base := filepath.Join(local, "sandpit")
	p.ConfigDir = cmp.Or(p.ConfigDir, filepath.Join(base, "config"))
	p.DataDir = cmp.Or(p.DataDir, filepath.Join(base, "data"))
	p.StateDir = cmp.Or(p.StateDir, filepath.Join(base, "state"))
	p.RuntimeDir = cmp.Or(p.RuntimeDir, windowsRuntimeDir(local))
	return p, nil
}

// localAppData returns the local application data folder of the user
// (FOLDERID_LocalAppData), else the variable LOCALAPPDATA.
func localAppData() (string, error) {
	if d, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, windows.KF_FLAG_DEFAULT); err == nil && filepath.IsAbs(d) {
		return d, nil
	}
	if d := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(d) {
		return d, nil
	}
	return "", errors.New("find the local application data folder (%LOCALAPPDATA%): it is not set; set SANDPIT_CONFIG_DIR, SANDPIT_DATA_DIR, SANDPIT_STATE_DIR and SANDPIT_RUNTIME_DIR")
}

// runtimeDirHint tells how to choose another runtime folder.
func runtimeDirHint() string {
	return `set SANDPIT_RUNTIME_DIR to a folder that only you can write to (the default is %LOCALAPPDATA%\sandpit\run).`
}

// checkPrivateDir checks a runtime folder: it is a folder and not a
// symbolic link or junction, the user of this process or the group
// Administrators owns it, and the access list lets no other account change
// what is in it (winsec.Security.PrivateDirProblem gives the rule and its
// reasons). LocalSystem and the Administrators group may: they can change
// each folder anyway. fi is from Lstat. The owner and the access list come
// from a handle of the folder itself, which does not follow a link.
func checkPrivateDir(dir string, fi os.FileInfo) error {
	if fi.Mode()&os.ModeSymlink != 0 || reparsePoint(fi) {
		return &UnsafeDirError{Dir: dir, Reason: "is a symbolic link or a junction"}
	}
	if !fi.IsDir() {
		return &UnsafeDirError{Dir: dir, Reason: "is not a folder"}
	}
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		return fmt.Errorf("check the runtime folder %s: %w", dir, err)
	}
	s, err := winsec.FileSecurity(dir)
	if err != nil {
		return fmt.Errorf("check the runtime folder %s: %w", dir, err)
	}
	if p := s.PrivateDirProblem(sid); p != "" {
		return &UnsafeDirError{Dir: dir, Reason: p}
	}
	return nil
}

// reparsePoint tells if the file info is of a reparse point, for example a
// junction. Lstat does not give ModeSymlink for each kind.
func reparsePoint(fi os.FileInfo) bool {
	d, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	return ok && d.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// makeDir makes the folder d and its parents. Each new folder has the user
// of this process as its owner and an owner-only access list from the
// start (winsec.MakeDir), also in a process with administrator rights. A
// folder that exists keeps its owner and its access list: the user can
// choose it, for example for a data folder that SANDPIT_DATA_DIR names.
func makeDir(d string) error {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		return err
	}
	return makeDirs(filepath.Clean(d), sid)
}

// makeDirs is makeDir for the clean path d and the user SID sid.
func makeDirs(d, sid string) error {
	fi, err := os.Stat(d)
	if err == nil {
		if !fi.IsDir() {
			return &os.PathError{Op: "mkdir", Path: d, Err: syscall.ENOTDIR}
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if parent := filepath.Dir(d); parent != d {
		if err := makeDirs(parent, sid); err != nil {
			return err
		}
	}
	err = winsec.MakeDir(d, sid)
	if errors.Is(err, os.ErrExist) {
		// Another process made it at the same time.
		if fi, serr := os.Stat(d); serr == nil && fi.IsDir() {
			return nil
		}
	}
	return err
}

// ensureRuntimeDir makes the runtime folder rt with the owner-only access
// list of winsec.MakeDir. It checks a folder that exists, and then gives it
// the same owner and access list.
func ensureRuntimeDir(rt string) error {
	if err := makeDir(filepath.Dir(rt)); err != nil {
		return fmt.Errorf("make folder %s: %w", filepath.Dir(rt), err)
	}
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		return err
	}
	// Not makeDir: it accepts a link to a folder at rt.
	if err := winsec.MakeDir(rt, sid); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("make folder %s: %w", rt, err)
	}
	fi, err := os.Lstat(rt)
	if err != nil {
		return err
	}
	if err := checkPrivateDir(rt, fi); err != nil {
		return fmt.Errorf("%w; remove it, or set SANDPIT_RUNTIME_DIR to a folder that only you can write to", err)
	}
	// No other user can change what is in the folder. Remove the entries
	// that it took from its parent, and make the user its owner when the
	// owner is the Administrators group.
	if err := winsec.ProtectDir(rt, sid); err != nil {
		return fmt.Errorf("protect folder %s: %w", rt, err)
	}
	return nil
}

// socketPath is the named pipe of the daemon API (PipeName) for the user
// of this process. When the SID of the user cannot be read, which does not
// happen for a normal process, the name has "unknown" in place of the
// SID; the daemon cannot make an access list for the pipe then, so no
// daemon listens on that name.
func socketPath(runtimeDir string) string {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		sid = "unknown"
	}
	return PipeName(sid, runtimeDir)
}

// remoteSocketPath is the named pipe of the remote socket
// (RemotePipeName) for the user of this process. As in socketPath, the
// name has "unknown" in place of a SID that cannot be read.
func remoteSocketPath(runtimeDir string) string {
	sid, err := winsec.CurrentUserSID()
	if err != nil {
		sid = "unknown"
	}
	return RemotePipeName(sid, runtimeDir)
}

// programDataDir returns the ProgramData folder of the computer
// (FOLDERID_ProgramData), or "" when it cannot be read. It does not read
// the variable ProgramData: each user can change a variable of the
// daemon, but not the folder of the computer.
func programDataDir() string {
	d, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DEFAULT)
	if err != nil || !filepath.IsAbs(d) {
		return ""
	}
	return d
}
