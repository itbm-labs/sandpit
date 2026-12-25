package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the commands of review mode: diff and apply. In review
// mode, the writes of a sandbox go to an overlay, and the host workspace
// gets them only when the user applies them.
//
// The paths, the link targets and the patch come from the guest, so they
// are untrusted. The commands show each path as Git does with
// core.quotePath (review.QuotePath): a path with a special byte is in
// double quotes, with C escapes, so it is printable ASCII. On a terminal,
// and with colour, the patch goes through escapeTerminal. To a file or a
// pipe with no colour, the patch stays as it is, so that git apply can
// read it.

const (
	// maxUnified is the largest number of context lines of a patch, as
	// in the API.
	maxUnified = 100
	// maxSeenBody is the largest JSON body of an apply request that names
	// the changes that the user saw. The limit of the daemon is 8 MiB.
	maxSeenBody = 7 << 20
	// maxSeenPaths is the largest number of paths, and of expect items,
	// of an apply request (the API limit).
	maxSeenPaths = 100000
	// reviewHintTimeout limits the diff that counts the changes after
	// an attach ends.
	reviewHintTimeout = 5 * time.Second
	// maxPatchLine is the largest part of a patch line that patchWriter
	// holds before it writes it.
	maxPatchLine = 64 << 10
)

// The colours of a patch, as git diff uses them.
const (
	colorMeta  = "\x1b[1m"
	colorFrag  = "\x1b[36m"
	colorOld   = "\x1b[31m"
	colorNew   = "\x1b[32m"
	colorReset = "\x1b[m"
)

// diffForm is the output form of sandpit diff.
type diffForm int

const (
	formPatch diffForm = iota
	formStat
	formNameOnly
	formNameStatus
	formJSON
)

// diffFlags are the flags of sandpit diff.
type diffFlags struct {
	stat       bool
	nameOnly   bool
	nameStatus bool
	binary     bool
	git        bool
	ignored    bool
	unified    int
	color      string
}

// applyFlags are the flags of sandpit apply.
type applyFlags struct {
	dryRun      bool
	force       bool
	overwrite   bool
	discard     bool
	interactive bool
	ignored     bool
	merge       bool
	markers     bool
	skip        bool
}

func (a *app) diffCmd() *cobra.Command {
	var o diffFlags
	cmd := &cobra.Command{
		Use:   "diff NAME [PATH...]",
		Short: "Show the changes of a sandbox in review or clone mode",
		Long: `Diff shows the changes of a sandbox in review or clone mode. In review mode,
the writes of the sandbox go to an overlay, and the host workspace does not
change. Diff compares the overlay with the host workspace as it is now.

In clone mode, diff compares the files of the clone with the newest commit
that the host repository also has. So the diff has the commits of the agent
and the files that are not committed, also new files. Diff also gets the
commits into the host repository, as a stop does, and tells how to merge
them. For a stopped sandbox, the diff has only the commits.

In direct mode, there is no diff: the sandbox writes to the workspace
itself. Use git diff in the workspace.

With no PATH, diff shows all changes. A folder selects all the changes in it.
A relative PATH starts at the current folder when that is in the workspace,
as with git diff. In another folder, it starts at the workspace. An absolute
PATH must be in the workspace. The output always has paths that start at the
workspace.

The default output is a patch in the format of git diff. You can give the
patch to git apply. For a binary file, the patch has only a line that tells
that the file is different, and git apply then refuses the patch. Use
--binary to put the content of the binary files in the patch.

The patch comes from the sandbox, so it is untrusted.
On a terminal, and with colour, diff shows each control character as an
escape sequence, for example \x1b. To a file or a pipe with no colour, diff
writes the bytes of the patch with no change.

The other outputs:

  - --stat: the number of changed lines of each file, and a summary line.
  - --name-only: only the paths. -q gives the same output.
  - --name-status: a letter for the kind of each change (A added, M
    modified, D deleted, T type changed), a mark (! in conflict with the
    host, x refused) and the path.
  - --format json: the list of changes, with the digests that apply uses.

In review mode, two kinds of changes are not in the output. Diff shows a line
on stderr that tells how many there are:

  - The changes in .git folders. The Git data of the sandbox is private to
    it, because apply never copies it. To list these changes, use --git with
    --name-status, --name-only, --stat or --format json. To get the commits
    of an agent, use clone mode.
  - The changes of the paths that .gitignore ignores, for example
    node_modules. To see them, use --ignored, or give the PATH.

Diff puts a path that has a special character in double quotes, as Git
does. A change in conflict with the host, and a change that apply refuses,
get a warning on stderr. Diff names the first 20 changes of each kind, and
then gives the number of the others. --name-status and --format json show
all of them.

In review mode, diff needs a running sandbox. For the gvisor backend, diff
also works on a stopped sandbox.`,
		Example: `  sandpit diff claude-my-app
  sandpit diff claude-my-app --stat
  sandpit diff claude-my-app src/ README.md
  sandpit diff claude-my-app --binary > changes.patch`,
		Args:              minArgs(1, "a sandbox NAME, and optional PATHs"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runDiff(cmd, args[0], args[1:], &o)
		},
	}
	fs := cmd.Flags()
	fs.BoolVar(&o.stat, "stat", false, "show the number of changed lines of each file, and a summary line")
	fs.BoolVar(&o.nameOnly, "name-only", false, "show only the paths of the changes (the same as -q)")
	fs.BoolVar(&o.nameStatus, "name-status", false, "show the kind, a conflict mark and the path of each change")
	fs.BoolVar(&o.git, "git", false, "list also the changes in .git folders")
	fs.BoolVar(&o.ignored, "ignored", false, "show also the changes of the paths that .gitignore ignores")
	fs.BoolVar(&o.binary, "binary", false, "put the content of the binary files in the patch, for git apply")
	fs.IntVarP(&o.unified, "unified", "U", 3, "number of context lines in the patch, from 0 to 100")
	fs.StringVar(&o.color, "color", "auto", "colour the patch and the --stat output: auto, always or never (auto: only on a terminal, and only when NO_COLOR is empty and TERM is not dumb)")
	return cmd
}

