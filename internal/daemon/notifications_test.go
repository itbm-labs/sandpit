package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/itbm-labs/sandpit/internal/hostnotify"
	"github.com/itbm-labs/sandpit/internal/notifier"
	"github.com/itbm-labs/sandpit/internal/tasks"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of this package must show nothing on the desktop of the
// developer.
func init() { newDesktopNotifier = func() hostnotify.Notifier { return testDesktop{} } }

type testDesktop struct{}

func (testDesktop) Show(context.Context, hostnotify.Notification) error { return nil }
func (testDesktop) Remove(context.Context, string) error                { return nil }
func (testDesktop) Check(context.Context) error                         { return errors.New("no desktop in a test") }
func (testDesktop) Close() error                                        { return nil }

func TestNotificationsOfTheDaemon(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	startDaemon(t, p)
	resp, err := unixClient(p.Socket()).Get("http://sandpitd/v1/system/info")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var info api.SystemInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if n := info.Notifications; n == nil || n.ShownBy != api.NotificationInfoShownByNone || n.Reason == nil || *n.Reason != "No desktop in a test." {
		t.Errorf("notifications %+v", n)
	}
}

func TestEndOfTask(t *testing.T) {
	zero, one := 0, 1
	task := &tasks.Task{Spec: tasks.Spec{Name: "fix", Check: "make test"}, Repository: "/r", Attempts: []*tasks.Attempt{
		{State: tasks.StateSucceeded, Check: &tasks.Check{ExitCode: &zero}},
		{State: tasks.StateSucceeded, Check: &tasks.Check{ExitCode: &one}},
		{State: tasks.StateFailed},
		{State: tasks.StateStopped},
	}}
	if got, want := endOfTask(task), (notifier.Task{Name: "fix", Repository: "/r", Attempts: 4, Succeeded: 2, Check: true, Passed: 1}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
