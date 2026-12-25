//go:build !unix && !windows

package diskspace

import "errors"

// Free is not available on this system. The callers then work without a
// check of the free disk space.
func Free(string) (int64, error) {
	return 0, errors.New("the free disk space is not known on this system")
}
