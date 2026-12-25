// Package services has the Go services that the desktop app binds to its
// front end. Each service is a thin wrapper over the Go SDK
// (pkg/client), the CLI or a helper package. The package does not import
// Wails: package app gives it small interfaces (Emitter, Dialogs, Windows,
// Autostart), so that the tests need no GTK.
//
// Wails binds every exported method of a service type, and a page in the
// app can call any of them. The front end is therefore not a trust
// boundary, and each bound method checks its own input:
//
//   - AppService.OpenURL opens only https URLs, and only after the user
//     agrees in a native dialog.
//   - SandboxService.OpenFolder, OpenInEditor and OpenEditor take a
//     sandbox ID, not a path. They open only the host folder that the
//     daemon reports for that sandbox, or, for the editors with SSH, a
//     vscode-remote URI that the app makes from the sandbox. The app asks
//     in a native dialog before it changes ~/.ssh/config.
//   - HistoryService.Export and SandboxService.SaveLogs write only the file
//     that the user selects in a native dialog.
//   - HistoryService.Copy writes the text of a conversation to the
//     clipboard. The page gives only the ID of the conversation.
//   - SystemService.ChangeSettings changes only the keys of a fixed list. No
//     key of the list names a program, a file or a host.
//   - SandboxService.Create, JobService.CreateSandbox and TaskService.Create
//     ask in a native dialog before a sandbox gets the home folder or a folder
//     with keys.
//   - SandboxService.OpenPullRequest pushes only the commit of a preview of
//     this app run, only to the remote of the preview, and only after the user
//     agrees in a native dialog. The dialog shows the branch and the URL of
//     the remote.
//   - SandboxService.OpenPort takes a sandbox ID and a host port, not a
//     URL. It opens http://IP:PORT/ only for a port that the daemon reports
//     for that sandbox.
//   - TerminalService.Paste returns the text of the clipboard only for an
//     open terminal of this app run, and only after the user agrees in a
//     native dialog. The dialog shows the start of the text.
//   - SystemService.RevokeToken revokes a token only after the user agrees
//     in a native dialog. No method returns a token value.
//   - The editor preference is a name of a fixed list, or the absolute path
//     of one of these programs, with no arguments. The app never runs a
//     shell.
//   - DisplayService.Open takes a sandbox ID and returns a session ID. The
//     display stream accepts each session ID of this app run only once.
//
// A secret value goes from SecretService.Set to the daemon and nowhere
// else: not into a log, an error text or a return value. The same is true
// for the code of a login (SecretService.SubmitLoginCode and
// McpService.SubmitLoginCode) and for the values of the credential
// headers of an event sink (SystemService.SetSinkCredential). The key of a
// credential helper (SecretService.UseHelper and SetCustomHelper) does not
// go into an error text either.
//
// Every error of a bound method goes to the front end through MarshalError
// as {"code","message","hint"}.
package services

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/locate"
	"github.com/itbm-labs/sandpit/desktop/internal/opener"
	"github.com/itbm-labs/sandpit/desktop/internal/prefs"
	"github.com/itbm-labs/sandpit/desktop/internal/recent"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Names of the Wails events and streams of the app.
const (
	// EventBuild carries the output of template builds (BuildEvent).
	EventBuild = "sandpit:build"
	// StreamAttach is the stream of the terminal sessions.
	StreamAttach = "sandpit.attach"
)

// Emitter sends events to the front end.
type Emitter interface {
	Emit(name string, data any)
}

// Dialogs shows native dialogs. A native dialog is not a part of the web
// page, so a page cannot change it or click it.
type Dialogs interface {
	// Confirm asks a question with the buttons okLabel and Cancel. It
	// returns true when the user selects okLabel.
	Confirm(ctx context.Context, title, message, okLabel string) (bool, error)
	// PickFolder asks for a folder. It returns "" when the user cancels.
	PickFolder(ctx context.Context, title string) (string, error)
	// PickFile asks for a file. It returns "" when the user cancels.
	PickFile(ctx context.Context, title string) (string, error)
	// SaveFile asks for the path of a new file. name is the first value of
	// the name. The dialog asks before it gives the path of a file that
	// exists. SaveFile returns "" when the user cancels.
	SaveFile(ctx context.Context, title, name string) (string, error)
}

// Windows controls the windows of the app.
type Windows interface {
	// ShowMain shows the main window at a route of the front end, for
	// example "/sandboxes".
	ShowMain(route string) error
}

// Clipboard reads and writes the clipboard of the host.
type Clipboard interface {
	// Text returns the text of the clipboard. ok is false when the
	// clipboard has no text.
	Text() (text string, ok bool)
	// SetText puts a text into the clipboard. It tells if that worked.
	SetText(text string) bool
}

// Autostart starts the app at login.
type Autostart interface {
	Enable() error
	Disable() error
}

