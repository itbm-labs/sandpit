package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The question for a sensitive folder: the home folder, a folder that holds
// it, or a folder with keys or logins (internal/workspace/sensitive.go).
//
// The daemon refuses such a folder without allow_sensitive_folders. The CLI
// checks the folders of a local daemon itself first, so that the question
// comes before a login and before the build of a template. For the server of
// a remote host, only the daemon knows the home folder.

const (
	sensitiveFlag     = "--allow-sensitive-folders"
	sensitiveNoFolder = "Use a project folder, or run the agent with no host folder: --mode mountless."
)

// hasFeature tells if the daemon has a function of api.SystemInfo.Features.
func (a *app) hasFeature(ctx context.Context, c *client.Client, name string) (bool, error) {
	info, err := a.daemonInfo(ctx, c)
	if err != nil {
		return false, err
	}
	return slices.Contains(strs(info.Features), name), nil
}

// daemonInfo returns the information about the daemon. It asks the daemon
// one time.
func (a *app) daemonInfo(ctx context.Context, c *client.Client) (*api.SystemInfo, error) {
	if a.info == nil {
		info, err := c.SystemInfo(ctx)
		if err != nil {
			return nil, err
		}
		a.info = info
	}
	return a.info, nil
}

// allowSensitive asks for the sensitive folders of a create request on this
// computer. When the user accepts them, or gave the flag, the request tells
// it to the daemon. The flag does not help for a folder that the daemon never
// accepts, so the error for it comes here, before a login and a build.
func (a *app) allowSensitive(ctx context.Context, c *client.Client, req *api.SandboxCreate) error {
	if !a.remote() {
		text, never := a.sensitiveText(*req)
		switch {
		case never:
			return &cmdError{msg: text, hint: sensitiveNoFolder}
		case text != "" && req.AllowSensitiveFolders == nil:
			if err := a.askSensitive(text); err != nil {
				return err
			}
			req.AllowSensitiveFolders = ptr(true)
		}
	}
	if req.AllowSensitiveFolders == nil {
		return nil
	}
	ok, err := a.hasFeature(ctx, c, api.FeatureSensitiveFolders)
	if err != nil {
		return err
	}
	if !ok {
		// An old daemon has no check, and it refuses the field.
		req.AllowSensitiveFolders = nil
	}
	return nil
}

// sensitiveText returns the text for the sensitive folders of a request, or
// "". never tells that a folder holds a folder of Sandpit, which the daemon
// never accepts.
func (a *app) sensitiveText(req api.SandboxCreate) (text string, never bool) {
	if a.probes == nil || a.probes.homeFolders == nil {
		return "", false
	}
	type folder struct{ what, path string }
	var list []folder
	if req.Workspace != nil && req.Worktree == nil && (req.Mode == nil || *req.Mode != api.Mountless) {
		list = append(list, folder{"the workspace ", *req.Workspace})
	}
	if req.Mounts != nil {
		for _, m := range *req.Mounts {
			list = append(list, folder{"the mount ", m.Source})
		}
	}
	var found []string
	for _, f := range list {
		s := workspace.CheckSensitive(f.path, a.probes.homeFolders(f.path))
		d := a.sandpitFolderIn(f.path)
		switch {
		case d != "" && s != nil && s.Home != "":
			return fmt.Sprintf("%s%s. It also holds the Sandpit folder %s, which a sandbox must not see", f.what, clean(s.Text()), clean(d)), true
		case d != "":
			return fmt.Sprintf("%s%s holds the Sandpit folder %s, which a sandbox must not see", f.what, clean(f.path), clean(d)), true
		case s != nil:
			found = append(found, f.what+clean(s.Text()))
		}
	}
	return strings.Join(found, ". Also, "), false
}

// sandpitFolderIn returns a folder of Sandpit that the host folder dir is or
// holds, or "". The home folder usually holds all of them, and ~/.config the
// one with the settings.
func (a *app) sandpitFolderIn(dir string) string {
	if a.d.Paths == nil {
		return ""
	}
	p, err := a.d.Paths()
	if err != nil {
		return ""
	}
	for _, d := range []string{p.DataDir, p.ConfigDir, p.StateDir} {
		if d != "" && workspace.Holds(dir, d) {
			return d
		}
	}
	return ""
}

// askSensitive shows the text of a sensitive folder and asks. The default
// answer is no. When the CLI cannot ask, it stops and names the flag.
func (a *app) askSensitive(text string) error {
	if !a.canAsk() {
		return &cmdError{msg: text, hint: sensitiveNoFolder + " To use this folder all the same, add " + sensitiveFlag + "."}
	}
	a.warnf("%s.", text)
	err := a.confirm("Give the sandbox this folder all the same?", "")
	if errors.Is(err, errDeclined) {
		return &hintError{err: err, hint: sensitiveNoFolder}
	}
	return err
}

// retrySensitive asks for the sensitive folder that the daemon found, and
// sets the field of the request. It returns err when err has another cause.
func (a *app) retrySensitive(req *api.SandboxCreate, err error) error {
	var ae *client.Error
	if !errors.As(err, &ae) || ae.Reason != client.ReasonSensitiveFolder || req.AllowSensitiveFolders != nil {
		return err
	}
	if err := a.askSensitive(clean(ae.Message)); err != nil {
		return err
	}
	req.AllowSensitiveFolders = ptr(true)
	return nil
}
