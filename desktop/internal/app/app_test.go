package app

import (
	"context"
	"log/slog"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/itbm/sandpit/desktop/internal/services"
	"github.com/itbm/sandpit/internal/paths"
	"github.com/itbm/sandpit/pkg/client"
)

func TestOptions(t *testing.T) {
	c, err := client.New("unix://" + filepath.Join(t.TempDir(), "none.sock"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	set, err := services.New(services.Deps{Client: c, Paths: paths.Paths{ConfigDir: dir, DataDir: dir, StateDir: dir, RuntimeDir: dir}})
	if err != nil {
		t.Fatal(err)
	}
	o := Options(set)
	if len(o.Services) != 9 {
		t.Errorf("the app binds %d services, want 9", len(o.Services))
	}
	if o.MarshalError == nil || o.Assets.Handler == nil || !o.Assets.DisableLogging {
		t.Errorf("options = %+v", o)
	}
	if o.LogLevel < slog.LevelInfo {
		t.Errorf("log level %v logs the arguments of calls", o.LogLevel)
	}
	// g_application_id_is_valid: elements of letters, digits, _ and -,
	// none that starts with a digit.
	if !regexp.MustCompile(`^[A-Za-z_-][A-Za-z0-9_-]*(\.[A-Za-z_-][A-Za-z0-9_-]*)+$`).MatchString(o.Linux.ApplicationID) {
		t.Errorf("application ID %q is not valid", o.Linux.ApplicationID)
	}
}

func TestMainWindowOptions(t *testing.T) {
	w := MainWindowOptions(true)
	if w.Name != MainWindow || !w.Hidden || w.URL != "/" || w.DevToolsEnabled || w.AllowSimpleEventEmit {
		t.Errorf("window options = %+v", w)
	}
	for _, p := range []application.PermissionType{
		application.PermissionMicrophone, application.PermissionCamera, application.PermissionGeolocation,
		application.PermissionNotifications, application.PermissionClipboardRead,
	} {
		if w.Permissions[p] != application.PermissionDeny {
			t.Errorf("permission %v is not denied", p)
		}
	}
}

func TestWiringBeforeStart(t *testing.T) {
	w := &wiring{}
	if _, err := w.Confirm(context.Background(), "t", "m", "OK"); err != errNotStarted {
		t.Errorf("Confirm = %v", err)
	}
	if _, err := w.PickFolder(context.Background(), "t"); err != errNotStarted {
		t.Errorf("PickFolder = %v", err)
	}
	if err := w.Enable(); err != errNotStarted {
		t.Errorf("Enable = %v", err)
	}
	if err := w.ShowMain("/sandboxes"); err != errNotStarted {
		t.Errorf("ShowMain = %v", err)
	}
	if err := w.ShowMain("/a';alert(1);'"); err == nil || err == errNotStarted {
		t.Errorf("ShowMain with a bad route = %v", err)
	}
	w.Emit(services.EventBuild, services.BuildEvent{ID: "b"})
}
