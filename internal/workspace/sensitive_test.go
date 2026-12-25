package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// sensitiveHome makes a home folder with entries. A name with "/" at the end
// is a folder.
func sensitiveHome(t *testing.T, entries ...string) string {
	t.Helper()
	home := filepath.Join(realOr(t.TempDir()), "users", "sam")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		p := filepath.Join(home, filepath.FromSlash(e))
		if strings.HasSuffix(e, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func TestCheckSensitive(t *testing.T) {
	home := sensitiveHome(t, ".ssh/id_ed25519", ".ssh/id_ed25519.pub", ".ssh/known_hosts", ".aws/credentials",
		".docker/config.json", ".docker/cli-plugins/", ".config/gcloud/creds.db", ".config/nvim/init.lua",
		".claude/.credentials.json", ".claude/skills/a/SKILL.md", ".netrc", "code/app/main.go", ".sshfs/")
	for _, tc := range []struct {
		path string
		// want is a part of the text, or "" for a path that is not
		// sensitive.
		want string
		home bool
	}{
		{path: ".", want: "is your home folder", home: true},
		{path: "..", want: "holds your home folder", home: true},
		{path: "../..", want: "holds your home folder", home: true},
		{path: ".ssh", want: "~/.ssh (SSH keys)"},
		{path: ".ssh/id_ed25519", want: "~/.ssh (SSH keys)"},
		{path: ".ssh/id_ed25519.pub"},
		{path: ".ssh/known_hosts"},
		{path: ".aws", want: "AWS credentials"},
		{path: ".docker", want: "registry logins"},
		{path: ".docker/config.json", want: "registry logins"},
		{path: ".docker/cli-plugins"},
		{path: ".config", want: "~/.config/gcloud (Google Cloud logins)"},
		{path: ".config/gcloud", want: "Google Cloud logins"},
		{path: ".config/nvim"},
		{path: ".claude", want: "conversations of Claude Code"},
		{path: ".claude/.credentials.json", want: "the Claude Code login"},
		{path: ".claude/skills"},
		{path: ".netrc", want: "logins"},
		{path: ".sshfs"},
		{path: "code"},
		{path: "code/app"},
		{path: "code/not-there"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			s := checkSensitive("linux", filepath.Join(home, tc.path), []string{home})
			if tc.want == "" {
				if s != nil {
					t.Fatalf("got %q, want no result", s.Text())
				}
				return
			}
			if s == nil {
				t.Fatal("got no result")
			}
			if !strings.Contains(s.Text(), tc.want) {
				t.Errorf("text = %q, want %q", s.Text(), tc.want)
			}
			if (s.Home != "") != tc.home {
				t.Errorf("home = %q", s.Home)
			}
		})
	}
}

// The home folder names the entries that exist, and one time only.
func TestCheckSensitiveHomeNames(t *testing.T) {
	home := sensitiveHome(t, ".ssh/id_rsa", ".docker/config.json", ".config/gh/hosts.yml")
	s := checkSensitive("linux", home, []string{home})
	if s == nil {
		t.Fatal("got no result")
	}
	want := []string{"~/.ssh (SSH keys)", "~/.docker (registry logins)", "~/.config/gh (the GitHub CLI login)",
		"~/.config (the settings and logins of your programs)"}
	if !slices.Equal(s.Holds, want) {
		t.Errorf("holds = %q, want %q", s.Holds, want)
	}

	empty := sensitiveHome(t)
	s = checkSensitive("linux", empty, []string{empty})
	if s == nil || len(s.Holds) != 0 || !strings.Contains(s.Text(), "can read all your files") {
		t.Errorf("empty home = %+v", s)
	}
}

func TestSensitiveTextIsShort(t *testing.T) {
	home := sensitiveHome(t, ".ssh/", ".aws/", ".gnupg/", ".kube/", ".azure/", ".docker/", ".mozilla/", ".netrc")
	s := checkSensitive("linux", home, []string{home})
	if s == nil {
		t.Fatal("got no result")
	}
	if text := s.Text(); !strings.HasSuffix(text, " and 2 more") || strings.Contains(text, ".netrc") {
		t.Errorf("text = %q", text)
	}
}

// A link does not hide a sensitive folder, on either side.
func TestCheckSensitiveLinks(t *testing.T) {
	home := sensitiveHome(t, ".ssh/id_rsa", "dotfiles/config/app.toml", "code/")
	link := filepath.Join(home, "code", "keys")
	if err := os.Symlink(filepath.Join(home, ".ssh"), link); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	if s := checkSensitive("linux", link, []string{home}); s == nil {
		t.Error("a link to ~/.ssh is not found")
	}
	if err := os.Symlink(filepath.Join(home, "dotfiles", "config"), filepath.Join(home, ".config")); err != nil {
		t.Fatal(err)
	}
	if s := checkSensitive("linux", filepath.Join(home, "dotfiles"), []string{home}); s == nil {
		t.Error("the folder that holds the target of ~/.config is not found")
	}
	alias := filepath.Join(filepath.Dir(home), "alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	if s := checkSensitive("linux", home, []string{alias}); s == nil || s.Home != home {
		t.Errorf("a home folder that is a link gives %+v", s)
	}
}

func TestCheckSensitiveSystems(t *testing.T) {
	home := sensitiveHome(t, "Library/Keychains/login.db", "Library/Mobile Documents/", "AppData/Local/")
	if s := checkSensitive("linux", filepath.Join(home, "Library"), []string{home}); s != nil {
		t.Errorf("Linux: %q", s.Text())
	}
	if s := checkSensitive("darwin", filepath.Join(home, "Library"), []string{home}); s == nil {
		t.Error("macOS: ~/Library is not found")
	}
	if s := checkSensitive("darwin", filepath.Join(home, "Library", "Mobile Documents"), []string{home}); s != nil {
		t.Errorf("macOS: %q", s.Text())
	}
	if s := checkSensitive("windows", filepath.Join(home, "AppData", "Local"), []string{home}); s == nil {
		t.Error("Windows: AppData/Local is not found")
	}
	// These systems compare names with no case.
	upper := filepath.Join(filepath.Dir(home), "SAM")
	if s := checkHome("darwin", upper, home); s == nil {
		t.Error("macOS: the home folder in another case is not found")
	}
	if s := checkHome("linux", upper, home); s != nil {
		t.Errorf("Linux: %q", s.Text())
	}
}

// A user with no home folder has "/" or nothing as home.
func TestHoldsSystems(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("the paths of Linux and macOS do not have the separator of this system")
	}
	for _, tc := range []struct {
		goos, dir, p string
		want         bool
	}{
		{"linux", "/Users/sam", "/Users/sam/x", true},
		{"linux", "/Users/sam", "/Users/samuel", false},
		{"linux", "/Users/sam", "/users/sam/x", false},
		{"linux", "/Users/sam", "/System/Volumes/Data/Users/sam", false},
		{"darwin", "/Users/sam", "/users/SAM/x", true},
		{"darwin", "/Users/sam", "/System/Volumes/Data/Users/sam", true},
		{"darwin", "/system/volumes/data/Users/sam", "/Users/sam/x", true},
		{"darwin", "/System/Volumes/Data", "/Users/sam", true},
		{"darwin", "/System/Volumes/Data/", "/Users/sam", true},
		{"darwin", "/Users/sam/x", "/System/Volumes/Data/Users/sam", false},
		{"darwin", "/System/Volumes/Database", "/Users/sam", false},
	} {
		if got := holds(tc.goos, tc.dir, tc.p); got != tc.want {
			t.Errorf("%s: holds(%q, %q) = %v, want %v", tc.goos, tc.dir, tc.p, got, tc.want)
		}
	}
}

// A folder that does not exist yet can be below a link.
func TestHoldsMissing(t *testing.T) {
	base := realOr(t.TempDir())
	home, link := filepath.Join(base, "home"), filepath.Join(base, "link")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, link); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	none := filepath.Join(link, "none", "sandpit")
	if !Holds(home, none) || !Holds(none, filepath.Join(home, "none", "sandpit", "x")) || Holds(filepath.Join(home, "other"), none) {
		t.Error("the link in the path of a folder that does not exist is not found")
	}
}

func TestCheckSensitiveNoHome(t *testing.T) {
	dir := t.TempDir()
	if s := CheckSensitive(dir, []string{"", "/", "relative"}); s != nil {
		t.Errorf("got %q", s.Text())
	}
}

func TestHomeFolders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	got := HomeFolders(home)
	if len(got) == 0 || got[0] != home {
		t.Errorf("HomeFolders() = %q, want %q first", got, home)
	}
}
