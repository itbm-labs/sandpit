package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// The sensitive folders of the host.
//
// A sandbox reads all files of its workspace and of its mounts. The home
// folder, a folder that holds it, and a folder with keys or logins give the
// agent the credentials of the user, which Sandpit keeps out of a sandbox
// at all other places. CheckSensitive finds such a folder, and the daemon
// refuses it unless the user allows it.
//
// The check compares real paths, so a link to ~/.ssh does not hide it, and a
// folder of configuration files that holds the target of a link such as
// ~/.config counts too. It is a check for the user and not a security
// boundary: it does not know each place where a program keeps a login.

// Sensitive is a folder or a file of the host that gives an agent private
// data of the user.
type Sensitive struct {
	// Path is the real path.
	Path string
	// Home is the home folder when Path is the home folder or holds it, or
	// "".
	Home string
	// Holds names the private data that the agent can read, for example
	// "~/.ssh (SSH keys)". It has only names that exist.
	Holds []string
}

// Text tells what the folder is and what an agent can read in it.
func (s Sensitive) Text() string {
	holds := s.Holds
	more := ""
	if len(holds) > maxSensitiveNames {
		more = fmt.Sprintf(" and %d more", len(holds)-maxSensitiveNames)
		holds = holds[:maxSensitiveNames]
	}
	list := strings.Join(holds, ", ") + more
	switch {
	case s.Home != "" && s.Path == s.Home:
		if list == "" {
			return fmt.Sprintf("%s is your home folder. An agent in the sandbox can read all your files", s.Path)
		}
		return fmt.Sprintf("%s is your home folder. An agent in the sandbox can read all your files, also %s", s.Path, list)
	case s.Home != "":
		if list == "" {
			return fmt.Sprintf("%s holds your home folder %s. An agent in the sandbox can read all your files", s.Path, s.Home)
		}
		return fmt.Sprintf("%s holds your home folder %s. An agent in the sandbox can read all your files, also %s", s.Path, s.Home, list)
	}
	return fmt.Sprintf("%s has private data. An agent in the sandbox can read %s", s.Path, list)
}

// maxSensitiveNames is the number of names in Sensitive.Text.
const maxSensitiveNames = 6

// sensitivePath is a path below the home folder with private data.
type sensitivePath struct {
	// rel is the path relative to the home folder, with "/".
	rel string
	// what names the data.
	what string
	// inside tells that each file below the path is private too. Without
	// it, only the path and the folders that hold it are private: a project
	// can be in ~/.config or in ~/Library.
	inside bool
	// goos is the system that has the path, or "" for each system.
	goos string
}

// sensitivePaths is the table of the check. The sequence is the sequence in
// the message: the keys come first.
var sensitivePaths = []sensitivePath{
	{rel: ".ssh", what: "SSH keys", inside: true},
	{rel: ".aws", what: "AWS credentials", inside: true},
	{rel: ".gnupg", what: "GnuPG keys", inside: true},
	{rel: ".kube", what: "Kubernetes logins", inside: true},
	{rel: ".azure", what: "Azure logins", inside: true},
	{rel: ".docker", what: "registry logins"},
	{rel: ".docker/config.json", what: "registry logins", inside: true},
	{rel: "Library/Keychains", what: "keychains", inside: true, goos: "darwin"},
	{rel: "Library", what: "keychains, browser data and the data of your programs", goos: "darwin"},
	{rel: "Library/Application Support", what: "browser data and the data of your programs", goos: "darwin"},
	{rel: "Library/Cookies", what: "browser cookies", inside: true, goos: "darwin"},
	{rel: "AppData", what: "browser data and the logins of your programs", goos: "windows"},
	{rel: "AppData/Roaming", what: "the logins of your programs", goos: "windows"},
	{rel: "AppData/Local", what: "browser data and the data of your programs", goos: "windows"},
	{rel: ".config/gcloud", what: "Google Cloud logins", inside: true},
	{rel: ".config/gh", what: "the GitHub CLI login", inside: true},
	{rel: ".config/op", what: "the 1Password CLI data", inside: true},
	{rel: ".config/google-chrome", what: "browser data", inside: true},
	{rel: ".config/chromium", what: "browser data", inside: true},
	{rel: ".config/BraveSoftware", what: "browser data", inside: true},
	{rel: ".config", what: "the settings and logins of your programs"},
	{rel: ".mozilla", what: "browser data", inside: true},
	{rel: ".local/share/keyrings", what: "keyrings", inside: true},
	{rel: ".local/share/kwalletd", what: "wallets", inside: true},
	{rel: ".local/share", what: "the data of your programs"},
	{rel: ".password-store", what: "passwords", inside: true},
	{rel: ".claude", what: "the login and the conversations of Claude Code"},
	{rel: ".claude/.credentials.json", what: "the Claude Code login", inside: true},
	{rel: ".claude.json", what: "the settings of Claude Code", inside: true},
	{rel: ".codex", what: "the login and the conversations of Codex"},
	{rel: ".codex/auth.json", what: "the Codex login", inside: true},
	{rel: ".gemini", what: "the login and the conversations of Gemini CLI"},
	{rel: ".gemini/oauth_creds.json", what: "the Gemini CLI login", inside: true},
	{rel: ".copilot", what: "the login and the conversations of Copilot CLI"},
	{rel: ".netrc", what: "logins", inside: true},
	{rel: "_netrc", what: "logins", inside: true, goos: "windows"},
	{rel: ".git-credentials", what: "Git logins", inside: true},
	{rel: ".npmrc", what: "npm logins", inside: true},
	{rel: ".pypirc", what: "PyPI logins", inside: true},
	{rel: ".cargo/credentials.toml", what: "crates.io logins", inside: true},
	{rel: ".terraform.d", what: "Terraform logins", inside: true},
	{rel: ".vault-token", what: "a Vault token", inside: true},
}

