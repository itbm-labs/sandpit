//go:build !unix

package credhelper

import "os/exec"

// setProcess makes a cancel of the call stop the helper. On this system,
// a program that the helper starts can keep running.
func setProcess(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
}
