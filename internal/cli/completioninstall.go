package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// This file turns on the completion of the commands in the shell of the
// user, for sandpit setup. For bash and fish, it writes the script in the
// folder where the shell looks for it. For zsh, which has no such folder of
// the user, it adds some lines to .zshrc.

// completionPlan is how setup turns on the completion in one shell.
type completionPlan struct {
	shell string
	// installed names the file that has the completion already, or is
	// empty.
	installed string
	// file is the file to write, or to add to.
	file string
	// text is the text of the file, or for zsh the lines to add.
	text []byte
	// add is true when text goes at the end of the file.
	add bool
	// old is true when the file has the completion of another version.
	old bool
}

// The folders of the completion scripts of a package or of Homebrew.
var completionDirs = map[string][]string{
	"bash": {"/usr/share/bash-completion/completions/sandpit", "/usr/local/share/bash-completion/completions/sandpit",
		"/opt/homebrew/etc/bash_completion.d/sandpit", "/usr/local/etc/bash_completion.d/sandpit"},
	"zsh": {"/usr/share/zsh/vendor-completions/_sandpit", "/usr/share/zsh/site-functions/_sandpit", "/usr/local/share/zsh/site-functions/_sandpit",
		"/opt/homebrew/share/zsh/site-functions/_sandpit"},
	"fish": {"/usr/share/fish/vendor_completions.d/sandpit.fish", "/usr/local/share/fish/vendor_completions.d/sandpit.fish",
		"/opt/homebrew/share/fish/vendor_completions.d/sandpit.fish"},
}

// bashCompletion are the scripts that make bash load the files of
// completionPlan: the package bash-completion of a distribution, of NixOS
// and of Homebrew. Without the package, bash does not look for the files.
var bashCompletion = []string{"/usr/share/bash-completion/bash_completion", "/usr/local/share/bash-completion/bash_completion", "/etc/bash_completion",
	"/run/current-system/sw/share/bash-completion/bash_completion", "/home/linuxbrew/.linuxbrew/etc/profile.d/bash_completion.sh",
	"/opt/homebrew/etc/profile.d/bash_completion.sh", "/usr/local/etc/profile.d/bash_completion.sh", "/usr/local/etc/bash_completion"}

// completionNeeds returns the hint for a package that the shell needs for
// the completion and that this computer does not have, or "".
func (a *app) completionNeeds(p completionPlan) string {
	if p.shell != "bash" || slices.ContainsFunc(bashCompletion, func(f string) bool {
		_, err := a.probes.stat(f)
		return err == nil
	}) {
		return ""
	}
	if a.probes.goos == "darwin" {
		return "Run: brew install bash-completion@2. Then do the steps that brew shows, and open a new terminal"
	}
	return a.packageHint(bashCompletionPackages) + ". Then open a new terminal"
}

// zshMark starts the lines that setup adds to .zshrc.
const zshMark = "# Sandpit completion, added by sandpit setup."

// zshLines turn on the completion in zsh. compdef exists only after
// compinit, so the lines run it when no other line did.
const zshLines = "\n" + zshMark + `
if (( $+commands[sandpit] )); then
  (( $+functions[compdef] )) || { autoload -Uz compinit && compinit }
  source <(sandpit completion zsh)
fi
`

// completionFor returns the plan for the shell of the user. It returns
// false when $SHELL is not a shell with completion.
func (a *app) completionFor(root *cobra.Command) (completionPlan, bool, error) {
	shell := filepath.Base(a.d.Getenv("SHELL"))
	home := a.homeDir()
	if home == "" {
		return completionPlan{}, false, nil
	}
	dir := func(variable string, parts ...string) string {
		if d := a.d.Getenv(variable); filepath.IsAbs(d) {
			return d
		}
		return filepath.Join(append([]string{home}, parts...)...)
	}
	p := completionPlan{shell: shell}
	var b bytes.Buffer
	switch shell {
	case "bash":
		if err := root.GenBashCompletionV2(&b, true); err != nil {
			return p, false, err
		}
		p.file = filepath.Join(dir("XDG_DATA_HOME", ".local", "share"), "bash-completion", "completions", "sandpit")
	case "fish":
		if err := root.GenFishCompletion(&b, true); err != nil {
			return p, false, err
		}
		p.file = filepath.Join(dir("XDG_CONFIG_HOME", ".config"), "fish", "completions", "sandpit.fish")
	case "zsh":
		b.WriteString(zshLines)
		p.file, p.add = filepath.Join(dir("ZDOTDIR"), ".zshrc"), true
	default:
		return p, false, nil
	}
	p.text = b.Bytes()
	for _, f := range completionDirs[shell] {
		if _, err := a.probes.stat(f); err == nil {
			p.installed = f
			return p, true, nil
		}
	}
	old, err := os.ReadFile(p.file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return p, true, fmt.Errorf("cannot read %s: %s", p.file, pathErrText(err))
	case p.add && (bytes.Contains(old, []byte(zshMark)) || bytes.Contains(old, []byte("sandpit completion zsh"))):
		p.installed = p.file
	case !p.add && bytes.Equal(old, p.text):
		p.installed = p.file
	case !p.add:
		p.old = true
	}
	return p, true, nil
}

// install writes the completion. It follows a link, because .zshrc is a
// link in many collections of dotfiles.
func (p completionPlan) install() error {
	if err := os.MkdirAll(filepath.Dir(p.file), 0o755); err != nil {
		return fmt.Errorf("cannot make the folder %s: %s", filepath.Dir(p.file), pathErrText(err))
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if p.add {
		flags = os.O_WRONLY | os.O_CREATE | os.O_APPEND
	}
	f, err := os.OpenFile(p.file, flags, 0o644)
	if err != nil {
		return fmt.Errorf("cannot write %s: %s", p.file, pathErrText(err))
	}
	_, err = io.Copy(f, bytes.NewReader(p.text))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("cannot write %s: %s", p.file, pathErrText(err))
	}
	return nil
}

// question asks for the completion, and names the file.
func (p completionPlan) question() string {
	verb := "This writes the file"
	if p.add {
		verb = "This adds some lines to"
	}
	return "Complete the sandpit commands with the Tab key in " + p.shell + "? " + verb + " " + strings.TrimSpace(p.file) + "."
}
