package atomicfile

import (
	"errors"

	"golang.org/x/sys/windows"
)

// fileInUse tells if a rename failed because a program has the target open.
// Windows gives one of these errors for that.
func fileInUse(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
