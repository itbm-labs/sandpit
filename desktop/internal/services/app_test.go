package services

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/desktop/internal/opener"
	"github.com/itbm-labs/sandpit/desktop/internal/prefs"
)

func TestOpenURLRefusesOtherSchemes(t *testing.T) {
	e := newEnv(t)
	e.dialogs.answer = true
	for _, raw := range []string{
		"http://example.com/",
		"HTTP://example.com/",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"vscode://open?file=/etc/passwd",
		"https://user:pass@example.com/",
		"https:///no-host",
		"https://example.com/a b",
		" https://example.com/",
		"",
	} {
		ok, err := e.set.App.OpenURL(context.Background(), raw)
		if ok || errCode(err) != CodeInvalid {
			t.Errorf("OpenURL(%q) = %v, %v; want an invalid_argument error", raw, ok, err)
		}
		if err != nil && raw != "" && strings.Contains(err.Error(), raw) {
			t.Errorf("the error of OpenURL(%q) holds the URL: %v", raw, err)
		}
	}
	if n := e.dialogs.confirms(); n != 0 {
		t.Errorf("OpenURL showed %d dialogs for refused URLs", n)
	}
	if u := e.openedURLs(); len(u) != 0 {
		t.Errorf("OpenURL opened %v", u)
	}
}

func TestOpenURLAsksFirst(t *testing.T) {
	e := newEnv(t)
	const link = "https://example.com/docs?x=1"

	ok, err := e.set.App.OpenURL(context.Background(), link)
	if err != nil || ok {
		t.Fatalf("OpenURL with Cancel = %v, %v; want false, nil", ok, err)
	}
	if u := e.openedURLs(); len(u) != 0 {
		t.Fatalf("OpenURL opened %v after Cancel", u)
	}
	if !strings.Contains(e.dialogs.messages[0], "example.com") {
		t.Errorf("the dialog does not show the host: %q", e.dialogs.messages[0])
	}

	e.dialogs.answer = true
	ok, err = e.set.App.OpenURL(context.Background(), link)
	if err != nil || !ok {
		t.Fatalf("OpenURL with Open = %v, %v; want true, nil", ok, err)
	}
	if u := e.openedURLs(); len(u) != 1 || u[0] != link {
		t.Fatalf("opened %v, want [%s]", u, link)
	}

	e.dialogs.err = context.Canceled
	if ok, err := e.set.App.OpenURL(context.Background(), link); ok || err != nil {
		t.Errorf("OpenURL with a closed dialog = %v, %v; want false, nil", ok, err)
	}
	e.dialogs.err = errors.New("no display")
	if ok, err := e.set.App.OpenURL(context.Background(), link); ok || err == nil {
		t.Errorf("OpenURL with a dialog error = %v, %v; want an error", ok, err)
	}
}

func TestOpenURLNoDialogs(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Dialogs = nil })
	ok, err := e.set.App.OpenURL(context.Background(), "https://example.com/")
	if ok || errCode(err) != CodeUnavailable {
		t.Fatalf("OpenURL with no dialogs = %v, %v", ok, err)
	}
	if u := e.openedURLs(); len(u) != 0 {
		t.Fatalf("opened %v with no dialog", u)
	}
}

func TestShowMain(t *testing.T) {
	e := newEnv(t)
	for _, r := range []string{"", "/", "/sandboxes", "/sandboxes/abc-1_2", "settings"} {
		if err := e.set.App.ShowMain(context.Background(), r); err != nil {
			t.Errorf("ShowMain(%q): %v", r, err)
		}
	}
	for _, r := range []string{"/a?b", "/a#b", "javascript:x", "/a b", "/a\n", "/'+alert(1)+'", strings.Repeat("a", 200)} {
		if err := e.set.App.ShowMain(context.Background(), r); errCode(err) != CodeInvalid {
			t.Errorf("ShowMain(%q) = %v, want invalid_argument", r, err)
		}
	}
	if len(e.windows.routes) != 5 {
		t.Errorf("routes = %q", e.windows.routes)
	}
}

