package cli

import (
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the tips about the option --shadow for a new sandbox.

// depFolders are the usual dependency folders at the top of a project, with
// the files that tell that the project uses them.
var depFolders = []struct {
	name    string
	because []string
}{
	{"node_modules", []string{"package.json"}},
	{".venv", []string{"pyproject.toml", "requirements.txt", "setup.py", "Pipfile"}},
	{"vendor", []string{"composer.json"}},
}

// manyIgnored is the number of changes in ignored paths from which diff and
// apply give the tip.
const manyIgnored = 100

// maxIgnoreFile is the largest .gitignore file that the tips read.
const maxIgnoreFile = 1 << 20

// createTips gives the tips for the new sandbox sb. The workspace of a daemon
// on a remote host is not on this computer, so there are none for it.
func (a *app) createTips(sb *api.Sandbox) {
	ws := str(sb.Workspace)
	if a.quiet || a.remote() || ws == "" {
		return
	}
	if sb.Mode == api.Review {
		if args := missingDepShadows(ws, strs(sb.Shadows)); len(args) > 0 {
			a.infof("Tip: %s keeps the dependencies out of the review. It is an option for a new sandbox.", shellquote.Command(args...))
		}
	}
}

// missingDepShadows returns the --shadow options for the dependency folders
// of the project ws that Git ignores and that no shadow has. Git tracks the
// other folders, so their changes are for the review.
func missingDepShadows(ws string, shadows []string) []string {
	guest, err := guestPath(ws)
	if err != nil {
		return nil
	}
	var args []string
	for _, d := range depFolders {
		uses := slices.ContainsFunc(d.because, func(name string) bool {
			fi, err := os.Stat(filepath.Join(ws, name))
			return err == nil && fi.Mode().IsRegular()
		})
		if uses && !slices.Contains(shadows, path.Join(guest, d.name)) && gitIgnores(ws, d.name) {
			args = append(args, "--shadow", d.name)
		}
	}
	return args
}

// gitIgnores tells if a .gitignore file ignores the folder name in dir. It
// reads the files from dir up to the top of the repository. It does not run
// Git, because an agent can have changed the Git settings of the folder.
func gitIgnores(dir, name string) bool {
	for rel := name; ; {
		if data, err := readSmallFile(filepath.Join(dir, ".gitignore"), maxIgnoreFile); err == nil {
			if ignored, ok := review.Ignores(data, rel, true); ok {
				return ignored
			}
		}
		parent := filepath.Dir(dir)
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil || parent == dir {
			return false
		}
		dir, rel = parent, filepath.Base(dir)+"/"+rel
	}
}

// ignoredTip gives the tip after the line about the changes in ignored paths.
// A dependency folder usually has most of them.
func (a *app) ignoredTip(ignored *api.ReviewIgnoredChanges) {
	if ignored.Changes < manyIgnored {
		return
	}
	for _, p := range ignored.Paths {
		for _, d := range depFolders {
			if path.Base(p.Path) == d.name {
				a.infof("Tip: %s keeps the dependencies out of the review. It is an option for a new sandbox.", shellquote.Command("--shadow", p.Path))
				return
			}
		}
	}
}
