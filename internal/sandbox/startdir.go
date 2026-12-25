package sandbox

import (
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The start folder of a sandbox is the folder where the agent, an exec with
// no folder, and an SSH session start (CreateRequest.Workdir). It is not the
// same as Sandbox.Workdir, which is the workspace, the clone or the folder
// of a mountless sandbox: the shadow folders, the clone and the move of a
// sandbox need that folder.
//
// The guest makes a start folder that does not exist, but never in a folder
// of the host and never in the clone (makeStartDir). A folder there must
// exist at the create. When the agent deletes it later, the agent and the
// commands start in Sandbox.Workdir.

// WorkFolder returns the folder where the agent and the commands with no
// folder start.
func (sb *Sandbox) WorkFolder() string {
	if sb.StartDir != "" {
		return sb.StartDir
	}
	return sb.Workdir
}

// checkStartDir checks the form of the start folder of a create request.
func checkStartDir(dir string) *Error {
	switch {
	case dir == "":
		return nil
	case len(dir) > maxGuestPath || cleanText(dir, maxGuestPath) != dir:
		return errInvalid("Give a path of printable characters, for example packages/api.", "the working folder %q is not valid", cleanText(dir, 256))
	case !path.IsAbs(dir) && !filepath.IsLocal(filepath.FromSlash(dir)):
		return errInvalid("Give a folder in the workspace, for example packages/api. For another folder of the sandbox, give an absolute path.",
			"the working folder %q is not in the workspace", dir)
	}
	return nil
}

// joinStartDir returns the start folder dir as a clean absolute guest path.
// A relative dir starts at base. checkStartDir checked dir.
func joinStartDir(base, dir string) string {
	if path.IsAbs(dir) {
		return path.Clean(dir)
	}
	return path.Join(base, dir)
}

// resolveStartDir returns the guest path of the start folder dir of a
// create request. It is empty when the request gives no folder, and for a
// relative folder of a mountless sandbox, whose working folder comes from
// the template (runCreate). A start folder in the workspace, or in another
// folder of the host, must exist, unless it is in a shadow folder. mounts
// are the mounts of the sandbox, and shadows are the guest paths of the shadow
// folders.
func resolveStartDir(dir string, mode Mode, ws workspace.Info, mounts []backend.Mount, shadows []string) (string, *Error) {
	if dir == "" || mode == ModeMountless && !path.IsAbs(dir) {
		return "", nil
	}
	base := ""
	if ws.Path != "" {
		base = guestPath(ws.Path)
	}
	guest := joinStartDir(base, dir)
	for _, s := range shadows {
		if guestWithin(guest, s) {
			return guest, nil
		}
	}
	// The host folder of the deepest mount that has the guest path. In
	// clone mode, the workspace is not a mount at its own path, and the
	// clone gets the folders of the repository.
	src, at := "", ""
	if base != "" && guestWithin(guest, base) {
		src, at = ws.Path, base
	}
	for _, mt := range mounts {
		if guestWithin(guest, mt.Destination) && len(mt.Destination) > len(at) {
			src, at = mt.Source, mt.Destination
		}
	}
	if src == "" {
		return guest, nil
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(guest, at), "/")
	if !isHostFolder(src, rel) {
		return "", errInvalid("Make the folder first, or give another working folder.",
			"the working folder %s does not exist in %s", cleanText(rel, 256), cleanText(src, 256))
	}
	return guest, nil
}

// isHostFolder tells if rel is a folder in the host folder src. A link that
// leads out of src is no folder: it leads to another place in the sandbox.
func isHostFolder(src, rel string) bool {
	root, err := os.OpenRoot(src)
	if err != nil {
		return false
	}
	defer root.Close()
	if rel == "" {
		return true
	}
	fi, err := root.Stat(filepath.FromSlash(rel))
	return err == nil && fi.IsDir()
}

// makeStartDir tells if the guest makes the start folder of sb when it does
// not exist. It does not make a folder in a mount, in a shadow folder or in
// the workspace.
func makeStartDir(sb *Sandbox) bool {
	if sb.StartDir == "" {
		return false
	}
	if sb.Mode != ModeMountless && sb.Workdir != "" && guestWithin(sb.StartDir, sb.Workdir) {
		return false
	}
	for _, mt := range sb.Mounts {
		if guestWithin(sb.StartDir, mt.Destination) {
			return false
		}
	}
	return true
}
