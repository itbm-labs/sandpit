package tray

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeUI records the calls of the controller.
type fakeUI struct {
	mu       sync.Mutex
	icons    int
	template bool
	tooltip  string
	label    string
	menus    [][]MenuItem
	menuAt   []time.Time
}

func (u *fakeUI) SetIcon(png []byte, template bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.icons++
	u.template = template
}

func (u *fakeUI) SetTooltip(text string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.tooltip = text
}

func (u *fakeUI) SetLabel(text string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.label = text
}

func (u *fakeUI) SetMenu(items []MenuItem) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.menus = append(u.menus, items)
	u.menuAt = append(u.menuAt, time.Now())
}

func (u *fakeUI) snapshot() (int, string, string, []MenuItem, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	var last []MenuItem
	if len(u.menus) > 0 {
		last = u.menus[len(u.menus)-1]
	}
	return u.icons, u.tooltip, u.label, last, len(u.menus)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func sb(id, name string, state api.SandboxState) api.Sandbox {
	return api.Sandbox{Id: id, Name: name, State: state}
}

func labels(items []MenuItem) []string {
	var out []string
	for _, it := range items {
		if it.Separator {
			out = append(out, "---")
			continue
		}
		out = append(out, it.Label)
	}
	return out
}

func find(items []MenuItem, label string) *MenuItem {
	for i := range items {
		if items[i].Label == label {
			return &items[i]
		}
	}
	return nil
}

func TestControllerMenuAndActions(t *testing.T) {
	ui := &fakeUI{}
	var lists atomic.Int32
	sandboxes := []api.Sandbox{
		sb("sb-2", "zeta", api.SandboxStateStopped),
		sb("sb-1", "my_app", api.SandboxStateRunning),
	}
	var mu sync.Mutex
	var calls []string
	record := func(s string) {
		mu.Lock()
		calls = append(calls, s)
		mu.Unlock()
	}
	c := New(Options{
		UI: ui,
		List: func(ctx context.Context) ([]api.Sandbox, error) {
			lists.Add(1)
			return sandboxes, nil
		},
		Actions: Actions{
			ShowMain:      func(r string) { record("show " + r) },
			ShowApprovals: func() { record("approvals") },
			OpenFolder:    func(id string) { record("folder " + id) },
			Start:         func(id string) { record("start " + id) },
			Stop:          func(id string) { record("stop " + id) },
			Quit:          func() { record("quit") },
		},
		Interval: 10 * time.Millisecond,
		GOOS:     "linux",
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)

	// Before the daemon connects, the menu says so and lists nothing.
	waitFor(t, "first menu", func() bool { _, _, _, m, _ := ui.snapshot(); return m != nil })
	_, tip, label, menu, _ := ui.snapshot()
	if tip != "Sandpit: the daemon does not run" || label != "Sandpit" || menu[0].Label != "The daemon does not run" {
		t.Errorf("tooltip %q, label %q, menu %q", tip, label, labels(menu))
	}
	if lists.Load() != 0 {
		t.Error("the controller listed the sandboxes with no daemon")
	}

	c.SetConnected(true)
	c.SetPending(1)
	waitFor(t, "menu with sandboxes", func() bool {
		_, _, _, m, _ := ui.snapshot()
		return find(m, "my__app (running)") != nil && find(m, "Approvals (1)…") != nil
	})
	_, tip, _, menu, _ = ui.snapshot()
	if tip != "Sandpit: 1 running, 1 approval waits" {
		t.Errorf("tooltip = %q", tip)
	}
	want := []string{"1 running, 1 stopped", "Approvals (1)…", "---", "my__app (running)", "zeta (stopped)", "---",
		"Open Sandpit", "Settings", "---", "Quit Sandpit"}
	if got := labels(menu); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("menu = %q\nwant %q", got, want)
	}
	if !menu[0].Disabled {
		t.Error("the status line can be selected")
	}

	run := find(menu, "my__app (running)").Submenu
	stopped := find(menu, "zeta (stopped)").Submenu
	if got := labels(run); strings.Join(got, ",") != "Open terminal,Open folder,Stop" {
		t.Errorf("running submenu = %q", got)
	}
	if !find(stopped, "Open terminal").Disabled || find(stopped, "Start") == nil {
		t.Errorf("stopped submenu = %+v", stopped)
	}
	find(run, "Open terminal").Action()
	find(run, "Open folder").Action()
	find(run, "Stop").Action()
	find(stopped, "Start").Action()
	find(menu, "Approvals (1)…").Action()
	find(menu, "Settings").Action()
	find(menu, "Quit Sandpit").Action()
	mu.Lock()
	got := strings.Join(calls, ";")
	mu.Unlock()
	if got != "show /sandboxes/sb-1/terminal;folder sb-1;stop sb-1;start sb-2;approvals;show /settings;quit" {
		t.Errorf("actions = %s", got)
	}

	// A sandbox.state event lists the sandboxes again.
	before := lists.Load()
	sandboxes = nil
	c.HandleEvent(api.Event{Type: "network.decision"})
	c.HandleEvent(api.Event{Type: "sandbox.state"})
	waitFor(t, "list after the event", func() bool { return lists.Load() > before })
	waitFor(t, "empty menu", func() bool { _, _, _, m, _ := ui.snapshot(); return m[0].Label == "No sandboxes" })

	// A disconnect clears the sandboxes.
	c.SetConnected(false)
	waitFor(t, "menu after disconnect", func() bool {
		_, tip, _, m, _ := ui.snapshot()
		return m[0].Label == "The daemon does not run" && tip == "Sandpit: the daemon does not run"
	})
}

// TestControllerThrottle checks that the controller changes the menu at
// most once per interval, and only when the menu changes.
func TestControllerThrottle(t *testing.T) {
	// The clock is a fake one, so the speed of the host does not change
	// the number of the menu changes.
	synctest.Test(t, func(t *testing.T) {
		const interval = 100 * time.Millisecond
		ui := &fakeUI{}
		c := New(Options{
			UI:       ui,
			List:     func(ctx context.Context) ([]api.Sandbox, error) { return nil, nil },
			Interval: interval,
			GOOS:     "linux",
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go c.Run(ctx)
		c.SetConnected(true)
		time.Sleep(2 * interval)
		synctest.Wait()
		_, _, _, m, before := ui.snapshot()
		if m == nil || m[0].Label != "No sandboxes" {
			t.Fatalf("the menu of a connected app: %+v", m)
		}
		for i := 1; i <= 50; i++ {
			c.SetPending(i)
			time.Sleep(time.Millisecond)
		}
		time.Sleep(2 * interval)
		synctest.Wait()
		if _, _, _, m, _ := ui.snapshot(); find(m, "Approvals (50)…") == nil {
			t.Fatalf("the menu does not show the last count: %+v", m)
		}
		ui.mu.Lock()
		times := append([]time.Time(nil), ui.menuAt...)
		ui.mu.Unlock()
		// The first update after a quiet time comes at once. One more change
		// has the other updates.
		if changes := len(times) - before; changes != 2 {
			t.Errorf("%d menu changes for 50 quick updates, want 2", changes)
		}
		for i := 1; i < len(times); i++ {
			if d := times[i].Sub(times[i-1]); d < interval {
				t.Errorf("two menu changes %v apart", d)
			}
		}
		// The same state again gives no new menu and no new icon.
		icons, _, _, _, menus := ui.snapshot()
		c.SetPending(50)
		time.Sleep(2 * interval)
		synctest.Wait()
		icons2, _, _, _, menus2 := ui.snapshot()
		if icons2 != icons || menus2 != menus {
			t.Errorf("an update with no change: icons %d to %d, menus %d to %d", icons, icons2, menus, menus2)
		}
	})
}

func TestControllerDarwinAndErrors(t *testing.T) {
	ui := &fakeUI{}
	c := New(Options{
		UI:       ui,
		List:     func(ctx context.Context) ([]api.Sandbox, error) { return nil, errors.New("down\x1b[31m") },
		Interval: 5 * time.Millisecond,
		GOOS:     "darwin",
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	c.SetConnected(true)
	waitFor(t, "darwin icon", func() bool { _, _, _, m, _ := ui.snapshot(); return m != nil && m[0].Label == "No sandboxes" })
	ui.mu.Lock()
	template, label := ui.template, ui.label
	ui.mu.Unlock()
	if !template || label != "" {
		t.Errorf("darwin: template %v, label %q", template, label)
	}
}

func TestMenuLimitAndLabels(t *testing.T) {
	var list []api.Sandbox
	for i := 0; i < MaxMenuSandboxes+3; i++ {
		list = append(list, sb(fmt.Sprintf("sb-%02d", i), fmt.Sprintf("s%02d", i), api.SandboxStateStopped))
	}
	list = append(list, sb("sb-run", "zz-running", api.SandboxStateRunning))
	items := buildMenu(menuState{connected: true, sandboxes: list}, Actions{}, "linux")
	subs := 0
	for _, it := range items {
		if it.Submenu != nil {
			subs++
		}
	}
	if subs != MaxMenuSandboxes {
		t.Errorf("%d sandboxes in the menu", subs)
	}
	if items[3].Label != "zz-running (running)" {
		t.Errorf("the first sandbox is %q, want the running one", items[3].Label)
	}
	if find(items, "4 more sandboxes…") == nil {
		t.Errorf("no item for the other sandboxes: %q", labels(items))
	}
	for _, tc := range []struct{ in, goos, want string }{
		{"a_b", "linux", "a__b"},
		{"a&b", "windows", "a&&b"},
		{"a_b&c", "darwin", "a_b&c"},
		{"x‮y\nz", "linux", "x y z"},
		{strings.Repeat("n", 100), "darwin", strings.Repeat("n", 48) + "..."},
	} {
		if got := MenuLabel(tc.in, tc.goos); got != tc.want {
			t.Errorf("MenuLabel(%q, %s) = %q, want %q", tc.in, tc.goos, got, tc.want)
		}
	}
	for _, tc := range []struct {
		connected                 bool
		running, waiting, pending int
		want                      string
	}{
		{false, 0, 0, 0, "Sandpit: the daemon does not run"},
		{true, 0, 0, 0, "Sandpit: 0 running"},
		{true, 2, 0, 1, "Sandpit: 2 running, 1 approval waits"},
		{true, 2, 0, 3, "Sandpit: 2 running, 3 approvals wait"},
		{true, 2, 1, 0, "Sandpit: 2 running, 1 agent waits for you"},
		{true, 3, 2, 1, "Sandpit: 3 running, 2 agents wait for you, 1 approval waits"},
	} {
		if got := Tooltip(tc.connected, tc.running, tc.waiting, tc.pending); got != tc.want {
			t.Errorf("Tooltip = %q, want %q", got, tc.want)
		}
	}
}
