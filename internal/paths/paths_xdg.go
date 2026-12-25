//go:build !windows

package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
)

// defaultPaths returns the XDG folders of the user. getenv reads the
// variables.
func defaultPaths(getenv func(string) string) (Paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Paths{}, fmt.Errorf("find home folder: %w", err)
	}
	p := Paths{
		ConfigDir:  pick(getenv, "SANDPIT_CONFIG_DIR", "XDG_CONFIG_HOME", filepath.Join(home, ".config")),
		DataDir:    pick(getenv, "SANDPIT_DATA_DIR", "XDG_DATA_HOME", filepath.Join(home, ".local", "share")),
		StateDir:   pick(getenv, "SANDPIT_STATE_DIR", "XDG_STATE_HOME", filepath.Join(home, ".local", "state")),
		RuntimeDir: getenv("SANDPIT_RUNTIME_DIR"),
	}
	if p.RuntimeDir == "" {
		if x := getenv("XDG_RUNTIME_DIR"); x != "" {
			p.RuntimeDir = filepath.Join(x, "sandpit")
		} else if d := loginRuntimeDir(); d != "" {
			// Some SSH and su sessions do not set XDG_RUNTIME_DIR. The
			// folder that systemd-logind makes for the user is the one
			// that the systemd user service of the daemon uses.
			p.RuntimeDir = filepath.Join(d, "sandpit")
		} else if d := macRuntimeDir(home); isMac && d != "" {
			p.RuntimeDir, p.Earlier = d, tempRuntimeDirs()
		} else {
			p.RuntimeDir = tempRuntimeDirs()[0]
		}
	}
	return p, nil
}

// isMac tells that macRuntimeDir is the default. Tests change it.
var isMac = runtime.GOOS == "darwin"

// tempRuntimeDirs returns the runtime folders in the temporary folder: in
// $TMPDIR, and in /tmp, which a login with no TMPDIR uses. They were the
// default on macOS before macRuntimeDir.
func tempRuntimeDirs() []string {
	name := fmt.Sprintf("sandpit-%d", os.Getuid())
	dirs := []string{filepath.Join(os.TempDir(), name)}
	if d := filepath.Join("/tmp", name); d != dirs[0] {
		dirs = append(dirs, d)
	}
	return dirs
}

// userRuntimeBase is the folder of the per-user runtime folders of
// systemd-logind. Tests change it.
var userRuntimeBase = "/run/user"

// loginRuntimeDir returns /run/user/<uid> when it is a folder of this user
// that no other user can write to, else "".
func loginRuntimeDir() string {
	d := filepath.Join(userRuntimeBase, strconv.Itoa(os.Getuid()))
	fi, err := os.Lstat(d)
	if err != nil || checkPrivateDir(d, fi) != nil {
		return ""
	}
	return d
}

// macRuntimeDir returns the default runtime folder on macOS for the home
// folder home: <home>/.sandpit/run. macOS has no folder as /run/user, and
// it removes files from the temporary folder that no program opened for
// three days. A sandbox can run longer than that. macRuntimeDir returns ""
// when the sockets of a sandbox in the folder would be longer than a Unix
// socket path can be on macOS.
func macRuntimeDir(home string) string {
	d := filepath.Join(home, ".sandpit", "run")
	if len(d)+sandboxSocketRoom > maxSocketPath("darwin") {
		return ""
	}
	return d
}

// runtimeDirHint tells how to choose another runtime folder.
func runtimeDirHint() string {
	return "set XDG_RUNTIME_DIR or SANDPIT_RUNTIME_DIR to a folder that only you can write to (the daemon of a systemd user service uses /run/user/" +
		strconv.Itoa(os.Getuid()) + "/sandpit)."
}

// checkPrivateDir checks the file info of a runtime folder, from Lstat.
func checkPrivateDir(dir string, fi os.FileInfo) error {
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return &UnsafeDirError{Dir: dir, Reason: "is a symbolic link"}
	case !fi.IsDir():
		return &UnsafeDirError{Dir: dir, Reason: "is not a folder"}
	}
	if uid, ok := ownerOf(fi); ok && uid != os.Getuid() {
		// Another user can make /tmp/sandpit-0 before root. That folder is
		// not the folder of a daemon, and root must not run as its owner.
		sudo := os.Getuid() == 0 && filepath.Base(dir) != filepath.Base(tempRuntimeDirs()[0])
		return &UnsafeDirError{Dir: dir, Reason: fmt.Sprintf("belongs to another user (uid %d)", uid), sudo: sudo}
	}
	if othersCanWrite(fi) {
		return &UnsafeDirError{Dir: dir, Reason: fmt.Sprintf("can be changed by other users (mode %04o)", fi.Mode().Perm())}
	}
	return nil
}

func pick(getenv func(string) string, override, xdg, fallback string) string {
	if v := getenv(override); v != "" {
		return v
	}
	if v := getenv(xdg); v != "" {
		return filepath.Join(v, "sandpit")
	}
	return filepath.Join(fallback, "sandpit")
}

// makeDir makes the folder d and its parents with mode 0700.
func makeDir(d string) error { return os.MkdirAll(d, 0o700) }

// ensureRuntimeDir makes the runtime folder rt, checks it and sets mode
// 0700.
func ensureRuntimeDir(rt string) error {
	if err := os.MkdirAll(filepath.Dir(rt), 0o700); err != nil {
		return fmt.Errorf("make folder %s: %w", filepath.Dir(rt), err)
	}
	// Mkdir, not MkdirAll: MkdirAll follows a symbolic link.
	if err := os.Mkdir(rt, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("make folder %s: %w", rt, err)
	}
	fi, err := os.Lstat(rt)
	if err != nil {
		return err
	}
	if err := checkPrivateDir(rt, fi); err != nil {
		return fmt.Errorf("%w; remove it, or set SANDPIT_RUNTIME_DIR to a folder that only you can write to", err)
	}
	// The folder is ours, and no other user can change what is in it. (In
	// /tmp, the sticky bit keeps other users from moving it away.)
	return os.Chmod(rt, 0o700)
}

// socketPath is the API socket in the runtime folder.
func socketPath(runtimeDir string) string { return filepath.Join(runtimeDir, "sandpitd.sock") }

// remoteSocketPath is the remote socket in the runtime folder.
func remoteSocketPath(runtimeDir string) string {
	return filepath.Join(runtimeDir, "sandpitd-remote.sock")
}

// programDataDir returns "": only Windows has a ProgramData folder.
func programDataDir() string { return "" }
