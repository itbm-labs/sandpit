//go:build unix

package agentconfig

import "syscall"

// openNoBlock makes the open of a named pipe return at once.
const openNoBlock = syscall.O_NONBLOCK