func (a *app) applyCmd() *cobra.Command {
	var o applyFlags
	cmd := &cobra.Command{
		Use:   "apply NAME [PATH...]",
		Short: "Copy the changes of a sandbox in review mode to the host",
		Long: `Apply copies the changes of a sandbox in review mode to the host workspace.
With no PATH, apply copies all changes. It then shows the number of changes
and asks first.

A PATH selects a change, or all the changes in a folder. A relative PATH
starts at the current folder when that is in the workspace. In another
folder, it starts at the workspace. An absolute PATH must be in the
workspace.

Apply writes nothing when a change is in conflict with the host, for
example when the host file changed after the sandbox read it. Examine the
change with sandpit diff. Then use one of these options:

  - --merge puts the changes of the host and of the sandbox together in each
    text file, as git merge-file does. When both changed the same lines, the
    file stays in conflict.
  - --conflict-markers does the same, and also writes a file in which both
    changed the same lines. The file then has both versions between conflict
    markers. Correct the file on the host.
  - --skip-conflicts copies only the other changes.
  - --overwrite writes the sandbox version over the host version.

Apply never copies these changes, and shows them as refused: a symbolic link
that points out of the workspace, a device or a FIFO, and a name that is not
valid UTF-8.

Apply leaves out the changes in .git folders. The Git data of the sandbox is
private to it. To get Git commits out of a sandbox, use clone mode. Apply
also leaves out the changes of the paths that .gitignore ignores, for
example node_modules. To copy them, use --ignored, or give the PATH.

Apply does not work in clone mode. There, fetch and merge the commits of the
sandbox.

With --discard, apply removes the selected changes from the diff, and does
not copy them. The next start of the sandbox removes them from the sandbox,
so that the sandbox sees the host files again.

With -i, apply asks about each change: y copies it, n skips it, d shows its
patch and q stops. Apply then copies only the changes that you accepted.
Apply copies a change of a folder only when you accept all the changes in
the folder.

Apply exits with code 1 when a change is refused or in conflict, and when it
writes conflict markers.`,
		Example: `  sandpit apply claude-my-app
  sandpit apply claude-my-app src/main.go docs/
  sandpit apply claude-my-app --dry-run
  sandpit apply claude-my-app --merge
  sandpit apply claude-my-app README.md --overwrite
  sandpit apply claude-my-app build/ --discard
  sandpit apply claude-my-app -i`,
		Args:              minArgs(1, "a sandbox NAME, and optional PATHs"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runApply(cmd, args[0], args[1:], &o)
		},
	}
	fs := cmd.Flags()
	fs.BoolVarP(&o.dryRun, "dry-run", "n", false, "show what apply would do, and write nothing")
	fs.BoolVarP(&o.force, "force", "f", false, "do not ask for a confirmation")
	fs.BoolVar(&o.merge, "merge", false, "merge the text files that the host and the sandbox changed")
	fs.BoolVar(&o.markers, "conflict-markers", false, "merge as --merge, and write conflict markers where both changed the same lines")
	fs.BoolVar(&o.skip, "skip-conflicts", false, "leave out the changes that are in conflict with the host")
	fs.BoolVar(&o.overwrite, "overwrite", false, "copy also the changes that are in conflict with the host")
	fs.BoolVar(&o.discard, "discard", false, "discard the selected changes, and do not copy them")
	fs.BoolVar(&o.ignored, "ignored", false, "select also the changes of the paths that .gitignore ignores")
	fs.BoolVarP(&o.interactive, "interactive", "i", false, "ask about each change")
	return cmd
}

// useColor tells if the output gets colour. auto gives colour when stdout
// is a terminal, NO_COLOR is empty and TERM is not dumb.
func (a *app) useColor(mode string) bool {
	switch mode {
	case "always":
		return true
	case "never":
		return false
	}
	return a.term.StdoutIsTerminal() && a.d.Getenv("NO_COLOR") == "" && a.d.Getenv("TERM") != "dumb"
}

// diffForm checks the flags of diff and returns the output form.
func (a *app) diffForm(cmd *cobra.Command, o *diffFlags) (diffForm, error) {
	n, form := 0, formPatch
	if o.stat {
		n, form = n+1, formStat
	}
	if o.nameOnly {
		n, form = n+1, formNameOnly
	}
	if o.nameStatus {
		n, form = n+1, formNameStatus
	}
	if n > 1 {
		return 0, usagef(cmd, "use only one of --stat, --name-only and --name-status")
	}
	switch {
	case a.jsonOut():
		if o.nameOnly || o.nameStatus {
			return 0, usagef(cmd, "--format json does not work with --name-only or --name-status")
		}
		form = formJSON
	case n == 0 && a.quiet:
		form = formNameOnly
	}
	if o.git && form == formPatch {
		return 0, usagef(cmd, "--git lists changes that a patch does not have, so use it with --name-status, --name-only, --stat or --format json")
	}
	if o.binary && form != formPatch {
		return 0, usagef(cmd, "--binary works only with the patch output")
	}
	if flagChanged(cmd.Flags(), "unified") {
		if form != formPatch {
			return 0, usagef(cmd, "-U works only with the patch output")
		}
		if o.unified < 0 || o.unified > maxUnified {
			return 0, usagef(cmd, "-U must be from 0 to %d", maxUnified)
		}
	}
	switch o.color {
	case "auto", "always", "never":
	default:
		return 0, usagef(cmd, "unknown --color %q: use auto, always or never", o.color)
	}
	return form, nil
}

