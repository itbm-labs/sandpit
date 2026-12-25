package server

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestAgentStatusOfSandbox(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	since := time.Date(2026, 3, 1, 10, 0, 0, 0, time.FixedZone("x", 3600))
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "wait", Agent: "claude", State: sandbox.StateRunning,
		AgentStatus: &agentstate.Status{State: agentstate.WaitingInput, Source: agentstate.SourceTerminal, Guess: true, Message: "A or B?", Since: since, Seq: 7}})
	m.add(&sandbox.Sandbox{ID: "0123456789ac", Name: "old", Agent: "claude", State: sandbox.StateRunning})

	var sb api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/wait", nil, &sb)
	st := sb.AgentStatus
	if st == nil || st.State != api.AgentStateWaitingInput || st.Source != api.AgentStatusSourceTerminal || !st.Guess ||
		st.Message == nil || *st.Message != "A or B?" || !st.Since.Equal(since) {
		t.Errorf("agent_status %+v", st)
	}
	var list []api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes", nil, &list)
	for _, sb := range list {
		if (sb.AgentStatus != nil) != (sb.Name == "wait") {
			t.Errorf("sandbox %s: agent_status %+v", sb.Name, sb.AgentStatus)
		}
	}
}

// The API has the same values as package agentstate.
func TestAgentStateValues(t *testing.T) {
	for _, s := range agentstate.States() {
		if !api.AgentState(s).Valid() {
			t.Errorf("the API has no state %s", s)
		}
	}
	for _, s := range []agentstate.Source{agentstate.SourceHook, agentstate.SourceTerminal, agentstate.SourceProcess, agentstate.SourceOutput} {
		if !api.AgentStatusSource(s).Valid() {
			t.Errorf("the API has no source %s", s)
		}
	}
}

// fakeNotifications counts the apps that are connected now, and all of them.
type fakeNotifications struct{ apps, all atomic.Int32 }

func (f *fakeNotifications) AddApp() func() {
	f.apps.Add(1)
	f.all.Add(1)
	return func() { f.apps.Add(-1) }
}

func (f *fakeNotifications) Info(context.Context) (string, string) {
	if f.apps.Load() > 0 {
		return "app", ""
	}
	return "none", "No desktop."
}

func TestShowsNotifications(t *testing.T) {
	f := &fakeNotifications{}
	h := newHarness(t, func(o *Options) { o.Notifications = f })
	h.withFakeManager()
	info := func() *api.NotificationInfo {
		var v api.SystemInfo
		h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &v)
		return v.Notifications
	}
	if n := info(); n == nil || n.ShownBy != api.NotificationInfoShownByNone || n.Reason == nil || *n.Reason != "No desktop." ||
		strings.Join(n.Events, " ") != "waiting-permission waiting-input finished failed approval" {
		t.Errorf("info %+v", n)
	}
	open := func(query string) (stop func()) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		req, err := http.NewRequestWithContext(ctx, "GET", h.ts.URL+"/v1/events"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		return func() { cancel(); resp.Body.Close() }
	}
	stopOther := open("")
	defer stopOther()
	if n := f.apps.Load(); n != 0 {
		t.Errorf("%d apps for a normal client", n)
	}
	stop := open("?shows_notifications=true")
	if n := info(); n.ShownBy != api.NotificationInfoShownByApp || n.Reason != nil {
		t.Errorf("info with the app %+v", n)
	}
	stop()
	deadline := time.Now().Add(10 * time.Second)
	for f.apps.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the app is still there after its stream ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/events?shows_notifications=maybe", nil)
}

// TestShowsNotificationsRemote: a client on another computer, for example
// with a token for reading only, cannot turn off the notifications on the
// desktop of the daemon.
func TestShowsNotificationsRemote(t *testing.T) {
	f := &fakeNotifications{}
	th := newTokenHarness(t, func(o *Options) { o.Notifications = f })
	_, value := th.token("reader", tokens.ScopeRead)
	const path = "/v1/events?shows_notifications=true"
	for _, transport := range []string{TransportSSH, TransportTLS} {
		if a := th.send(transport, "GET", path, value, nil); a.status != http.StatusOK {
			t.Fatalf("%s: status %d: %s", transport, a.status, a.body)
		}
		if n := f.all.Load(); n != 0 {
			t.Errorf("%s: the client counts as the app", transport)
		}
	}
	if a := th.send(TransportLocal, "GET", path, "", nil); a.status != http.StatusOK || f.all.Load() != 1 {
		t.Errorf("local: status %d, %d apps", a.status, f.all.Load())
	}
}
