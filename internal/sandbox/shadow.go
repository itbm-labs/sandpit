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
	var out shadowSet
	gws := guestPath(ws.Path)
	for _, s := range in {
		name, wantFile := strings.CutSuffix(s, shadowFileSuffix)
		guest, xerr := shadowGuestPath(name, ws)
		if xerr != nil {
			return shadowSet{}, xerr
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
	if xerr := out.sort(); xerr != nil {
		return shadowSet{}, xerr
	}
	return out, nil
}

// folders returns the items of paths that are folders.
func (s *shadowSet) folders() []string {
	return slices.DeleteFunc(slices.Clone(s.paths), func(p string) bool { return slices.Contains(s.files, p) })
}

// sort sorts the paths, and refuses a file in another shadow.
func (s *shadowSet) sort() *Error {
	sort.Strings(s.paths)
	sort.Strings(s.files)
	for _, f := range s.files {
		for _, p := range s.paths {
			if strings.HasPrefix(f, p+"/") {
				return errInvalid("Remove one of the two.", "the shadow path %s is in the shadow path %s, which hides it", f, p)
			}
			if strings.HasPrefix(p, f+"/") {
				return errInvalid("Remove one of the two.", "the shadow path %s is in the shadow path %s, which is a file", p, f)
			}
		}
	}
	return nil
}

// shadowGuestPath returns the guest path of name, which is a shadow of a
// request with no suffix.
func shadowGuestPath(name string, ws workspace.Info) (string, *Error) {
	const example = "Give a path in the workspace, for example node_modules or .env."
	if name == "" || strings.IndexByte(name, 0) >= 0 {
		return "", errInvalid(example, "bad shadow path %q", cleanText(name, 256))
	}
	gws := guestPath(ws.Path)
	c := path.Clean(filepath.ToSlash(name))
	h := filepath.Clean(name)
	switch {
	case gws != "" && path.IsAbs(c) && strings.HasPrefix(c, gws+"/"):
		// A guest path. The guest is Linux, so the compare is case
		// sensitive, also on Windows, where within is not.
		return c, nil
	case gws != "" && filepath.IsAbs(h) && within(h, ws.RealPath) && h != ws.RealPath:
		rel, _ := filepath.Rel(ws.RealPath, h)
		return path.Join(gws, filepath.ToSlash(rel)), nil
	case gws != "" && filepath.IsAbs(h) && within(h, ws.Path) && h != ws.Path:
		rel, _ := filepath.Rel(ws.Path, h)
		return path.Join(gws, filepath.ToSlash(rel)), nil
	case gws != "" && !path.IsAbs(c) && !filepath.IsAbs(h) && filepath.VolumeName(h) == "" &&
		c != "." && c != ".." && !strings.HasPrefix(c, "../"):
		return path.Join(gws, c), nil
	}
	return "", errInvalid(example, "the shadow path %q is not in the workspace %s", cleanText(name, 256), ws.Path)
}

// shadowBase returns the host folder of the shadows.
func shadowBase(ws workspace.Info) string {
	if ws.RealPath == "" {
		return ws.Path
	}
	return ws.RealPath
}

// shadowIsFile tells if the shadow at rel, a path relative to the workspace,
// is a file. want tells that the request has shadowFileSuffix.
func shadowIsFile(ws workspace.Info, rel string, want bool) (bool, *Error) {
	p := filepath.Join(shadowBase(ws), filepath.FromSlash(rel))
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
