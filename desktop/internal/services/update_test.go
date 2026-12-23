package services

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/desktop/internal/update"
)

// fakeUpdater is an Updater for the tests.
type fakeUpdater struct {
	mu         sync.Mutex
	status     update.Status
	checkErr   error
	installErr error
	restartErr error
	checks     int
	installs   int
	restarts   int
}

func (f *fakeUpdater) Status() update.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

func (f *fakeUpdater) Check(context.Context) (update.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	return f.status, f.checkErr
}

func (f *fakeUpdater) Install(context.Context) (update.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installs++
	if f.installErr == nil {
		f.status.State = update.StateDownloading
	}
	return f.status, f.installErr
}

func (f *fakeUpdater) Restart(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts++
	return f.restartErr
}

func availableStatus() update.Status {
	return update.Status{
		Enabled:    true,
		State:      update.StateAvailable,
		Channel:    update.ChannelStable,
		Current:    "1.2.3",
		CanInstall: true,
		Release:    &update.Release{Version: "1.3.0\u202e", Channel: update.ChannelStable, Size: 10},
	}
}

func TestUpdateServiceNotReady(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	st := e.set.Update.State(ctx)
	if st.State != update.StateOff || st.Channel != update.ChannelStable || st.Current != "1.2.3" || st.ReleasesURL != update.ReleasesURL || st.Message == "" {
		t.Errorf("state = %+v", st)
	}
	if _, err := e.set.Update.Check(ctx); errCode(err) != CodeUnavailable {
		t.Errorf("Check: %v", err)
	}
	if _, err := e.set.Update.Install(ctx); errCode(err) != CodeUnavailable {
		t.Errorf("Install: %v", err)
	}
	if err := e.set.Update.Restart(ctx); errCode(err) != CodeUnavailable {
		t.Errorf("Restart: %v", err)
	}
}

func TestUpdateServiceCheck(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := &fakeUpdater{status: availableStatus()}
	UseUpdater(e.set.Update, f)
	st, err := e.set.Update.Check(ctx)
	if err != nil || st.State != update.StateAvailable || f.checks != 1 {
		t.Fatalf("Check = %+v, %v", st, err)
	}
	if got := e.set.Update.State(ctx); got.Release == nil {
		t.Errorf("State = %+v", got)
	}
	// A failed check is a state, not an error.
	f.status = update.Status{Enabled: true, State: update.StateError, Message: "The check for updates failed: no network"}
	f.checkErr = errors.New("no network")
	if st, err := e.set.Update.Check(ctx); err != nil || st.State != update.StateError {
		t.Errorf("failed check = %+v, %v", st, err)
	}
	for err, code := range map[error]string{
		update.ErrNoKey: CodeNotImplemented,
		update.ErrOff:   CodeConflict,
		update.ErrBusy:  CodeConflict,
		update.ErrReady: CodeConflict,
	} {
		f.checkErr = err
		_, got := e.set.Update.Check(ctx)
		if errCode(got) != code || AsError(got).Message != err.Error() {
			t.Errorf("Check with %v: %v, want code %s", err, got, code)
		}
	}
}

func TestUpdateServiceInstall(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := &fakeUpdater{status: availableStatus()}
	UseUpdater(e.set.Update, f)

	// The user does not agree.
	st, err := e.set.Update.Install(ctx)
	if err != nil || f.installs != 0 || st.State != update.StateAvailable {
		t.Fatalf("Install with no agreement = %+v, %v (installs %d)", st, err, f.installs)
	}
	if e.dialogs.confirms() != 1 || !strings.Contains(e.dialogs.messages[0], "Sandpit 1.3.0 is available") || strings.Contains(e.dialogs.messages[0], "\u202e") {
		t.Errorf("dialog = %q", e.dialogs.messages)
	}

	e.dialogs.answer = true
	st, err = e.set.Update.Install(ctx)
	if err != nil || f.installs != 1 || st.State != update.StateDownloading {
		t.Fatalf("Install = %+v, %v (installs %d)", st, err, f.installs)
	}

	// A failed dialog.
	f.status = availableStatus()
	e.dialogs.err = errors.New("no window")
	if _, err := e.set.Update.Install(ctx); errCode(err) != CodeUnavailable || f.installs != 1 {
		t.Errorf("Install with a failed dialog: %v", err)
	}
	e.dialogs.err = nil

	// The rules come before the dialog.
	confirms := e.dialogs.confirms()
	cases := []struct {
		change func(*update.Status)
		code   string
	}{
		{func(s *update.Status) { s.Enabled = false }, CodeNotImplemented},
		{func(s *update.Status) { s.State = update.StateOff }, CodeConflict},
		{func(s *update.Status) { s.CanInstall = false }, CodeForbidden},
		{func(s *update.Status) { s.Release = nil }, CodeConflict},
		{func(s *update.Status) { s.State = update.StateDownloading }, CodeConflict},
	}
	for i, c := range cases {
		f.status = availableStatus()
		c.change(&f.status)
		if _, err := e.set.Update.Install(ctx); errCode(err) != c.code {
			t.Errorf("case %d: Install: %v, want %s", i, err, c.code)
		}
	}
	if e.dialogs.confirms() != confirms || f.installs != 1 {
		t.Errorf("Install asked %d times and installed %d times when a rule refused it", e.dialogs.confirms()-confirms, f.installs)
	}

	// The updater refuses the install after the dialog.
	f.status = availableStatus()
	f.installErr = update.ErrChannelChanged
	if _, err := e.set.Update.Install(ctx); errCode(err) != CodeConflict || !strings.Contains(err.Error(), "channel changed") {
		t.Errorf("Install after a channel change: %v", err)
	}
	// A failed download start is a state, not an error.
	f.installErr = errors.New("disk full")
	if _, err := e.set.Update.Install(ctx); err != nil {
		t.Errorf("Install with a failed download: %v", err)
	}

	// No dialogs.
	e2 := newEnv(t, func(d *Deps) { d.Dialogs = nil })
	UseUpdater(e2.set.Update, &fakeUpdater{status: availableStatus()})
	if _, err := e2.set.Update.Install(ctx); errCode(err) != CodeUnavailable {
		t.Errorf("Install with no dialogs: %v", err)
	}
}

func TestUpdateServiceRestart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	f := &fakeUpdater{status: availableStatus()}
	UseUpdater(e.set.Update, f)
	if err := e.set.Update.Restart(ctx); err != nil || f.restarts != 1 {
		t.Fatalf("Restart: %v", err)
	}
	f.restartErr = update.ErrNotReady
	if err := e.set.Update.Restart(ctx); errCode(err) != CodeConflict {
		t.Errorf("Restart before the install: %v", err)
	}
	f.restartErr = errors.New("cannot start the helper")
	if err := e.set.Update.Restart(ctx); errCode(err) != CodeInternal || !strings.Contains(err.Error(), "cannot start the helper") {
		t.Errorf("failed Restart: %v", err)
	}
}

func TestUpdateErrorHint(t *testing.T) {
	if e := updateError(update.ErrNotInstallable); e.Code != CodeForbidden || !strings.Contains(e.Hint, update.ReleasesURL) {
		t.Errorf("updateError = %+v", e)
	}
	if e := updateError(update.ErrOff); !strings.Contains(e.Hint, "update channel") {
		t.Errorf("updateError = %+v", e)
	}
}
