package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPersonal(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	s, err := loadText(t, `personal:
  dotfiles: ~/dotfiles
  packages: [fzf, "g++", "libssl3:amd64"]
  shell: zsh
  git: {name: Mia Example, email: mia@example.com, sign: true}
  env: {EDITOR: vim}
clipboard: {copy: "off", paste_images: false}
`)
	if err != nil {
		t.Fatal(err)
	}
	if dir, err := s.Personal.DotfilesFolder(); err != nil || dir != filepath.Join(home, "dotfiles") {
		t.Errorf("folder %q, %v", dir, err)
	}
	if !s.Personal.Active() || !s.Personal.HasImage() || s.Clipboard.CopyMode() != ClipboardOff || s.Clipboard.PastesImages() {
		t.Errorf("settings %+v, %+v", s.Personal, s.Clipboard)
	}
	if s, err = loadText(t, "personal: {enabled: false, shell: zsh}\n"); err != nil || s.Personal.Active() {
		t.Errorf("a personal setup that is off is active: %v", err)
	}
	if s, err = loadText(t, "personal: {env: {A: b}}\n"); err != nil || !s.Personal.Active() || s.Personal.HasImage() {
		t.Errorf("only variables: %+v, %v", s.Personal, err)
	}
	if d := Defaults(); d.Personal.Active() || d.Clipboard.CopyMode() != ClipboardAsk || !d.Clipboard.PastesImages() {
		t.Errorf("defaults %+v, %+v", d.Personal, d.Clipboard)
	}
	if s, err = loadText(t, "personal: {dotfiles: \"https://git.example.com/mia/dotfiles#main\"}\n"); err != nil {
		t.Error(err)
	} else if dir, err := s.Personal.DotfilesFolder(); dir != "" || err != nil {
		t.Errorf("a repository has the folder %q, %v", dir, err)
	}
	for _, tc := range []struct{ text, want string }{
		{"personal: {dotfiles: dotfiles}", "personal.dotfiles"},
		{"personal: {dotfiles: ~/}", "home folder"},
		{"personal: {dotfiles: \"https://user:pw@git.example.com/a\"}", "personal.dotfiles"},
		{"personal: {packages: [\"-oDebug=1\"]}", "personal.packages[0]"},
		{"personal: {packages: [\"a; id\"]}", "personal.packages[0]"},
		{"personal: {shell: /bin/zsh}", "personal.shell"},
		{"personal: {git: {name: \"a\\nb\"}}", "personal.git.name"},
		{"personal: {env: {\"A-B\": c}}", "personal.env"},
		{"clipboard: {copy: always}", "clipboard.copy"},
	} {
		if _, err := loadText(t, tc.text+"\n"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error with %q", tc.text, err, tc.want)
		}
	}
}