func (a *app) runDiff(cmd *cobra.Command, name string, args []string, o *diffFlags) error {
	form, err := a.diffForm(cmd, o)
	if err != nil {
		return err
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	sel, err := a.reviewPaths(cmd, c, name, args)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	d, err := a.getDiff(ctx, c, name, &client.DiffOptions{Paths: sel.paths, Stat: o.stat, Git: o.git, Ignored: o.ignored})
	if err != nil {
		return err
	}
	if form == formJSON {
		return a.printJSON(d)
	}
	a.reviewWarnings(d)
	if d.Clone != nil && len(d.Changes) > 0 {
		defer a.cloneDiffNote(ctx, c, name, d.Clone)
	}
	defer a.hiddenNotice(d.Git, d.Ignored, name, "Add --ignored to see them.")
	color := a.useColor(o.color)
	switch form {
	case formNameOnly:
		for _, ch := range d.Changes {
			fmt.Fprintln(a.out, review.QuotePath(ch.Path))
		}
		return nil
	case formNameStatus:
		for _, ch := range d.Changes {
			fmt.Fprintf(a.out, "%s%s %s\n", kindLetter(ch.Kind), changeMark(ch), review.QuotePath(ch.Path))
		}
		return nil
	case formStat:
		if len(d.Changes) == 0 {
			a.noChanges(name, sel)
			return nil
		}
		return a.printStat(d, color)
	}
	if len(d.Changes) == 0 {
		a.noChanges(name, sel)
		return nil
	}
	po := &client.PatchOptions{Paths: sel.paths, Binary: o.binary, Ignored: o.ignored}
	if flagChanged(cmd.Flags(), "unified") {
		po.Context = &o.unified
	}
	return a.showPatch(ctx, c, name, po, color)
}

// getDiff gets the changes of the sandbox name.
func (a *app) getDiff(ctx context.Context, c *client.Client, name string, o *client.DiffOptions) (d *api.ReviewDiff, err error) {
	err = a.slow(reading(name), func() error {
		d, err = c.SandboxDiff(ctx, name, o)
		return err
	})
	return d, err
}

// showPatch gets a patch and writes it to stdout.
func (a *app) showPatch(ctx context.Context, c *client.Client, name string, po *client.PatchOptions, color bool) error {
	var body io.ReadCloser
	err := a.slow(reading(name), func() (err error) {
		body, err = c.SandboxPatch(ctx, name, po)
		return err
	})
	if err != nil {
		return err
	}
	defer body.Close()
	left := &binaryLines{}
	if err := a.copyPatch(io.TeeReader(body, left), color); err != nil {
		return err
	}
	if left.n == 0 || a.term.StdoutIsTerminal() {
		// On a terminal, the user sees the lines of the binary files.
		return nil
	}
	if po.Binary {
		a.warnf("the patch does not have the content of %s, because a file is larger than 64 MiB or the daemon is older than this command. git apply refuses the patch. Use sandpit apply to copy these files.", plural(left.n, "binary file"))
	} else {
		a.warnf("the patch does not have the content of %s, so git apply refuses it. Add --binary to put the content in the patch.", plural(left.n, "binary file"))
	}
	return nil
}

// binaryLines counts the lines of a patch that tell that a binary file is
// different, and so have no content for git apply. A content line of a
// patch starts with " ", "+", "-" or "\", and a line of binary content with a
// letter and characters with no space, so only a header line can match.
type binaryLines struct {
	n int
	// line is the start of the current line, at most the length of
	// binaryLine.
	line []byte
}

// binaryLine is the start of the line of a binary file.
const binaryLine = "Binary files "

// Write implements io.Writer. It gives no error.
func (b *binaryLines) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		part := p
		if i >= 0 {
			part = p[:i]
		}
		if free := len(binaryLine) - len(b.line); free > 0 && len(part) > 0 {
			b.line = append(b.line, part[:min(free, len(part))]...)
			if string(b.line) == binaryLine {
				b.n++
			}
		}
		if i < 0 {
			break
		}
		b.line, p = b.line[:0], p[i+1:]
	}
	return n, nil
}

// readErr is a reader that keeps its first error, so that a copy can tell
// a read error from a write error.
type readErr struct {
	r   io.Reader
	err error
}

func (r *readErr) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF && r.err == nil {
		r.err = err
	}
	return n, err
}

// copyPatch copies a patch from r to stdout. On a terminal, and with
// colour, it escapes the patch (see patchWriter). A read error gives an
// error that tells that the patch is not complete, because the daemon
// breaks the connection when a large patch fails after its start.
func (a *app) copyPatch(r io.Reader, color bool) error {
	var w io.Writer = a.out
	var pw *patchWriter
	if color || a.term.StdoutIsTerminal() {
		pw = &patchWriter{w: a.out, color: color}
		w = pw
	}
	src := &readErr{r: r}
	_, err := io.Copy(w, src)
	if pw != nil {
		if cerr := pw.Close(); err == nil {
			err = cerr
		}
	}
	if src.err != nil {
		return &sandpitError{
			msg:  "the patch is not complete: " + src.err.Error(),
			hint: "The output stops before the end of the patch. Do not use it. Run the command again.",
		}
	}
	return err
}

// maxPathWarnings is the largest number of changes that reviewWarnings names
// for each kind of warning.
const maxPathWarnings = 20

// reviewWarnings prints the warnings of a diff to stderr: the warnings of
// the daemon, a list that is not complete, and the changes that apply
// refuses or that are in conflict with the host. It names at most
// maxPathWarnings changes of each kind.
func (a *app) reviewWarnings(d *api.ReviewDiff) {
	for _, w := range strs(d.Warnings) {
		a.warnf("%s", oneLine(w))
	}
	if d.Truncated != nil && *d.Truncated {
		a.warnf("sandbox %s has more changes than the daemon can list. Give PATHs to see the other changes.", oneLine(d.Sandbox))
	}
	refused, conflicts := 0, 0
	for _, ch := range d.Changes {
		switch {
		case inGitDir(ch.Path):
			// Only --git and a PATH in a .git folder list this change, and
			// apply refuses each of them.
		case str(ch.Refused) != "":
			if refused++; refused <= maxPathWarnings {
				a.warnf("apply refuses %s: %s", review.QuotePath(ch.Path), oneLine(*ch.Refused))
			}
		case str(ch.Conflict) != "":
			if conflicts++; conflicts <= maxPathWarnings {
				a.warnf("%s is in conflict with the host: %s", review.QuotePath(ch.Path), oneLine(*ch.Conflict))
			}
		}
	}
	all := "To see all of them, run: sandpit diff --name-status " + clean(d.Sandbox)
	if n := refused - maxPathWarnings; n > 0 {
		a.warnf("apply refuses %s. %s", plural(n, "other change"), all)
	}
	if n := conflicts - maxPathWarnings; n > 0 {
		verb := "are"
		if n == 1 {
			verb = "is"
		}
		a.warnf("%s %s in conflict with the host. %s", plural(n, "other change"), verb, all)
	}
	a.hostEditedWarning(d)
}

// hostEditedWarning tells which files the host changed while the sandbox
// ran, before the sandbox wrote them (review.NoteHostEdited). There is no
// conflict, but the sandbox version can be from before the change of the
// host.
func (a *app) hostEditedWarning(d *api.ReviewDiff) {
	var files []string
	for _, ch := range d.Changes {
		if slices.Contains(strs(ch.Notes), review.NoteHostEdited) {
			files = append(files, review.QuotePath(ch.Path))
		}
	}
	if len(files) == 0 {
		return
	}
	more := ""
	if n := len(files) - 5; n > 0 {
		files, more = files[:5], fmt.Sprintf(" and %d more", n)
	}
	a.warnf("the host changed %s%s while the sandbox ran, before the sandbox wrote the file. Check in the patch that the sandbox version has the change of the host.", strings.Join(files, ", "), more)
}

