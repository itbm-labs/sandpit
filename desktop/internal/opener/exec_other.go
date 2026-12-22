//go:build !unix

package opener

import "os/exec"

// detach does nothing on this system.
func detach(*exec.Cmd) {}