// Deps are the parts that the services use. New fills the fields that are
// nil or empty with defaults.
type Deps struct {
	// Client is the client of the daemon.
	Client *client.Client
	// Host is the daemon host of the app (--host): empty for the local
	// daemon. The CLI gets it.
	Host string
	// Paths are the folders of Sandpit for this user. Empty:
	// paths.Default.
	Paths paths.Paths
	// Prefs is the store of the preferences. Nil: the file of Paths.
	Prefs *prefs.Store
	// Recent is the store of the recent folders. Nil: the file of Paths.
	Recent *recent.Store
	// CLI runs the sandpit CLI. Nil: an ExecCLI.
	CLI CLI
	// Opener opens folders, editors and URLs. Nil: an opener.Opener.
	Opener *opener.Opener
	// Dialogs shows native dialogs. Nil: every dialog fails.
	Dialogs Dialogs
	// Clipboard reads and writes the clipboard. Nil: TerminalService.Paste
	// and HistoryService.Copy fail.
	Clipboard Clipboard
	// Windows controls the windows. Nil: ShowMain fails.
	Windows Windows
	// Emitter sends events. Nil: events go nowhere.
	Emitter Emitter
	// Autostart starts the app at login. Nil: StartAtLogin cannot change.
	Autostart Autostart
	// NewService makes the manager of the per-user daemon service. Nil:
	// service.New with the daemon that locate finds.
	NewService func() (service.Manager, error)
	// Locate finds a program of Sandpit. Nil: locate.Binary.
	Locate func(name string) (string, error)
	// Execs holds the terminal sessions of this app run. Nil: a new
	// registry.
	Execs *Execs
	// Displays holds the display sessions of this app run. Nil: a new
	// registry.
	Displays *Displays
	// Version is the version of the app.
	Version string
	// Commit is the Git commit of the app.
	Commit string
	// Now returns the time. Nil: time.Now.
	Now func() time.Time
	// NumCPU is the number of CPUs of the host, for the CPU use of a
	// sandbox with no CPU limit. Zero: runtime.NumCPU.
	NumCPU int
}

// Set holds all bound services of the app.
type Set struct {
	Sandbox  *SandboxService
	Terminal *TerminalService
	Network  *NetworkService
	Approval *ApprovalService
	Secret   *SecretService
	Template *TemplateService
	System   *SystemService
	Prefs    *PrefsService
	App      *AppService
	Update   *UpdateService
	Kit      *KitService
	Mcp      *McpService
	Display  *DisplayService
	Job      *JobService
	Usage    *UsageService
	History  *HistoryService
	Task     *TaskService

	// Execs is the registry of terminal sessions. The attach stream uses
	// it to accept only sessions of this app run.
	Execs *Execs
	// Displays is the registry of display sessions. The display stream
	// uses it to accept only sessions of this app run.
	Displays *Displays
}

// New makes all services.
func New(d Deps) (*Set, error) {
	if d.Client == nil {
		return nil, errors.New("services: the client is not set")
	}
	if err := d.fill(); err != nil {
		return nil, err
	}
	builds := newBuilds(d.CLI, d.Emitter, d.Host)
	jobs := newJobs(&d)
	return &Set{
		Sandbox:  &SandboxService{d: &d, cpu: newCPUSamples(d.Now, d.NumCPU), usage: newUsageLog(d.Now, d.NumCPU)},
		Terminal: &TerminalService{d: &d},
		Network:  &NetworkService{d: &d},
		Approval: &ApprovalService{d: &d},
		Secret:   &SecretService{d: &d},
		Template: &TemplateService{d: &d, builds: builds},
		System:   &SystemService{d: &d},
		Prefs:    &PrefsService{d: &d},
		App:      &AppService{d: &d},
		Update:   &UpdateService{d: &d},
		Kit:      &KitService{d: &d, builds: newBuildsFor(d.CLI, d.Emitter, d.Host, EventKitBuild, "kit-build-")},
		Mcp:      &McpService{d: &d},
		Display:  &DisplayService{d: &d},
		Job:      &JobService{d: &d, jobs: jobs},
		Usage:    &UsageService{d: &d},
		History:  &HistoryService{d: &d, jobs: jobs},
		Task:     &TaskService{d: &d},
		Execs:    d.Execs,
		Displays: d.Displays,
	}, nil
}

// fill sets the defaults of d.
func (d *Deps) fill() error {
	if d.Paths.ConfigDir == "" {
		p, err := paths.Default()
		if err != nil {
			return err
		}
		d.Paths = p
	}
	if d.Prefs == nil {
		d.Prefs = prefs.NewStore(d.Paths.DesktopSettingsFile())
	}
	if d.Recent == nil {
		d.Recent = recent.NewStore(filepath.Join(d.Paths.StateDir, "desktop-folders.json"))
	}
	if d.Locate == nil {
		d.Locate = locate.Binary
	}
	if d.CLI == nil {
		d.CLI = &ExecCLI{Locate: d.Locate, Host: d.Host}
	}
	if d.Opener == nil {
		d.Opener = &opener.Opener{}
	}
	if d.Emitter == nil {
		d.Emitter = nopEmitter{}
	}
	if d.Execs == nil {
		d.Execs = NewExecs()
	}
	if d.Displays == nil {
		d.Displays = NewDisplays(0)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.NewService == nil {
		d.NewService = d.defaultService
	}
	return nil
}

// defaultService makes the manager of the per-user daemon service.
func (d *Deps) defaultService() (service.Manager, error) {
	bin, _ := d.Locate("sandpitd")
	c := d.Client
	return service.New(service.Options{
		DaemonPath: bin,
		LogDir:     d.Paths.StateDir,
		Stop:       func(ctx context.Context) error { return shutdown(ctx, c) },
		Running:    func(ctx context.Context) bool { return healthy(ctx, c) },
	})
}

type nopEmitter struct{}

func (nopEmitter) Emit(string, any) {}

// healthy tells if the daemon answers the health check within 2 seconds.
func healthy(ctx context.Context, c *client.Client) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := c.Health(ctx)
	return err == nil
}

func ptr[T any](v T) *T { return &v }

// checkID checks a sandbox, rule, exec or operation ID from the front end.
func checkID(what, id string) error {
	if id == "" {
		return invalidf("the %s is not set", what)
	}
	if len(id) > 256 || hasControl(id) {
		return invalidf("the %s is not valid", what)
	}
	return nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == '\u2028' || r == '\u2029' || isBidi(r) {
			return true
		}
	}
	return false
}

func isBidi(r rune) bool {
	return r == '\u061c' || r == '\u200e' || r == '\u200f' || (r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069')
}
