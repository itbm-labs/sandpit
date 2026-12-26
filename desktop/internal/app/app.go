// Package app wires the desktop app with Wails: the bound services, the
// main window, the native dialogs, the start at login, the event
// forwarder, the attach stream and the display stream of package bridge,
// and the security parts of package security (the asset middleware and
// the log filter).
// It also wires the tray icon (package tray), the approval window and
// the approval queue (package approvalui), the notifications about the
// agents (package agentui), and the native notifications (package notify
// on Linux, the Wails notifications service on macOS and Windows). It
// connects the updater of package update to the Wails updater, and asks to
// restart the daemon after an update on macOS. With package main, it is the
// only package that imports Wails. The other packages take small
// interfaces, so that their tests need no GTK.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/itbm-labs/sandpit/desktop/frontend"
	"github.com/itbm-labs/sandpit/desktop/internal/agentui"
	"github.com/itbm-labs/sandpit/desktop/internal/approvalui"
	"github.com/itbm-labs/sandpit/desktop/internal/bridge"
	"github.com/itbm-labs/sandpit/desktop/internal/notify"
	"github.com/itbm-labs/sandpit/desktop/internal/security"
	"github.com/itbm-labs/sandpit/desktop/internal/services"
	"github.com/itbm-labs/sandpit/desktop/internal/tray"
	"github.com/itbm-labs/sandpit/desktop/internal/update"
	"github.com/itbm-labs/sandpit/internal/editor"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Names of the app.
const (
	// AppID is the application ID. On Linux, it is the GTK application ID
	// and the D-Bus name of the app. It has an underscore, because AppStream
	// does not accept a hyphen. The bundle ID on macOS does not permit an
	// underscore, so it has the hyphen.
	AppID = "io.github.itbm_labs.sandpit.desktop"
	// ProgramName is the name of the program for the window manager.
	ProgramName = "sandpit-desktop"
	// MainWindow is the name of the main window.
	MainWindow = "main"
	// ApprovalWindow is the name of the approval window.
	ApprovalWindow = "approval"
	// trayLabel is the title of the tray icon.
	trayLabel = "Sandpit"
	// notificationCategory is the category of the approval notifications
	// on macOS and Windows. It has the actions allow-once and deny.
	notificationCategory = "sandpit-approval"
	// notificationDenyCategory is the category of the notifications that
	// can only deny, for example a browser request: the user must see its
	// full URL in the approval window before an allow.
	notificationDenyCategory = "sandpit-deny"
	// updateNotificationID is the ID of the notification that tells that
	// an update is available.
	updateNotificationID = "update-available"
	// updatesRoute is the route of the Updates part of the Settings
	// screen.
	updatesRoute = "/settings/updates"
)

// daemonWait is the longest time that the app waits for the daemon after
// an update, before it asks to restart the daemon.
const daemonWait = 30 * time.Second

// trayWait is the longest time that the app waits for its tray icon to
// start.
const trayWait = 5 * time.Second

// openAgentWait is the longest time that a click on a notification waits
// for the daemon.
const openAgentWait = 5 * time.Second

// approvalOffset is the space in pixels between the tray icon and the
// approval window on macOS and Windows.
const approvalOffset = 8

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
	application.RegisterEvent[services.BuildEvent](services.EventKitBuild)
	application.RegisterEvent[bridge.EventBatch](bridge.EventEvents)
	application.RegisterEvent[services.DaemonState](bridge.EventDaemon)
	application.RegisterEvent[services.DaemonStart](services.EventDaemonStart)
	application.RegisterEvent[services.Job](services.EventJob)
	application.RegisterEvent[services.ApprovalQueue](services.EventApprovals)
}

// ErrRemoteHost tells that a daemon host is a remote daemon: a host of
// client.IsRemoteHost, or the name of a saved host of the CLI (sandpit
// host).
// The desktop app connects only to the local daemon of this user, so that
// no token or TLS key goes into the app.
var ErrRemoteHost = errors.New("the desktop app connects only to the local daemon of this user, not to a remote daemon (an ssh://, tcp://, https:// or http:// host, or a saved host of sandpit host)")

