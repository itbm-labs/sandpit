//go:build !unix && !windows

package mirror

import "errors"

// diskFree is not available on this system. The mirror then keeps
// downloads without a check of the free disk space.
func diskFree(string) (int64, error) {
	return 0, errors.New("the free disk space is not known on this system")
}
