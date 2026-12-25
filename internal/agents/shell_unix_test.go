//go:build unix

package agents

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestShellCommandArgs checks that the shell gets the agent arguments, as in
// "sandpit run shell -- -c COMMAND", with Bash and in a template that has
// only sh.
func TestShellCommandArgs(t *testing.T) {
	for _, shells := range [][]string{{"sh", "bash"}, {"sh"}} {
		bin := t.TempDir()
		for _, name := range shells {
			path, err := exec.LookPath(name)
			if err != nil {
				t.Skipf("no %s in PATH", name)
			}
			if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
				t.Fatal(err)
			}
		}
		c := append(ShellCommand(), "-c", `echo "$1 $2"; exit 3`, "x", "a b", "c")
		cmd := exec.Command(c[0], c[1:]...)
		cmd.Env = []string{"PATH=" + bin, "HOME=" + t.TempDir()}
		out, err := cmd.Output()
		if code := cmd.ProcessState.ExitCode(); string(out) != "a b c\n" || code != 3 {
			t.Errorf("%v: output %q, exit code %d (%v), want %q and 3", shells, out, code, err, "a b c\n")
		}
	}
}
