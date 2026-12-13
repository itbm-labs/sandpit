package app

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/itbm/sandpit/desktop/internal/security"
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
	if o.Logger == nil || o.Assets.Middleware == nil {
		t.Fatalf("the logger or the asset middleware is not set")
	}
	// The asset middleware is the middleware of package security.
	h := o.Assets.Middleware(o.Assets.Handler)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Result().Header.Get("Content-Security-Policy") != security.CSP {
		t.Errorf("the page has no CSP: %v", rr.Result().Header)
	}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/wails/runtime", strings.NewReader(`{"object":9,"method":0,"args":{"url":"http://example.com"}}`)))
	if rr.Code != http.StatusForbidden {
		t.Errorf("a Browser runtime call got %d", rr.Code)
	}
	rr = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Sec-Fetch-Dest", "iframe")
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("a frame request got %d", rr.Code)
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

// TestLoggerHidesCallArguments checks that a call of SecretService.Set
// leaves no trace of the value in the log of the app. The records are the
// records that Wails v3.1.0 writes for a bound call.
func TestLoggerHidesCallArguments(t *testing.T) {
	const value = "sk-ant-api03-not-a-real-key"
	var buf bytes.Buffer
	logger := NewLogger(&buf)
	method := "github.com/itbm/sandpit/desktop/internal/services.SecretService.Set"
	for _, l := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
		logger.Log(context.Background(), l, "Binding call started:", "id", "c1", "method", method)
		logger.Log(context.Background(), l, "Binding call complete:", "id", "c1", "method", method,
			"args", `["user","anthropic","`+value+`"]`, "result", "null")
	}
	logger.Info("The app is connected to the daemon.", "version", "1.0")
	out := buf.String()
	if strings.Contains(out, value) || strings.Contains(out, "Binding call") {
		t.Errorf("the log holds a call record:\n%s", out)
	}
	if !strings.Contains(out, "connected to the daemon") {
		t.Errorf("the log lost another record:\n%s", out)
	}
}
