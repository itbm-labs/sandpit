package cli

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the tips about the option --shadow.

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

// secretFiles are the patterns for the usual files with secrets in a project.
var secretFiles = []string{".env*", "*.pem", "*.key", "*.p12", "*.pfx", "id_rsa", "id_ecdsa", "id_ed25519"}

const (
	// secretFind limits the time to find the files with secrets.
	secretFind = time.Second
	// maxShadows is the limit of the daemon for the shadows of a sandbox.
	maxShadows = 32
)

// createTips gives the tips for the new sandbox sb. The workspace of a daemon
// on a remote host is not on this computer, so there are none for it.
func (a *app) createTips(ctx context.Context, c *client.Client, sb *api.Sandbox) {
	ws := str(sb.Workspace)
	if a.quiet || a.remote() || ws == "" {
		return
	}
	if sb.Mode == api.Direct || sb.Mode == api.Review {
		a.secretTip(ctx, c, sb, ws)
	}
	if sb.Mode == api.Review {
		if args := missingDepShadows(ws, strs(sb.Shadows)); len(args) > 0 {
			a.infof("Tip: %s keeps the dependencies out of the review.%s", shadowCommand(sb, args), newSandboxOnly(sb))
		}
	}
}

// secretTip tells which files with secrets the agent of the new sandbox sb can
// read, when sb is the first sandbox of its folder. A new worktree has only
// the files that Git tracks and the files that the user asked for.
func (a *app) secretTip(ctx context.Context, c *client.Client, sb *api.Sandbox, ws string) {
	guest, err := guestPath(ws)
	if err != nil || sb.Worktree != nil {
		return
	}
	patterns := make([]review.Pattern, len(secretFiles))
	for i, s := range secretFiles {
		if patterns[i], err = review.ParsePattern(s); err != nil {
			return
		}
	}
	var hidden []string
	for _, s := range strs(sb.Shadows) {
		hidden = append(hidden, strings.TrimPrefix(s, guest+"/"))
	}
	fctx, cancel := context.WithTimeout(ctx, secretFind)
	defer cancel()
	// In a very large folder, the tip has the files that are found in time.
	found, _ := workspace.FindShadows(fctx, ws, patterns, hidden)
	found = slices.DeleteFunc(found, func(m workspace.ShadowMatch) bool { return !m.Type.IsRegular() })
	if len(found) == 0 {
		return
	}
	list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Workspace: sb.Workspace})
	if err != nil || slices.ContainsFunc(list, func(o api.Sandbox) bool { return o.Id != sb.Id }) {
		return
	}
	var names, args []string
	n, left := 0, maxShadows-len(hidden)
	for i, s := range secretFiles {
		var of []string
		for _, m := range found {
			if m.Pattern == i {
				of = append(of, m.Path)
			}
		}
		// The daemon refuses a pattern that matches more files. Such files
		// are usually the data of tests.
		if len(of) == 0 || len(of) > left {
			continue
		}
		n, left = n+len(of), left-len(of)
		names = append(names, of...)
		arg := of[0]
		if len(of) > 1 {
			if arg = s; !review.IsPattern(s) {
				arg = "**/" + s
			}
		}
		args = append(args, "--shadow", arg)
	}
	if n == 0 {
		return
	}
	if n > 3 {
		names = append(names[:3], fmt.Sprintf("%d more", n-3))
	}
	for i := range names {
		names[i] = clean(names[i])
	}
	how := "run"
	if sb.Kit != nil {
		how = "make a new sandbox with"
	}
	a.infof("Tip: the agent can read %s that can have secrets: %s. To hide %s, %s: %s",
		plural(n, "file"), cloneinfo.List(names), map[bool]string{true: "it", false: "them"}[n == 1], how, shadowCommand(sb, args))
}

// shadowCommand is the command that gives the sandbox sb the shadows of args.
// The shadows of a sandbox with kits cannot change, so for such a sandbox it is
// only the options.
func shadowCommand(sb *api.Sandbox, args []string) string {
	if sb.Kit == nil {
		args = append([]string{"sandpit", "update", sb.Name}, args...)
	}
	return shellquote.Command(args...)
}

// newSandboxOnly is the sentence after shadowCommand for a sandbox with kits.
func newSandboxOnly(sb *api.Sandbox) string {
	if sb.Kit == nil {
		return ""
	}
	return " It is an option for a new sandbox."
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
// A dependency folder usually has most of them. name is the sandbox.
func (a *app) ignoredTip(name string, ignored *api.ReviewIgnoredChanges) {
	if ignored.Changes < manyIgnored {
		return
	}
	for _, p := range ignored.Paths {
		for _, d := range depFolders {
			if path.Base(p.Path) == d.name {
				a.infof("Tip: %s keeps the dependencies out of the review.", shadowCommand(&api.Sandbox{Name: name}, []string{"--shadow", p.Path}))
				return
			}
		}
	}
}