// inGitDir tells if a name of the path p is ".git".
func inGitDir(p string) bool {
	return slices.Contains(strings.Split(p, "/"), review.GitDir)
}

// hiddenNotice tells what the sandbox has that is not in the list of
// changes: the commits in its .git folder, and the changes of ignored paths.
// hint tells how to get the changes of the ignored paths. An older daemon
// gives no counts, because it lists all changes.
func (a *app) hiddenNotice(git *api.ReviewGitChanges, ignored *api.ReviewIgnoredChanges, name, hint string) {
	if git != nil {
		var has []string
		switch {
		case git.Commits > 0 && git.CommitsUnknown:
			has = append(has, "at least "+plural(git.Commits, "commit"))
		case git.Commits > 0:
			has = append(has, plural(git.Commits, "commit"))
		case git.CommitsUnknown:
			has = append(has, "new Git data")
		}
		if git.Stash {
			has = append(has, "a Git stash")
		}
		if len(has) > 0 {
			a.infof("Sandbox %s has %s in its private .git folder. Apply never copies Git data. To get the commits of an agent, use clone mode.",
				clean(name), strings.Join(has, " and "))
		}
	}
	if ignored == nil || ignored.Changes <= 0 {
		return
	}
	var paths []string
	for i, p := range ignored.Paths {
		if i == 3 {
			break
		}
		paths = append(paths, review.QuotePath(p.Path))
	}
	in := strings.Join(paths, ", ")
	if n := len(ignored.Paths) + ignored.MorePaths - len(paths); n > 0 {
		in += fmt.Sprintf(" and %d more", n)
	}
	a.infof("%s in ignored paths (%s) %s not in the list. %s", plural(ignored.Changes, "change"), in, isOrAre(ignored.Changes), hint)
	a.ignoredTip(name, ignored)
}

// isOrAre returns "is" for 1, else "are".
func isOrAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// kindLetter returns the letter of the kind of a change, as in git diff
// --name-status.
func kindLetter(k api.ReviewChangeKind) string {
	switch k {
	case api.ReviewChangeKindAdded:
		return "A"
	case api.ReviewChangeKindModified:
		return "M"
	case api.ReviewChangeKindDeleted:
		return "D"
	case api.ReviewChangeKindTypeChanged:
		return "T"
	}
	return "?"
}

// changeMark returns the mark of a change for --name-status: "x" for a
// change that apply refuses, "!" for a change in conflict, else a space.
func changeMark(ch api.ReviewChange) string {
	switch {
	case str(ch.Refused) != "":
		return "x"
	case str(ch.Conflict) != "":
		return "!"
	}
	return " "
}

// statRow is a line of the --stat output.
type statRow struct {
	name     string
	count    string
	add, del int
	binary   string
}

// printStat writes the --stat output, in the layout of git diff --stat:
// the path, the number of changed lines and a bar of "+" and "-", then a
// summary line. A binary file shows its sizes, when the daemon gives them.
func (a *app) printStat(d *api.ReviewDiff, color bool) error {
	width := 80
	if a.term.StdoutIsTerminal() {
		if cols, _, err := a.term.Size(); err == nil && cols > 0 {
			width = cols
		}
	}
	rows := make([]statRow, 0, len(d.Changes))
	nameWidth, countWidth, maxChange, adds, dels := 0, 0, 0, 0, 0
	for _, ch := range d.Changes {
		r := statRow{name: review.QuotePath(ch.Path)}
		if ch.Binary != nil && *ch.Binary {
			r.count = "Bin"
			if hasSize(ch.Old) || hasSize(ch.New) {
				r.binary = fmt.Sprintf("%d -> %d bytes", sideSize(ch.Old), sideSize(ch.New))
			}
		} else {
			r.add, r.del = max(derefInt(ch.LinesAdded), 0), max(derefInt(ch.LinesDeleted), 0)
			r.count = strconv.Itoa(r.add + r.del)
			maxChange = max(maxChange, r.add+r.del)
			adds += r.add
			dels += r.del
		}
		nameWidth = max(nameWidth, len(r.name))
		countWidth = max(countWidth, len(r.count))
		rows = append(rows, r)
	}
	// A line is " NAME | COUNT BAR".
	fixed := 1 + 3 + countWidth + 1
	nameWidth = min(nameWidth, max(width-fixed-10, 10))
	graph := max(width-fixed-nameWidth, 1)
	for _, r := range rows {
		name := r.name
		if len(name) > nameWidth {
			// QuotePath gives printable ASCII, so a cut at a byte is a
			// cut at a character.
			name = "..." + name[len(name)-(nameWidth-3):]
		}
		line := fmt.Sprintf(" %-*s | %*s", nameWidth, name, countWidth, r.count)
		if r.binary != "" {
			line += " " + r.binary
		} else if r.add+r.del > 0 {
			add, del := r.add, r.del
			if maxChange > graph {
				add, del = scaleStat(add, maxChange, graph), scaleStat(del, maxChange, graph)
			}
			plus, minus := strings.Repeat("+", add), strings.Repeat("-", del)
			if color {
				if plus != "" {
					plus = colorNew + plus + colorReset
				}
				if minus != "" {
					minus = colorOld + minus + colorReset
				}
			}
			line += " " + plus + minus
		}
		if _, err := fmt.Fprintln(a.out, line); err != nil {
			return err
		}
	}
	summary := " " + plural(len(rows), "change")
	if adds > 0 || dels == 0 {
		summary += ", " + plural(adds, "insertion") + "(+)"
	}
	if dels > 0 || adds == 0 {
		summary += ", " + plural(dels, "deletion") + "(-)"
	}
	_, err := fmt.Fprintln(a.out, summary)
	return err
}

// scaleStat scales a number of lines to a bar of at most width
// characters, as git does: a change that is not 0 gets at least one
// character.
func scaleStat(n, maxChange, width int) int {
	if n == 0 || maxChange == 0 {
		return 0
	}
	return 1 + n*(width-1)/maxChange
}

// hasSize tells if one side of a change has a size. A diff of a clone has no
// sizes.
func hasSize(s *api.ReviewSide) bool { return s != nil && s.Size != nil }

