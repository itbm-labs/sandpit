// Package approvalui runs the approval queue of the desktop app, the
// approval window and the approval notifications.
//
// The queue holds the items that need the user:
//
//   - the approvals that wait (kinds network, ssh-sign, browser and
//     kit), from the list of the daemon when the app connects, and then
//     from the approval.requested and approval.resolved events;
//   - the credential-misuse alerts, until the user dismisses them;
//   - other alerts, which only the Approvals view of the main window shows;
//   - the login pages that a sandbox asked to open and that the daemon
//     could not open (oauth.browser events with the decision not-opened).
//     The app opens such a page only after a click.
//
// Events can arrive out of order, and the list of the daemon can be older
// than an event. So the queue keys its items by ID, remembers the IDs of
// resolved approvals for a time, and drops a resolve for an unknown ID.
//
// A new item shows the approval window and sends a native notification.
// An approval notification has only the actions "Allow once" and "Deny",
// because a wider scope needs the window. A browser request has only
// "Deny": the user must see its full URL in the window before an allow.
// A kit approval also has only "Deny": the user must see the new
// permissions of the kits in the window before an allow.
// When more than three approvals wait, the app sends one summary
// notification instead. When the queue becomes empty, the window hides.
//
// The window disables its buttons for a short time after it shows
// (DefaultArmDelay). The Go side keeps the same rule for an allow (see
// AllowReady), because a page that an attacker changes could skip it. An
// "Allow once" from a notification in this time shows the window and does
// not answer.
//
// The package does not import Wails: package app gives it a Window and a
// notify.Notifier, so that its tests need no GTK.
package approvalui

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/notify"
	"github.com/itbm-labs/sandpit/desktop/internal/security"
	"github.com/itbm-labs/sandpit/desktop/internal/services"
	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Limits and times of the queue.
const (
	// MaxApprovals is the most approvals in the queue.
	MaxApprovals = 256
	// MaxKitApprovals is the most kit approvals in the queue. A kit
	// approval can hold much more text than other approvals.
	MaxKitApprovals = 16
	// MaxAlerts is the most alerts in the queue. A new alert removes the
	// oldest one.
	MaxAlerts = 50
	// MaxLogins is the most login prompts in the queue.
	MaxLogins = 20
	// LoginTTL is how long a login prompt stays. A guest login waits at
	// most 10 minutes.
	LoginTTL = 10 * time.Minute
	// SummaryAbove is the number of waiting approvals above which the app
	// sends one summary notification, and no notification for each one.
	SummaryAbove = 3
	// DefaultArmDelay is the time after the window shows in which the app
	// refuses an allow.
	DefaultArmDelay = 750 * time.Millisecond
	// maxEventData is the largest data of an event that the queue reads.
	maxEventData = 64 << 10
	// maxApprovalData is the largest data of an approval.requested event
	// that the queue reads. A kit approval can have up to 128 KiB of
	// text, and JSON can escape each byte.
	maxApprovalData = 1 << 20
	// maxTombstones is the most IDs of resolved approvals that the queue
	// remembers.
	maxTombstones = 1024
	// tombstoneTTL is how long the queue remembers a resolved approval.
	tombstoneTTL = 10 * time.Minute
	// expiryGrace is the time after expires_at when the queue removes an
	// approval that got no resolved event.
	expiryGrace = 5 * time.Second
	// listTimeout is the longest time of the list of approvals.
	listTimeout = 10 * time.Second
	// answerTimeout is the longest time of an answer from a notification.
	answerTimeout = 10 * time.Second
	// notifyRate and notifyWindow limit the notifications.
	notifyRate   = 6
	notifyWindow = 10 * time.Second
	// SummaryID is the ID of the summary notification.
	SummaryID = "approval-summary"
	// maxText is the longest text from an event that the queue keeps.
	maxText = 1024
	// maxIDLen is the longest ID of an approval.
	maxIDLen = 256
	// MinPageHeight and MaxPageHeight limit the height of the page in the
	// approval window in pixels. A longer request scrolls; its buttons stay
	// in view.
	MinPageHeight = 240
	MaxPageHeight = 620
)

