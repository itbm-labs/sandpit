package cli

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// reviewSel is the PATH arguments of diff and apply for one sandbox.
type reviewSel struct {
	// paths are the paths for the API.
	paths []string
	// relative tells that an argument was a relative path. It starts at base,
	// a folder in the workspace ("" is the workspace). workspace is the host
	// path of the workspace, or empty when the CLI did not ask for it.
	relative  bool
	base      string
	workspace string
}

// reviewPaths converts the PATH arguments of diff and apply for the API.
//
// As with Git, a relative path starts at the current folder when that is in
// the workspace of the sandbox name. In another folder, and for a remote host,
// it starts at the workspace. The result has "/" separators and no "."
// element.
//
// An absolute path, or a path that starts with "~", becomes a clean absolute
// path, which the daemon finds in the workspace. For the local daemon on
// Windows, C:\src\app\x becomes /c/src/app/x (guestPath).
func (a *app) reviewPaths(cmd *cobra.Command, c *client.Client, name string, args []string) (*reviewSel, error) {
	sel := &reviewSel{}
	for _, p := range args {
		switch {
		case p == "":
			return nil, usagef(cmd, "a PATH must not be empty")
		case !absReviewPath(p):
			sel.relative = true
		}
	}
	if sel.relative && !a.remote() {
		sb, err := c.GetSandbox(cmd.Context(), name)
		if err != nil {
			return nil, err
		}
		if ws := str(sb.Workspace); ws != "" {
			sel.workspace, sel.base = ws, a.folderIn(ws)
		}
	}
	for _, p := range args {
		if absReviewPath(p) {
			abs, err := a.absPath(p)
			if err != nil {
				return nil, err
			}
			if !a.remote() {
				// The daemon looks for the path that the sandbox sees.
				if abs, err = guestPath(abs); err != nil {
					return nil, &cmdError{msg: err.Error()}
				}
			}
			sel.paths = append(sel.paths, abs)
			continue
		}
		rel := path.Join(sel.base, filepath.ToSlash(p))
		if rel == ".." || strings.HasPrefix(rel, "../") {
			where := "the workspace of sandbox " + clean(name)
			if sel.workspace != "" {
				where = "the workspace " + clean(sel.workspace)
			}
			return nil, &sandpitError{
				msg:  fmt.Sprintf("the PATH %s is not in %s", review.QuotePath(p), where),
				hint: "Give a path in the workspace. " + sel.start(),
			}
		}
		sel.paths = append(sel.paths, rel)
	}
	return sel, nil
}

// absReviewPath tells if the PATH argument p does not depend on the current
// folder.
func absReviewPath(p string) bool {
	return filepath.IsAbs(p) || p == "~" || strings.HasPrefix(p, "~/")
}

// folderIn gives the current folder relative to the host folder ws, with "/"
// separators. It gives "" when it is ws, or when it is not in ws. The overlay
// has the real names, so folderIn looks at the real path of the current folder
// first. It compares the folders and not their names, because a host can
// ignore the case of names.
func (a *app) folderIn(ws string) string {
	top, err := os.Stat(ws)
	if err != nil {
		return ""
	}
	wd, err := a.d.Getwd()
	if err != nil {
		return ""
	}
	try := []string{wd}
	if real, err := realpath.Eval(wd); err == nil && real != wd {
		try = []string{real, wd}
	}
	for _, dir := range try {
		for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
			if fi, err := os.Stat(d); err == nil && os.SameFile(fi, top) {
				rel, err := filepath.Rel(d, dir)
				if err != nil || rel == "." {
					return ""
				}
				return filepath.ToSlash(rel)
			}
			if d == filepath.Dir(d) {
				break
			}
		}
	}
	return ""
}

// start tells where a relative PATH starts.
func (s *reviewSel) start() string {
	switch {
	case s.base != "":
		return fmt.Sprintf("A relative PATH starts at the current folder: %s in the workspace %s.", review.QuotePath(s.base+"/"), clean(s.workspace))
	case s.workspace != "":
		return fmt.Sprintf("A relative PATH starts at the workspace %s.", clean(s.workspace))
	}
	return "A relative PATH starts at the workspace of the sandbox."
}

// maxNamedPaths is the largest number of PATHs in a message.
const maxNamedPaths = 3

// noChanges tells that sandbox name has no changes, or no changes at the
// PATHs of sel.
func (a *app) noChanges(name string, sel *reviewSel) {
	if len(sel.paths) == 0 {
		a.infof("Sandbox %s has no changes.", clean(name))
		return
	}
	var names []string
	for _, p := range sel.paths[:min(len(sel.paths), maxNamedPaths)] {
		names = append(names, review.QuotePath(p))
	}
	what := strings.Join(names, ", ")
	if n := len(sel.paths) - len(names); n > 0 {
		what += fmt.Sprintf(" or %s", plural(n, "other PATH"))
	}
	msg := fmt.Sprintf("No change of sandbox %s matches %s.", clean(name), what)
	if sel.relative {
		msg += " " + sel.start()
	}
	a.infof("%s See all changes with: sandpit diff %s --stat", msg, clean(name))
}

// The times of the progress lines of a review command. Tests change them.
var (
	// slowAfter is the time before the first line.
	slowAfter = time.Second
	// slowEvery is the time between two later lines.
	slowEvery = 10 * time.Second
)

// slow runs fn. While fn needs more than slowAfter, it prints lines on stderr
// that tell what the command does. No line comes after fn returns.
func (a *app) slow(what string, fn func() error) error {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		start := time.Now()
		t := time.NewTimer(slowAfter)
		defer t.Stop()
		for first := true; ; first = false {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if ctx.Err() != nil {
				return
			}
			if first {
				a.infof("%s...", what)
			} else {
				a.infof("%s... (%s)", what, time.Since(start).Round(time.Second))
			}
			t.Reset(slowEvery)
		}
	}()
	defer func() {
		cancel()
		<-done
	}()
	return fn()
}

// reading is the text of slow for a command that reads the changes.
func reading(name string) string { return "Reading the changes of sandbox " + clean(name) }
