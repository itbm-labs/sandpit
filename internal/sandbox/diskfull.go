package sandbox

import "github.com/itbm-labs/sandpit/internal/diskspace"

// isDiskFull tells if err is the error of a disk with no free space on the
// host.
func isDiskFull(err error) bool { return diskspace.IsFull(hostOS, err) }