// Client is the part of the daemon client that the queue uses.
// *client.Client implements it.
type Client interface {
	ListApprovals(ctx context.Context) ([]api.Approval, error)
	AnswerApproval(ctx context.Context, id string, a api.ApprovalAnswer) (*api.Approval, error)
}

// Window is the approval window. package app implements it with a Wails
// window. The controller calls it from the goroutine of Run, and from the
// goroutines of ShowWindow and of the notification actions, so its
// methods must be safe for concurrent use.
type Window interface {
	// Show shows the window on top of the other windows.
	Show()
	// Hide hides the window.
	Hide()
	// Grow changes the height of the window by a number of pixels. A
	// negative number makes the window smaller.
	Grow(by int)
}

// Options configure a Controller.
type Options struct {
	// Client answers approvals and lists them.
	Client Client
	// Window is the approval window. Nil: no window.
	Window Window
	// Notifier sends the notifications. Nil: no notifications.
	Notifier notify.Notifier
	// Notifications tells if the user wants notifications (the
	// preference). Nil: always.
	Notifications func() bool
	// OnChange gets the number of approvals that wait when it changes, for
	// the tray. It runs on the goroutine of Run.
	OnChange func(approvals int)
	// OnQueue gets the state of the queue after it changes, for the
	// pages. It runs on the goroutine of Run, and must not block.
	OnQueue func(services.ApprovalQueue)
	// ShowMain shows the Approvals view of the main window. The controller
	// calls it for a click on a notification of an item that the approval
	// window does not show. Nil: nothing.
	ShowMain func()
	// Tray tells that the desktop shows the tray icon of the app.
	Tray bool
	// ArmDelay is the time after the window shows in which AllowReady is
	// false. Zero: DefaultArmDelay.
	ArmDelay time.Duration
	// Now returns the time. Nil: time.Now.
	Now func() time.Time
	// Logger gets the problems of the controller. Nil: no log.
	Logger *slog.Logger
}

// entry is one item of the queue.
type entry struct {
	item services.ApprovalItem
	// loginURL is the full URL of a login prompt.
	loginURL string
	// expires is the time when the queue removes the item. Zero: never.
	expires time.Time
	// gen is the list generation when the item came from an event.
	gen uint64
	// announced tells that the controller showed the item (window and
	// notification).
	announced bool
	// notified tells that the item has a notification of its own.
	notified bool
	// order keeps the order of arrival.
	order uint64
}

// Controller runs the approval queue. HandleEvent and HandleState never
// block, so the event forwarder can call them. The methods of
// services.ApprovalQueuer are safe for concurrent use.
type Controller struct {
	o       Options
	kick    chan struct{}
	limiter *notify.Limiter

	mu         sync.Mutex
	items      map[string]*entry
	tombstones map[string]time.Time
	order      uint64
	gen        uint64
	connected  bool
	needList   bool
	// version counts the changes of the queue.
	version uint64
	// remove holds the IDs of notifications that the goroutine of Run
	// removes.
	remove []string
	// The state of the window and the notifications. Only the goroutine
	// of Run changes them, under mu.
	windowShown bool
	shownAt     time.Time
	shown       int
	summary     bool
	summaryN    int
	lastCount   int
	// lastVersion is the version that OnQueue got last. Only the goroutine
	// of Run uses it.
	lastVersion uint64
}

// New returns a Controller. Call Run to start it.
func New(o Options) *Controller {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.ArmDelay <= 0 {
		o.ArmDelay = DefaultArmDelay
	}
	c := &Controller{
		o:          o,
		kick:       make(chan struct{}, 1),
		limiter:    notify.NewLimiter(notifyRate, notifyWindow),
		items:      map[string]*entry{},
		tombstones: map[string]time.Time{},
		lastCount:  -1,
	}
	if o.Notifier != nil {
		o.Notifier.OnAction(c.HandleAction)
	}
	return c
}

func (c *Controller) poke() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// HandleState takes the connection state of the daemon. After a new
// connection, the controller lists the approvals again.
func (c *Controller) HandleState(connected bool) {
	c.mu.Lock()
	if connected && !c.connected {
		c.needList = true
	}
	c.connected = connected
	c.mu.Unlock()
	c.poke()
}