// CheckSensitive tells if the host path p gives an agent private data of the
// user, or returns nil. homes are the home folders to check (HomeFolders).
// p can be a folder or a file.
func CheckSensitive(p string, homes []string) *Sensitive {
	return checkSensitive(runtime.GOOS, p, homes)
}

func checkSensitive(goos, p string, homes []string) *Sensitive {
	real := realOr(p)
	for _, h := range homes {
		if h == "" || !filepath.IsAbs(h) {
			continue
		}
		home := realOr(h)
		if isRoot(home) {
			// A user with no home folder, for example the user of a service.
			continue
		}
		if s := checkHome(goos, real, home); s != nil {
			return s
		}
	}
	return nil
}

// checkHome is CheckSensitive for one home folder. p and home are real
// paths.
func checkHome(goos, p, home string) *Sensitive {
	s := &Sensitive{Path: p}
	if holds(goos, p, home) {
		s.Home = home
	}
	var listed []string
	for _, e := range sensitivePaths {
		if e.goos != "" && e.goos != goos {
			continue
		}
		named := filepath.Join(home, filepath.FromSlash(e.rel))
		if _, err := os.Lstat(named); err != nil {
			continue
		}
		at := realOr(named)
		switch {
		case s.Home != "", holds(goos, p, at):
		case e.inside && holds(goos, at, p) && !publicSSHFile(e, p):
		default:
			continue
		}
		// The text of a folder tells about its entries too.
		if !slices.ContainsFunc(listed, func(rel string) bool { return strings.HasPrefix(e.rel, rel+"/") }) {
			listed = append(listed, e.rel)
			s.Holds = append(s.Holds, "~/"+e.rel+" ("+e.what+")")
		}
	}
	if s.Home == "" && len(s.Holds) == 0 {
		return nil
	}
	return s
}

// publicSSHFile tells if p is a file of ~/.ssh with no secret: a public key,
// or the list of the known hosts.
func publicSSHFile(e sensitivePath, p string) bool {
	if e.rel != ".ssh" {
		return false
	}
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	name := filepath.Base(p)
	return strings.HasSuffix(name, ".pub") || name == "known_hosts"
}

// holds tells if the folder dir is p or holds it. Both are real paths. macOS
// and Windows compare names with no case by default.
func holds(goos, dir, p string) bool {
	if goos == "darwin" {
		dir, p = noDataVolume(dir), noDataVolume(p)
	}
	if goos == "darwin" || goos == "windows" {
		dir, p = strings.ToLower(dir), strings.ToLower(p)
	}
	if dir == p {
		return true
	}
	if !strings.HasSuffix(dir, string(filepath.Separator)) {
		dir += string(filepath.Separator)
	}
	return strings.HasPrefix(p, dir)
}

// noDataVolume returns the usual path of a folder of macOS. The folders of the
// user are on a volume of their own: /Users is also /System/Volumes/Data/Users,
// and no symbolic link tells so.
func noDataVolume(p string) string {
	const volume = "/system/volumes/data"
	if n := len(volume); len(p) >= n && strings.EqualFold(p[:n], volume) && (len(p) == n || p[n] == '/') {
		return "/" + strings.TrimPrefix(p[n:], "/")
	}
	return p
}

// Holds tells if the host folder dir is p or holds it. It compares the real
// paths.
func Holds(dir, p string) bool { return holds(runtime.GOOS, realOr(dir), realOr(p)) }

// isRoot tells if p is the root of a file system tree.
func isRoot(p string) bool { return filepath.Dir(p) == p }

// realOr returns the real path of p, or the clean form of p when it has no
// real path. When p does not exist, it resolves the deepest folder that
// exists.
func realOr(p string) string {
	p = filepath.Clean(p)
	for dir, rest := p, ""; ; dir, rest = filepath.Dir(dir), filepath.Join(filepath.Base(dir), rest) {
		r, err := realpath.Eval(dir)
		if err == nil {
			return filepath.Join(r, rest)
		}
		if _, lerr := os.Lstat(dir); lerr == nil || !errors.Is(err, fs.ErrNotExist) || filepath.Dir(dir) == dir {
			return p
		}
	}
}

// HomeFolders returns the home folders whose data a sandbox with the host
// path p can show: the home folder of this process, and the home folder of
// the owner of p. They are not the same for a daemon that runs as root.
func HomeFolders(p string) []string {
	var out []string
	add := func(h string) {
		if h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	if h, err := os.UserHomeDir(); err == nil {
		add(h)
	}
	if u, err := user.Current(); err == nil {
		add(u.HomeDir)
	}
	if fi, err := os.Stat(p); err == nil {
		if uid, _, ok := fileOwner(fi); ok && uid != os.Getuid() {
			if u, err := user.LookupId(strconv.Itoa(uid)); err == nil {
				add(u.HomeDir)
			}
		}
	}
	return out
}
