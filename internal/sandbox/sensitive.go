package sandbox

import (
	"fmt"
	"strings"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The check for sensitive folders at a create, and for the new mounts of an
// update.
//
// workspace.CheckSensitive knows the home folder and the folders with keys
// and logins. A create with such a folder needs AllowSensitive, for each
// client: the command line, the terminal dashboard, the desktop app, the
// environment files and the API. A client can ask the user and send the
// request again.
//
// The check is only for a new sandbox and for a new mount. A sandbox that
// exists keeps its folders, also when an earlier version made it.

const (
	sensitiveHint     = "Use a project folder, or run the agent with no host folder: --mode mountless. To use this folder all the same, add --allow-sensitive-folders (allow_sensitive_folders in the API)."
	sensitiveHomeHint = "Use a project folder, or run the agent with no host folder: --mode mountless."
	moveSensitiveHint = "Give another folder with --workspace, leave out the extra mounts with --drop-mounts, or add --allow-sensitive-folders."
)

// checkSensitive returns the error for a sensitive workspace or a sensitive
// extra mount of a create request. ws is the real path of the workspace,
// or "".
func (m *manager) checkSensitive(req CreateRequest, ws string, extra []backend.Mount) *Error {
	if req.AllowSensitive || req.helper != nil || m.homeFolders == nil {
		return nil
	}
	// The message names each folder: a request that accepts one accepts
	// all of them.
	var found []string
	if ws != "" {
		if s := workspace.CheckSensitive(ws, m.homeFolders(ws)); s != nil {
			found = append(found, "the workspace "+s.Text())
		}
	}
	for _, mt := range extra {
		if s := workspace.CheckSensitive(mt.Source, m.homeFolders(mt.Source)); s != nil {
			found = append(found, "the mount "+s.Text())
		}
	}
	if len(found) == 0 {
		return nil
	}
	const most = 4
	if n := len(found) - most; n > 0 {
		found = append(found[:most], fmt.Sprintf("%d more mounts have private data", n))
	}
	err := newError(CodeForbidden, sensitiveHint, "%s", cleanText(strings.Join(found, ". Also, "), most*maxErrText))
	err.Reason = ReasonSensitiveFolder
	return err
}

// holdsProtected is the error for a host folder that holds the Sandpit
// folder d. No request can accept it. The home folder is the usual one, so
// its message tells more.
func (m *manager) holdsProtected(real, d string) *Error {
	if m.homeFolders != nil {
		if s := workspace.CheckSensitive(real, m.homeFolders(real)); s != nil && s.Home != "" {
			return newError(CodeForbidden, sensitiveHomeHint, "the folder %s. It also holds the Sandpit folder %s, which a sandbox must not see",
				cleanText(s.Text(), maxErrText), d)
		}
	}
	return newError(CodeForbidden, "Use a folder that does not hold "+d+".",
		"the folder %s holds the Sandpit folder %s, which a sandbox must not see", real, d)
}
