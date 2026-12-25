//go:build desktope2e && linux

package e2e

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/notify/dbustest"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// approvalCommand is the command of the guest process of the first
// approval. It has markup, so the test sees that the notification and the
// window show it as text.
const approvalCommand = `curl -sO "https://downloads.example.org/<b>tool</b>.tar.gz" && echo done`

// waitAnswer waits until the fake daemon has the answer of an approval,
// and checks it.
func waitAnswer(t testing.TB, f *clienttest.Server, id string, decision api.ApprovalAnswerDecision, scope api.ApprovalAnswerScope) {
	t.Helper()
	poll(t, 10*time.Second, "the answer of "+id, func() error {
		got, ok := answer(f, id)
		if !ok {
			return errors.New("no answer")
		}
		gotScope := api.ApprovalAnswerScopeOnce
		if got.Scope != nil {
			gotScope = *got.Scope
		}
		if got.Decision != decision || gotScope != scope {
			return fmt.Errorf("the answer is %s %s, want %s %s", got.Decision, gotScope, decision, scope)
		}
		return nil
	})
}

// waitNotification waits for the notification of an approval, and
// returns it.
func waitNotification(t testing.TB, n *dbustest.Notifications, approvalID string) dbustest.Notify {
	t.Helper()
	var out dbustest.Notify
	poll(t, 15*time.Second, "the notification of "+approvalID, func() error {
		// The notification has no approval ID, so the test finds it by
		// the host in its body.
		for _, c := range n.Calls() {
			if strings.Contains(c.Body, "Sandbox "+nameClaude) && c.Summary == "Sandpit: a sandbox asks for a connection" &&
				strings.Contains(c.Body, hostOf(approvalID)) {
				out = c
				return nil
			}
		}
		return fmt.Errorf("%d notifications, none for %s", len(n.Calls()), approvalID)
	})
	return out
}

// hostOf returns the host of the test approval with an ID.
func hostOf(id string) string { return id + ".example.org" }

// armed waits until the buttons of the approval in a window are on.
func armed(t testing.TB, a *App, window, id string) {
	t.Helper()
	a.Eval(t, window, fmt.Sprintf(`await waitFor(() => {
  const card = $('[data-testid="approval-item"][data-id="%s"]');
  return card && !card.querySelector("button[data-testid^=approval-]:disabled");
}, 10000, "the buttons of %s");
return true;`, id, id))
}

// buttonsInView checks that the user sees each button of the approval window
// with no scrolling. With fit it also waits until the window has the height
// of the request, so that nothing of the request is hidden.
func buttonsInView(t testing.TB, a *App, fit bool) {
	t.Helper()
	if fit {
		a.Eval(t, "approval", `await waitFor(() => {
  const body = $(".approval-body");
  return body && body.scrollHeight <= body.clientHeight;
}, 10000, "the window with the height of the request");
return true;`)
	}
	var out struct {
		Hidden []string `json:"hidden"`
		Count  int      `json:"count"`
	}
	a.EvalInto(t, "approval", `const all = $$("button", document);
const hidden = all.filter((b) => {
  const r = b.getBoundingClientRect();
  return r.width === 0 || r.top < 0 || r.left < 0 || r.bottom > window.innerHeight || r.right > window.innerWidth;
});
return {
  hidden: hidden.map((b) => norm(b.textContent) + " " + JSON.stringify(b.getBoundingClientRect()) + " in " + window.innerWidth + "x" + window.innerHeight),
  count: all.length,
};`, &out)
	if len(out.Hidden) != 0 || out.Count == 0 {
		t.Errorf("%d of %d buttons of the approval window are not in view: %q", len(out.Hidden), out.Count, out.Hidden)
	}
}

