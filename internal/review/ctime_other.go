//go:build !linux && !darwin

package review

import (
	"io/fs"
	"time"
)

// hostChangeTime tells that changeTime is the change time of the host entry.
const hostChangeTime = false

// changeTime gives the time of the last change of a host entry. Windows
// gives no change time (ctime) in fs.FileInfo, so the conflict check uses
// the modification time there.
func changeTime(fi fs.FileInfo) time.Time {
	return fi.ModTime()
}
