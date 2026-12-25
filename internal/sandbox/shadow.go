package sandbox

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/itbm-labs/sandpit/internal/workspace"
)

// shadowFileSuffix marks a shadow path as a file, as in ".env:file". It is
// necessary only when the host does not have the file at the create.
const shadowFileSuffix = ":file"

// shadowSet are the shadows of a create request.
type shadowSet struct {
	// paths are the guest paths of the shadow folders and files, sorted, so
	// that a parent folder comes before its subfolders.
	paths []string
	// files are the items of paths that are files.
	files []string
	// typed are the paths of the request, with shadowFileSuffix at each
	// file. A new worktree has no untracked file such as .env, so the type
	// of the path comes from the repository.
	typed []string
}

// resolveShadows returns the shadows of a create request. A shadow is a
// path relative to the workspace, a guest path in the workspace, or a host
// path in the workspace. On Windows, a relative path can have backslashes.
//
// The type of a shadow comes from the host: a file gives a shadow file, and
// a folder gives a shadow folder. A path that the host does not have is a
// folder, or a file with shadowFileSuffix.
func resolveShadows(in []string, ws workspace.Info) (shadowSet, *Error) {
	const example = "Give a path in the workspace, for example node_modules or .env."
	var out shadowSet
	gws := guestPath(ws.Path)
	for _, s := range in {
		name, wantFile := strings.CutSuffix(s, shadowFileSuffix)
		if name == "" || strings.IndexByte(name, 0) >= 0 {
			return shadowSet{}, errInvalid(example, "bad shadow path %q", cleanText(s, 256))
		}
		var guest string
		c := path.Clean(filepath.ToSlash(name))
		h := filepath.Clean(name)
		switch {
		case gws != "" && path.IsAbs(c) && strings.HasPrefix(c, gws+"/"):
			// A guest path. The guest is Linux, so the compare is case
			// sensitive, also on Windows, where within is not.
			guest = c
		case gws != "" && filepath.IsAbs(h) && within(h, ws.RealPath) && h != ws.RealPath:
			rel, _ := filepath.Rel(ws.RealPath, h)
			guest = path.Join(gws, filepath.ToSlash(rel))
		case gws != "" && filepath.IsAbs(h) && within(h, ws.Path) && h != ws.Path:
			rel, _ := filepath.Rel(ws.Path, h)
			guest = path.Join(gws, filepath.ToSlash(rel))
		case gws != "" && !path.IsAbs(c) && !filepath.IsAbs(h) && filepath.VolumeName(h) == "" &&
			c != "." && c != ".." && !strings.HasPrefix(c, "../"):
			guest = path.Join(gws, c)
		default:
			return shadowSet{}, errInvalid(example,
				"the shadow path %q is not in the workspace %s", cleanText(name, 256), ws.Path)
		}
		if slices.Contains(out.paths, guest) {
			return shadowSet{}, errInvalid("", "the shadow path %s is in the list twice", guest)
		}
		file, xerr := shadowIsFile(ws, strings.TrimPrefix(guest, gws+"/"), wantFile)
		if xerr != nil {
			return shadowSet{}, xerr
		}
		out.paths = append(out.paths, guest)
		if file {
			out.files = append(out.files, guest)
			name += shadowFileSuffix
		}
		out.typed = append(out.typed, name)
	}
	sort.Strings(out.paths)
	sort.Strings(out.files)
	for _, f := range out.files {
		for _, p := range out.paths {
			if strings.HasPrefix(f, p+"/") {
				return shadowSet{}, errInvalid("Remove one of the two.", "the shadow path %s is in the shadow path %s, which hides it", f, p)
			}
			if strings.HasPrefix(p, f+"/") {
				return shadowSet{}, errInvalid("Remove one of the two.", "the shadow path %s is in the shadow path %s, which is a file", p, f)
			}
		}
	}
	return out, nil
}

// shadowIsFile tells if the shadow at rel, a path relative to the workspace,
// is a file. want tells that the request has shadowFileSuffix.
func shadowIsFile(ws workspace.Info, rel string, want bool) (bool, *Error) {
	base := ws.RealPath
	if base == "" {
		base = ws.Path
	}
	p := filepath.Join(base, filepath.FromSlash(rel))
	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return want, nil
	case err != nil:
		// For example, a name in the path is a file. The start gives the
		// exact error.
		return want, nil
	case fi.Mode()&fs.ModeSymlink != 0:
		return false, errInvalid("Give the path that the link names, when it is in the workspace.",
			"the shadow path %s is a symbolic link", p)
	case fi.IsDir() && want:
		return false, errInvalid("Give the path without "+shadowFileSuffix+".", "the shadow path %s is a folder, not a file", p)
	}
	return !fi.IsDir(), nil
}

// isShadowFile tells if the shadow at the guest path p of sb is a file.
func (sb *Sandbox) isShadowFile(p string) bool { return slices.Contains(sb.ShadowFiles, p) }
