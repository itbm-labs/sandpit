//go:build darwin

package review

import (
	"io/fs"
	"syscall"
	"time"
)

// changeTime gives the change time (ctime) of a host entry. The conflict
// check compares it with ReviewEntry.Since.
func changeTime(fi fs.FileInfo) time.Time {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return time.Unix(int64(st.Ctimespec.Sec), int64(st.Ctimespec.Nsec))
	}
	return fi.ModTime()
}
