// Package compat32 makes system calls through the i386 compat ABI (int
// 0x80) from a 64-bit amd64 process. Only the jail tests of package vmm use
// it, to check that the seccomp filter of the helper refuses them. On other
// architectures the package is empty.
package compat32