// HandleEvent takes an event of the daemon.
func (c *Controller) HandleEvent(ev api.Event) {
	switch ev.Type {
	case "approval.requested", "approval.resolved", "alert", "oauth.browser", "oauth.login":
	default:
		return
	}
	limit := maxEventData
	if ev.Type == "approval.requested" {
		limit = maxApprovalData
	}
	data, err := json.Marshal(ev.Data)
	if err != nil || len(data) > limit {
		return
	}
	sandbox := ""
	if ev.Sandbox != nil {
		sandbox = *ev.Sandbox
	}
	changed := false
	switch ev.Type {
	case "approval.requested":
		var a api.Approval
		if json.Unmarshal(data, &a) == nil {
			changed = c.addApproval(a)
		}
	case "approval.resolved":
		var a api.Approval
		if json.Unmarshal(data, &a) == nil {
			changed = c.resolve(a.Id)
		}
	case "alert":
		changed = c.addAlert(ev.Seq, ev.Time, sandbox, data)
	case "oauth.browser":
		changed = c.addLogin(ev.Seq, ev.Time, sandbox, data)
	case "oauth.login":
		changed = c.loginEnded(sandbox, data)
	}
	if changed {
		c.poke()
	}
}

// validID tells if an ID from the daemon is safe to keep.
func validID(id string) bool {
	if id == "" || len(id) > maxIDLen {
		return false
	}
	return security.CleanText(id, maxIDLen) == id
}

