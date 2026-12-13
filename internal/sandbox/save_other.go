//go:build !unix

package sandbox

import "errors"

// diskFree is not available on this system. A template save then does not
// check the free disk space before the export.
func diskFree(string) (int64, error) {
	return 0, errors.New("the free disk space is not known on this system")
}
