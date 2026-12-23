package unpack

// utimeOmit tells utimensat not to change a time (UTIME_OMIT in sys/stat.h).
// The package unix does not have it for macOS.
const utimeOmit = -2
