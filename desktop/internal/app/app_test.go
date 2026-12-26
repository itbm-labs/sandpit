package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/itbm-labs/sandpit/desktop/internal/notify"
	"github.com/itbm-labs/sandpit/desktop/internal/security"
	"github.com/itbm-labs/sandpit/desktop/internal/services"
	"github.com/itbm-labs/sandpit/desktop/internal/tray"
	"github.com/itbm-labs/sandpit/desktop/internal/update"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/client"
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
	if len(o.Services) != 17 {
		t.Errorf("the app binds %d services, want 17", len(o.Services))
	}
	checkMarshalers(t, o.Services)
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

// checkMarshalers checks that each service sends its errors with
// services.MarshalError. Wails does not use the MarshalError function of
// the application for the methods of a service, and it has no way to read
// the options of a service, so the test reads the private field.
func checkMarshalers(t *testing.T, list []application.Service) {
	t.Helper()
	for _, s := range list {
		name := reflect.TypeOf(s.Instance()).String()
		f := reflect.ValueOf(s).FieldByName("options").FieldByName("MarshalError")
		if !f.IsValid() {
			t.Fatal("application.Service has no options.MarshalError: check how Wails marshals the errors of a service")
		}
		if f.IsNil() {
			t.Errorf("the service %s has no MarshalError, so the page shows a generic text for its errors", name)
			continue
		}
		if f.Pointer() != reflect.ValueOf(services.MarshalError).Pointer() {
			t.Errorf("the service %s has another MarshalError", name)
		}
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

func TestApprovalWindowOptions(t *testing.T) {
	w := ApprovalWindowOptions()
	if w.Name != ApprovalWindow || !w.Hidden || !w.AlwaysOnTop || w.URL != "/#/approval" ||
		w.Width != 420 || w.Height != 340 || w.DevToolsEnabled || w.AllowSimpleEventEmit {
		t.Errorf("window options = %+v", w)
	}
	for p, v := range MainWindowOptions(false).Permissions {
		if w.Permissions[p] != v {
			t.Errorf("permission %v = %v, want %v", p, w.Permissions[p], v)
		}
	}
}

func TestTopOnScreen(t *testing.T) {
	for _, c := range []struct{ y, height, top, screen, want int }{
		{100, 340, 0, 800, 100},
		{460, 340, 0, 800, 460},
		{515, 461, 0, 800, 339},
		// A second screen under the first one.
		{1500, 400, 800, 1000, 1400},
		// The window is higher than the screen.
		{50, 700, 30, 600, 30},
		// The size of the screen is not known.
		{515, 461, 0, 0, 515},
	} {
		if got := topOnScreen(c.y, c.height, c.top, c.screen); got != c.want {
			t.Errorf("topOnScreen(%d, %d, %d, %d) = %d, want %d", c.y, c.height, c.top, c.screen, got, c.want)
		}
	}
}

func TestAddMenuItems(t *testing.T) {
	clicked := make(chan string, 1)
	m := application.NewMenu()
	addMenuItems(m, []tray.MenuItem{
		{Label: "Sandpit: 1 running", Disabled: true},
		{Separator: true},
		{Label: "web (running)", Submenu: []tray.MenuItem{
			{Label: "Stop", Action: func() { clicked <- "stop" }},
		}},
		{Label: "Quit Sandpit", Action: func() {}},
	})
	if it := m.ItemAt(0); it == nil || it.Label() != "Sandpit: 1 running" || it.Enabled() {
		t.Errorf("item 0 = %+v", it)
	}
	if it := m.ItemAt(1); it == nil || !it.IsSeparator() {
		t.Errorf("item 1 is not a separator")
	}
	sub := m.ItemAt(2)
	if sub == nil || !sub.IsSubmenu() || sub.GetSubmenu().FindByLabel("Stop") == nil {
		t.Fatalf("item 2 = %+v", sub)
	}
	if it := m.FindByLabel("Quit Sandpit"); it == nil || !it.Enabled() {
		t.Errorf("quit item = %+v", it)
	}
}

func TestWailsNotifier(t *testing.T) {
	n := &wailsNotifier{}
	if err := n.Send(notify.Notification{ID: "approval-a", Title: "t"}); err != errNotificationsOff {
		t.Errorf("Send before the start = %v", err)
	}
	if n.Markup() || n.Remove("approval-a") != nil || n.Close() != nil {
		t.Error("the notifier before the start")
	}
	type rec struct{ id, action string }
	var got []rec
	n.OnAction(func(id, action string) { got = append(got, rec{id, action}) })
	for _, a := range []string{notifications.DefaultActionIdentifier, "", notify.ActionAllowOnce, notify.ActionDeny, "allow-always", "reply"} {
		n.response(notifications.NotificationResult{Response: notifications.NotificationResponse{ID: "approval-a", ActionIdentifier: a}})
	}
	n.response(notifications.NotificationResult{Error: errNotStarted, Response: notifications.NotificationResponse{ID: "approval-a", ActionIdentifier: notify.ActionAllowOnce}})
	want := []rec{
		{"approval-a", notify.ActionDefault}, {"approval-a", notify.ActionDefault},
		{"approval-a", notify.ActionAllowOnce}, {"approval-a", notify.ActionDeny},
	}
	if len(got) != len(want) {
		t.Fatalf("actions = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("action %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestNotificationCategory(t *testing.T) {
	allow := notify.Action{ID: notify.ActionAllowOnce, Label: "Allow once"}
	deny := notify.Action{ID: notify.ActionDeny, Label: "Deny"}
	for _, c := range []struct {
		actions []notify.Action
		want    string
	}{
		{nil, ""},
		{[]notify.Action{allow, deny}, notificationCategory},
		// A browser request can only be denied from a notification.
		{[]notify.Action{deny}, notificationDenyCategory},
	} {
		if got := categoryFor(c.actions); got != c.want {
			t.Errorf("categoryFor(%+v) = %q, want %q", c.actions, got, c.want)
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
	w.closeNote()
}

// TestLoggerHidesCallArguments checks that a call of SecretService.Set
// leaves no trace of the value in the log of the app. The records are the
// records that Wails v3.1.0 writes for a bound call.
func TestLoggerHidesCallArguments(t *testing.T) {
	const value = "sk-ant-api03-not-a-real-key"
	var buf bytes.Buffer
	logger := NewLogger(&buf)
	method := "github.com/itbm-labs/sandpit/desktop/internal/services.SecretService.Set"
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

// recordNotifier is a notify.Notifier that records the notifications.
type recordNotifier struct {
	sent   []notify.Notification
	action func(id, action string)
}

func (n *recordNotifier) Send(x notify.Notification) error {
	n.sent = append(n.sent, x)
	return nil
}
func (n *recordNotifier) Remove(string) error                 { return nil }
func (n *recordNotifier) OnAction(fn func(id, action string)) { n.action = fn }
func (n *recordNotifier) Markup() bool                        { return true }
func (n *recordNotifier) Close() error                        { return nil }

func TestRoutedNotifier(t *testing.T) {
	inner := &recordNotifier{}
	updates := 0
	var agent []string
	r := &routedNotifier{Notifier: inner, onUpdate: func() { updates++ }, onAgent: func(id, action string) bool {
		if !strings.HasPrefix(id, "agent-") {
			return false
		}
		agent = append(agent, id+" "+action)
		return true
	}}
	var queue []string
	r.OnAction(func(id, action string) { queue = append(queue, id+" "+action) })
	inner.action(updateNotificationID, notify.ActionDefault)
	inner.action(updateNotificationID, notify.ActionDeny)
	inner.action("approval-ap-1", notify.ActionAllowOnce)
	inner.action("agent-box", notify.ActionDefault)
	if updates != 1 || len(queue) != 1 || queue[0] != "approval-ap-1 "+notify.ActionAllowOnce {
		t.Errorf("updates %d, queue %q", updates, queue)
	}
	if len(agent) != 1 || agent[0] != "agent-box "+notify.ActionDefault {
		t.Errorf("agent notifications %q", agent)
	}
	if err := r.Send(updateNotification(update.Release{Version: "1.5.0"}, r.Markup())); err != nil {
		t.Fatal(err)
	}
	n := inner.sent[0]
	if n.ID != updateNotificationID || n.Title == "" || len(n.Actions) != 0 ||
		n.Body != "Sandpit 1.5.0 is available. To install it, open Settings, then Updates." {
		t.Errorf("notification = %+v", n)
	}
	if err := services.CheckRoute(updatesRoute); err != nil {
		t.Errorf("route %s: %v", updatesRoute, err)
	}
}

func TestNeedDaemonRestart(t *testing.T) {
	for _, c := range []struct {
		st   services.DaemonState
		want bool
	}{
		{services.DaemonState{Connected: true, Version: "1.4.0"}, true},
		{services.DaemonState{Connected: true, Version: "1.5.0"}, false},
		{services.DaemonState{Connected: true}, false},
		{services.DaemonState{Version: "1.4.0"}, false},
	} {
		if got := needDaemonRestart(c.st, "1.5.0"); got != c.want {
			t.Errorf("needDaemonRestart(%+v) = %v, want %v", c.st, got, c.want)
		}
	}
}

// The app talks only to the local daemon: Run refuses a remote host before
// it makes a client or a window.
func TestRunRefusesRemoteHost(t *testing.T) {
	for _, host := range []string{"ssh://me@server", "tcp://server:7443", " SSH://me@server", "Tcp://server:7443", "buildserver"} {
		err := Run(Config{Host: host})
		if err == nil || !strings.Contains(err.Error(), "only to the local daemon") || !errors.Is(err, ErrRemoteHost) {
			t.Errorf("Run(%q) error = %v", host, err)
		}
		if err != nil && strings.Contains(err.Error(), "server") {
			t.Errorf("the error of Run(%q) quotes the host: %v", host, err)
		}
	}
}

func TestCheckLocalHost(t *testing.T) {
	for _, host := range []string{"", "local", " local ", "unix:///run/user/1000/sandpit/sandpitd.sock", "/run/user/1000/sandpit/sandpitd.sock", `npipe:////./pipe/sandpitd`} {
		if err := CheckLocalHost(host); err != nil {
			t.Errorf("CheckLocalHost(%q) = %v, want nil", host, err)
		}
	}
	// A name with no ":", "/" or "\" is a saved host of the CLI, which
	// is always a remote daemon.
	for _, host := range []string{"ssh://me@server", "tcp://server:7443", "SSH://server", "\tTCP://server:1", "https://server", "http://127.0.0.1:7780", "HTTPS://server", "build", "prod-1.example"} {
		if err := CheckLocalHost(host); !errors.Is(err, ErrRemoteHost) {
			t.Errorf("CheckLocalHost(%q) = %v, want ErrRemoteHost", host, err)
		}
	}
}