func TestPickAndVersion(t *testing.T) {
	e := newEnv(t)
	e.dialogs.pick = "/home/u/project"
	got, err := e.set.App.PickFolder(context.Background(), "Pick\x1b[31m a folder")
	if err != nil || got != "/home/u/project" {
		t.Fatalf("PickFolder = %q, %v", got, err)
	}
	if _, err := e.set.App.PickFile(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if e.dialogs.titles[0] != "Pick [31m a folder" || e.dialogs.titles[1] != "Select a file" {
		t.Errorf("titles = %q", e.dialogs.titles)
	}
	v := e.set.App.Version(context.Background())
	if v.Version != "1.2.3" || v.Commit != "abc123" || v.OS == "" {
		t.Errorf("Version = %+v", v)
	}
}

func TestPrefsService(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	st := e.set.Prefs.Get(ctx)
	if st.Prefs != prefs.Default() || st.Problem != "" || st.Path != e.paths.DesktopSettingsFile() {
		t.Fatalf("Get = %+v", st)
	}

	p := prefs.Default()
	p.Editor = "zed"
	p.StartAtLogin = true
	if _, err := e.set.Prefs.Set(ctx, p); err != nil {
		t.Fatal(err)
	}
	if got := e.mustPrefs(t); got != p {
		t.Fatalf("saved %+v, want %+v", got, p)
	}
	if len(e.auto.calls) != 1 || !e.auto.calls[0] {
		t.Fatalf("autostart calls = %v, want [true]", e.auto.calls)
	}

	// No change of StartAtLogin: no autostart call.
	p.CloseToTray = false
	if _, err := e.set.Prefs.Set(ctx, p); err != nil {
		t.Fatal(err)
	}
	if len(e.auto.calls) != 1 {
		t.Fatalf("autostart calls = %v", e.auto.calls)
	}

	// The editor refuses arguments, shells and unknown names.
	for _, ed := range []string{"code --disable-extensions", "vim", "sh -c 'rm -rf /'", "/bin/sh", "code;id", "./code", "/usr/bin/../bin/code"} {
		bad := p
		bad.Editor = ed
		if _, err := e.set.Prefs.Set(ctx, bad); errCode(err) != CodeInvalid {
			t.Errorf("Set with editor %q = %v, want invalid_argument", ed, err)
		}
	}
	bad := p
	bad.UpdateChannel = "nightly"
	if _, err := e.set.Prefs.Set(ctx, bad); errCode(err) != CodeInvalid {
		t.Errorf("Set with channel nightly = %v", err)
	}
	if got := e.mustPrefs(t); got != p {
		t.Fatalf("a refused Set changed the file: %+v", got)
	}

	// A failed autostart saves nothing.
	e.auto.err = errors.New("no autostart")
	p2 := p
	p2.StartAtLogin = false
	if _, err := e.set.Prefs.Set(ctx, p2); err == nil {
		t.Fatal("Set with a failed autostart worked")
	}
	if got := e.mustPrefs(t); !got.StartAtLogin {
		t.Fatal("Set saved after a failed autostart")
	}
}

func TestPrefsServiceBadFile(t *testing.T) {
	e := newEnv(t)
	e.writePrefs(t, "editor: \"code --evil\"\n")
	st := e.set.Prefs.Get(context.Background())
	if st.Problem == "" || st.Prefs != prefs.Default() {
		t.Fatalf("Get of a bad file = %+v", st)
	}
	// Set replaces the bad file.
	if _, err := e.set.Prefs.Set(context.Background(), prefs.Default()); err != nil {
		t.Fatal(err)
	}
	if st := e.set.Prefs.Get(context.Background()); st.Problem != "" {
		t.Fatalf("Get after Set = %+v", st)
	}
}

func TestPrefsServiceNoAutostart(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Autostart = nil })
	p := prefs.Default()
	p.StartAtLogin = true
	if _, err := e.set.Prefs.Set(context.Background(), p); errCode(err) != CodeNotImplemented {
		t.Fatalf("Set = %v, want not_implemented", err)
	}
}

func TestPrefsEditors(t *testing.T) {
	e := newEnv(t)
	got := e.set.Prefs.Editors(context.Background())
	want := map[string]bool{"code": true, "zed": true}
	if len(got) != len(opener.Editors) {
		t.Fatalf("Editors = %+v", got)
	}
	for _, ed := range got {
		if ed.Available != want[ed.Name] {
			t.Errorf("%s: available = %v", ed.Name, ed.Available)
		}
		if ssh := !slices.Contains([]string{"zed", "subl", "idea", "goland"}, ed.Name); ed.SSH != ssh {
			t.Errorf("%s: ssh = %v, want %v", ed.Name, ed.SSH, ssh)
		}
	}
}
