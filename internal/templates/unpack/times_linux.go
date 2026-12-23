package unpack

import "golang.org/x/sys/unix"

// utimeOmit tells utimensat not to change a time.
const utimeOmit = unix.UTIME_OMIT
