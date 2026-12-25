package workspace

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/review"
)

// maxFindEntries is the largest number of files and folders that FindShadows
// looks at.
const maxFindEntries = 200000

// ErrFindLimit tells that a folder has more than maxFindEntries files and
// folders.
var ErrFindLimit = errors.New("the folder has too many files")

// findSkip are the folders that FindShadows does not search: Git data and
// installed packages. A package can have files such as cacert.pem that the
// programs in the sandbox need.
var findSkip = []string{".git", "node_modules", "site-packages", "vendor", ".venv", "venv", ".tox"}

// exampleSuffixes are the ends of the names of example files. Git usually
// tracks them, and they have no secrets.
var exampleSuffixes = []string{".example", ".sample", ".template", ".dist"}

// ShadowMatch is a path that a pattern matches.
type ShadowMatch struct {
	// Path is relative to the folder, with slashes.
	Path string
	// Type is the type of a regular file, a folder or a symbolic link.
	Type fs.FileMode
	// Pattern is the index of the first pattern that matches.
	Pattern int
}

// ShadowPattern returns the pattern of a value of --shadow. text is the value,
// and rel is its clean path relative to the workspace, with slashes. A pattern
// with a slash starts at the workspace, as "./.env*" does.
func ShadowPattern(text, rel string) (review.Pattern, error) {
	text, dir := strings.CutSuffix(filepath.ToSlash(text), "/")
	if strings.Contains(text, "/") {
		rel = "/" + rel
	}
	if dir {
		rel += "/"
	}
	return review.ParsePattern(rel)
}

// FindShadows returns the paths in dir that one of the patterns matches, the
// paths near the top first. It does not search the folders that match, the
// folders of findSkip and the paths of hidden, which are relative to dir. It
// leaves out example files. It follows no symbolic link. With an error, the
// result is not complete.
func FindShadows(ctx context.Context, dir string, patterns []review.Pattern, hidden []string) ([]ShadowMatch, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	depth := 0 // no limit
	if !slices.ContainsFunc(patterns, func(p review.Pattern) bool { return p.Depth() == 0 }) {
		for _, p := range patterns {
			depth = max(depth, p.Depth())
		}
	}
	var out []ShadowMatch
	left := maxFindEntries
	for level, dirs := 1, []string{"."}; len(dirs) > 0 && (depth == 0 || level <= depth); level++ {
		var next []string
		for _, d := range dirs {
			if err := ctx.Err(); err != nil {
				return out, err
			}
			ents := readDirIn(root, d, left+1)
			if left -= len(ents); left < 0 {
				return out, ErrFindLimit
			}
			slices.SortFunc(ents, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
			for _, e := range ents {
				p, typ := path.Join(d, e.Name()), e.Type()
				switch {
				case slices.Contains(hidden, p):
					continue
				case typ.IsDir():
					if slices.ContainsFunc(findSkip, func(s string) bool { return strings.EqualFold(s, e.Name()) }) {
						continue
					}
				case !typ.IsRegular() && typ != fs.ModeSymlink, isExample(e.Name()):
					continue
				}
				if i := slices.IndexFunc(patterns, func(pt review.Pattern) bool { return pt.Match(p, typ.IsDir()) }); i >= 0 {
					out = append(out, ShadowMatch{Path: p, Type: typ, Pattern: i})
				} else if typ.IsDir() {
					next = append(next, p)
				}
			}
		}
		dirs = next
	}
	return out, nil
}

func isExample(name string) bool {
	return slices.ContainsFunc(exampleSuffixes, func(s string) bool { return strings.HasSuffix(strings.ToLower(name), s) })
}
