package update

import (
	"os"
	"path/filepath"
	"strings"
)

// Notes of Installable for the front end.
const (
	noteWindows = "The Windows installer puts the app in a folder for all users, so the app cannot replace its own files. Download the new installer from the releases page."
	noteRoot    = "The app runs as root, so it does not replace its own files. Install the new version in the same way that you installed this one."
	noteManaged = "The app cannot replace its own files, because you cannot write them. If a package manager installed the app, update it with the package manager. Otherwise, install the new version in the same way that you installed this one."
	noteMissing = "The app cannot find its own program file."
)

// Installable tells if the app can replace its own files, and why not.
// goos is runtime.GOOS and exe is the program file of the app
// (os.Executable).
//
// The app replaces its files only when the user can write them: the
// files of the app are owned by the user, and the user can write the
// folder that holds them. On macOS, the files are the app bundle
// (Sandpit.app). Elsewhere, they are the program file. A .deb or .rpm
// package installs files that root owns, so the app only shows that an
// update exists. On Windows, the installer is per machine, so the app
// never replaces its files. An app that runs as root never replaces its
// files.
func Installable(goos, exe string) (bool, string) {
	if goos == "windows" {
		return false, noteWindows
	}
	if exe == "" {
		return false, noteMissing
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return userWritable(target(goos, exe))
}

// target returns the files that an update replaces: the app bundle that
// holds exe on macOS, else exe. The Wails updater uses the same rule.
func target(goos, exe string) string {
	if goos != "darwin" {
		return exe
	}
	parts := strings.Split(filepath.Clean(exe), string(os.PathSeparator))
	for i, p := range parts {
		if strings.HasSuffix(p, ".app") && i > 0 {
			return string(os.PathSeparator) + filepath.Join(parts[1:i+1]...)
		}
	}
	return exe
}