// sideSize returns the size of one side of a change, or 0.
func sideSize(s *api.ReviewSide) int64 {
	if s == nil || s.Size == nil {
		return 0
	}
	return *s.Size
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// patchWriter writes a patch from a sandbox to a terminal. It escapes the
// bytes with escapeTerminal, and keeps tabs and new lines. With color, it
// colours each line as git diff does. The colour codes are the only
// control characters that it writes. It holds at most maxPatchLine bytes of
// a line, so a patch with long lines can stream. Call Close at the end.
type patchWriter struct {
	w     io.Writer
	color bool
	// buf holds the bytes of the current line that are not written yet.
	buf []byte
	// mid tells that a part of the current line is written.
	mid bool
	// code is the colour code of the current line.
	code string
	// header tells that the current line is in the header of a file
	// section: from "diff --git" to the first "@@" line.
	header bool
	err    error
}

// Write implements io.Writer.
func (p *patchWriter) Write(b []byte) (int, error) {
	if p.err != nil {
		return 0, p.err
	}
	n := len(b)
	for len(b) > 0 && p.err == nil {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			p.buf = append(p.buf, b...)
			if len(p.buf) >= maxPatchLine {
				p.emit(false)
			}
			break
		}
		p.buf = append(p.buf, b[:i+1]...)
		b = b[i+1:]
		p.emit(true)
	}
	if p.err != nil {
		return 0, p.err
	}
	return n, nil
}

// Close writes the rest of the patch. It ends the colour of a line with no
// new line at its end.
func (p *patchWriter) Close() error {
	if p.err == nil && (len(p.buf) > 0 || p.mid) {
		p.emit(true)
	}
	return p.err
}

// emit writes the bytes in buf. end tells that they end the line: with a
// new line, or at the end of the patch.
func (p *patchWriter) emit(end bool) {
	line := p.buf
	nl := len(line) > 0 && line[len(line)-1] == '\n'
	if nl {
		line = line[:len(line)-1]
	}
	var out []byte
	if !p.mid && p.color {
		p.code = p.lineColor(line)
		out = append(out, p.code...)
	}
	out, rest := appendEscaped(out, line, end)
	if end {
		if p.code != "" {
			out = append(out, colorReset...)
		}
		if nl {
			out = append(out, '\n')
		}
		p.buf, p.mid, p.code = p.buf[:0], false, ""
	} else {
		// rest is an incomplete UTF-8 sequence at the end of buf. Keep it
		// for the next bytes.
		p.buf, p.mid = append(p.buf[:0], rest...), true
	}
	if _, err := p.w.Write(out); err != nil {
		p.err = err
	}
}

// lineColor returns the colour code of a patch line, from its start. A
// content line of a patch always starts with " ", "+", "-" or "\", so a
// line from the guest cannot look like a header line.
func (p *patchWriter) lineColor(line []byte) string {
	switch {
	case bytes.HasPrefix(line, []byte("diff --git ")):
		p.header = true
		return colorMeta
	case bytes.HasPrefix(line, []byte("@@")):
		p.header = false
		return colorFrag
	case p.header:
		return colorMeta
	case bytes.HasPrefix(line, []byte("+")):
		return colorNew
	case bytes.HasPrefix(line, []byte("-")):
		return colorOld
	}
	return ""
}

