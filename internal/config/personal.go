package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/gitsource"
)

// Personal is the personal setup of the user: the dotfiles, the packages, the
// shell, the Git identity and the variables that each new sandbox gets.
//
// The dotfiles, the packages and the shell go into an image that the daemon
// makes one time (internal/sandbox/personal.go). So a change applies to new
// sandboxes. The Git identity and the variables apply at each start of a
// sandbox.
type Personal struct {
	// Enabled turns the personal setup on. Nil means on. Use Active to read
	// it.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Dotfiles is a folder of the host, as an absolute path or with "~/", or
	// the URL of a Git repository (gitsource.Parse). The daemon copies it to
	// ~/.dotfiles.
	Dotfiles string `yaml:"dotfiles,omitempty" json:"dotfiles,omitempty"`
	// Install is a shell command that runs as the agent user in the folder of
	// the dotfiles, or in the home folder when Dotfiles is empty. Empty means
	// the install script of the dotfiles, or a link in the home folder for
	// each dotfile when there is no script.
	Install string `yaml:"install,omitempty" json:"install,omitempty"`
	// Packages are the names of packages of the Linux distribution of the
	// template.
	Packages []string `yaml:"packages,omitempty" json:"packages,omitempty"`
	// Shell is the name of the login shell, for example "zsh".
	Shell string `yaml:"shell,omitempty" json:"shell,omitempty"`
	// Git is the Git identity in the sandboxes.
	Git PersonalGit `yaml:"git" json:"git"`
	// Env are variables of the sandboxes. A variable of the sandbox wins.
	Env map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
}

// PersonalGit is the Git identity of the user in the sandboxes.
type PersonalGit struct {
	// Name and Email replace the identity of the Git configuration of the
	// host. A .gitconfig of the dotfiles wins.
	Name  string `yaml:"name,omitempty" json:"name,omitempty"`
	Email string `yaml:"email,omitempty" json:"email,omitempty"`
	// Sign signs the commits with the first key of the SSH agent, in a
	// sandbox that has the SSH agent of the host.
	Sign bool `yaml:"sign,omitempty" json:"sign,omitempty"`
}

// The limits of the personal setup.
const (
	maxPersonalPackages = 128
	maxPersonalEnv      = 64
	maxPersonalValue    = 4 << 10
	maxPersonalCommand  = 8 << 10
	maxGitIdentity      = 256
)

var (
	packageRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+._:@~=/-]{0,127}$`)
	shellRE   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,255}$`)
)

// Active tells if the user has a personal setup that is on.
func (p Personal) Active() bool {
	return (p.Enabled == nil || *p.Enabled) && (p.HasImage() || len(p.Env) > 0 || p.Git != PersonalGit{})
}

// HasImage tells if the personal setup changes the files of a sandbox, and so
// needs an image.
func (p Personal) HasImage() bool {
	return p.Dotfiles != "" || strings.TrimSpace(p.Install) != "" || len(p.Packages) > 0 || p.Shell != ""
}

// DotfilesFolder returns the folder of the dotfiles with no "~". It is empty
// when the dotfiles come from a Git repository, or when there are none.
func (p Personal) DotfilesFolder() (string, error) {
	if p.Dotfiles == "" || gitsource.Is(p.Dotfiles) {
		return "", nil
	}
	if rest, ok := strings.CutPrefix(p.Dotfiles, "~"); ok && (rest == "" || rest[0] == '/' || rest[0] == filepath.Separator) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, rest), nil
	}
	return filepath.Clean(p.Dotfiles), nil
}

