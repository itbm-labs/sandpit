package compat32

// Syscall makes the i386 system call nr with three arguments through int
// 0x80 and returns the result: a negative errno on failure. The kernel uses
// only the low 32 bits of each register, so pointers must be below 4 GiB.
// A kernel with no IA32 emulation kills the process with SIGSEGV.
func Syscall(nr, a1, a2, a3 uintptr) uintptr

// i386 system call numbers.
const (
	SysGetpid     = 20
	SysSocketcall = 102
	SysSocket     = 359
	SysConnect    = 362
)
