package personal

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gitsource"
)

func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if strings.HasPrefix(text, "#!") {
			mode = 0o755
		}
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
}

func none(string) string { return "" }

// names returns the entries of a tar stream.
func names(t *testing.T, tree []byte) []string {
	t.Helper()
	var out []string
	for tr := tar.NewReader(bytes.NewReader(tree)); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, h.Name)
	}
}

func TestFolder(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{".vimrc": "set nu", ".config/a/b": "x", ".git/config": "x", ".netrc": "secret", "install.sh": "#!/bin/sh\n"})
	if runtime.GOOS != "windows" {
		for name, to := range map[string]string{"in": ".vimrc", "out": "../x", "abs": "/etc/passwd"} {
			if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	p := config.Personal{Dotfiles: dir}
	s, err := Load(t.Context(), p, none)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := s.Files(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got := names(t, tree)
	for _, want := range []string{".dotfiles/.vimrc", ".dotfiles/.config/a/b", ".dotfiles/install.sh"} {
		if !slices.Contains(got, want) {
			t.Errorf("%s is not in %q", want, got)
		}
	}
	for _, bad := range []string{".dotfiles/.netrc", ".dotfiles/.git/config", ".dotfiles/out", ".dotfiles/abs"} {
		if slices.Contains(got, bad) {
			t.Errorf("%s is in the stream", bad)
		}
	}
	if n := strings.Join(s.Notes(), "\n"); !strings.Contains(n, ".netrc") {
		t.Errorf("notes %q", n)
	}
	// The key changes with the files, the setup, the base image and the user.
	key := s.Key("base", "agent", "/home/agent")
	if again, err := Load(t.Context(), p, none); err != nil || again.Key("base", "agent", "/home/agent") != key {
		t.Errorf("the same files give another key: %v", err)
	}
	keys := []string{key, s.Key("other", "agent", "/home/agent"), s.Key("base", "root", "/root")}
	write(t, dir, map[string]string{".vimrc": "set nonu"})
	for _, p := range []config.Personal{p, {Dotfiles: dir, Shell: "zsh"}, {Dotfiles: dir, Install: "make"}} {
		s, err := Load(t.Context(), p, none)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, s.Key("base", "agent", "/home/agent"))
	}
	slices.Sort(keys)
	if n := len(slices.Compact(slices.Clone(keys))); n != len(keys) {
		t.Errorf("%d keys, %d are different", len(keys), n)
	}
}

func TestRepository(t *testing.T) {
	oldResolve, oldFetch := resolve, fetch
	t.Cleanup(func() { resolve, fetch = oldResolve, oldFetch })
	commit := strings.Repeat("ab", 20)
	var down error
	resolve = func(context.Context, gitsource.Source) (string, error) { return commit, down }
	fetch = func(_ context.Context, src gitsource.Source, dir string) (string, string, error) {
		if src.Ref != commit {
			t.Errorf("fetch of %q", src.Ref)
		}
		write(t, dir, map[string]string{".zshrc": "x"})
		return commit, dir, nil
	}
	p := config.Personal{Dotfiles: "https://git.example.com/mia/dotfiles"}
	s, err := Load(t.Context(), p, none)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := s.Files(t.Context(), t.TempDir())
	if err != nil || !slices.Contains(names(t, tree), ".dotfiles/.zshrc") {
		t.Errorf("files %q, %v", names(t, tree), err)
	}
	key := s.Key("b", "u", "h")
	// The server is down: the commit of the last image, or an error.
	down = errors.New("no route")
	if _, err := Load(t.Context(), p, none); err == nil {
		t.Error("no error with no commit")
	}
	s, err = Load(t.Context(), p, func(source string) string {
		if source != s.Source {
			t.Errorf("source %q", source)
		}
		return commit
	})
	if err != nil || s.Key("b", "u", "h") != key || len(s.Notes()) != 1 {
		t.Errorf("%+v, %v", s, err)
	}
}

// TestDotfilesScript runs the script in a folder of the test.
func TestDotfilesScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script runs in a sandbox")
	}
	run := func(home string, s *Setup) string {
		t.Helper()
		steps := s.Steps("agent", home)
		st := steps[len(steps)-1]
		cmd := exec.Command(st.Argv[0], st.Argv[1:]...)
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }

	home := t.TempDir()
	write(t, home, map[string]string{
		".dotfiles/.vimrc": "mine", ".dotfiles/.config/app/conf": "mine", ".dotfiles/.gitignore": "x", ".dotfiles/README": "x",
		".vimrc": "old", ".config/other/conf": "keep",
	})
	run(home, &Setup{HasDotfiles: true})
	for name, want := range map[string]string{".vimrc": "mine", ".config/app/conf": "mine", ".config/other/conf": "keep", ".gitignore": "", "README": ""} {
		if got := read(filepath.Join(home, name)); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	// An install script and an install command take the place of the links.
	home = t.TempDir()
	write(t, home, map[string]string{".dotfiles/.vimrc": "mine", ".dotfiles/install.sh": "echo script in $(basename \"$PWD\")\n"})
	if got := run(home, &Setup{HasDotfiles: true}); got != "script in .dotfiles\n" {
		t.Errorf("output %q", got)
	}
	if got := run(home, &Setup{HasDotfiles: true, Install: "echo 'my command'; ls -A"}); got != "my command\n.vimrc\ninstall.sh\n" {
		t.Errorf("output %q", got)
	}
	if got := run(home, &Setup{Install: "ls -A"}); got != ".dotfiles\n" {
		t.Errorf("output %q", got)
	}
}

func TestPackagesStep(t *testing.T) {
	s := &Setup{Packages: []string{"fzf", "tmux"}, Shell: "zsh"}
	steps := s.Steps("agent", "/home/agent")
	if len(steps) != 1 || !steps[0].Root || !slices.Equal(steps[0].Argv[3:], []string{"sandpit-packages", "agent", "zsh", "fzf", "tmux"}) {
		t.Fatalf("steps %+v", steps)
	}
	if !strings.HasSuffix(steps[0].Title, "fzf, tmux, zsh") {
		t.Errorf("title %q", steps[0].Title)
	}
	if len((&Setup{}).Steps("agent", "/home/agent")) != 0 {
		t.Error("an empty setup has steps")
	}
	if runtime.GOOS == "windows" {
		return
	}
	for _, script := range []string{packagesScript, dotfilesScript} {
		if out, err := exec.Command("/bin/sh", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("%v: %s", err, out)
		}
	}
}
