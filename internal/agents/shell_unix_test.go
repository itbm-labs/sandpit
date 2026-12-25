//go:build unix

package agents

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestShellCommandLogin checks that the login shell of the user starts when
// it is Zsh or fish and the image has it.
func TestShellCommandLogin(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"zsh", "fish", "odd", "bash"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\necho "+name+" \"$@\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for shell, want := range map[string]string{
		filepath.Join(bin, "zsh"):       "zsh -l -c x",
		filepath.Join(bin, "fish"):      "fish -l -c x",
		filepath.Join(bin, "odd"):       "bash -l -c x",
		filepath.Join(bin, "none/fish"): "bash -l -c x",
		"":                              "bash -l -c x",
	} {
		c := append(ShellCommand(), "-c", "x")
		cmd := exec.Command(c[0], c[1:]...)
		cmd.Env = []string{"PATH=" + bin, "SHELL=" + shell}
		if out, err := cmd.Output(); err != nil || string(out) != want+"\n" {
			t.Errorf("SHELL=%s: %q, %v, want %q", shell, out, err, want)
		}
	}
}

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
