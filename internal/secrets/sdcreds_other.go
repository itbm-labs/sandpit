//go:build !unix

package secrets

import "os/exec"

func setNoTTY(*exec.Cmd) {}
