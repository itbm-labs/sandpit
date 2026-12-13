// Package app wires the desktop app with Wails: the bound services, the
// main window, the native dialogs, the start at login, the event
// forwarder and the attach stream of package bridge, and the security
// parts of package security (the asset middleware and the log filter).
// With package main, it is the only package that imports Wails. The other
// packages take small interfaces, so that their tests need no GTK.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/itbm/sandpit/desktop/frontend"
	"github.com/itbm/sandpit/desktop/internal/bridge"
	"github.com/itbm/sandpit/desktop/internal/security"
	"github.com/itbm/sandpit/desktop/internal/services"
	"github.com/itbm/sandpit/pkg/client"
)

// Names of the app.
const (
	// AppID is the application ID. On Linux, it is the GTK application ID
	// and the D-Bus name of the app.
	AppID = "io.github.itbm.sandpit.desktop"
	// ProgramName is the name of the program for the window manager.
	ProgramName = "sandpit-desktop"
	// MainWindow is the name of the main window.
	MainWindow = "main"
)

// dialogWait is the longest time that a confirmation dialog waits for the
// user.
const dialogWait = 10 * time.Minute

// forwarderStopWait is the longest time that the shutdown waits for the
// event forwarder to send its last batch and stop.
const forwarderStopWait = 2 * time.Second

// Config is the configuration of a run of the app.
type Config struct {
	// Host is the daemon host (--host). Empty: the local daemon of this
	// user.
	Host string
	// Hidden starts the app with no visible window.
	Hidden bool
	// Version is the version of the app.
	Version string
	// Commit is the Git commit of the app.
	Commit string
}

func init() {
	// Wails needs the data type of each event before the app starts.
	application.RegisterEvent[services.BuildEvent](services.EventBuild)
	application.RegisterEvent[bridge.EventBatch](bridge.EventEvents)
	application.RegisterEvent[services.DaemonState](bridge.EventDaemon)
}

// Run starts the app and returns when it ends.
func Run(cfg Config) error {
	c, err := client.New(cfg.Host, client.WithUserAgent("sandpit-desktop/"+cfg.Version))
	if err != nil {
		return fmt.Errorf("cannot use the daemon host: %w", err)
	}
	w := &wiring{}
	set, err := services.New(services.Deps{
		Client:    c,
		Host:      cfg.Host,
		Dialogs:   w,
		Windows:   w,
		Emitter:   w,
		Autostart: w,
		Version:   cfg.Version,
		Commit:    cfg.Commit,
	})
	if err != nil {
		return err
	}
	opts := Options(set)
	app := application.New(opts)
	w.setApp(app)

	// The attach stream connects the terminals of the page to command
	// sessions. It accepts only the sessions of set.Execs.
	attach := bridge.NewAttachHandler(c, set.Execs, opts.Logger)
	app.HandleStream(services.StreamAttach, func(sc *application.StreamConn) { attach.Serve(sc) })

	// The forwarder sends the events of the daemon to the page. It starts
	// with the app and stops at shutdown.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fwd := bridge.NewForwarder(c, w, opts.Logger)
	fwdDone := make(chan struct{})
	var startOnce sync.Once
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		startOnce.Do(func() {
			go func() {
				defer close(fwdDone)
				fwd.Run(ctx)
			}()
		})
	})
	app.OnShutdown(func() {
		cancel()
		// The shutdown tasks run on the main thread. Wait only a short
		// time: a subscriber of the forwarder that waits for the main
		// thread must not block the shutdown. When the forwarder did not
		// start, do not wait.
		startOnce.Do(func() { close(fwdDone) })
		select {
		case <-fwdDone:
		case <-time.After(forwarderStopWait):
		}
	})

	w.setMain(app.Window.NewWithOptions(MainWindowOptions(cfg.Hidden)))
	return app.Run()
}

// Options returns the options of the Wails application for a set of
// services. Every service of the set is bound, and nothing else.
func Options(set *services.Set) application.Options {
	return application.Options{
		Name:        "Sandpit",
		Description: "Run AI coding agents in sandboxes",
		Services: []application.Service{
			application.NewService(set.Sandbox),
			application.NewService(set.Terminal),
			application.NewService(set.Network),
			application.NewService(set.Approval),
			application.NewService(set.Secret),
			application.NewService(set.Template),
			application.NewService(set.System),
			application.NewService(set.Prefs),
			application.NewService(set.App),
		},
		MarshalError: services.MarshalError,
		// Info and higher only: Wails logs the arguments of each call at
		// the debug level, and an argument can be a secret value. The log
		// handler also drops these records at all levels.
		LogLevel: slog.LevelInfo,
		Logger:   NewLogger(os.Stderr),
		Assets: application.AssetOptions{
			Handler: AssetHandler(),
			// The middleware sets the Content-Security-Policy, refuses
			// frames and lets through only the runtime calls that the
			// app uses.
			Middleware:     security.Middleware,
			DisableLogging: true,
		},
		Linux: application.LinuxOptions{
			ProgramName:   ProgramName,
			ApplicationID: AppID,
		},
	}
}

