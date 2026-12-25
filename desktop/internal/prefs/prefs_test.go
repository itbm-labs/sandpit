package prefs

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLoadDefault(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "missing", "desktop.yaml"))
	p, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if p != Default() {
		t.Fatalf("Load = %+v, want %+v", p, Default())
	}
}

func TestSaveLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "desktop.yaml")
	s := NewStore(path)
	want := Prefs{UpdateChannel: ChannelBeta, Editor: "zed", Notifications: false, StartAtLogin: true, CloseToTray: false, Theme: ThemeDark}
	if err := s.Save(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("Load = %+v, want %+v", got, want)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, want 0600", fi.Mode().Perm())
		}
		di, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		if di.Mode().Perm() != 0o700 {
			t.Fatalf("folder mode = %v, want 0700", di.Mode().Perm())
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("the folder has %d files, want 1 (no temporary file)", len(entries))
	}
}

func TestLoadPartialFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop.yaml")
	if err := os.WriteFile(path, []byte("editor: subl\nunknown_key: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := NewStore(path).Load()
	if err != nil {
		t.Fatal(err)
	}
	want := Default()
	want.Editor = "subl"
	if p != want {
		t.Fatalf("Load = %+v, want %+v", p, want)
	}
}

// The SSH preference of the editors is on by default. A file
// without the key keeps it on, and a file can turn it off.
func TestEditorRemote(t *testing.T) {
	if !Default().EditorRemote {
		t.Fatal("EditorRemote is off by default")
	}
	path := filepath.Join(t.TempDir(), "desktop.yaml")
	s := NewStore(path)
	if err := os.WriteFile(path, []byte("editor: code\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := s.Load(); err != nil || !p.EditorRemote {
		t.Fatalf("Load with no editor_remote = %+v, %v", p, err)
	}
	if err := os.WriteFile(path, []byte("editor_remote: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := s.Load(); err != nil || p.EditorRemote {
		t.Fatalf("Load with editor_remote false = %+v, %v", p, err)
	}
	p := Default()
	p.EditorRemote = false
	if err := s.Save(p); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "editor_remote: false") {
		t.Fatalf("file = %q, %v", data, err)
	}
	if got, err := s.Load(); err != nil || got != p {
		t.Fatalf("Load = %+v, %v; want %+v", got, err, p)
	}
	if err := os.WriteFile(path, []byte("editor_remote: maybe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(); err == nil {
		t.Fatal("Load took editor_remote: maybe")
	}
}

// The theme follows the desktop by default. A file without the key keeps
// this, and only the three names are good.
func TestTheme(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop.yaml")
	s := NewStore(path)
	if err := os.WriteFile(path, []byte("editor: code\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := s.Load(); err != nil || p.Theme != ThemeSystem {
		t.Fatalf("Load with no theme = %+v, %v", p, err)
	}
	for _, theme := range []string{ThemeLight, ThemeDark, ThemeSystem} {
		p := Default()
		p.Theme = theme
		if err := s.Save(p); err != nil {
			t.Fatalf("Save with the theme %q = %v", theme, err)
		}
		if got, err := s.Load(); err != nil || got != p {
			t.Fatalf("Load = %+v, %v; want %+v", got, err, p)
		}
	}
	for _, theme := range []string{"", "Dark", "blue", "dark; x"} {
		p := Default()
		p.Theme = theme
		if err := s.Save(p); err == nil || !strings.Contains(err.Error(), "theme") {
			t.Errorf("Save with the theme %q = %v, want an error about the theme", theme, err)
		}
	}
	if err := os.WriteFile(path, []byte("theme: blue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := s.Load(); err == nil || p != Default() {
		t.Fatalf("Load of a bad theme = %+v, %v; want the defaults and an error", p, err)
	}
}

func TestEditorRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop.yaml")
	s := NewStore(path)
	for _, e := range []string{"vim", "code --wait", "code; rm -rf ~", "/bin/sh", "./code", "sh -c code", "/usr/bin/code -n", "nano"} {
		p := Default()
		p.Editor = e
		if err := s.Save(p); err == nil {
			t.Errorf("Save with editor %q = nil, want an error", e)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("a refused Save wrote the file")
	}
	// A file with a bad editor is refused at load, and the defaults stay.
	if err := os.WriteFile(path, []byte("editor: \"code --wait\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := s.Load()
	if err == nil {
		t.Fatal("Load of a bad editor = nil, want an error")
	}
	if p.Editor != "" {
		t.Fatalf("Load gave editor %q", p.Editor)
	}
	for _, e := range []string{"", "code", "cursor", "code-insiders", "codium", "windsurf", "zed", "subl", "idea", "goland"} {
		p := Default()
		p.Editor = e
		if err := s.Save(p); err != nil {
			t.Errorf("Save with editor %q = %v", e, err)
		}
	}
}

func TestChannelRefused(t *testing.T) {
	p := Default()
	p.UpdateChannel = "nightly"
	if err := NewStore(filepath.Join(t.TempDir(), "d.yaml")).Save(p); err == nil || !strings.Contains(err.Error(), "channel") {
		t.Fatalf("Save with a bad channel = %v", err)
	}
}

func TestLoadBadFiles(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		"bad-yaml":    "editor: [\n",
		"bad-type":    "notifications: maybe-not\n",
		"too-large":   "editor: code\n" + strings.Repeat("# x\n", MaxFile/4+1),
		"bad-channel": "update_channel: weekly\n",
	} {
		path := filepath.Join(dir, name+".yaml")
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewStore(path).Load(); err == nil {
			t.Errorf("Load(%s) = nil, want an error", name)
		}
	}
	if _, err := NewStore(dir).Load(); err == nil {
		t.Error("Load of a folder = nil, want an error")
	}
}