// addApproval adds or updates an approval that waits.
func (c *Controller) addApproval(a api.Approval) bool {
	if !validID(a.Id) || (a.State != "" && a.State != api.ApprovalStatePending) {
		return false
	}
	item := services.ItemForApproval(a)
	switch item.Kind {
	case services.ItemNetwork, services.ItemSSHSign, services.ItemBrowser:
	case services.ItemKit:
		if item.Approval.Kit == nil {
			return false
		}
	default:
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, dead := c.tombstones[a.Id]; dead {
		return false
	}
	c.version++
	if e, ok := c.items[a.Id]; ok {
		e.item = item
		e.expires = a.ExpiresAt
		e.gen = c.gen
		return true
	}
	if c.countLocked(isApproval) >= MaxApprovals {
		return false
	}
	if item.Kind == services.ItemKit && c.countLocked(isKitApproval) >= MaxKitApprovals {
		return false
	}
	c.order++
	c.items[a.Id] = &entry{item: item, expires: a.ExpiresAt, gen: c.gen, order: c.order}
	return true
}

// resolve removes an approval and remembers its ID. A resolve for an
// unknown ID changes nothing in the queue.
func (c *Controller) resolve(id string) bool {
	if !validID(id) {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tombstoneLocked(id)
	e, ok := c.items[id]
	if !ok || !isApproval(e) {
		return false
	}
	c.deleteLocked(id)
	return true
}

func (c *Controller) tombstoneLocked(id string) {
	now := c.o.Now()
	if len(c.tombstones) >= maxTombstones {
		// Forget the oldest IDs.
		var oldest string
		var at time.Time
		for k, t := range c.tombstones {
			if oldest == "" || t.Before(at) {
				oldest, at = k, t
			}
		}
		delete(c.tombstones, oldest)
	}
	c.tombstones[id] = now
}

// deleteLocked removes an item, and its notification later.
func (c *Controller) deleteLocked(id string) {
	e, ok := c.items[id]
	if !ok {
		return
	}
	if e.notified {
		c.remove = append(c.remove, notificationID(id))
	}
	delete(c.items, id)
	c.version++
}

// eventItemID returns the ID of an item that comes from an event: the
// prefix, the sequence number and, when it is set, the time of the event
// in milliseconds. The same event sent again (after a reconnect) gives the
// same ID. A daemon that restarts counts its events from 1 again, so the
// time keeps its items apart from the items of the daemon before.
func eventItemID(prefix string, seq int64, at time.Time) string {
	id := prefix + strconv.FormatInt(seq, 10)
	if !at.IsZero() {
		id += "-" + strconv.FormatInt(at.UnixMilli(), 10)
	}
	return id
}

// alertData is the data of an alert event.
type alertData struct {
	Kind    string            `json:"kind"`
	Message string            `json:"message"`
	Details map[string]string `json:"details"`
}

// addAlert adds an alert. A credential-misuse alert shows in the window.
func (c *Controller) addAlert(seq int64, at time.Time, sandbox string, data []byte) bool {
	var a alertData
	if json.Unmarshal(data, &a) != nil || a.Kind == "" {
		return false
	}
	kind := services.ItemAlert
	if a.Kind == "credential-misuse" {
		kind = services.ItemCredentialMisuse
	}
	if sandbox == "" {
		sandbox = a.Details["sandbox"]
	}
	item := services.ApprovalItem{
		ID:      eventItemID("alert-", seq, at),
		Kind:    kind,
		Sandbox: security.CleanText(sandbox, maxText),
		Time:    at,
		Window:  kind == services.ItemCredentialMisuse,
		Alert: &services.ApprovalAlert{
			Kind:    security.CleanText(a.Kind, 64),
			Message: security.CleanText(a.Message, maxText),
			Host:    security.CleanText(a.Details["host"], maxText),
			Service: security.CleanText(a.Details["service"], maxText),
			Where:   security.CleanText(a.Details["where"], maxText),
		},
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.items[item.ID]; ok {
		return false
	}
	for c.countLocked(isAlert) >= MaxAlerts {
		c.deleteLocked(c.oldestLocked(isAlert))
	}
	c.order++
	c.version++
	c.items[item.ID] = &entry{item: item, order: c.order}
	return true
}

// browserData is the data of an oauth.browser event.
type browserData struct {
	Decision string `json:"decision"`
	Host     string `json:"host"`
	Path     string `json:"path"`
	Login    bool   `json:"login"`
	URL      string `json:"url"`
}

// addLogin adds a login prompt for an oauth.browser event with the
// decision not-opened and a login URL. The URL must pass
// services.CheckLoginURL; the queue keeps its canonical form.
func (c *Controller) addLogin(seq int64, at time.Time, sandbox string, data []byte) bool {
	var b browserData
	if json.Unmarshal(data, &b) != nil || b.Decision != "not-opened" || !b.Login || b.URL == "" {
		return false
	}
	canonical, err := services.CheckLoginURL(b.URL)
	if err != nil {
		c.o.Logger.Info("The app ignored a login page with a bad URL.", "sandbox", security.CleanText(sandbox, 64))
		return false
	}
	now := c.o.Now()
	item := services.ApprovalItem{
		ID:      eventItemID("login-", seq, at),
		Kind:    services.ItemLogin,
		Sandbox: security.CleanText(sandbox, maxText),
		Time:    at,
		Window:  true,
		Login: &services.LoginPrompt{
			Host:      security.CleanText(b.Host, maxText),
			Path:      security.CleanText(b.Path, maxText),
			ExpiresAt: now.Add(LoginTTL),
		},
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.items[item.ID]; ok {
		return false
	}
	for c.countLocked(isLogin) >= MaxLogins {
		c.deleteLocked(c.oldestLocked(isLogin))
	}
	c.order++
	c.version++
	c.items[item.ID] = &entry{item: item, loginURL: canonical, expires: now.Add(LoginTTL), order: c.order}
	return true
}

// loginData is the data of an oauth.login event.
type loginData struct {
	Origin string `json:"origin"`
	State  string `json:"state"`
}

// loginEnded removes the login prompts of a sandbox when its login ends.
func (c *Controller) loginEnded(sandbox string, data []byte) bool {
	var l loginData
	if sandbox == "" || json.Unmarshal(data, &l) != nil || l.Origin != "sandbox" {
		return false
	}
	switch l.State {
	case "succeeded", "failed", "cancelled":
	default:
		return false
	}
	sandbox = security.CleanText(sandbox, maxText)
	c.mu.Lock()
	defer c.mu.Unlock()
	changed := false
	for id, e := range c.items {
		if isLogin(e) && e.item.Sandbox == sandbox {
			c.deleteLocked(id)
			changed = true
		}
	}
	return changed
}

func isApproval(e *entry) bool {
	switch e.item.Kind {
	case services.ItemNetwork, services.ItemSSHSign, services.ItemBrowser, services.ItemKit:
		return true
	}
	return false
}

func isKitApproval(e *entry) bool { return e.item.Kind == services.ItemKit }

func isAlert(e *entry) bool {
	return e.item.Kind == services.ItemAlert || e.item.Kind == services.ItemCredentialMisuse
}

func isLogin(e *entry) bool { return e.item.Kind == services.ItemLogin }

func (c *Controller) countLocked(match func(*entry) bool) int {
	n := 0
	for _, e := range c.items {
		if match(e) {
			n++
		}
	}
	return n
}

func (c *Controller) oldestLocked(match func(*entry) bool) string {
	var id string
	var order uint64
	for k, e := range c.items {
		if match(e) && (id == "" || e.order < order) {
			id, order = k, e.order
		}
	}
	return id
}

// sortedLocked returns the entries, oldest first.
func (c *Controller) sortedLocked() []*entry {
	out := make([]*entry, 0, len(c.items))
	for _, e := range c.items {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].order < out[j].order })
	return out
}

// Snapshot returns the state of the queue (services.ApprovalQueuer).
func (c *Controller) Snapshot() services.ApprovalQueue {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked()
	out := services.ApprovalQueue{
		Items:         make([]services.ApprovalItem, 0, len(c.items)),
		Tray:          c.o.Tray,
		Notifications: c.o.Notifier != nil,
		Shown:         c.shown,
		Limit:         approvals.DefaultMaxPending,
	}
	for _, e := range c.sortedLocked() {
		out.Items = append(out.Items, e.item)
	}
	return out
}

// Dismiss removes an alert or a login prompt (services.ApprovalQueuer).
func (c *Controller) Dismiss(id string) bool {
	c.mu.Lock()
	e, ok := c.items[id]
	if !ok || isApproval(e) {
		c.mu.Unlock()
		return false
	}
	c.deleteLocked(id)
	c.mu.Unlock()
	c.poke()
	return true
}

// LoginURL returns the full URL of a login prompt
// (services.ApprovalQueuer).
func (c *Controller) LoginURL(id string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked()
	e, ok := c.items[id]
	if !ok || !isLogin(e) {
		return "", false
	}
	return e.loginURL, true
}

// Answered removes an approval that the user answered
// (services.ApprovalQueuer).
func (c *Controller) Answered(id string) {
	if c.resolve(id) {
		c.poke()
	}
}

// ApprovalKind returns the kind of an approval (services.ApprovalQueuer).
func (c *Controller) ApprovalKind(id string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.items[id]
	if !ok || !isApproval(e) {
		return "", false
	}
	return e.item.Kind, true
}

// AllowReady tells if an allow can go to the daemon now
// (services.ApprovalQueuer). It is false for ArmDelay after the window
// shows.
func (c *Controller) AllowReady() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.shownAt.IsZero() || c.o.Now().Sub(c.shownAt) >= c.o.ArmDelay
}

// ShowWindow shows the approval window when an item of the window waits.
// It returns false when no such item waits. Call it from a goroutine that
// is not the main thread of the app.
func (c *Controller) ShowWindow() bool {
	c.mu.Lock()
	has := false
	for _, e := range c.items {
		if e.item.Window {
			has = true
			break
		}
	}
	c.mu.Unlock()
	if !has || c.o.Window == nil {
		return false
	}
	c.showWindow()
	return true
}

func (c *Controller) showWindow() {
	c.mu.Lock()
	c.windowShown = true
	c.shownAt = c.o.Now()
	c.shown++
	c.version++
	c.mu.Unlock()
	c.o.Window.Show()
}

// FitWindow gives the page of the approval window the height content, within
// MinPageHeight and MaxPageHeight (services.ApprovalQueuer). view is the
// height that the page has now. Only the page knows it: the size of the window
// also has the title bar on some platforms.
func (c *Controller) FitWindow(content, view int) {
	if c.o.Window == nil || view <= 0 {
		return
	}
	if by := min(max(content, MinPageHeight), MaxPageHeight) - view; by != 0 {
		c.o.Window.Grow(by)
	}
}

// WindowHidden tells the controller that the user closed the approval
// window. The next new item shows it again.
func (c *Controller) WindowHidden() {
	c.mu.Lock()
	c.windowShown = false
	c.mu.Unlock()
}

// HandleAction takes the action of the user on a notification. Allow
// once and deny answer the approval. A click on the body shows the
// window. An allow for a browser request or a kit approval, or an allow
// in the time after the window shows (see AllowReady), shows the window
// and does not answer. It runs the work on a new goroutine, because it can come from
// the goroutine of the Notifier.
func (c *Controller) HandleAction(id, action string) {
	go c.handleAction(id, action)
}

func (c *Controller) handleAction(id, action string) {
	itemID, ok := itemFromNotification(id)
	if action == notify.ActionDefault {
		if ok && c.inWindow(itemID) && c.ShowWindow() {
			return
		}
		if c.o.ShowMain != nil {
			c.o.ShowMain()
		}
		return
	}
	if !ok {
		return
	}
	approvalID := itemID
	var a api.ApprovalAnswer
	switch action {
	case notify.ActionAllowOnce:
		a.Decision = api.ApprovalAnswerDecisionAllow
	case notify.ActionDeny:
		a.Decision = api.ApprovalAnswerDecisionDeny
	default:
		return
	}
	a.Scope = ptr(api.ApprovalAnswerScopeOnce)
	kind, ok := c.ApprovalKind(approvalID)
	if !ok {
		return
	}
	if a.Decision == api.ApprovalAnswerDecisionAllow && (kind == services.ItemBrowser || kind == services.ItemKit || !c.AllowReady()) {
		// The user must see the full URL of a browser request, and the
		// new permissions of a kit approval, before an allow. An allow
		// just after the window shows can be a click that the user meant
		// for another window. In these cases the window shows the
		// request.
		if !c.ShowWindow() && c.o.ShowMain != nil {
			c.o.ShowMain()
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), answerTimeout)
	defer cancel()
	if _, err := c.o.Client.AnswerApproval(ctx, approvalID, a); err != nil {
		c.o.Logger.Info("The app cannot answer the approval.", "error", security.CleanText(services.AsError(err).Message, 300))
		return
	}
	c.Answered(approvalID)
}

// inWindow tells if the approval window shows an item.
func (c *Controller) inWindow(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.items[id]
	return ok && e.item.Window
}

// notificationID returns the ID of the notification of an item.
func notificationID(itemID string) string { return "approval-" + itemID }

// itemFromNotification returns the item ID of a notification ID.
func itemFromNotification(id string) (string, bool) {
	const prefix = "approval-"
	if id == SummaryID || !strings.HasPrefix(id, prefix) || len(id) == len(prefix) {
		return "", false
	}
	return id[len(prefix):], true
}

func ptr[T any](v T) *T { return &v }

// pruneLocked removes the approvals and login prompts that expired, and
// the old tombstones.
func (c *Controller) pruneLocked() {
	now := c.o.Now()
	for id, e := range c.items {
		if e.expires.IsZero() {
			continue
		}
		limit := e.expires
		if isApproval(e) {
			limit = limit.Add(expiryGrace)
		}
		if now.After(limit) {
			c.deleteLocked(id)
		}
	}
	for id, t := range c.tombstones {
		if now.Sub(t) > tombstoneTTL {
			delete(c.tombstones, id)
		}
	}
}

// Run lists the approvals at each new connection, and shows the window
// and the notifications of new items, until ctx ends.
func (c *Controller) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		c.sync(ctx)
		select {
		case <-ctx.Done():
			return
		case <-c.kick:
		case <-t.C:
		}
	}
}