// NewLogger returns the logger of the app. It writes text records of the
// level info and higher to w, through the log filter of package security:
// the Wails records about bound calls and runtime calls never reach w.
func NewLogger(w io.Writer) *slog.Logger {
	return slog.New(security.NewLogHandler(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo})))
}

// AssetHandler serves the built front end, or the placeholder page when
// the front end is not built.
func AssetHandler() http.Handler {
	if frontend.Built() {
		return application.AssetFileServerFS(frontend.FS())
	}
	return frontend.PlaceholderHandler()
}

// MainWindowOptions returns the options of the main window. The window
// refuses the camera, the microphone, the location, web notifications and
// clipboard reads.
func MainWindowOptions(hidden bool) application.WebviewWindowOptions {
	return application.WebviewWindowOptions{
		Name:      MainWindow,
		Title:     "Sandpit",
		Width:     1200,
		Height:    800,
		MinWidth:  800,
		MinHeight: 500,
		URL:       "/",
		Hidden:    hidden,
		Permissions: map[application.PermissionType]application.Permission{
			application.PermissionMicrophone:    application.PermissionDeny,
			application.PermissionCamera:        application.PermissionDeny,
			application.PermissionGeolocation:   application.PermissionDeny,
			application.PermissionNotifications: application.PermissionDeny,
			application.PermissionClipboardRead: application.PermissionDeny,
		},
	}
}

// wiring gives the services the parts of Wails that they use.
type wiring struct {
	mu   sync.Mutex
	app  *application.App
	main *application.WebviewWindow
}

func (w *wiring) setApp(a *application.App) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.app = a
}

func (w *wiring) setMain(win *application.WebviewWindow) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.main = win
}

func (w *wiring) get() (*application.App, *application.WebviewWindow) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.app, w.main
}

var errNotStarted = errors.New("the app has not started")

// Emit sends an event to the front end.
func (w *wiring) Emit(name string, data any) {
	if app, _ := w.get(); app != nil {
		app.Event.Emit(name, data)
	}
}

// Confirm shows a native question dialog with the buttons okLabel and
// Cancel. Cancel is the default button, so that Enter does not agree.
func (w *wiring) Confirm(ctx context.Context, title, message, okLabel string) (bool, error) {
	app, win := w.get()
	if app == nil {
		return false, errNotStarted
	}
	answer := make(chan bool, 1)
	send := func(v bool) {
		select {
		case answer <- v:
		default:
		}
	}
	dlg := app.Dialog.Question().SetTitle(title).SetMessage(message)
	dlg.AddButton(okLabel).OnClick(func() { send(true) })
	cancel := dlg.AddButton("Cancel").OnClick(func() { send(false) })
	dlg.SetDefaultButton(cancel)
	dlg.SetCancelButton(cancel)
	if win != nil {
		dlg.AttachToWindow(win)
	}
	dlg.Show()
	t := time.NewTimer(dialogWait)
	defer t.Stop()
	select {
	case v := <-answer:
		return v, nil
	case <-ctx.Done():
		return false, ctx.Err()
	case <-t.C:
		return false, context.DeadlineExceeded
	}
}

// PickFolder shows a native dialog that selects one folder.
func (w *wiring) PickFolder(_ context.Context, title string) (string, error) {
	app, win := w.get()
	if app == nil {
		return "", errNotStarted
	}
	dlg := app.Dialog.OpenFile().CanChooseDirectories(true).CanChooseFiles(false).CanCreateDirectories(true).SetTitle(title)
	if win != nil {
		dlg.AttachToWindow(win)
	}
	return dlg.PromptForSingleSelection()
}

// PickFile shows a native dialog that selects one file.
func (w *wiring) PickFile(_ context.Context, title string) (string, error) {
	app, win := w.get()
	if app == nil {
		return "", errNotStarted
	}
	dlg := app.Dialog.OpenFile().CanChooseFiles(true).CanChooseDirectories(false).SetTitle(title)
	if win != nil {
		dlg.AttachToWindow(win)
	}
	return dlg.PromptForSingleSelection()
}

// ShowMain shows the main window at a route of the front end. The route is
// checked with services.CheckRoute, and goes into the script as a JSON
// string.
func (w *wiring) ShowMain(route string) error {
	if err := services.CheckRoute(route); err != nil {
		return err
	}
	_, win := w.get()
	if win == nil {
		return errNotStarted
	}
	if route != "" {
		js, err := json.Marshal("#/" + strings.TrimPrefix(route, "/"))
		if err != nil {
			return err
		}
		win.ExecJS("window.location.hash = " + string(js) + ";")
	}
	win.Show()
	win.Focus()
	return nil
}

// Enable makes the app start at login.
func (w *wiring) Enable() error {
	app, _ := w.get()
	if app == nil {
		return errNotStarted
	}
	return app.Autostart.Enable()
}

// Disable stops the start at login.
func (w *wiring) Disable() error {
	app, _ := w.get()
	if app == nil {
		return errNotStarted
	}
	return app.Autostart.Disable()
}