func (a *app) runApply(cmd *cobra.Command, name string, args []string, o *applyFlags) error {
	if o.markers {
		o.merge = true
	}
	switch {
	case o.discard && o.overwrite:
		return usagef(cmd, "--overwrite does not work with --discard")
	case o.discard && (o.merge || o.skip):
		return usagef(cmd, "--merge, --conflict-markers and --skip-conflicts do not work with --discard, because a discard has no conflicts")
	case o.overwrite && (o.merge || o.skip):
		return usagef(cmd, "--overwrite does not work with --merge, --conflict-markers or --skip-conflicts")
	}
	if o.interactive && !a.canAsk() {
		return &cmdError{
			msg:  "--interactive needs a terminal to ask questions",
			hint: "Give the PATHs of the changes: sandpit apply " + name + " PATH...",
		}
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	sel, err := a.reviewPaths(cmd, c, name, args)
	if err != nil {
		return err
	}
	paths := sel.paths
	ctx := cmd.Context()
	req := api.ReviewApply{}
	if o.dryRun {
		req.DryRun = ptr(true)
	}
	if o.overwrite {
		req.Overwrite = ptr(true)
	}
	if o.discard {
		req.Discard = ptr(true)
	}
	if o.ignored {
		req.Ignored = ptr(true)
	}
	if o.merge {
		req.Merge = ptr(true)
	}
	if o.markers {
		req.ConflictMarkers = ptr(true)
	}
	if o.skip {
		req.SkipConflicts = ptr(true)
	}
	ask := !o.force && !o.dryRun && len(paths) == 0
	if !o.interactive && !ask {
		if len(paths) > 0 {
			req.Paths = &paths
		}
		return a.doApply(ctx, c, name, "", req, o)
	}

	// Get the changes, to ask about them. The request then names the
	// changes that the user accepted, with their digests: apply then
	// writes no other change, and the daemon gives a conflict when the
	// sandbox or the host entry changed after the question.
	d, err := a.getDiff(ctx, c, name, &client.DiffOptions{Paths: paths, Ignored: o.ignored})
	if err != nil {
		return err
	}
	if d.Clone != nil {
		// Apply cannot work in clone mode, so there is nothing to ask. The
		// daemon tells how to take the commits.
		req.DryRun = ptr(true)
		if _, err := a.sendApply(ctx, c, name, req); err != nil {
			return err
		}
		return &cmdError{msg: fmt.Sprintf("sandbox %s is in clone mode, and apply works only in review mode", clean(name)),
			hint: "Fetch and merge the commits of the sandbox: git fetch sandpit-" + name}
	}
	if d.Ignored == nil {
		// An older daemon lists the changes of the ignored paths, and does
		// not know the field.
		req.Ignored = nil
	}
	for _, w := range strs(d.Warnings) {
		a.warnf("%s", oneLine(w))
	}
	if len(d.Changes) == 0 {
		a.noChanges(name, sel)
		if a.jsonOut() {
			return a.printJSON(api.ReviewApplyResult{Items: []api.ReviewApplyItem{}, DryRun: o.dryRun, Git: d.Git, Ignored: d.Ignored})
		}
		a.hiddenNotice(d.Git, d.Ignored, name, o.ignoredHint())
		return nil
	}
	if !o.discard {
		a.hostEditedWarning(d)
	}
	if d.Truncated != nil && *d.Truncated && len(paths) == 0 {
		return &cmdError{
			msg:  fmt.Sprintf("sandbox %s has more changes than the daemon can list, so apply needs PATHs", name),
			hint: "Give the PATHs of the changes: sandpit apply " + name + " PATH...",
		}
	}
	if o.interactive {
		accepted, err := a.chooseChanges(ctx, c, name, d, o)
		if err != nil {
			return err
		}
		if len(accepted) == 0 {
			a.infof("You accepted no changes. Apply wrote nothing.")
			if a.jsonOut() {
				return a.printJSON(api.ReviewApplyResult{Items: []api.ReviewApplyItem{}, DryRun: o.dryRun, Git: d.Git, Ignored: d.Ignored})
			}
			return nil
		}
		a.setSeen(&req, accepted, paths)
		return a.doApply(ctx, c, name, d.Workspace, req, o)
	}
	a.setSeen(&req, d.Changes, paths)
	n := applyCounts{}
	for _, ch := range d.Changes {
		switch {
		case str(ch.Refused) != "":
			n.refused++
			continue
		case str(ch.Conflict) != "":
			n.conflicts++
		}
		n.apply++
	}
	if !o.discard && !o.overwrite && n.conflicts > 0 {
		// The daemon writes nothing when a change is in conflict and has no
		// merge, so there is nothing to ask. A dry run shows the conflicts
		// and the merges, and it cannot write when the conflicts went away
		// after the diff.
		dry := req
		dry.DryRun = ptr(true)
		res, err := a.sendApply(ctx, c, name, dry)
		if err != nil {
			return a.applyError(err)
		}
		if res.Conflicts > 0 && !o.skip || res.Applied == 0 {
			return a.applyResult(res, name, d.Workspace, o)
		}
		n = countApply(res)
	}
	if q, ok := applyQuestion(d, name, n, o); ok {
		if err := a.confirm(q, retryApply(name, o)); err != nil {
			return err
		}
	}
	return a.doApply(ctx, c, name, d.Workspace, req, o)
}

// applyCounts are the numbers of changes for the question and for the summary
// of apply.
type applyCounts struct {
	// apply is the number of changes that apply writes, and merged and
	// markers count those with a merge and with conflict markers.
	apply, merged, markers int
	refused, conflicts     int
}

// countApply counts the items of a result.
func countApply(res *api.ReviewApplyResult) applyCounts {
	n := applyCounts{apply: res.Applied, refused: res.Refused, conflicts: res.Conflicts}
	for _, it := range res.Items {
		if it.Action != api.ReviewApplyItemActionMerge || it.Status != api.ReviewApplyItemStatusApplied && it.Status != api.ReviewApplyItemStatusPlanned {
			continue
		}
		if n.merged++; derefInt(it.MergeConflicts) > 0 {
			n.markers++
		}
	}
	return n
}

// mergedText tells the number of merges, for the end of a sentence, or
// returns "".
func (n applyCounts) mergedText() string {
	switch {
	case n.merged == 0:
		return ""
	case n.markers == 0:
		return fmt.Sprintf(" (%d merged with the host version)", n.merged)
	}
	return fmt.Sprintf(" (%d merged with the host version, %d with conflict markers)", n.merged, n.markers)
}

// applyQuestion returns the question that apply asks before it applies or
// discards all the changes of d. It returns false when there is nothing
// to ask, because apply refuses all the changes.
func applyQuestion(d *api.ReviewDiff, name string, n applyCounts, o *applyFlags) (string, bool) {
	if o.discard {
		return fmt.Sprintf("Discard %s of sandbox %s? The host workspace does not change.", plural(len(d.Changes), "change"), clean(name)), true
	}
	if n.apply <= 0 {
		return "", false
	}
	q := fmt.Sprintf("Apply %s to %s", plural(n.apply, "change"), clean(d.Workspace)) + n.mergedText()
	if n.refused > 0 {
		q += fmt.Sprintf(" (apply refuses %s more)", plural(n.refused, "change"))
	}
	if o.skip && n.conflicts > 0 {
		q += fmt.Sprintf(" (apply leaves out %s in conflict)", plural(n.conflicts, "change"))
	}
	return q + "?", true
}

// retryApply returns the apply command that does the same work with no
// question.
func retryApply(name string, o *applyFlags) string {
	s := "sandpit apply " + name
	if o.overwrite {
		s += " --overwrite"
	}
	if o.discard {
		s += " --discard"
	}
	if o.ignored {
		s += " --ignored"
	}
	switch {
	case o.markers:
		s += " --conflict-markers"
	case o.merge:
		s += " --merge"
	}
	if o.skip {
		s += " --skip-conflicts"
	}
	return s + " -f"
}

// ignoredHint tells how to select the changes of the ignored paths.
func (o *applyFlags) ignoredHint() string {
	if o.discard {
		return "Add --ignored to discard them too."
	}
	return "Add --ignored to apply them too."
}

// setSeen sets the paths and the expect digests of req to the changes that
// the user saw. A path selects all the changes in it, so the paths are
// only the changes that are not in the folder of another change. The
// expect digests are for all the changes. When the request is too large
// for the daemon, setSeen keeps the PATHs of the command, and warns that
// apply cannot check the changes.
func (a *app) setSeen(req *api.ReviewApply, changes []api.ReviewChange, paths []string) {
	if len(changes) <= maxSeenPaths {
		in := make(map[string]bool, len(changes))
		for _, ch := range changes {
			in[ch.Path] = true
		}
		ps := make([]string, 0, len(changes))
		ex := make([]api.ReviewExpect, 0, len(changes))
		for _, ch := range changes {
			if !inFolderOf(ch.Path, in) {
				ps = append(ps, ch.Path)
			}
			ex = append(ex, api.ReviewExpect{Path: ch.Path, OldDigest: ch.OldDigest, NewDigest: ch.NewDigest})
		}
		r := *req
		r.Paths, r.Expect = &ps, &ex
		if b, err := json.Marshal(r); err == nil && len(b) <= maxSeenBody {
			*req = r
			return
		}
	}
	a.warnf("the list of changes is too large to send with the digests. Apply uses the changes of the sandbox at the time of the apply.")
	req.Paths, req.Expect = nil, nil
	if len(paths) > 0 {
		ps := append([]string(nil), paths...)
		req.Paths = &ps
	}
}

// seenUnder returns the expect items of the changes at the path p and in
// the folder p: the digests that the user saw.
func seenUnder(changes []api.ReviewChange, p string) []api.ReviewExpect {
	var ex []api.ReviewExpect
	for _, ch := range changes {
		if ch.Path == p || strings.HasPrefix(ch.Path, p+"/") {
			ex = append(ex, api.ReviewExpect{Path: ch.Path, OldDigest: ch.OldDigest, NewDigest: ch.NewDigest})
		}
	}
	return ex
}

// inFolderOf tells if a parent folder of the relative path p is in set.
func inFolderOf(p string, set map[string]bool) bool {
	for q := path.Dir(p); q != "." && q != "/"; q = path.Dir(q) {
		if set[q] {
			return true
		}
	}
	return false
}

// chooseChanges asks about each change of d, and returns the changes that
// the user accepted. A path selects all the changes in it, so a change of a
// folder that has other changes in it is accepted only when the user
// accepts all of them. With --discard, apply refuses no change.
func (a *app) chooseChanges(ctx context.Context, c *client.Client, name string, d *api.ReviewDiff, o *applyFlags) ([]api.ReviewChange, error) {
	inDiff := make(map[string]bool, len(d.Changes))
	for _, ch := range d.Changes {
		inDiff[ch.Path] = true
	}
	parent := map[string]bool{}
	for _, ch := range d.Changes {
		for q := path.Dir(ch.Path); q != "." && q != "/"; q = path.Dir(q) {
			if inDiff[q] {
				parent[q] = true
			}
		}
	}
	verb := "Apply"
	if o.discard {
		verb = "Discard"
	}
	accepted := map[string]bool{}
	quit := false
	for _, ch := range d.Changes {
		if quit {
			break
		}
		if parent[ch.Path] {
			continue
		}
		label := kindLetter(ch.Kind) + " " + review.QuotePath(ch.Path)
		if r := str(ch.Refused); r != "" && !o.discard {
			fmt.Fprintf(a.errOut, "Apply refuses %s (%s).\n", label, oneLine(r))
			continue
		}
		var notes []string
		if cf := str(ch.Conflict); cf != "" {
			notes = append(notes, "conflict: "+oneLine(cf))
		}
		if ns := strs(ch.Notes); len(ns) > 0 {
			notes = append(notes, "notes: "+oneLine(strings.Join(ns, ", ")))
		}
		if len(notes) > 0 {
			label += " (" + strings.Join(notes, "; ") + ")"
		}
	ask:
		for {
			fmt.Fprintf(a.errOut, "%s %s? [y,n,d,q,?] ", verb, label)
			ans, err := a.readLine()
			if errors.Is(err, io.EOF) {
				fmt.Fprintln(a.errOut)
				quit = true
				break
			}
			if err != nil {
				return nil, &cmdError{msg: "no answer: " + err.Error()}
			}
			switch strings.ToLower(ans) {
			case "y", "yes":
				accepted[ch.Path] = true
				break ask
			case "n", "no":
				break ask
			case "q", "quit":
				quit = true
				break ask
			case "d", "diff":
				// The patch reads the sandbox again. The digests of the
				// diff tie it to the apply: the daemon shows only these
				// changes, and the apply writes only these changes.
				po := &client.PatchOptions{Paths: []string{ch.Path}, Ignored: o.ignored && d.Ignored != nil, Expect: seenUnder(d.Changes, ch.Path)}
				if err := a.showPatch(ctx, c, name, po, a.useColor("auto")); err != nil {
					return nil, err
				}
			default:
				fmt.Fprintf(a.errOut, "y: %s this change\nn: skip this change\nd: show the patch of this change\nq: stop, and %s only the changes that you accepted\n",
					strings.ToLower(verb), strings.ToLower(verb))
			}
		}
	}
	// A folder with changes in it: accept it when the user accepted all
	// the changes in it. Go from the deepest folder up, so that a folder
	// in a folder counts.
	for i := len(d.Changes) - 1; i >= 0; i-- {
		f := d.Changes[i].Path
		if !parent[f] {
			continue
		}
		all := true
		for _, ch := range d.Changes {
			if strings.HasPrefix(ch.Path, f+"/") && !accepted[ch.Path] {
				all = false
				break
			}
		}
		if all && (o.discard || str(d.Changes[i].Refused) == "") {
			accepted[f] = true
		}
	}
	var out []api.ReviewChange
	for _, ch := range d.Changes {
		if accepted[ch.Path] {
			out = append(out, ch)
		}
	}
	return out, nil
}

// doApply sends an apply request and shows the result. workspace is the
// host workspace for the summary, or empty when the CLI does not know it.
func (a *app) doApply(ctx context.Context, c *client.Client, name, workspace string, req api.ReviewApply, o *applyFlags) error {
	res, err := a.sendApply(ctx, c, name, req)
	if err != nil {
		return a.applyError(err)
	}
	return a.applyResult(res, name, workspace, o)
}

// sendApply sends an apply request.
func (a *app) sendApply(ctx context.Context, c *client.Client, name string, req api.ReviewApply) (res *api.ReviewApplyResult, err error) {
	what := "Applying the changes of sandbox " + clean(name)
	switch {
	case req.DryRun != nil && *req.DryRun:
		what = "Checking the changes of sandbox " + clean(name)
	case req.Discard != nil && *req.Discard:
		what = "Discarding the changes of sandbox " + clean(name)
	}
	err = a.slow(what, func() error {
		res, err = c.ApplySandboxChanges(ctx, name, req)
		return err
	})
	return res, err
}

// applyError gives a clear error when the daemon does not know a field of the
// apply request, because it is older than this CLI.
func (a *app) applyError(err error) error {
	switch f := client.UnknownField(err); f {
	case "":
		return err
	case "merge", "conflict_markers", "skip_conflicts", "ignored":
		return a.oldDaemon("use --" + strings.ReplaceAll(f, "_", "-"))
	default:
		return a.oldDaemon(fmt.Sprintf("use the setting %q of an apply", clean(f)))
	}
}

// conflictOptions names the options that can still apply a change in
// conflict.
func (o *applyFlags) conflictOptions() string {
	switch {
	case !o.merge:
		return "--merge or --overwrite"
	case !o.markers:
		return "--conflict-markers or --overwrite"
	}
	return "--overwrite"
}

// applyResult shows the result of an apply. It returns an error (exit code
// 1) when a change is refused or in conflict, or when a file has conflict
// markers.
func (a *app) applyResult(res *api.ReviewApplyResult, name, workspace string, o *applyFlags) error {
	switch {
	case a.jsonOut():
		if err := a.printJSON(res); err != nil {
			return err
		}
	case a.quiet:
		for _, it := range res.Items {
			if it.Status == api.ReviewApplyItemStatusApplied || it.Status == api.ReviewApplyItemStatusPlanned {
				fmt.Fprintln(a.out, review.QuotePath(it.Path))
			}
		}
	default:
		for _, it := range res.Items {
			reason := str(it.Reason)
			if it.Status == api.ReviewApplyItemStatusConflict && !o.overwrite && !o.discard {
				if reason != "" {
					reason += "; "
				}
				reason += "use " + o.conflictOptions()
			}
			line := fmt.Sprintf("%-9s %-8s %s", oneLine(string(it.Status)), oneLine(string(it.Action)), review.QuotePath(it.Path))
			if reason != "" {
				line += " (" + oneLine(reason) + ")"
			}
			fmt.Fprintln(a.out, line)
		}
	}
	if !a.jsonOut() {
		a.applySummary(res, name, workspace, o)
		a.hiddenNotice(res.Git, res.Ignored, name, o.ignoredHint())
	}
	var msgs, hints []string
	if res.Conflicts > 0 {
		if o.overwrite || o.discard {
			msgs = append(msgs, fmt.Sprintf("%s in conflict, and apply did not write %s", isAre(res.Conflicts), itThem(res.Conflicts)))
			hints = append(hints, "A change in the sandbox or on the host came after the diff that you saw. See the changes again with: sandpit diff "+name)
		} else {
			// The dry run of runApply for a conflict is not a dry run of
			// the user, so the text uses o.dryRun.
			done := "so apply wrote nothing"
			switch {
			case o.skip && o.dryRun:
				done = "and apply leaves " + itThem(res.Conflicts) + " out"
			case o.skip:
				done = "and apply left " + itThem(res.Conflicts) + " out"
			case o.dryRun:
				done = "so apply writes nothing"
			}
			msgs = append(msgs, fmt.Sprintf("%s in conflict with the host, %s", isAre(res.Conflicts), done))
			hint := fmt.Sprintf("Examine the changes with: sandpit diff %s.", name)
			switch {
			case !o.merge:
				hint += " To put the changes of the host and of the sandbox together in the text files, add --merge."
			case !o.markers:
				hint += " To write the files with both versions between conflict markers, add --conflict-markers."
			}
			if !o.skip {
				hint += " To apply only the other changes, add --skip-conflicts."
			}
			hints = append(hints, hint+" To write over the host versions, add --overwrite.")
		}
	}
	if marked := markedFiles(res); len(marked) > 0 {
		has := "have"
		if len(marked) == 1 {
			has = "has"
		}
		more := ""
		if n := len(marked) - 5; n > 0 {
			more = fmt.Sprintf(" and %d more", n)
		}
		files := strings.Join(marked[:min(len(marked), 5)], ", ") + more
		if res.DryRun {
			msgs = append(msgs, fmt.Sprintf("%s would get conflict markers", plural(len(marked), "file")))
			hints = append(hints, "The host and the sandbox changed the same lines of "+files+".")
		} else {
			msgs = append(msgs, fmt.Sprintf("%s %s conflict markers", plural(len(marked), "file"), has))
			hints = append(hints, "Correct on the host: "+files+". Each conflict starts with a line <<<<<<< host.")
		}
	}
	if res.Refused > 0 {
		msgs = append(msgs, fmt.Sprintf("apply refuses %s", plural(res.Refused, "change")))
		hints = append(hints, fmt.Sprintf("Sandpit never applies a refused change. To remove it from the diff, run: sandpit apply %s --discard PATH", name))
	}
	if len(msgs) > 0 {
		return &stopError{code: exitFailed, msg: strings.Join(msgs, "; "), hint: strings.Join(hints, " ")}
	}
	return nil
}

// markedFiles returns the files that have conflict markers after the apply, or
// that would get them, in the form for the terminal.
func markedFiles(res *api.ReviewApplyResult) []string {
	var out []string
	for _, it := range res.Items {
		if derefInt(it.MergeConflicts) > 0 && (it.Status == api.ReviewApplyItemStatusApplied || it.Status == api.ReviewApplyItemStatusPlanned) {
			out = append(out, review.QuotePath(it.Path))
		}
	}
	return out
}

// applySummary prints the summary line of an apply to stderr.
func (a *app) applySummary(res *api.ReviewApplyResult, name, workspace string, o *applyFlags) {
	where := "the workspace of sandbox " + clean(name)
	if workspace != "" {
		where = clean(workspace)
	}
	n := plural(res.Applied, "change")
	switch {
	case res.Applied == 0 && res.Conflicts == 0 && res.Refused == 0:
		a.infof("Sandbox %s has no changes to apply.", clean(name))
	case res.Applied == 0:
	case res.DryRun && o.discard:
		a.infof("Dry run: apply would discard %s. It changed nothing.", n)
	case res.DryRun:
		a.infof("Dry run: apply would write %s to %s%s. It wrote nothing.", n, where, countApply(res).mergedText())
	case o.discard:
		a.infof("Discarded %s. The next start of sandbox %s removes %s from the sandbox.", n, clean(name), itThem(res.Applied))
	default:
		a.infof("Applied %s to %s%s.", n, where, countApply(res).mergedText())
	}
	if cp := str(res.Checkpoint); cp != "" {
		a.infof("The workspace from before the apply is checkpoint %s. To undo the apply, run: sandpit checkpoint restore %s %s", clean(cp), clean(name), clean(cp))
	}
	if w := str(res.CheckpointWarning); w != "" {
		a.warnf("%s", clean(w))
	}
}

// isAre returns "1 change is" or "N changes are".
func isAre(n int) string {
	if n == 1 {
		return "1 change is"
	}
	return fmt.Sprintf("%d changes are", n)
}

// itThem returns "it" for 1, else "them".
func itThem(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

// reviewHint tells the user how to see and apply the changes of a sandbox
// in review mode, after an attach ends. It counts the changes with a diff
// that has a time limit. It prints nothing when the sandbox has no
// changes.
func (a *app) reviewHint(ctx context.Context, c *client.Client, name string) {
	ctx, cancel := context.WithTimeout(ctx, reviewHintTimeout)
	defer cancel()
	d, err := c.SandboxDiff(ctx, name, nil)
	n := clean(name)
	switch {
	case err != nil:
		a.infof("Sandbox %s is in review mode. See its changes with: sandpit diff %s. Apply them with: sandpit apply %s", n, n, n)
	case len(d.Changes) > 0:
		are, them := "are", itThem(len(d.Changes))
		if len(d.Changes) == 1 {
			are = "is"
		}
		a.infof("Sandbox %s has %s that %s not on the host. See %s with: sandpit diff %s. Apply %s with: sandpit apply %s",
			n, plural(len(d.Changes), "change"), are, them, n, them, n)
	}
}
