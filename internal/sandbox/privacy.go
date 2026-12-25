package sandbox

import (
	"errors"
	"io"
	"os"
	goruntime "runtime"
	"syscall"
)

// privacyProtection tells if the system has the privacy protection of
// checkPrivacy. A test changes it.
var privacyProtection = goruntime.GOOS == "darwin"

// openSource opens a mount source with no wait: the open of a named pipe
// waits for a writer without O_NONBLOCK. A test replaces it.
var openSource = func(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// checkPrivacy refuses a mount source that the privacy protection of macOS
// hides from Sandpit (TCC: Documents, Desktop, Downloads, iCloud Drive and
// external disks). The guest would only see "operation not permitted" for
// each file. The read makes macOS ask the user, and it waits for the answer.
//
// macOS gives EPERM in this case. A folder with a mode that does not let the
// user read gives EACCES, and the guest root can still have a use for it, so
// this function lets it through.
//
// macOS gives the permission to the responsible process. That is sandpitd
// for the launchd agent, Sandpit for the desktop app, and the terminal app
// for a daemon that "sandpit daemon start" started in a terminal.
func checkPrivacy(source string) *Error {
	if !privacyProtection {
		return nil
	}
	f, err := openSource(source)
	if err == nil {
		defer f.Close()
		if fi, serr := f.Stat(); serr == nil && fi.IsDir() {
			if _, err = f.Readdirnames(1); errors.Is(err, io.EOF) {
				err = nil
			}
		}
	}
	if !errors.Is(err, syscall.EPERM) {
		return nil
	}
	return newError(CodeForbidden,
		"In System Settings > Privacy & Security > Files and Folders, let sandpitd, or the app that started it (for example Terminal), use the folder. Or move the project to a folder that macOS does not protect, for example ~/Projects.",
		"macOS does not let Sandpit read %s", source)
}
