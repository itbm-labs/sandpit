package services

import (
	"context"
	"errors"
	"regexp"
	"runtime"

	"github.com/itbm-labs/sandpit/desktop/internal/opener"
)

// maxTitle is the longest dialog title in bytes that the front end can set.
const maxTitle = 200

// maxShownURL is the longest part of a URL in bytes that the confirmation
// dialog shows.
const maxShownURL = 300

// routeRe matches a route of the front end, for example "/sandboxes/abc".
var routeRe = regexp.MustCompile(`^/?[A-Za-z0-9/_-]{0,128}$`)

// AppInfo is the version of the app.
type AppInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

// AppService controls the app: windows, native dialogs and links.
type AppService struct {
	d *Deps
}

// Version returns the version of the app.
func (s *AppService) Version(ctx context.Context) AppInfo {
	return AppInfo{Version: s.d.Version, Commit: s.d.Commit, OS: runtime.GOOS, Arch: runtime.GOARCH}
}

// CheckRoute checks a route of the front end. A route has only letters,
// digits, "/", "_" and "-".
func CheckRoute(route string) error {
	if !routeRe.MatchString(route) {
		return invalidf("the route is not valid")
	}
	return nil
}

// ShowMain shows the main window at a route of the front end.
func (s *AppService) ShowMain(ctx context.Context, route string) error {
	if err := CheckRoute(route); err != nil {
		return err
	}
	if s.d.Windows == nil {
		return errorf(CodeUnavailable, "the app has no main window")
	}
	return s.d.Windows.ShowMain(route)
}

// PickFolder asks the user for a folder in a native dialog. It returns ""
// when the user cancels.
func (s *AppService) PickFolder(ctx context.Context, title string) (string, error) {
	if s.d.Dialogs == nil {
		return "", errorf(CodeUnavailable, "the app cannot show dialogs")
	}
	return s.d.Dialogs.PickFolder(ctx, dialogTitle(title, "Select a folder"))
}

// PickFile asks the user for a file in a native dialog. It returns "" when
// the user cancels.
func (s *AppService) PickFile(ctx context.Context, title string) (string, error) {
	if s.d.Dialogs == nil {
		return "", errorf(CodeUnavailable, "the app cannot show dialogs")
	}
	return s.d.Dialogs.PickFile(ctx, dialogTitle(title, "Select a file"))
}

// OpenURL opens an https URL in the browser of the host. A link can come
// from a terminal or from the daemon, so OpenURL first shows the URL in a
// native dialog. It opens the URL only when the user selects Open. It
// returns false when the user cancels. It refuses every URL that is not
// https (see opener.ParseURL), and then shows no dialog.
func (s *AppService) OpenURL(ctx context.Context, raw string) (bool, error) {
	u, err := opener.ParseURL(raw)
	if err != nil {
		return false, &Error{Code: CodeInvalid, Message: opener.ErrURL.Error()}
	}
	if s.d.Dialogs == nil {
		return false, errorf(CodeUnavailable, "the app cannot show dialogs")
	}
	shown := u.String()
	if len(shown) > maxShownURL {
		shown = shown[:maxShownURL] + "..."
	}
	msg := "Open this link in your browser?\n\nHost: " + u.Host + "\n\n" + shown
	ok, err := s.d.Dialogs.Confirm(ctx, "Open link", msg, "Open")
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return false, nil
		}
		return false, err
	}
	if !ok {
		return false, nil
	}
	if err := s.d.Opener.URL(ctx, u.String()); err != nil {
		return false, errorf(CodeInternal, "cannot open the link in the browser")
	}
	return true, nil
}

// dialogTitle returns a clean title, or def when title is empty.
func dialogTitle(title, def string) string {
	t := cleanText(title, maxTitle)
	if t == "" {
		return def
	}
	return t
}
