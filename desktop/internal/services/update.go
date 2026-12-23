package services

import (
	"context"
	"errors"
	"sync"

	"github.com/itbm-labs/sandpit/desktop/internal/update"
)

// Updater is the updater of the app (package update). The UpdateService
// uses it when package app connects it with UseUpdater.
type Updater interface {
	// Status returns the state of the updater.
	Status() update.Status
	// Check looks for a new version. It never downloads it.
	Check(ctx context.Context) (update.Status, error)
	// Install starts the download and the install of the new version
	// that the last check found.
	Install(ctx context.Context) (update.Status, error)
	// Restart ends the app and starts the installed version.
	Restart(ctx context.Context) error
}

// UpdateService looks for new versions of the app and installs them with
// the updater of package update. The app installs an update only after
// the user agrees in a native dialog, so that a page cannot start an
// install.
type UpdateService struct {
	d *Deps

	mu sync.Mutex
	u  Updater
}

// UseUpdater connects the service to the updater of the app. It is a
// function and not a method, so that the front end cannot call it.
func UseUpdater(s *UpdateService, u Updater) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.u = u
}

func (s *UpdateService) updater() Updater {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.u
}

// State returns the state of the updater.
func (s *UpdateService) State(ctx context.Context) update.Status {
	u := s.updater()
	if u == nil {
		return s.notReady(ctx)
	}
	return u.Status()
}

// notReady is the state before package app connects the updater.
func (s *UpdateService) notReady(ctx context.Context) update.Status {
	p, _ := s.d.Prefs.Load()
	return update.Status{
		State:       update.StateOff,
		Message:     "The updater of the app is not ready.",
		Channel:     p.UpdateChannel,
		Current:     cleanText(s.d.Version, update.MaxVersion),
		ReleasesURL: update.ReleasesURL,
	}
}

// Check looks for a new version on the update channel of the
// preferences. A failed check is not an error: the state is "error" and
// its message tells what went wrong.
func (s *UpdateService) Check(ctx context.Context) (update.Status, error) {
	u := s.updater()
	if u == nil {
		return update.Status{}, updateError(nil)
	}
	st, err := u.Check(ctx)
	if err != nil && isUpdateRule(err) {
		return update.Status{}, updateError(err)
	}
	return st, nil
}

// Install downloads, checks and installs the new version that the last
// check found, after the user agrees in a native dialog. It returns when
// the download starts; State shows the progress. A failed download is
// not an error: the state is "error" and its message tells what went
// wrong.
func (s *UpdateService) Install(ctx context.Context) (update.Status, error) {
	u := s.updater()
	if u == nil {
		return update.Status{}, updateError(nil)
	}
	st := u.Status()
	switch {
	case !st.Enabled:
		return update.Status{}, updateError(update.ErrNoKey)
	case st.State == update.StateOff:
		return update.Status{}, updateError(update.ErrOff)
	case !st.CanInstall:
		return update.Status{}, updateError(update.ErrNotInstallable)
	case st.Release == nil || (st.State != update.StateAvailable && st.State != update.StateError):
		return update.Status{}, updateError(update.ErrNoUpdate)
	}
	if s.d.Dialogs == nil {
		return update.Status{}, errorf(CodeUnavailable, "the app cannot show dialogs")
	}
	ok, err := s.d.Dialogs.Confirm(ctx, "Install the update",
		"Sandpit "+cleanText(st.Release.Version, update.MaxVersion)+" is available. "+
			"The app downloads it, checks its signature and installs it. "+
			"Then restart the app to use the new version. The sandboxes keep running.",
		"Install")
	if err != nil {
		return update.Status{}, errorf(CodeUnavailable, "the app cannot ask you: %s", cleanText(err.Error(), maxErrorText))
	}
	if !ok {
		return u.Status(), nil
	}
	st, err = u.Install(ctx)
	if err != nil && isUpdateRule(err) {
		return update.Status{}, updateError(err)
	}
	return st, nil
}

// Restart ends the app and starts the installed version. The sandboxes
// keep running.
func (s *UpdateService) Restart(ctx context.Context) error {
	u := s.updater()
	if u == nil {
		return updateError(nil)
	}
	if err := u.Restart(ctx); err != nil {
		if isUpdateRule(err) {
			return updateError(err)
		}
		return errorf(CodeInternal, "the app cannot restart: %s", cleanText(err.Error(), maxErrorText))
	}
	return nil
}

// isUpdateRule tells if err is an error of the rules of package update,
// and not a failed check or download.
func isUpdateRule(err error) bool {
	for _, e := range []error{
		update.ErrNoKey, update.ErrOff, update.ErrBusy, update.ErrNoUpdate,
		update.ErrChannelChanged, update.ErrNotInstallable, update.ErrNotReady, update.ErrReady,
	} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// updateError converts an error of package update to an *Error. A nil
// error means that the updater is not connected.
func updateError(err error) *Error {
	switch {
	case err == nil:
		return &Error{Code: CodeUnavailable, Message: "the updater of the app is not ready"}
	case errors.Is(err, update.ErrNoKey):
		return &Error{Code: CodeNotImplemented, Message: err.Error(), Hint: "Install new versions in the same way that you installed this one."}
	case errors.Is(err, update.ErrOff):
		return &Error{Code: CodeConflict, Message: err.Error(), Hint: "Select the stable or the beta update channel in Settings, App."}
	case errors.Is(err, update.ErrNotInstallable):
		return &Error{Code: CodeForbidden, Message: err.Error(), Hint: "Download the new version from " + update.ReleasesURL}
	default:
		return &Error{Code: CodeConflict, Message: err.Error()}
	}
}
