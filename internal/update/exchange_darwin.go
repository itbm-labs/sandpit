package update

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// renameExchange exchanges two folders in one step. The error is
// errors.ErrUnsupported when the file system cannot do it.
func renameExchange(a, b string) error {
	err := unix.RenamexNp(a, b, unix.RENAME_SWAP)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) {
		return fmt.Errorf("exchange %s and %s: %w", a, b, errors.ErrUnsupported)
	}
	if err != nil {
		return &os.LinkError{Op: "exchange", Old: a, New: b, Err: err}
	}
	return nil
}