// sync does the work of one turn of Run.
func (c *Controller) sync(ctx context.Context) {
	c.mu.Lock()
	list := c.needList && c.connected && c.o.Client != nil
	c.needList = false
	c.mu.Unlock()
	if list {
		c.list(ctx)
	}
	if ctx.Err() != nil {
		return
	}

	c.mu.Lock()
	c.pruneLocked()
	var fresh []*entry
	window, showWindow := false, false
	for _, e := range c.sortedLocked() {
		window = window || e.item.Window
		if !e.announced {
			e.announced = true
			fresh = append(fresh, e)
			showWindow = showWindow || (e.item.Window && !c.windowShown)
		}
	}
	// Copies of the fresh items, for the work outside the lock.
	items := make([]services.ApprovalItem, len(fresh))
	for i, e := range fresh {
		items[i] = e.item
	}
	remove := c.remove
	c.remove = nil
	approvals := c.countLocked(isApproval)
	wasShown := c.windowShown
	summaryShown, summaryN := c.summary, c.summaryN
	c.mu.Unlock()

	n := c.o.Notifier
	if n != nil {
		for _, id := range remove {
			_ = n.Remove(id)
		}
	}

	// The window.
	if c.o.Window != nil {
		switch {
		case showWindow:
			c.showWindow()
		case !window && wasShown:
			c.WindowHidden()
			c.o.Window.Hide()
		}
	}

	// The notifications. The preference is read only when a new item
	// waits, because it comes from a file.
	if n != nil && (len(fresh) > 0 || summaryShown) {
		summary := summaryShown
		if len(fresh) > 0 && !c.wantNotifications() {
			fresh = nil
		}
		for i, e := range fresh {
			item := items[i]
			approval := isApproval(e)
			if approval && (approvals > SummaryAbove || summary) {
				summary = true
				continue
			}
			if !c.limiter.Allow(c.o.Now()) {
				summary = summary || approval
				continue
			}
			if err := n.Send(Notification(item, n.Markup())); err != nil {
				c.o.Logger.Info("The app cannot send a notification.", "error", security.CleanText(err.Error(), 300))
				continue
			}
			if approval || item.Window {
				c.mu.Lock()
				if cur, ok := c.items[item.ID]; ok && cur == e {
					cur.notified = true
				} else {
					// The item went away while the notification was sent.
					c.remove = append(c.remove, notificationID(item.ID))
					c.poke()
				}
				c.mu.Unlock()
			}
		}
		switch {
		case approvals == 0 && summaryShown:
			_ = n.Remove(SummaryID)
			c.mu.Lock()
			c.summary, c.summaryN = false, 0
			c.mu.Unlock()
		case summary && approvals > 0 && approvals != summaryN:
			if err := n.Send(summaryNotification(approvals)); err == nil {
				c.mu.Lock()
				c.summary, c.summaryN = true, approvals
				c.mu.Unlock()
			}
		}
	}

	if c.o.OnChange != nil && approvals != c.lastCount {
		c.lastCount = approvals
		c.o.OnChange(approvals)
	}
	if c.o.OnQueue != nil {
		c.mu.Lock()
		v := c.version
		c.mu.Unlock()
		if v != c.lastVersion {
			c.lastVersion = v
			c.o.OnQueue(c.Snapshot())
		}
	}
}