func (p Personal) validate() error {
	if p.Dotfiles != "" {
		if gitsource.Is(p.Dotfiles) {
			if _, err := gitsource.Parse(p.Dotfiles); err != nil {
				return fmt.Errorf("personal.dotfiles: %w", err)
			}
		} else if err := p.checkFolder(); err != nil {
			return err
		}
	}
	if len(p.Install) > maxPersonalCommand || !utf8.ValidString(p.Install) || strings.IndexByte(p.Install, 0) >= 0 {
		return fmt.Errorf("personal.install must be a shell command of at most %d bytes", maxPersonalCommand)
	}
	if len(p.Packages) > maxPersonalPackages {
		return fmt.Errorf("personal.packages has %d packages; the limit is %d", len(p.Packages), maxPersonalPackages)
	}
	for i, name := range p.Packages {
		if !packageRE.MatchString(name) {
			return fmt.Errorf("personal.packages[%d] is not the name of a package: %q", i, shortText(name))
		}
	}
	if p.Shell != "" && !shellRE.MatchString(p.Shell) {
		return fmt.Errorf("personal.shell must be the name of a shell, for example zsh, not %q", shortText(p.Shell))
	}
	for _, v := range []struct{ key, val string }{{"name", p.Git.Name}, {"email", p.Git.Email}} {
		if len(v.val) > maxGitIdentity || !utf8.ValidString(v.val) || strings.ContainsFunc(v.val, unicode.IsControl) {
			return fmt.Errorf("personal.git.%s must be one line of at most %d bytes", v.key, maxGitIdentity)
		}
	}
	if len(p.Env) > maxPersonalEnv {
		return fmt.Errorf("personal.env has %d variables; the limit is %d", len(p.Env), maxPersonalEnv)
	}
	for _, name := range slices.Sorted(maps.Keys(p.Env)) {
		if !envNameRE.MatchString(name) {
			return fmt.Errorf("personal.env has a name that is not valid: %q", shortText(name))
		}
		if v := p.Env[name]; len(v) > maxPersonalValue || strings.IndexByte(v, 0) >= 0 {
			return fmt.Errorf("the value of personal.env.%s must have at most %d bytes and no NUL byte", name, maxPersonalValue)
		}
	}
	return nil
}

func (p Personal) checkFolder() error {
	if !utf8.ValidString(p.Dotfiles) || strings.ContainsFunc(p.Dotfiles, unicode.IsControl) {
		return errors.New("personal.dotfiles has a character that is not valid")
	}
	dir, err := p.DotfilesFolder()
	if err != nil {
		return fmt.Errorf("personal.dotfiles: %w", err)
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("personal.dotfiles must be an absolute path, a path that starts with ~/, or the URL of a Git repository, not %q", shortText(p.Dotfiles))
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.Clean(home) == dir {
		return errors.New("personal.dotfiles must not be the home folder; give the folder that has only the dotfiles")
	}
	return nil
}

// The values of Clipboard.Copy.
const (
	ClipboardAsk = "ask"
	ClipboardOn  = "on"
	ClipboardOff = "off"
)

// Clipboard configures the clipboard of this computer for the terminal
// sessions that the user attaches to. The CLI and the desktop app read it, and
// not the daemon: with a remote daemon, the settings file of the computer of
// the user counts.
type Clipboard struct {
	// Copy tells what happens when a program in the sandbox copies text to
	// the clipboard with the terminal sequence OSC 52: ClipboardAsk,
	// ClipboardOn or ClipboardOff. Empty means ClipboardAsk. A sandbox can
	// never read the clipboard. Use CopyMode to read it.
	Copy string `yaml:"copy,omitempty" json:"copy,omitempty"`
	// PasteImages copies the image of the clipboard into the sandbox when
	// the user presses Ctrl-V in an agent session. Nil means on. Use
	// PastesImages to read it.
	PasteImages *bool `yaml:"paste_images,omitempty" json:"paste_images,omitempty"`
}

// CopyMode returns Copy, or its default.
func (c Clipboard) CopyMode() string {
	if c.Copy == "" {
		return ClipboardAsk
	}
	return c.Copy
}

// PastesImages tells if Ctrl-V pastes an image of the clipboard.
func (c Clipboard) PastesImages() bool { return c.PasteImages == nil || *c.PasteImages }

func (c Clipboard) validate() error {
	switch c.Copy {
	case "", ClipboardAsk, ClipboardOn, ClipboardOff:
		return nil
	}
	return fmt.Errorf("clipboard.copy must be %s, %s or %s, not %q", ClipboardAsk, ClipboardOn, ClipboardOff, shortText(c.Copy))
}
