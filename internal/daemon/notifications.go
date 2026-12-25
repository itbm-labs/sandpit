package daemon

import (
	"context"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/hostnotify"
	"github.com/itbm-labs/sandpit/internal/notifier"
	"github.com/itbm-labs/sandpit/internal/tasks"
)

// newDesktopNotifier makes the notifier of the host desktop. Tests replace
// it, so that they show nothing on the desktop of the developer.
var newDesktopNotifier = hostnotify.New

// startNotifier starts the notifications about the agents. The sandbox
// manager must exist.
func (d *daemon) startNotifier() {
	desktop := newDesktopNotifier()
	d.notifier = notifier.New(notifier.Options{
		Bus:       d.bus,
		Sandboxes: d.manager,
		Settings:  func() config.Notifications { return d.live.Get().Notifications },
		Desktop:   desktop,
		File:      d.paths.NotificationsFile(),
		Logger:    d.log.With("part", "notifications"),
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.notifier.Run(ctx)
	}()
	d.notifierStop = func() {
		cancel()
		<-done
		if err := desktop.Close(); err != nil {
			d.log.Debug("close the desktop notifications", "error", err)
		}
	}
}

// endOfTask counts the attempts of a task that ended.
func endOfTask(t *tasks.Task) notifier.Task {
	n := notifier.Task{Name: t.Name, Repository: t.Repository, Attempts: len(t.Attempts), Check: t.Check != ""}
	for _, a := range t.Attempts {
		if a.State == tasks.StateSucceeded {
			n.Succeeded++
			if a.Check.Passed() {
				n.Passed++
			}
		}
	}
	return n
}