func (c *Controller) wantNotifications() bool {
	return c.o.Notifications == nil || c.o.Notifications()
}

// list loads the approvals of the daemon and merges them into the queue.
// An approval of the queue that the list does not hold, and that no event
// added after the list started, has ended.
func (c *Controller) list(ctx context.Context) {
	c.mu.Lock()
	c.gen++
	gen := c.gen
	c.mu.Unlock()
	lctx, cancel := context.WithTimeout(ctx, listTimeout)
	list, err := c.o.Client.ListApprovals(lctx)
	cancel()
	if err != nil {
		c.o.Logger.Info("The app cannot list the approvals.", "error", security.CleanText(services.AsError(err).Message, 300))
		c.mu.Lock()
		c.needList = true
		c.mu.Unlock()
		return
	}
	keep := map[string]bool{}
	for _, a := range list {
		if c.addListed(a) {
			keep[a.Id] = true
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, e := range c.items {
		if isApproval(e) && !keep[id] && e.gen < gen {
			c.deleteLocked(id)
		}
	}
}

// addListed adds an approval of the list. It tells if the queue holds the
// approval after the call.
func (c *Controller) addListed(a api.Approval) bool {
	if !c.addApproval(a) {
		c.mu.Lock()
		_, ok := c.items[a.Id]
		c.mu.Unlock()
		return ok
	}
	return true
}

// Notification returns the notification of an item. Each value from the
// daemon goes through notify.Text with the markup flag of the server.
func Notification(item services.ApprovalItem, markup bool) notify.Notification {
	text := func(s string, max int) string { return notify.Text(s, max, markup) }
	sb := text(item.Sandbox, notify.MaxName)
	n := notify.Notification{ID: notificationID(item.ID)}
	deny := notify.Action{ID: notify.ActionDeny, Label: "Deny"}
	answer := []notify.Action{{ID: notify.ActionAllowOnce, Label: "Allow once"}, deny}
	switch item.Kind {
	case services.ItemNetwork:
		a := item.Approval
		n.Title = "Sandpit: a sandbox asks for a connection"
		target := text(a.Host, notify.MaxHost)
		if target == "" && a.Ip != nil {
			target = text(*a.Ip, notify.MaxHost)
		}
		n.Body = fmt.Sprintf("Sandbox %s wants to connect to %s:%d.", sb, target, a.Port)
		if p := a.Process; p != nil && p.Command != nil && *p.Command != "" {
			n.Body += "\nProcess: " + text(*p.Command, notify.MaxCommand)
		}
		n.Actions, n.Urgent = answer, true
	case services.ItemSSHSign:
		key := ""
		if s := item.Approval.Ssh; s != nil {
			if s.KeyComment != nil && *s.KeyComment != "" {
				key = text(*s.KeyComment, notify.MaxName)
			} else if s.KeyFingerprint != nil {
				key = text(*s.KeyFingerprint, notify.MaxName)
			}
		}
		n.Title = "Sandpit: a sandbox asks for an SSH signature"
		n.Body = fmt.Sprintf("Sandbox %s wants to sign with the SSH key %s.", sb, key)
		n.Actions, n.Urgent = answer, true
	case services.ItemBrowser:
		host, path := "", ""
		if b := item.Approval.Browser; b != nil {
			host, path = text(b.Host, notify.MaxHost), text(b.Path, notify.MaxPath)
		}
		n.Title = "Sandpit: a sandbox asks to open a web page"
		n.Body = fmt.Sprintf("Sandbox %s wants to open %s%s in your browser. Open Sandpit to see the full URL.", sb, host, path)
		// The user must see the full URL before an allow, so the
		// notification can only deny.
		n.Actions, n.Urgent = []notify.Action{deny}, true
	case services.ItemKit:
		n.Title = "Sandpit: kits ask for new permissions"
		n.Body = text(services.KitApprovalText(item.Sandbox, item.Approval.Kit), notify.MaxBody)
		// The user must see the new permissions before an allow, so the
		// notification can only deny.
		n.Actions, n.Urgent = []notify.Action{deny}, true
	case services.ItemCredentialMisuse:
		al := item.Alert
		n.Title = "Sandpit blocked a credential"
		n.Body = fmt.Sprintf("Sandbox %s sent the %s credential to %s. Sandpit blocked the request.",
			sb, text(al.Service, notify.MaxName), text(al.Host, notify.MaxHost))
	case services.ItemLogin:
		n.Title = "Sandpit: a sandbox asks you to log in"
		n.Body = fmt.Sprintf("Sandbox %s wants to open the login page of %s. Open Sandpit to continue.",
			sb, text(item.Login.Host, notify.MaxHost))
	default:
		n.Title = "Sandpit alert"
		n.Body = text(item.Alert.Message, notify.MaxMessage)
		if sb != "" {
			n.Body = "Sandbox " + sb + ": " + n.Body
		}
	}
	return n
}

// summaryNotification returns the summary notification for count
// approvals.
func summaryNotification(count int) notify.Notification {
	title := fmt.Sprintf("Sandpit: %d approvals wait", count)
	if count == 1 {
		title = "Sandpit: 1 approval waits"
	}
	return notify.Notification{
		ID:     SummaryID,
		Title:  title,
		Body:   "Open Sandpit to answer them.",
		Urgent: true,
	}
}
