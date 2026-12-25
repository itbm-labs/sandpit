package sandbox

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// shadowPattern is a shadow of a request that is a pattern, for example
// ".env*". The create makes a shadow for each file and folder of the
// workspace that the pattern matches. The sandbox keeps only the paths.
type shadowPattern struct {
	text    string
	pattern review.Pattern
}

// splitShadows splits the shadows of a request in paths and patterns. A
// pattern has a "*", a "?" or a "[", and is not a path that the host has.
func splitShadows(in []string, ws workspace.Info) (paths []string, patterns []shadowPattern, xerr *Error) {
	for _, s := range in {
		name, wantFile := strings.CutSuffix(s, shadowFileSuffix)
		if !review.IsPattern(name) {
			paths = append(paths, s)
			continue
		}
		guest, xerr := shadowGuestPath(name, ws)
		if xerr != nil {
			return nil, nil, xerr
		}
		rel := strings.TrimPrefix(guest, guestPath(ws.Path)+"/")
		if _, err := os.Lstat(filepath.Join(shadowBase(ws), filepath.FromSlash(rel))); err == nil {
			paths = append(paths, s)
			continue
		}
		if wantFile {
			return nil, nil, errInvalid("Give the pattern without "+shadowFileSuffix+". The type of each path comes from the host.",
				"the shadow %q is a pattern, so it cannot have %s", cleanText(name, 256), shadowFileSuffix)
		}
		// A pattern with a slash starts at the workspace, as "./.env*" does.
		text, dir := strings.CutSuffix(filepath.ToSlash(name), "/")
		if strings.Contains(text, "/") {
			rel = "/" + rel
		}
		if dir {
			rel += "/"
		}
		p, err := review.ParsePattern(rel)
		if err != nil {
			return nil, nil, errInvalid("Give a pattern such as \".env*\" or \"config/*.pem\".", "bad shadow pattern %q: %v", cleanText(name, 256), err)
		}
		patterns = append(patterns, shadowPattern{text: name, pattern: p})
	}
	return paths, patterns, nil
}

// addMatches adds the files and folders of the workspace that the patterns
// match. It gives warnings for the user.
func (s *shadowSet) addMatches(ctx context.Context, patterns []shadowPattern, ws workspace.Info) (warnings []string, xerr *Error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	base, prefix := shadowBase(ws), guestPath(ws.Path)+"/"
	var hidden []string
	for _, p := range s.paths {
		hidden = append(hidden, strings.TrimPrefix(p, prefix))
	}
	list := make([]review.Pattern, len(patterns))
	for i, p := range patterns {
		list[i] = p.pattern
	}
	found, err := workspace.FindShadows(ctx, base, list, hidden)
	switch {
	case errors.Is(err, workspace.ErrFindLimit):
		return nil, errInvalid("Give the path of each file, or a pattern that starts at the workspace, for example \"./.env*\".",
			"the workspace %s has too many files to search it for a shadow pattern", ws.Path)
	case err != nil:
		return nil, errInvalid("Give the path of each file.", "cannot search the workspace %s for a shadow pattern: %s", ws.Path, cleanText(err.Error(), maxErrText))
	}
	used := make([]bool, len(patterns))
	var links []string
	for _, f := range found {
		used[f.Pattern] = true
		if f.Type == fs.ModeSymlink {
			links = append(links, f.Path)
			continue
		}
		s.paths = append(s.paths, prefix+f.Path)
		if !f.Type.IsDir() {
			s.files = append(s.files, prefix+f.Path)
		}
	}
	if len(s.paths) > maxShadows {
		return nil, errInvalid("Use a pattern that matches fewer files, or give the folder of the files.",
			"the shadow patterns give too many shadow paths: %d (the limit is %d)", len(s.paths), maxShadows)
	}
	if xerr := s.sort(); xerr != nil {
		return nil, xerr
	}
	for i, p := range patterns {
		if !used[i] {
			warnings = append(warnings, "No file of the workspace matches the shadow pattern "+cleanText(p.text, 256)+". Sandpit does not hide a file that you add later.")
		}
	}
	for _, l := range links {
		// A link to a hidden file, or out of the workspace, shows nothing.
		target, err := realpath.Eval(filepath.Join(base, filepath.FromSlash(l)))
		if err != nil || !within(target, base) || target == base {
			continue
		}
		rel, _ := filepath.Rel(base, target)
		guest := prefix + filepath.ToSlash(rel)
		if !slices.ContainsFunc(s.paths, func(p string) bool { return guest == p || strings.HasPrefix(guest, p+"/") }) {
			warnings = append(warnings, "The symbolic link "+cleanText(l, 256)+" matches a shadow pattern, but Sandpit does not hide the file "+
				cleanText(filepath.ToSlash(rel), 256)+", which it names. To hide the file, give its path with --shadow.")
			break
		}
	}
	return warnings, nil
}
