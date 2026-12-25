package sandbox

import (
	"context"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The BROWSER, review, kit and agent configuration folders of the guest are
// system paths: a mount must not cover them, be in them or be one of them. A
// folder with a similar name is not a system path.
func TestCheckDestinationGuestFolders(t *testing.T) {
	for _, dst := range []string{
		guestproto.BrowserSocketDir,
		guestproto.BrowserSocket,
		guestproto.BrowserSocketDir + "/x/y",
		guestproto.ReviewDir,
		guestproto.ReviewUpperDir,
		guestproto.ReviewLowerDir,
		guestproto.KitDir,
		guestproto.KitDir + "/cred",
		guestproto.AgentConfigDir + "/.claude",
		"/run",
	} {
		xerr := checkDestination(dst)
		if xerr == nil || xerr.Code != CodeInvalid {
			t.Errorf("checkDestination(%q) = %v, want an invalid argument error", dst, xerr)
			continue
		}
		if !strings.Contains(xerr.Message, "system path") {
			t.Errorf("checkDestination(%q): message %q", dst, xerr.Message)
		}
	}
	for _, dst := range []string{"/run/sandpit-browsers", "/run/sandpit-reviews", "/srv/sandpit-review", "/run/sandpit-kits", "/srv/sandpit-kit"} {
		if xerr := checkDestination(dst); xerr != nil {
			t.Errorf("checkDestination(%q) = %v, want no error", dst, xerr)
		}
	}
}

// The create check refuses a mount at or in the BROWSER, review and kit
// folders, and makes no sandbox.
func TestCreateRefusesGuestFolders(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "w")
	extra := workspaceDir(t, "extra")
	for _, dst := range []string{
		"/run/sandpit-browser",
		"/run/sandpit-browser/browser.sock",
		"/run/sandpit-review",
		"/run/sandpit-review/lower",
		"/run/sandpit-review/upper/x",
		"/run/sandpit-kit",
		"/run/sandpit-kit/x",
	} {
		t.Run(dst, func(t *testing.T) {
			_, err := te.m.Create(context.Background(), CreateRequest{
				Agent:     "claude",
				Workspace: ws,
				Mounts:    []backend.Mount{{Source: extra, Destination: dst}},
			})
			e := wantCode(t, err, CodeInvalid)
			if !strings.Contains(e.Message, "system path") {
				t.Fatalf("message %q", e.Message)
			}
		})
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatalf("%d sandboxes", total)
	}
}
