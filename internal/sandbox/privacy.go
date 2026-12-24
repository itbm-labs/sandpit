package sandbox

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// openSource opens a mount source. A test replaces it.
var openSource = os.Open

// checkPrivacy refuses a mount source that the privacy protection of macOS
// hides from Sandpit (TCC: Documents, Desktop, Downloads, iCloud Drive and
// external disks). The guest would only see "operation not permitted" for
// each file. The read makes macOS ask the user, and it waits for the answer.
//
// macOS gives EPERM in this case. A folder with a mode that does not let the
// user read gives EACCES, and the guest root can still have a use for it, so
// this function lets it through.
func checkPrivacy(source string) *Error {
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
		"In System Settings > Privacy & Security > Files and Folders, let sandpitd use the folder. Or move the project to a folder that macOS does not protect, for example ~/Projects.",
		"macOS does not let Sandpit read %s", source)
}