// TestDesktopApproval checks the approvals of the app against the fake
// daemon: the notification with its actions, the approval window, the
// answers from the notification, the window and the Approvals view, and
// the Escape key.
func TestDesktopApproval(t *testing.T) {
	bus := dbustest.StartBus(t)
	dbustest.NewWatcher(t, bus, true)
	n := dbustest.NewNotifications(t, bus, "actions", "body", "body-markup")
	f := newFake(t)
	a := StartApp(t, AppOptions{Host: f.Host(), Bus: bus})
	a.WaitWindow(t, "approval", false, 5*time.Second)

	// 1. An approval sends a notification and shows the approval window.
	addApproval(f, networkApproval("ap1", hostOf("ap1"), approvalCommand))
	note := waitNotification(t, n, "ap1")
	wantBody := "Sandbox " + nameClaude + " wants to connect to " + hostOf("ap1") + ":443.\nProcess: " +
		`curl -sO "https://downloads.example.org/&lt;b&gt;tool&lt;/b&gt;.tar.gz" &amp;&amp; echo done`
	if note.Body != wantBody {
		t.Errorf("the body of the notification is\n%q\nwant\n%q", note.Body, wantBody)
	}
	wantActions := []string{"default", "Open", "allow-once", "Allow once", "deny", "Deny"}
	if !slices.Equal(note.Actions, wantActions) {
		t.Errorf("the actions of the notification are %q, want %q", note.Actions, wantActions)
	}
	a.WaitWindow(t, "approval", true, 10*time.Second)
	a.WaitPage(t, "approval")
	armed(t, a, "approval", "ap1")
	var card struct {
		Title   string `json:"title"`
		Process string `json:"process"`
		Host    string `json:"host"`
		Bold    int    `json:"bold"`
		Buttons []string
	}
	a.EvalInto(t, "approval", `const card = $('[data-testid="approval-item"]');
return {
  title: norm($("h1", card).textContent),
  process: norm($('[data-testid="approval-process"]', card).textContent),
  host: norm($('[data-testid="approval-host"]', card).textContent),
  bold: $$("b", card).length,
  Buttons: $$("button", card).map((b) => norm(b.textContent)),
};`, &card)
	if want := nameClaude + " wants to connect to " + hostOf("ap1") + ":443"; card.Title != want {
		t.Errorf("the window shows the headline %q, want %q", card.Title, want)
	}
	if card.Process != approvalCommand {
		t.Errorf("the window shows the process %q, want %q", card.Process, approvalCommand)
	}
	if card.Host != hostOf("ap1") {
		t.Errorf("the window shows the host %q", card.Host)
	}
	if card.Bold != 0 {
		t.Errorf("the window shows the markup of the command as HTML")
	}
	for _, b := range []string{"Allow once", "Allow for this sandbox", "Deny"} {
		if !slices.Contains(card.Buttons, b) {
			t.Errorf("the window has no button %q: %q", b, card.Buttons)
		}
	}
	buttonsInView(t, a, true)
	screenshot(t, a, "approval", "approval-window")

	// 2. Allow once in the notification answers the approval. The
	// window shows for more than 750 ms already, so the app takes the
	// allow. The app closes the notification and hides the window.
	if err := n.Invoke(note.ID, "allow-once"); err != nil {
		t.Fatal(err)
	}
	waitAnswer(t, f, "ap1", api.ApprovalAnswerDecisionAllow, api.ApprovalAnswerScopeOnce)
	poll(t, 10*time.Second, "the app closes the notification", func() error {
		if !slices.Contains(n.ClosedIDs(), note.ID) {
			return fmt.Errorf("closed: %v", n.ClosedIDs())
		}
		return nil
	})
	a.WaitWindow(t, "approval", false, 10*time.Second)

	// 3. Deny in the window answers the approval.
	addApproval(f, networkApproval("ap2", hostOf("ap2"), "npm install left-pad"))
	waitNotification(t, n, "ap2")
	a.WaitWindow(t, "approval", true, 10*time.Second)
	armed(t, a, "approval", "ap2")
	a.Eval(t, "approval", `return click($('[data-testid="approval-item"][data-id="ap2"] [data-testid="approval-deny"]'));`)
	waitAnswer(t, f, "ap2", api.ApprovalAnswerDecisionDeny, api.ApprovalAnswerScopeOnce)
	a.WaitWindow(t, "approval", false, 10*time.Second)

	// 4. Escape denies the approval at the top of the window.
	addApproval(f, networkApproval("ap3", hostOf("ap3"), "pip install requests"))
	waitNotification(t, n, "ap3")
	a.WaitWindow(t, "approval", true, 10*time.Second)
	armed(t, a, "approval", "ap3")
	a.Eval(t, "approval", `window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); return true;`)
	waitAnswer(t, f, "ap3", api.ApprovalAnswerDecisionDeny, api.ApprovalAnswerScopeOnce)
	a.WaitWindow(t, "approval", false, 10*time.Second)

	// 5. The Approvals view of the main window shows the approvals that
	// wait, and answers them.
	addApproval(f, networkApproval("ap4", hostOf("ap4"), "go mod download"))
	addApproval(f, networkApproval("ap5", hostOf("ap5"), "cargo fetch"))
	waitNotification(t, n, "ap5")
	a.WaitWindow(t, "approval", true, 10*time.Second)
	armed(t, a, "approval", "ap4")
	a.Eval(t, "approval", `await waitFor(() => $('[data-testid="approval-deny-all"]'), 10000, "the button that denies both requests"); return true;`)
	buttonsInView(t, a, false)
	// The approval window is on top of the main window. Hide it for the
	// screenshot of the main window.
	_ = a.hook.Hide("approval")
	a.Go(t, "/approvals", "screen-approvals")
	armed(t, a, "main", "ap4")
	armed(t, a, "main", "ap5")
	screenshot(t, a, "main", "approvals")
	a.Eval(t, "main", `return click($('[data-testid="approval-item"][data-id="ap4"] [data-testid="approval-allow-sandbox"]'));`)
	waitAnswer(t, f, "ap4", api.ApprovalAnswerDecisionAllow, api.ApprovalAnswerScopeSandbox)
	if _, ok := answer(f, "ap5"); ok {
		t.Errorf("the app answered ap5")
	}

	// 6. One button answers all requests of a sandbox.
	addApproval(f, networkApproval("ap6", hostOf("ap6"), "cargo build"))
	armed(t, a, "main", "ap6")
	a.Eval(t, "main", `await waitFor(() => $('[data-testid="approvals-deny-all"]:not(:disabled)'), 10000, "the button that denies all requests");
return click($('[data-testid="approvals-deny-all"]'));`)
	waitAnswer(t, f, "ap5", api.ApprovalAnswerDecisionDeny, api.ApprovalAnswerScopeOnce)
	waitAnswer(t, f, "ap6", api.ApprovalAnswerDecisionDeny, api.ApprovalAnswerScopeOnce)
}
