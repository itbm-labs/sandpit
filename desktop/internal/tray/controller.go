package tray

import (
	"context"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/security"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Times of the controller.
const (
	// DefaultInterval is the shortest time between two changes of the
	// icon or the menu.
	DefaultInterval = 500 * time.Millisecond
	// DefaultRefresh is the time between two lists of the sandboxes when
	// no event asks for one.
	DefaultRefresh = 30 * time.Second
	// listTimeout is the longest time that one list of the sandboxes
	// takes.
	listTimeout = 5 * time.Second
)

// UI is the native tray icon. package app implements it with the Wails
// system tray. The controller calls it only from its own goroutine.
type UI interface {
	// SetIcon sets the icon, a PNG image. template marks a template icon
	// of macOS.
	SetIcon(png []byte, template bool)
	// SetTooltip sets the text that shows when the pointer is on the icon.
	SetTooltip(text string)
	// SetLabel sets the title of the tray item. macOS shows it next to
	// the icon.
	SetLabel(text string)
	// SetMenu replaces the menu.
	SetMenu(items []MenuItem)
}

// Options configure a Controller.
type Options struct {
	// UI is the native tray icon.
	UI UI
	// Actions are the things that the menu does.
	Actions Actions
	// List returns all sandboxes.
	List func(ctx context.Context) ([]api.Sandbox, error)
	// Interval is the shortest time between two changes of the icon or the
	// menu. Zero: DefaultInterval.
	Interval time.Duration
	// Refresh is the time between two lists of the sandboxes. Zero:
	// DefaultRefresh.
	Refresh time.Duration
	// GOOS is the operating system. Empty: runtime.GOOS.
	GOOS string
	// Logger gets the problems of the controller. Nil: no log.
	Logger *slog.Logger
}

// Controller keeps the tray icon, its tooltip and its menu up to date. It
// lists the sandboxes at the start, after each sandbox.state and
// agent.state event and every 30 seconds. It changes the icon and the menu at most every 500 ms,
// and only when they change.
//
// HandleEvent, SetConnected, SetPending and SetDark never block, so the
// event forwarder can call them.
type Controller struct {
	o    Options
	kick chan struct{}

	mu        sync.Mutex
	connected bool
	pending   int
	dark      bool
	needList  bool
	sandboxes []api.Sandbox

	// The state that the UI shows. Only the goroutine of Run uses these.
	iconKey  string
	tooltip  string
	label    string
	menuKey  string
	lastDraw time.Time
}

// New returns a Controller. Call Run to start it.
func New(o Options) *Controller {
	if o.Interval <= 0 {
		o.Interval = DefaultInterval
	}
	if o.Refresh <= 0 {
		o.Refresh = DefaultRefresh
	}
	if o.GOOS == "" {
		o.GOOS = runtime.GOOS
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &Controller{o: o, kick: make(chan struct{}, 1), needList: true}
}

// poke asks the goroutine of Run for an update.
func (c *Controller) poke() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// SetConnected records the connection state of the daemon. After a new
// connection, the controller lists the sandboxes again.
func (c *Controller) SetConnected(connected bool) {
	c.mu.Lock()
	if connected && !c.connected {
		c.needList = true
	}
	if !connected {
		c.sandboxes = nil
	}
	c.connected = connected
	c.mu.Unlock()
	c.poke()
}

// SetPending records the number of approvals that wait.
func (c *Controller) SetPending(n int) {
	c.mu.Lock()
	c.pending = n
	c.mu.Unlock()
	c.poke()
}

// SetDark records the theme of the desktop: true for a dark panel.
func (c *Controller) SetDark(dark bool) {
	c.mu.Lock()
	c.dark = dark
	c.mu.Unlock()
	c.poke()
}

// HandleEvent takes an event of the daemon. A sandbox.state or an
// agent.state event makes the controller list the sandboxes again.
func (c *Controller) HandleEvent(ev api.Event) {
	if ev.Type != "sandbox.state" && ev.Type != "agent.state" {
		return
	}
	c.mu.Lock()
	c.needList = true
	c.mu.Unlock()
	c.poke()
}

// Run updates the tray until ctx ends.
func (c *Controller) Run(ctx context.Context) {
	t := time.NewTicker(c.o.Refresh)
	defer t.Stop()
	c.update(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.kick:
		case <-t.C:
			c.mu.Lock()
			c.needList = true
			c.mu.Unlock()
		}
		if wait := c.o.Interval - time.Since(c.lastDraw); wait > 0 {
			tm := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				tm.Stop()
				return
			case <-tm.C:
			}
		}
		c.update(ctx)
	}
}

// update lists the sandboxes when needed, and changes the parts of the UI
// that changed.
func (c *Controller) update(ctx context.Context) {
	c.mu.Lock()
	list := c.needList && c.connected && c.o.List != nil
	c.needList = false
	c.mu.Unlock()
	if list {
		lctx, cancel := context.WithTimeout(ctx, listTimeout)
		sbs, err := c.o.List(lctx)
		cancel()
		c.mu.Lock()
		if err != nil {
			c.o.Logger.Info("The tray cannot list the sandboxes.", "error", security.CleanText(err.Error(), 300))
		} else if c.connected {
			c.sandboxes = sbs
		}
		c.mu.Unlock()
	}

	c.mu.Lock()
	st := menuState{connected: c.connected, sandboxes: append([]api.Sandbox(nil), c.sandboxes...), pending: c.pending}
	dark := c.dark
	c.mu.Unlock()
	if ctx.Err() != nil {
		return
	}

	running, waiting := countRunning(st.sandboxes), countWaiting(st.sandboxes)
	// The dot of the icon tells that something waits for the user.
	dot := waiting + st.pending
	ui := c.o.UI
	template := c.o.GOOS == "darwin"
	iconKey := CountText(running) + "|" + boolKey(dot > 0) + "|" + boolKey(dark)
	if template {
		iconKey = boolKey(dot > 0) + "|template"
	}
	if iconKey != c.iconKey {
		if template {
			ui.SetIcon(RenderTemplate(dot), true)
		} else {
			ui.SetIcon(Render(running, dot, dark), false)
		}
		c.iconKey = iconKey
	}
	if tip := Tooltip(st.connected, running, waiting, st.pending); tip != c.tooltip {
		ui.SetTooltip(tip)
		c.tooltip = tip
	}
	label := "Sandpit"
	if template {
		// macOS shows the label next to the icon in the menu bar.
		label = CountText(running)
	}
	if label != c.label {
		ui.SetLabel(label)
		c.label = label
	}
	items := buildMenu(st, c.o.Actions, c.o.GOOS)
	if key := menuKey(items); key != c.menuKey {
		ui.SetMenu(items)
		c.menuKey = key
	}
	c.lastDraw = time.Now()
}

func boolKey(b bool) string {
	if b {
		return "1"
	}
	return "0"
}
