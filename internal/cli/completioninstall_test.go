package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// completionRun runs only the completion step of setup.
func (s *setupHost) completionRun(code int, args ...string) {
	s.t.Helper()
	s.mustRun(code, append([]string{"setup", "--no-input", "--skip", "host,linger,preset,credentials,agent,template,test"}, args...)...)
}

func testWrite(t *testing.T, file, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func testRead(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestCompletionZsh adds the lines to .zshrc one time, and keeps the text
// and the link of the user.
func TestCompletionZsh(t *testing.T) {
	s := newSetupHost(t)
	s.env["SHELL"] = "/usr/bin/zsh"
	dotfiles := filepath.Join(t.TempDir(), "zshrc")
	testWrite(t, dotfiles, "alias ll='ls -l'")
	rc := filepath.Join(s.env["HOME"], ".zshrc")
	if err := os.Symlink(dotfiles, rc); err != nil {
		t.Fatal(err)
	}

	s.completionRun(0)
	s.has("skip  completion: off. To turn it on: sandpit setup --completion")
	if got := testRead(t, rc); got != "alias ll='ls -l'" {
		t.Errorf("setup changed .zshrc without a yes: %q", got)
	}

	s.completionRun(0, "--completion")
	s.has("ok    completion: on in zsh, in each new terminal (" + rc + ")")
	want := "alias ll='ls -l'" + zshLines
	if got := testRead(t, dotfiles); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if st, err := os.Lstat(rc); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Errorf(".zshrc is no link now: %v", err)
	}

	s.completionRun(0, "--completion")
	s.has("ok    completion: on in zsh\n")
	if got := testRead(t, dotfiles); got != want {
		t.Errorf("the second run changed the file: %q", got)
	}

	// The user has the line of the documentation already.
	testWrite(t, dotfiles, "source <(sandpit completion zsh)\n")
	s.completionRun(0, "--completion")
	if got := testRead(t, dotfiles); got != "source <(sandpit completion zsh)\n" {
		t.Errorf("setup added the completion again: %q", got)
	}

	// ZDOTDIR selects another folder.
	s.env["ZDOTDIR"] = t.TempDir()
	s.completionRun(0, "--completion")
	if got := testRead(t, filepath.Join(s.env["ZDOTDIR"], ".zshrc")); got != zshLines {
		t.Errorf("got %q", got)
	}
}

// TestCompletionFile writes the file of bash and fish, and updates the file
// of an older version without a question.
func TestCompletionFile(t *testing.T) {
	for shell, tc := range map[string]struct{ variable, file, text string }{
		"bash": {"XDG_DATA_HOME", "bash-completion/completions/sandpit", "__start_sandpit"},
		"fish": {"XDG_CONFIG_HOME", "fish/completions/sandpit.fish", "complete -c sandpit"},
	} {
		t.Run(shell, func(t *testing.T) {
			s := newSetupHost(t)
			s.env["SHELL"], s.env[tc.variable] = "/bin/"+shell, t.TempDir()
			file := filepath.Join(s.env[tc.variable], tc.file)

			s.completionRun(0)
			s.has("skip  completion: off")
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Errorf("setup wrote the file without a yes: %v", err)
			}

			s.completionRun(0, "--completion")
			s.has("ok    completion: on in " + shell + ", in each new terminal (" + file + ")")
			text := testRead(t, file)
			if !strings.Contains(text, tc.text) {
				t.Errorf("no %q in the file", tc.text)
			}

			testWrite(t, file, "# an old version\n")
			s.completionRun(0)
			s.has("ok    completion: on in " + shell + ", in each new terminal")
			if testRead(t, file) != text {
				t.Error("setup did not update the old file")
			}
			s.completionRun(0)
			s.has("ok    completion: on in " + shell + "\n")
		})
	}
}

// TestCompletionPackage writes no file when a package has the completion.
func TestCompletionPackage(t *testing.T) {
	s := newSetupHost(t)
	s.host.stats["/usr/share/bash-completion/completions/sandpit"] = true
	s.completionRun(0, "--completion")
	s.has("ok    completion: on in bash\n")
	if _, err := os.Stat(filepath.Join(s.env["HOME"], ".local/share/bash-completion/completions/sandpit")); !os.IsNotExist(err) {
		t.Errorf("setup wrote a second file: %v", err)
	}
}

// TestCompletionProblems checks a shell without completion, and a file that
// setup cannot read or write.
func TestCompletionProblems(t *testing.T) {
	s := newSetupHost(t)
	s.env["SHELL"] = "/bin/ksh"
	s.completionRun(0)
	s.hasNot("completion:")
	s.completionRun(0, "--completion")
	s.has("skip  completion: setup knows the completion of bash, zsh and fish only")

	// A folder in the place of the file.
	s.env["SHELL"] = "/bin/zsh"
	rc := filepath.Join(s.env["HOME"], ".zshrc")
	if err := os.Mkdir(rc, 0o755); err != nil {
		t.Fatal(err)
	}
	s.completionRun(1, "--completion")
	s.has("fail  completion: cannot read "+rc, "setup is not complete: 1 step failed")

	// A file in the place of the folder.
	s.env["SHELL"], s.env["XDG_CONFIG_HOME"] = "/usr/bin/fish", filepath.Join(t.TempDir(), "config")
	testWrite(t, s.env["XDG_CONFIG_HOME"], "")
	s.completionRun(1, "--completion")
	s.has("fail  completion: cannot ", s.env["XDG_CONFIG_HOME"])
}
