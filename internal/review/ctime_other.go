//go:build !linux && !darwin

package review

import (
	"io/fs"
	"time"
)

// changeTime gives the time of the last change of a host entry. Windows
// gives no change time (ctime) in fs.FileInfo, so the conflict check uses
// the modification time there.
func changeTime(fi fs.FileInfo) time.Time {
	return fi.ModTime()
}