// CheckLocalHost checks that a daemon host selects a local daemon: no
// host, the name "local" (the local daemon, as in the CLI), a unix:// or a
// npipe:// host, or a socket path. It refuses an ssh://, a tcp://, an
// https:// or an http:// host, also with upper case letters in the scheme,
// and the name of a saved host of the CLI, which is always a remote daemon,
// with ErrRemoteHost. The error does not quote the host.
func CheckLocalHost(host string) error {
	h := strings.TrimSpace(host)
	if client.IsRemoteHost(strings.ToLower(h)) || isSavedHostName(h) {
		return ErrRemoteHost
	}
	return nil
}

// isSavedHostName tells if a host value is the name of a saved host of the
// CLI: a value that is not "local" and has no ":", "/" or "\" (the rule of
// "sandpit --host"). "sandpit host add" saves only remote hosts.
func isSavedHostName(h string) bool {
	return h != "" && h != editor.LocalHost && !strings.ContainsAny(h, `:/\`)
}

// Run starts the app and returns when it ends.
func Run(cfg Config) error {
	// The app talks only to the local daemon of this user.
	if err := CheckLocalHost(cfg.Host); err != nil {
		return fmt.Errorf("cannot use the daemon host: %w; use a unix:// or npipe:// host, or no host", err)
	}
	// "local" is the local daemon, as in the CLI.
	if strings.TrimSpace(cfg.Host) == editor.LocalHost {
		cfg.Host = ""
	}
	c, err := client.New(cfg.Host,
		client.WithUserAgent("sandpit-desktop/"+cfg.Version),
		// The terminal of the app (xterm.js) shows 24-bit colours.
		client.WithTerminal(map[string]string{"COLORTERM": "truecolor"}))
	if err != nil {
		return fmt.Errorf("cannot use the daemon host: %w", err)
	}
	w := &wiring{}
	set, err := services.New(services.Deps{
		Client:    c,
		Host:      cfg.Host,
		Dialogs:   w,
		Clipboard: w,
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
	logger := opts.Logger
	// Only a test build (tag desktope2e) has a test hook. It can change
	// the options, and it gets the app before the app runs.
	var hookApp func(*application.App)
	if testHook != nil {
		hookApp = testHook(&opts, logger)
	}
	// On Linux, the tray icon needs a tray host on the session bus, and
	// the single instance lock needs the session bus.
	hasTray := tray.Available()
	single := tray.SessionBus()
	if single {
		opts.SingleInstance = &application.SingleInstanceOptions{
			UniqueID: AppID,
			// A second start of the app shows the main window of the first
			// one. The data of the second start is not used.
			OnSecondInstanceLaunch: func(application.SecondInstanceData) {
				if err := w.ShowMain(""); err != nil {
					logger.Info("The app cannot show the main window.", "error", err)
				}
			},
		}
	}
	// The app ends with "Quit Sandpit", or when the user closes the main
	// window and close_to_tray is off. It does not end when its last
	// window closes.
	opts.Linux.DisableQuitOnLastWindowClosed = true
	opts.Windows.DisableQuitOnLastWindowClosed = true
	app := application.New(opts)
	w.setApp(app)

	// The attach stream connects the terminals of the page to command
	// sessions. It accepts only the sessions of set.Execs.
	attach := bridge.NewAttachHandler(c, set.Execs, logger)
	app.HandleStream(services.StreamAttach, func(sc *application.StreamConn) { attach.Serve(sc) })
	// The display stream connects the VNC client of the page to the
	// display of a sandbox. It accepts only the sessions of set.Displays.
	display := bridge.NewDisplayHandler(set.Displays, logger)
	app.HandleStream(services.StreamDisplay, func(sc *application.StreamConn) { display.Serve(sc) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The notifications: package notify on Linux, the notifications
	// service of Wails on macOS and Windows. The service is not bound, so
	// the page cannot send notifications.
	var notifier notify.Notifier
	var wn *wailsNotifier
	if runtime.GOOS == "linux" {
		if single {
			if d, err := notify.ConnectDBus(trayLabel); err == nil {
				notifier = d
			} else {
				logger.Info("The app cannot send notifications.", "error", security.CleanText(err.Error(), 300))
			}
		}
	} else {
		wn = &wailsNotifier{svc: notifications.New()}
		notifier = wn
	}
	// The notifications about the agents and the tasks. A click on one shows
	// the terminal of its sandbox, or its task. A click on the update notification shows the Updates
	// part of the Settings screen. The actions of the other notifications
	// go to the approval queue.
	var agents *agentui.Controller
	if notifier != nil {
		agents = agentui.New(agentui.Options{
			Notifier: notifier,
			Enabled:  func() bool { return set.Prefs.Get(ctx).Prefs.Notifications },
			Open:     func(name string) { openAgent(ctx, c, w, name) },
			OpenTask: func(name string) { openTask(ctx, c, w, name) },
			Logger:   logger,
		})
		notifier = &routedNotifier{Notifier: notifier, onAgent: agents.HandleAction, onUpdate: func() {
			go func() { _ = w.ShowMain(updatesRoute) }()
		}}
	}

	// The updater. It looks for new versions only when the build has a
	// release key and the update channel is not off.
	upd := newUpdater(ctx, app, set, cfg, notifier, logger)

	// The tray icon. It starts when the app starts, with the title, the
	// icon and the tooltip that it has now.
	var trayIcon *application.SystemTray
	if hasTray {
		trayIcon = app.SystemTray.New()
		trayIcon.SetTooltip(tray.Tooltip(false, 0, 0, 0))
		if runtime.GOOS == "darwin" {
			// macOS shows the label next to the icon in the menu bar. The
			// tray controller sets it to the number of running sandboxes.
			trayIcon.SetTemplateIcon(tray.RenderTemplate(0))
		} else {
			trayIcon.SetLabel(trayLabel)
			trayIcon.SetIcon(tray.Render(0, 0, false))
			// A click on the icon shows the main window. The menu opens
			// with the other button.
			trayIcon.OnClick(func() { _ = w.ShowMain("") })
		}
	}

	// The approval window and the approval queue.
	approvalWin := app.Window.NewWithOptions(ApprovalWindowOptions())
	var trayCtl *tray.Controller
	queue := approvalui.New(approvalui.Options{
		Client:   c,
		Window:   &approvalWindow{win: approvalWin, tray: trayIcon},
		Notifier: notifier,
		Notifications: func() bool {
			return set.Prefs.Get(ctx).Prefs.Notifications
		},
		OnChange: func(n int) {
			if trayCtl != nil {
				trayCtl.SetPending(n)
			}
		},
		OnQueue:  func(q services.ApprovalQueue) { w.Emit(services.EventApprovals, q) },
		ShowMain: func() { _ = w.ShowMain("/approvals") },
		Tray:     hasTray,
		Logger:   logger,
	})
	services.UseApprovalQueue(set.Approval, queue)
	// Closing the approval window hides it. The items stay in the queue
	// and in the Approvals view.
	approvalWin.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		approvalWin.Hide()
		queue.WindowHidden()
	})
	showApprovals := func() {
		if !queue.ShowWindow() {
			_ = w.ShowMain("/approvals")
		}
	}

	if trayIcon != nil {
		trayCtl = tray.New(tray.Options{
			UI: &trayUI{t: trayIcon},
			Actions: tray.Actions{
				ShowMain:      func(route string) { _ = w.ShowMain(route) },
				ShowApprovals: showApprovals,
				OpenFolder: func(id string) {
					logAction(logger, set.Sandbox.OpenFolder(ctx, id))
				},
				Start: func(id string) {
					_, err := set.Sandbox.Start(ctx, id)
					logAction(logger, err)
				},
				Stop: func(id string) {
					_, err := set.Sandbox.Stop(ctx, id)
					logAction(logger, err)
				},
				Quit: app.Quit,
			},
			List: func(ctx context.Context) ([]api.Sandbox, error) {
				return c.ListSandboxes(ctx, nil)
			},
			Logger: logger,
		})
		app.Event.OnApplicationEvent(events.Common.ThemeChanged, func(e *application.ApplicationEvent) {
			trayCtl.SetDark(e.Context().IsDarkMode())
		})
	}

	// The forwarder sends the events of the daemon to the page, the
	// approval queue, the tray and the notifications about the agents. It
	// starts with the app and stops at shutdown. Its callbacks run on its
	// goroutine and never block.
	fwd := bridge.NewForwarder(c, w, logger)
	// While the app can send notifications, the daemon sends none. The app
	// tells it so also when the user turned the notifications of the app
	// off: then the user wants none on this desktop.
	fwd.ShowsNotifications = func() bool { return agents != nil && (wn == nil || wn.ready.Load()) }
	fwd.Subscribe(func(ev api.Event) {
		queue.HandleEvent(ev)
		if agents != nil {
			agents.HandleEvent(ev)
		}
		if trayCtl != nil {
			trayCtl.HandleEvent(ev)
		}
	})
	fwd.OnState(func(st services.DaemonState) {
		queue.HandleState(st.Connected)
		if trayCtl != nil {
			trayCtl.SetConnected(st.Connected)
		}
	})
	fwdDone := make(chan struct{})
	var startOnce sync.Once
	app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		startOnce.Do(func() {
			go func() {
				defer close(fwdDone)
				fwd.Run(ctx)
			}()
			go queue.Run(ctx)
			if agents != nil {
				go agents.Run(ctx)
			}
			go services.SampleUsage(ctx, set.Sandbox)
			go func() {
				if err := services.AutoStartDaemon(ctx, set.System); err != nil && ctx.Err() == nil {
					logger.Warn("The app cannot start the daemon.", "error", security.CleanText(err.Error(), 300))
				}
			}()
			if wn != nil {
				go func() {
					wn.start(logger)
					if wn.ready.Load() {
						// Tell the daemon that the app shows the
						// notifications from now.
						fwd.Refresh()
					}
				}()
			}
			if trayCtl != nil {
				go startTray(ctx, app, trayCtl, logger)
			}
			if upd != nil {
				go upd.Run(ctx)
				go afterUpdate(ctx, upd, set, w, cfg.Version, logger)
			}
		})
	})
	// On macOS, a click on the Dock icon shows the main window.
	app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(*application.ApplicationEvent) {
		go func() { _ = w.ShowMain("") }()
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
		if notifier != nil {
			_ = notifier.Close()
		}
		set.Displays.CloseAll()
	})

	mainWin := app.Window.NewWithOptions(MainWindowOptions(cfg.Hidden))
	w.setMain(mainWin)
	// Closing the main window hides it when close_to_tray is on and the
	// user can show it again: from the tray icon, or with a second start
	// of the app. Otherwise it ends the app.
	var noted atomic.Bool
	mainWin.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		if !set.Prefs.Get(ctx).Prefs.CloseToTray || !(hasTray || single) {
			go app.Quit()
			return
		}
		mainWin.Hide()
		if !hasTray && noted.CompareAndSwap(false, true) {
			go w.closeNote()
		}
	})
	if hookApp != nil {
		hookApp(app)
	}
	return app.Run()
}

// testHook installs the test hook of the end-to-end tests. It is nil,
// except in a build with the tag desktope2e (e2ehook.go). Release builds
// never have that tag (make desktop-check-release).
var testHook func(opts *application.Options, logger *slog.Logger) func(*application.App)

// newUpdater makes the updater of the app and connects it to the
// UpdateService. It returns nil when the updater cannot start.
func newUpdater(ctx context.Context, app *application.App, set *services.Set, cfg Config, notifier notify.Notifier, logger *slog.Logger) *update.Manager {
	key, err := update.BuildKey()
	if err != nil && !errors.Is(err, update.ErrNoKey) {
		logger.Warn("The release key of this build is not valid, so updates are off.")
	}
	stateDir := ""
	if p, err := paths.Default(); err == nil {
		stateDir = p.StateDir
	}
	upd, err := update.New(update.Options{
		Engine:    app.Updater,
		Version:   cfg.Version,
		PublicKey: key,
		Channel:   func() string { return set.Prefs.Get(ctx).Prefs.UpdateChannel },
		StateDir:  stateDir,
		OnAvailable: func(r update.Release) {
			if notifier != nil && set.Prefs.Get(ctx).Prefs.Notifications {
				_ = notifier.Send(updateNotification(r, notifier.Markup()))
			}
		},
		Logger: logger,
	})
	if err != nil {
		logger.Warn("The updater cannot start.", "error", security.CleanText(err.Error(), 300))
		return nil
	}
	services.UseUpdater(set.Update, upd)
	return upd
}

// updateNotification is the notification that tells that an update is
// available.
func updateNotification(r update.Release, markup bool) notify.Notification {
	return notify.Notification{
		ID:    updateNotificationID,
		Title: "Sandpit update",
		Body:  notify.Text("Sandpit "+r.Version+" is available. To install it, open Settings, then Updates.", 300, markup),
	}
}

// openAgent shows the terminal of the sandbox name in the main window. The
// routes of the page have the ID of a sandbox. When the sandbox is not
// there any more, the window shows the list of the sandboxes.
func openAgent(ctx context.Context, c *client.Client, windows services.Windows, name string) {
	ctx, cancel := context.WithTimeout(ctx, openAgentWait)
	defer cancel()
	route := "/sandboxes"
	if sb, err := c.GetSandbox(ctx, name); err == nil {
		route = "/sandboxes/" + url.PathEscape(sb.Id) + "/terminal"
	}
	_ = windows.ShowMain(route)
}

// openTask shows the task name in the main window, for a click on a
// notification. When the task is gone, it shows the list.
func openTask(ctx context.Context, c *client.Client, windows services.Windows, name string) {
	ctx, cancel := context.WithTimeout(ctx, openAgentWait)
	defer cancel()
	route := "/tasks"
	if t, err := c.GetTask(ctx, name); err == nil {
		route += "/" + url.PathEscape(t.Id)
	}
	_ = windows.ShowMain(route)
}

// routedNotifier sends a click on the update notification to onUpdate, the
// actions of the notifications about the agents to onAgent, and the other
// actions to the function of OnAction.
type routedNotifier struct {
	notify.Notifier
	onUpdate func()
	// onAgent returns false for a notification that is not about an agent.
	onAgent func(id, action string) bool
}

// OnAction sets the function that gets the actions of the other
// notifications.
func (r *routedNotifier) OnAction(fn func(id, action string)) {
	r.Notifier.OnAction(func(id, action string) {
		if id == updateNotificationID {
			if action == notify.ActionDefault {
				r.onUpdate()
			}
			return
		}
		if r.onAgent != nil && r.onAgent(id, action) {
			return
		}
		if fn != nil {
			fn(id, action)
		}
	})
}

// afterUpdate runs at the first start of the app after an update. On
// macOS, the app bundle holds the daemon, so the update also changed the
// program of the daemon, but the daemon that runs is the old one. The app
// asks the user to restart the daemon. The sandboxes keep running.
func afterUpdate(ctx context.Context, upd *update.Manager, set *services.Set, dialogs services.Dialogs, version string, logger *slog.Logger) {
	from, ok := upd.AfterUpdate()
	if !ok || runtime.GOOS != "darwin" {
		return
	}
	deadline := time.Now().Add(daemonWait)
	st := set.System.State(ctx)
	for !st.Connected && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
		st = set.System.State(ctx)
	}
	if !needDaemonRestart(st, version) {
		return
	}
	yes, err := dialogs.Confirm(ctx, "Restart the daemon",
		fmt.Sprintf("Sandpit was updated from version %s to %s. The daemon still runs version %s. "+
			"Restart the daemon now to use the new version? The sandboxes keep running.",
			from, version, security.CleanText(st.Version, update.MaxVersion)),
		"Restart the daemon")
	if err != nil || !yes {
		return
	}
	if _, err := set.System.RestartDaemon(ctx); err != nil {
		logger.Info("The app cannot restart the daemon.", "error", security.CleanText(services.AsError(err).Message, 300))
	}
}

// needDaemonRestart tells if the daemon that runs has another version than
// the app.
func needDaemonRestart(st services.DaemonState, version string) bool {
	return st.Connected && st.Version != "" && st.Version != version
}

// startTray starts the tray controller when the tray icon is ready. The
// Wails tray starts on a goroutine of its own when the app starts, and a
// change of the icon before it is ready can stop the app.
func startTray(ctx context.Context, app *application.App, ctl *tray.Controller, logger *slog.Logger) {
	wctx, cancel := context.WithTimeout(ctx, trayWait)
	ok := tray.WaitItem(wctx)
	cancel()
	if !ok {
		logger.Warn("The tray icon did not start.")
		return
	}
	// The tray starts on the main thread. This call returns after the
	// work that waits for the main thread.
	time.Sleep(100 * time.Millisecond)
	application.InvokeSync(func() {})
	ctl.SetDark(app.Env.IsDarkMode())
	ctl.Run(ctx)
}

// logAction logs the error of a tray action. The error text comes from
// the daemon, so it goes through security.CleanText.
func logAction(logger *slog.Logger, err error) {
	if err != nil {
		logger.Info("The tray action failed.", "error", security.CleanText(services.AsError(err).Message, 300))
	}
}

// boundServices returns the services that the app binds: every service of
// the set, and nothing else. Wails v3.1 uses only the MarshalError function
// of each service for the errors of its methods, not the one of the
// application. A service with no such function sends its errors with the
// field names of the Go type, and the front end then shows a generic text
// in place of the message and the hint.
func boundServices(set *services.Set) []application.Service {
	o := application.ServiceOptions{MarshalError: services.MarshalError}
	// The binding generator reads these calls, so each service has its own
	// call.
	return []application.Service{
		application.NewServiceWithOptions(set.Sandbox, o),
		application.NewServiceWithOptions(set.Terminal, o),
		application.NewServiceWithOptions(set.Network, o),
		application.NewServiceWithOptions(set.Approval, o),
		application.NewServiceWithOptions(set.Secret, o),
		application.NewServiceWithOptions(set.Template, o),
		application.NewServiceWithOptions(set.System, o),
		application.NewServiceWithOptions(set.Prefs, o),
		application.NewServiceWithOptions(set.App, o),
		application.NewServiceWithOptions(set.Update, o),
		application.NewServiceWithOptions(set.Kit, o),
		application.NewServiceWithOptions(set.Mcp, o),
		application.NewServiceWithOptions(set.Display, o),
		application.NewServiceWithOptions(set.Job, o),
		application.NewServiceWithOptions(set.Usage, o),
		application.NewServiceWithOptions(set.History, o),
		application.NewServiceWithOptions(set.Task, o),
	}
}

// Options returns the options of the Wails application for a set of
// services. Every service of the set is bound, and nothing else.
func Options(set *services.Set) application.Options {
	return application.Options{
		Name:         "Sandpit",
		Description:  "Run AI coding agents in sandboxes",
		Services:     boundServices(set),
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
		Name:        MainWindow,
		Title:       "Sandpit",
		Width:       1200,
		Height:      800,
		MinWidth:    800,
		MinHeight:   500,
		URL:         "/",
		Hidden:      hidden,
		Permissions: deniedPermissions(),
	}
}

// ApprovalWindowOptions returns the options of the approval window. It
// starts hidden, stays on top of the other windows, and refuses the same
// permissions as the main window. The page changes the height to fit its
// content (approvalWindow.Grow).
func ApprovalWindowOptions() application.WebviewWindowOptions {
	return application.WebviewWindowOptions{
		Name:        ApprovalWindow,
		Title:       "Sandpit approval",
		Width:       420,
		Height:      340,
		MinWidth:    360,
		MinHeight:   approvalui.MinPageHeight,
		URL:         "/#/approval",
		Hidden:      true,
		AlwaysOnTop: true,
		Permissions: deniedPermissions(),
	}
}

// deniedPermissions refuses the camera, the microphone, the location, web
// notifications and clipboard reads.
func deniedPermissions() map[application.PermissionType]application.Permission {
	return map[application.PermissionType]application.Permission{
		application.PermissionMicrophone:    application.PermissionDeny,
		application.PermissionCamera:        application.PermissionDeny,
		application.PermissionGeolocation:   application.PermissionDeny,
		application.PermissionNotifications: application.PermissionDeny,
		application.PermissionClipboardRead: application.PermissionDeny,
	}
}

// approvalWindow is the approval window of package approvalui. On macOS
// and Windows, it shows next to the tray icon. On Linux, the app cannot
// know where the icon is, so the window shows at the centre of the screen.
type approvalWindow struct {
	win  *application.WebviewWindow
	tray *application.SystemTray
}

// Show shows the window on top of the other windows. The desktop can give
// it the keyboard focus. No button of the page has the focus and the
// buttons stay disabled for a short time, so a key that the user meant
// for another window cannot allow a request.
func (a *approvalWindow) Show() {
	if !a.atTray() {
		a.win.Center()
	}
	a.win.Show()
}

// atTray puts the window next to the tray icon. It returns false when the
// app does not know the place of the icon.
func (a *approvalWindow) atTray() bool {
	return a.tray != nil && (runtime.GOOS == "darwin" || runtime.GOOS == "windows") &&
		a.tray.PositionWindow(a.win, approvalOffset) == nil
}

// Hide hides the window.
func (a *approvalWindow) Hide() { a.win.Hide() }

// Grow changes the height of the window and keeps all of it on the screen,
// because the buttons are at its lower edge.
func (a *approvalWindow) Grow(by int) {
	width, height := a.win.Size()
	if width <= 0 || height <= 0 {
		return
	}
	height = max(height+by, approvalui.MinPageHeight)
	a.win.SetSize(width, height)
	if a.atTray() || !a.win.IsVisible() {
		return
	}
	screen, err := a.win.GetScreen()
	if err != nil || screen == nil {
		return
	}
	x, y := a.win.Position()
	if top := topOnScreen(y, height, screen.WorkArea.Y, screen.WorkArea.Height); top != y {
		a.win.SetPosition(x, top)
	}
}

// topOnScreen returns the top edge of a window that has its place at y, so
// that the lower edge is on the screen. A window that is higher than the
// screen starts at the top edge of the screen.
func topOnScreen(y, height, screenTop, screenHeight int) int {
	if screenHeight <= 0 || y+height <= screenTop+screenHeight {
		return y
	}
	return max(screenTop, screenTop+screenHeight-height)
}

// trayUI is the tray icon of package tray, on the Wails system tray. Each
// call waits for the main thread, so the tray controller calls it from its
// own goroutine.
type trayUI struct {
	t *application.SystemTray
}

func (u *trayUI) SetIcon(png []byte, template bool) {
	if template {
		u.t.SetTemplateIcon(png)
		return
	}
	u.t.SetIcon(png)
}

func (u *trayUI) SetTooltip(text string) { u.t.SetTooltip(text) }

func (u *trayUI) SetLabel(text string) { u.t.SetLabel(text) }

func (u *trayUI) SetMenu(items []tray.MenuItem) {
	m := application.NewMenu()
	addMenuItems(m, items)
	u.t.SetMenu(m)
}

// addMenuItems adds the items of package tray to a Wails menu. The labels
// are clean already (tray.MenuLabel).
func addMenuItems(m *application.Menu, items []tray.MenuItem) {
	for _, it := range items {
		switch {
		case it.Separator:
			m.AddSeparator()
		case len(it.Submenu) > 0:
			addMenuItems(m.AddSubmenu(it.Label), it.Submenu)
		default:
			mi := m.Add(it.Label).SetEnabled(!it.Disabled)
			if act := it.Action; act != nil {
				mi.OnClick(func(*application.Context) { act() })
			}
		}
	}
}

// errNotificationsOff is the error of a notification before the
// notifications service is ready.
var errNotificationsOff = errors.New("the notifications are not ready")

// wailsNotifier sends the notifications of macOS and Windows with the
// notifications service of Wails. The app starts the service itself and
// does not bind it, so the page cannot call it.
type wailsNotifier struct {
	svc   *notifications.NotificationService
	ready atomic.Bool

	mu sync.Mutex
	fn func(id, action string)
}

// start starts the service, asks for the permission on macOS, and
// registers the category of the approval notifications. Until it ends
// with no error, Send refuses each notification.
func (n *wailsNotifier) start(logger *slog.Logger) {
	fail := func(err error) {
		logger.Info("The app cannot send notifications.", "error", security.CleanText(err.Error(), 300))
	}
	if err := n.svc.ServiceStartup(context.Background(), application.ServiceOptions{}); err != nil {
		fail(err)
		return
	}
	if runtime.GOOS == "darwin" {
		ok, err := n.svc.RequestNotificationAuthorization()
		if err == nil && !ok {
			err = errors.New("the user does not allow notifications")
		}
		if err != nil {
			fail(err)
			return
		}
	}
	for _, cat := range []notifications.NotificationCategory{
		{ID: notificationCategory, Actions: []notifications.NotificationAction{
			{ID: notify.ActionAllowOnce, Title: "Allow once"},
			{ID: notify.ActionDeny, Title: "Deny", Destructive: true},
		}},
		{ID: notificationDenyCategory, Actions: []notifications.NotificationAction{
			{ID: notify.ActionDeny, Title: "Deny", Destructive: true},
		}},
	} {
		if err := n.svc.RegisterNotificationCategory(cat); err != nil {
			fail(err)
			return
		}
	}
	n.svc.OnNotificationResponse(n.response)
	n.ready.Store(true)
}

// response takes the action of the user on a notification. Only the
// default action, allow-once and deny go to the approval queue.
func (n *wailsNotifier) response(r notifications.NotificationResult) {
	if r.Error != nil {
		return
	}
	action := r.Response.ActionIdentifier
	switch action {
	case "", notifications.DefaultActionIdentifier:
		action = notify.ActionDefault
	case notify.ActionAllowOnce, notify.ActionDeny:
	default:
		return
	}
	n.mu.Lock()
	fn := n.fn
	n.mu.Unlock()
	if fn != nil {
		fn(r.Response.ID, action)
	}
}

// Send sends a notification. A notification with actions uses the
// category of the approval notifications.
func (n *wailsNotifier) Send(x notify.Notification) error {
	if !n.ready.Load() {
		return errNotificationsOff
	}
	o := notifications.NotificationOptions{ID: x.ID, Title: x.Title, Body: x.Body}
	if x.Urgent {
		o.InterruptionLevel = notifications.InterruptionLevelTimeSensitive
	}
	if o.CategoryID = categoryFor(x.Actions); o.CategoryID != "" {
		return n.svc.SendNotificationWithActions(o)
	}
	return n.svc.SendNotification(o)
}

// categoryFor returns the notification category for the actions of a
// notification: none for no actions, the category with allow-once and
// deny when the actions have allow-once, else the category with deny
// only.
func categoryFor(actions []notify.Action) string {
	switch {
	case len(actions) == 0:
		return ""
	case slices.ContainsFunc(actions, func(a notify.Action) bool { return a.ID == notify.ActionAllowOnce }):
		return notificationCategory
	}
	return notificationDenyCategory
}

// Remove removes a notification.
func (n *wailsNotifier) Remove(id string) error {
	if !n.ready.Load() {
		return nil
	}
	return n.svc.RemoveNotification(id)
}

// OnAction sets the function that gets the actions of the user.
func (n *wailsNotifier) OnAction(fn func(id, action string)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.fn = fn
}

// Markup is false: macOS and Windows show the text as it is.
func (n *wailsNotifier) Markup() bool { return false }

// Close stops the service.
func (n *wailsNotifier) Close() error {
	if !n.ready.Load() {
		return nil
	}
	return n.svc.ServiceShutdown()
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

// Text returns the text of the clipboard, for TerminalService.Paste. The
// page has no other way to read the clipboard: see package security.
func (w *wiring) Text() (string, bool) {
	app, _ := w.get()
	if app == nil {
		return "", false
	}
	return app.Clipboard.Text()
}

// SetText puts a text into the clipboard, for HistoryService.Copy.
func (w *wiring) SetText(text string) bool {
	app, _ := w.get()
	return app != nil && app.Clipboard.SetText(text)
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

// SaveFile shows a native dialog that selects the path of a new file. The
// dialog asks before it replaces a file, or SaveFile asks itself.
func (w *wiring) SaveFile(ctx context.Context, title, name string) (string, error) {
	app, win := w.get()
	if app == nil {
		return "", errNotStarted
	}
	dlg := app.Dialog.SaveFile()
	dlg.SetOptions(&application.SaveFileDialogOptions{Title: title, Filename: name, CanCreateDirectories: true})
	if win != nil {
		dlg.AttachToWindow(win)
	}
	path, err := dlg.PromptForSingleSelection()
	if err != nil || path == "" || saveDialogAsks {
		return path, err
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return path, nil
	}
	yes, err := w.Confirm(ctx, "Replace the file", "The file "+security.CleanText(path, 4096)+" exists. Do you want to replace it?", "Replace")
	if err != nil || !yes {
		return "", err
	}
	return path, nil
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

// closeNote tells the user, once in each run of the app, that the app
// keeps running after the main window closes, because the desktop shows no
// tray icon.
func (w *wiring) closeNote() {
	app, _ := w.get()
	if app == nil {
		return
	}
	dlg := app.Dialog.Question().
		SetTitle("Sandpit keeps running").
		SetMessage("Your desktop shows no tray icon for Sandpit. Sandpit keeps running, so that it can show approvals and notifications. To show the window again, start Sandpit again.")
	dlg.AddButton("Quit Sandpit").OnClick(func() { go app.Quit() })
	keep := dlg.AddButton("Keep running")
	dlg.SetDefaultButton(keep)
	dlg.SetCancelButton(keep)
	dlg.Show()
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
