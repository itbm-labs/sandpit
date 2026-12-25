//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of review mode. In review mode, the host workspace is the
// read-only lower layer of an overlay, and the writes of the sandbox go to
// the upper layer. The tests run on each backend: the gVisor helper makes
// the overlay on the host, and stage 0 of a microVM guest makes it in the
// guest kernel. Only a stopped gVisor sandbox can show its changes: the
// upper layer of a stopped microVM is in its disk image.

// reviewOwnerUID and reviewOwnerGID own the workspace of
// TestReviewDiffApply when the tests run as root, so that the test sees
// the chown of apply.
const reviewOwnerUID, reviewOwnerGID = 23456, 23457

// conflictWait is longer than the skew of the conflict check: a host
// change after this wait is a conflict.
const conflictWait = review.DefaultSkew + time.Second

// hostEntry is one entry of a host folder for snapshotTree.
type hostEntry struct {
	mode     fs.FileMode
	uid, gid int
	// data is the content of a file, or the target of a link.
	data string
}

// snapshotTree returns each entry under root, by its path relative to
// root with "/" separators. It does not follow links.
func snapshotTree(t testing.TB, root string) map[string]hostEntry {
	t.Helper()
	out := map[string]hostEntry{}
	err := filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := de.Info()
		if err != nil {
			return err
		}
		uid, gid := fileOwnerIDs(fi)
		e := hostEntry{mode: fi.Mode(), uid: uid, gid: gid}
		switch {
		case fi.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			e.data = string(b)
		case fi.Mode()&fs.ModeSymlink != 0:
			if e.data, err = os.Readlink(p); err != nil {
				return err
			}
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = e
		return nil
	})
	if err != nil {
		t.Fatalf("read the host folder %s: %v", root, err)
	}
	return out
}

// unchangedTree fails the test when the host folder root is not the same as
// the snapshot want.
func unchangedTree(t testing.TB, root string, want map[string]hostEntry, what string) {
	t.Helper()
	got := snapshotTree(t, root)
	if maps.Equal(got, want) {
		return
	}
	all := maps.Clone(got)
	maps.Copy(all, want)
	var lines []string
	for _, p := range slices.Sorted(maps.Keys(all)) {
		g, gok := got[p]
		w, wok := want[p]
		switch {
		case !gok:
			lines = append(lines, "  removed: "+p)
		case !wok:
			lines = append(lines, "  new: "+p)
		case g != w:
			lines = append(lines, fmt.Sprintf("  changed: %s (%v %d:%d %q, was %v %d:%d %q)", p, g.mode, g.uid, g.gid, g.data, w.mode, w.uid, w.gid, w.data))
		}
	}
	t.Errorf("%s: the host folder %s changed:\n%s", what, root, strings.Join(lines, "\n"))
}

// subTree returns the entries of snap under the folder dir (dir included).
func subTree(snap map[string]hostEntry, dir string) map[string]hostEntry {
	out := map[string]hostEntry{}
	for p, e := range snap {
		if p == dir || strings.HasPrefix(p, dir+"/") {
			out[p] = e
		}
	}
	return out
}

// createReview makes a sandbox of the shell agent in review mode for the
// workspace ws, and checks the review fields of the sandbox.
func (d *Daemon) createReview(t testing.TB, ws string, extra ...string) api.Sandbox {
	t.Helper()
	sb := d.CreateShell(t, ws, append([]string{"--mode", "review"}, extra...)...)
	if sb.Mode != api.Review || sb.State != api.SandboxStateRunning || sb.Workspace == nil || *sb.Workspace != ws {
		t.Fatalf("sandbox after the create: mode %s, state %s, workspace %v", sb.Mode, sb.State, sb.Workspace)
	}
	if len(sb.Mounts) == 0 || sb.Mounts[0].Review == nil || !*sb.Mounts[0].Review || sb.Mounts[0].ReadOnly == nil || !*sb.Mounts[0].ReadOnly ||
		sb.Mounts[0].Source != ws || sb.Mounts[0].Destination != ws {
		t.Fatalf("the first mount of a sandbox in review mode is not the read-only workspace: %+v", sb.Mounts)
	}
	if sb.Review == nil {
		t.Fatalf("a sandbox in review mode has no review summary")
	}
	return sb
}

// reviewDiff runs "sandpit --format json diff NAME ARGS..." and returns the
// diff.
func (d *Daemon) reviewDiff(t testing.TB, name string, args ...string) api.ReviewDiff {
	t.Helper()
	r := d.MustRun(t, append([]string{"--format", "json", "diff", name}, args...)...)
	var df api.ReviewDiff
	if err := json.Unmarshal([]byte(r.Stdout), &df); err != nil {
		t.Fatalf("read the output of diff: %v\n%s", err, r)
	}
	if df.Sandbox != name || df.Totals.Files != len(df.Changes) {
		t.Fatalf("diff of %s: sandbox %q, totals %+v, %d changes", name, df.Sandbox, df.Totals, len(df.Changes))
	}
	return df
}

// changedPaths returns the paths of the changes of a diff.
func changedPaths(df api.ReviewDiff) []string {
	out := make([]string, 0, len(df.Changes))
	for _, ch := range df.Changes {
		out = append(out, ch.Path)
	}
	return out
}

// nameOnly runs "sandpit diff NAME --name-only" and returns its lines.
func (d *Daemon) nameOnly(t testing.TB, name string, args ...string) []string {
	t.Helper()
	r := d.MustRun(t, append([]string{"diff", name, "--name-only"}, args...)...)
	return strings.Fields(r.Stdout)
}

// samePaths fails the test when got and want do not have the same paths.
func samePaths(t testing.TB, what string, got, want []string) {
	t.Helper()
	g, w := slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))
	if !slices.Equal(g, w) {
		t.Errorf("%s: got the paths\n  %s\nwant\n  %s", what, strings.Join(g, "\n  "), strings.Join(w, "\n  "))
	}
}

// wantFail fails the test when the command r did not exit with code, or
// when its stderr does not have each text of want.
func wantFail(t testing.TB, r Result, code int, want ...string) {
	t.Helper()
	if r.Code != code {
		t.Errorf("want exit code %d: %s", code, r)
		return
	}
	for _, w := range want {
		if !strings.Contains(r.Stderr, w) {
			t.Errorf("no %q in the stderr: %s", w, r)
		}
	}
}

// reviewChange is what TestReviewDiffApply expects of one change.
type reviewChange struct {
	kind    api.ReviewChangeKind
	refused bool
}

// TestReviewDiffApply makes changes of each kind in a sandbox in review
// mode, and checks that the host does not change, the outputs of diff,
// the dry run, an apply of some paths, the refused changes, and an apply
// of all changes. A daemon that runs as root gives the new host entries to
// the owner of the workspace.
func TestReviewDiffApply(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	writeFile(t, filepath.Join(ws, "keep.txt"), "keep\n")
	writeFile(t, filepath.Join(ws, "edit.txt"), "line1\nline2\n")
	writeFile(t, filepath.Join(ws, "gone.txt"), "gone\n")
	writeFile(t, filepath.Join(ws, "tree", "a.txt"), "a\n")
	writeFile(t, filepath.Join(ws, "tree", "sub", "b.txt"), "b\n")
	writeFile(t, filepath.Join(ws, "olddir", "x.txt"), "x\n")
	writeFile(t, filepath.Join(ws, "run.sh"), "#!/bin/sh\necho run\n")
	writeFile(t, filepath.Join(ws, ".git", "HEAD"), "ref: refs/heads/main\n")
	mkdir(t, filepath.Join(ws, ".git", "hooks"))
	ownerUID, ownerGID := suite.uid, suite.gid
	if IsRoot() {
		ownerUID, ownerGID = reviewOwnerUID, reviewOwnerGID
		err := filepath.WalkDir(ws, func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return os.Lchown(p, ownerUID, ownerGID)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	before := snapshotTree(t, ws)

	// The create rules of the CLI: the extra folders must be read-only.
	other := NewWorkspace(t)
	r := d.Run(t, "create", "shell", ws, other, "--mode", "review", "--template", Template(), "--no-start")
	wantFail(t, r, 125, "only read-only extra mounts")
	r = d.Run(t, "create", "shell", ws, "--mode", "review", "--mount", other+":/ref", "--template", Template(), "--no-start")
	wantFail(t, r, 125, "only read-only extra mounts")
	// The daemon has the same rule.
	mode := api.Review
	err := createRefused(t, d, api.SandboxCreate{Agent: "shell", Workspace: &ws, Mode: &mode, Mounts: &[]api.Mount{{Source: other, Destination: "/ref"}}})
	var ae *client.Error
	if !errors.As(err, &ae) || ae.Code != client.CodeInvalid || !strings.Contains(ae.Message, "only read-only extra mounts") {
		t.Errorf("an API create in review mode with a read-write mount: want the code invalid_argument; got %#v", err)
	}

	sb := d.createReview(t, ws)
	name := sb.Name
	d.Sh(t, name, `set -e
cd `+ws+`
echo added > added.txt
echo line3 >> edit.txt
rm gone.txt
rm -rf tree
mkdir tree
echo new > tree/c.txt
mv olddir newdir
chmod +x run.sh
mkdir newsub
echo deep > newsub/deep.txt
printf 'evil \033]0;title\007 text\n' > esc.txt
printf '#!/bin/sh\necho hook\n' > .git/hooks/post-checkout
ln -s /etc/passwd abs-link
ln -s ../../outside rel-link
ln -s edit.txt in-link
mkfifo pipe
`)
	d.MustRun(t, "exec", "-u", "root", name, "--", "sh", "-c", "echo root > "+ws+"/rootfile")

	// The guest sees its changes, and the host does not change.
	if got := d.Sh(t, name, "cd "+ws+" && cat edit.txt tree/c.txt newdir/x.txt && ls tree && test ! -e gone.txt && test ! -e olddir && echo ok"); got != "line1\nline2\nline3\nnew\nx\nc.txt\nok\n" {
		t.Errorf("the guest view of the workspace:\n%s", got)
	}
	unchangedTree(t, ws, before, "after the changes of the guest")
	// Root in the guest cannot write the upper layer through its
	// read-only view.
	if r := d.Run(t, "exec", "-u", "root", name, "--", "sh", "-c", "echo x > "+guestproto.ReviewUpperDir+"/forged"); r.Code == 0 {
		t.Errorf("root in the guest can write the view of the upper layer: %s", r)
	}

	// The diff in JSON.
	want := map[string]reviewChange{
		"abs-link":        {api.ReviewChangeKindAdded, true},
		"added.txt":       {api.ReviewChangeKindAdded, false},
		"edit.txt":        {api.ReviewChangeKindModified, false},
		"esc.txt":         {api.ReviewChangeKindAdded, false},
		"gone.txt":        {api.ReviewChangeKindDeleted, false},
		"in-link":         {api.ReviewChangeKindAdded, false},
		"newdir":          {api.ReviewChangeKindAdded, false},
		"newdir/x.txt":    {api.ReviewChangeKindAdded, false},
		"newsub":          {api.ReviewChangeKindAdded, false},
		"newsub/deep.txt": {api.ReviewChangeKindAdded, false},
		"olddir":          {api.ReviewChangeKindDeleted, false},
		"olddir/x.txt":    {api.ReviewChangeKindDeleted, false},
		"rel-link":        {api.ReviewChangeKindAdded, true},
		"rootfile":        {api.ReviewChangeKindAdded, false},
		"run.sh":          {api.ReviewChangeKindModified, false},
		"tree/a.txt":      {api.ReviewChangeKindDeleted, false},
		"tree/c.txt":      {api.ReviewChangeKindAdded, false},
		"tree/sub":        {api.ReviewChangeKindDeleted, false},
		"tree/sub/b.txt":  {api.ReviewChangeKindDeleted, false},
	}
	df := d.reviewDiff(t, name, "--stat")
	if df.Workspace != ws {
		t.Errorf("the diff has the workspace %q, want %q", df.Workspace, ws)
	}
	got := map[string]api.ReviewChange{}
	for _, ch := range df.Changes {
		got[ch.Path] = ch
	}
	// gVisor keeps a FIFO in its memory, not in the upper layer. A
	// microVM keeps it in the upper layer, and apply refuses it.
	if ch, ok := got["pipe"]; ok {
		want["pipe"] = reviewChange{api.ReviewChangeKindAdded, true}
		if ch.New == nil || ch.New.Type != api.ReviewSideTypeOther {
			t.Errorf("the FIFO in the diff: %+v", ch)
		}
	}
	refusedPaths := []string{}
	for p, w := range want {
		ch, ok := got[p]
		if !ok {
			t.Errorf("the diff has no change %s", p)
			continue
		}
		if ch.Kind != w.kind || (str(ch.Refused) != "") != w.refused || str(ch.Conflict) != "" {
			t.Errorf("change %s: kind %s, refused %q, conflict %q; want kind %s, refused %v", p, ch.Kind, str(ch.Refused), str(ch.Conflict), w.kind, w.refused)
		}
		if w.refused {
			refusedPaths = append(refusedPaths, p)
		}
	}
	for p, ch := range got {
		// The overlay can keep a folder with no change of its own, for
		// example tree after rm -rf and mkdir.
		if _, ok := want[p]; !ok && !(p == "tree" && ch.Kind == api.ReviewChangeKindModified) {
			t.Errorf("the diff has a change %s that the test does not expect: %+v", p, ch)
		}
	}
	if ch := got["run.sh"]; !slices.Contains(strs(ch.Notes), "mode") || !slices.Contains(strs(ch.Notes), "executable") {
		t.Errorf("the notes of run.sh: %v", strs(ch.Notes))
	}
	if ch := got["edit.txt"]; ch.LinesAdded == nil || *ch.LinesAdded != 1 || ch.LinesDeleted == nil || *ch.LinesDeleted != 0 {
		t.Errorf("the line counts of edit.txt: %v, %v", ch.LinesAdded, ch.LinesDeleted)
	}
	if ch := got["abs-link"]; !strings.Contains(str(ch.Refused), "absolute") {
		t.Errorf("the reason of abs-link: %q", str(ch.Refused))
	}
	if ch := got["rel-link"]; !strings.Contains(str(ch.Refused), "out of the workspace") {
		t.Errorf("the reason of rel-link: %q", str(ch.Refused))
	}
	// The .git folder is private to the sandbox: only --git lists its
	// entries, and apply refuses them.
	if df.Git == nil || df.Git.Changes == 0 || df.Git.Commits != 0 {
		t.Errorf("the counts of the Git data: %+v", df.Git)
	}
	const hook = ".git/hooks/post-checkout"
	withGit := d.reviewDiff(t, name, "--git")
	i := slices.IndexFunc(withGit.Changes, func(ch api.ReviewChange) bool { return ch.Path == hook })
	if i < 0 || withGit.Changes[i].Kind != api.ReviewChangeKindAdded || !strings.Contains(str(withGit.Changes[i].Refused), ".git") {
		t.Errorf("the diff with --git has not the hook as refused: %+v", withGit.Changes)
	}
	if df.Totals.Refused != len(refusedPaths) {
		t.Errorf("the totals count %d refused changes, want %d", df.Totals.Refused, len(refusedPaths))
	}
	allPaths := changedPaths(df)
	t.Logf("the changes of the sandbox: %s", strings.Join(allPaths, " "))

	// The other outputs.
	samePaths(t, "diff --name-only", d.nameOnly(t, name), allPaths)
	samePaths(t, "diff -q", strings.Fields(d.MustRun(t, "-q", "diff", name).Stdout), allPaths)
	ns := d.MustRun(t, "diff", name, "--name-status")
	for _, line := range []string{"M  edit.txt", "A  added.txt", "D  gone.txt", "Ax abs-link", "Ax rel-link"} {
		if !slices.Contains(strings.Split(ns.Stdout, "\n"), line) {
			t.Errorf("no line %q in the output of diff --name-status:\n%s", line, ns.Stdout)
		}
	}
	if !strings.Contains(ns.Stderr, "apply refuses abs-link") {
		t.Errorf("diff --name-status gives no warning about a refused change: %s", ns)
	}
	stat := d.MustRun(t, "diff", name, "--stat")
	if !regexp.MustCompile(`(?m)^ edit\.txt +\| +1 \+$`).MatchString(stat.Stdout) ||
		!regexp.MustCompile(`(?m)^ \d+ changes, \d+ insertions\(\+\), \d+ deletions\(-\)$`).MatchString(stat.Stdout) {
		t.Errorf("the output of diff --stat:\n%s", stat.Stdout)
	}
	patch := d.MustRun(t, "diff", name).Stdout
	for _, s := range []string{
		"diff --git a/edit.txt b/edit.txt\n", " line1\n line2\n+line3\n",
		"diff --git a/added.txt b/added.txt\nnew file mode 100644\n",
		"diff --git a/gone.txt b/gone.txt\ndeleted file mode 100644\n",
		"diff --git a/run.sh b/run.sh\nold mode 100644\nnew mode 100755\n",
		"diff --git a/in-link b/in-link\nnew file mode 120000\n", "+edit.txt\n\\ No newline at end of file\n",
		// To a pipe, the patch keeps the bytes of the guest.
		"+evil \x1b]0;title\x07 text\n",
	} {
		if !strings.Contains(patch, s) {
			t.Errorf("no %q in the patch:\n%s", s, patch)
		}
	}
	if u0 := d.MustRun(t, "diff", name, "edit.txt", "-U", "0").Stdout; !strings.Contains(u0, "+line3\n") || strings.Contains(u0, " line2\n") {
		t.Errorf("the patch with -U 0 has context lines:\n%s", u0)
	}
	// With colour, the patch has no control character of the guest.
	colored := d.MustRun(t, "diff", name, "esc.txt", "--color", "always").Stdout
	plain := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(colored, "")
	if strings.ContainsAny(plain, "\x1b\x07") || !strings.Contains(plain, `+evil \x1b]0;title\x07 text`) || !strings.Contains(colored, "\x1b[32m+evil") {
		t.Errorf("the coloured patch of esc.txt: %q", colored)
	}

	// git apply reads the patch.
	if _, err := exec.LookPath("git"); err == nil {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "edit.txt"), "line1\nline2\n")
		writeFile(t, filepath.Join(dir, "run.sh"), "#!/bin/sh\necho run\n")
		pf := filepath.Join(t.TempDir(), "changes.patch")
		writeFile(t, pf, d.MustRun(t, "diff", name, "edit.txt", "added.txt", "newsub", "run.sh", "in-link").Stdout)
		cmd := exec.Command("git", "apply", pf)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("git apply of the patch: %v\n%s", err, out)
		} else {
			for p, want := range map[string]string{"edit.txt": "line1\nline2\nline3\n", "added.txt": "added\n", "newsub/deep.txt": "deep\n"} {
				if got := readFile(t, filepath.Join(dir, p)); got != want {
					t.Errorf("after git apply, %s has %q, want %q", p, got, want)
				}
			}
			if fi, err := os.Stat(filepath.Join(dir, "run.sh")); err != nil || fi.Mode().Perm()&0o111 == 0 {
				t.Errorf("after git apply, run.sh is not executable: %v", err)
			}
			if l, err := os.Readlink(filepath.Join(dir, "in-link")); err != nil || l != "edit.txt" {
				t.Errorf("after git apply, in-link is %q, %v", l, err)
			}
		}
	}

	// A dry run writes nothing, and exits with 1 for the refused changes.
	r = d.Run(t, "apply", name, "--dry-run")
	wantFail(t, r, 1, "apply refuses "+fmt.Sprint(len(refusedPaths))+" changes")
	if !regexp.MustCompile(`(?m)^planned +write +edit\.txt$`).MatchString(r.Stdout) ||
		!regexp.MustCompile(`(?m)^refused +symlink +abs-link \(`).MatchString(r.Stdout) {
		t.Errorf("the output of the dry run:\n%s", r.Stdout)
	}
	r = d.Run(t, "--format", "json", "apply", name, "--dry-run")
	var res api.ReviewApplyResult
	if err := json.Unmarshal([]byte(r.Stdout), &res); err != nil || r.Code != 1 {
		t.Fatalf("the dry run in JSON: %v\n%s", err, r)
	}
	if !res.DryRun || res.Refused != len(refusedPaths) || res.Conflicts != 0 || res.Applied == 0 {
		t.Errorf("the result of the dry run: %+v", res)
	}
	for _, it := range res.Items {
		if it.Status != api.ReviewApplyItemStatusPlanned && it.Status != api.ReviewApplyItemStatusRefused {
			t.Errorf("an item of the dry run has the status %s: %+v", it.Status, it)
		}
	}
	unchangedTree(t, ws, before, "after the dry run")

	// Apply of all changes asks first, so it needs a terminal or -f.
	r = d.Run(t, "apply", name)
	wantFail(t, r, 1, "this command needs a confirmation", "Run: sandpit apply "+name+" -f")
	unchangedTree(t, ws, before, "after an apply with no confirmation")

	// Apply of some paths. The current folder is not in the workspace, so a
	// PATH starts at the workspace.
	r = d.MustRun(t, "apply", name, "edit.txt", "added.txt", "rootfile")
	if !regexp.MustCompile(`(?m)^applied +write +edit\.txt$`).MatchString(r.Stdout) || !strings.Contains(r.Stderr, "Applied 3 changes to the workspace of sandbox "+name) {
		t.Errorf("the output of apply: %s", r)
	}
	for p, want := range map[string]string{"edit.txt": "line1\nline2\nline3\n", "added.txt": "added\n", "rootfile": "root\n", "gone.txt": "gone\n"} {
		if got := readFile(t, filepath.Join(ws, p)); got != want {
			t.Errorf("after the apply, the host file %s has %q, want %q", p, got, want)
		}
	}
	for _, p := range []string{"added.txt", "rootfile"} {
		if uid, gid := fileOwner(t, filepath.Join(ws, p)); uid != ownerUID || gid != ownerGID {
			t.Errorf("the applied file %s belongs to %d:%d, want the owner of the workspace %d:%d", p, uid, gid, ownerUID, ownerGID)
		}
	}
	samePaths(t, "diff --name-only after the apply of 3 paths", d.nameOnly(t, name),
		slices.DeleteFunc(slices.Clone(allPaths), func(p string) bool { return p == "edit.txt" || p == "added.txt" || p == "rootfile" }))

	// Apply never writes a refused change.
	r = d.Run(t, "apply", name, "abs-link", "rel-link", ".git/hooks/post-checkout")
	wantFail(t, r, 1, "apply refuses 3 changes", "sandpit apply "+name+" --discard PATH")
	if strings.Count(r.Stdout, "refused") != 3 {
		t.Errorf("the output of an apply of refused changes:\n%s", r.Stdout)
	}

	// Apply of all changes: it writes all but the refused changes.
	r = d.Run(t, "apply", name, "-f")
	wantFail(t, r, 1, "apply refuses")
	after := snapshotTree(t, ws)
	for p, want := range map[string]string{
		"tree/c.txt": "new\n", "newdir/x.txt": "x\n", "newsub/deep.txt": "deep\n", "esc.txt": "evil \x1b]0;title\x07 text\n", "keep.txt": "keep\n",
	} {
		if e, ok := after[p]; !ok || e.data != want || !e.mode.IsRegular() {
			t.Errorf("after the apply, the host file %s is %+v, want %q", p, e, want)
		}
	}
	for _, p := range []string{"gone.txt", "tree/a.txt", "tree/sub", "olddir", "abs-link", "rel-link", "pipe"} {
		if _, ok := after[p]; ok {
			t.Errorf("after the apply, the host has %s", p)
		}
	}
	if e := after["run.sh"]; e.mode.Perm() != 0o755 {
		t.Errorf("after the apply, run.sh has the mode %v, want 0755", e.mode)
	}
	if e := after["in-link"]; e.mode&fs.ModeSymlink == 0 || e.data != "edit.txt" {
		t.Errorf("after the apply, in-link is %+v", e)
	}
	for p, e := range after {
		if _, old := before[p]; !old && (e.uid != ownerUID || e.gid != ownerGID) {
			t.Errorf("the new host entry %s belongs to %d:%d, want %d:%d", p, e.uid, e.gid, ownerUID, ownerGID)
		}
	}
	if !maps.Equal(subTree(after, ".git"), subTree(before, ".git")) {
		t.Errorf("the apply changed the .git folder of the host: %v", subTree(after, ".git"))
	}
	// Only the refused changes are left.
	samePaths(t, "diff --name-only after the apply of all changes", d.nameOnly(t, name), refusedPaths)

	// Inspect shows the review mount and the state of the changes.
	ins := d.MustRun(t, "inspect", name).Stdout
	if !strings.Contains(ins, "(review)") || !regexp.MustCompile(`Review: +\d+ changes? not applied \(checked .*, last apply `).MatchString(ins) {
		t.Errorf("inspect:\n%s", ins)
	}
	if sb := d.Inspect(t, name); sb.Review == nil || sb.Review.Pending != len(refusedPaths) || sb.Review.AppliedAt == nil {
		t.Errorf("the review summary after the apply: %+v", sb.Review)
	}
}

// TestReviewConflict checks a change in conflict with the host: apply of
// all changes writes nothing, apply of the other paths works, and
// --overwrite writes over the host version. A host change after an apply
// is also a conflict while a program in the sandbox has the file open for
// writing. Then the sandbox gets the host version.
func TestReviewConflict(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	writeFile(t, filepath.Join(ws, "a.txt"), "host 1\n")
	writeFile(t, filepath.Join(ws, "b.txt"), "b\n")
	sb := d.createReview(t, ws)
	name := sb.Name
	d.Sh(t, name, "cd "+ws+" && echo guest >> a.txt && echo new > b.txt")

	// A host change after the change of the guest. The diff before it makes
	// the daemon record the host versions that the guest changed.
	samePaths(t, "the changes before the host change", d.nameOnly(t, name), []string{"a.txt", "b.txt"})
	time.Sleep(conflictWait)
	writeFile(t, filepath.Join(ws, "a.txt"), "host 2\n")
	df := d.reviewDiff(t, name)
	samePaths(t, "the changes", changedPaths(df), []string{"a.txt", "b.txt"})
	for _, ch := range df.Changes {
		if got := str(ch.Conflict); (ch.Path == "a.txt") != (got != "") {
			t.Errorf("change %s has the conflict %q", ch.Path, got)
		}
	}
	if df.Totals.Conflicts != 1 {
		t.Errorf("the totals count %d conflicts, want 1", df.Totals.Conflicts)
	}
	ns := d.MustRun(t, "diff", name, "--name-status")
	if !strings.Contains(ns.Stdout, "M! a.txt\n") || !strings.Contains(ns.Stderr, "a.txt is in conflict with the host: the host file changed after the sandbox read it") {
		t.Errorf("diff --name-status of a conflict: %s", ns)
	}
	// The patch shows the host version as the old side.
	if p := d.MustRun(t, "diff", name, "a.txt").Stdout; !strings.Contains(p, "-host 2\n") || !strings.Contains(p, "+host 1\n+guest\n") {
		t.Errorf("the patch of the conflict:\n%s", p)
	}

	// A conflict blocks the whole apply.
	r := d.Run(t, "apply", name, "-f")
	wantFail(t, r, 1, "1 change is in conflict with the host, so apply wrote nothing", "add --overwrite")
	if !regexp.MustCompile(`(?m)^conflict +write +a\.txt \(.*use --merge or --overwrite\)$`).MatchString(r.Stdout) ||
		!regexp.MustCompile(`(?m)^skipped +write +b\.txt`).MatchString(r.Stdout) {
		t.Errorf("the output of an apply with a conflict:\n%s", r.Stdout)
	}
	// Apply with no PATH and no -f does a dry run first, and asks nothing.
	r = d.Run(t, "apply", name)
	wantFail(t, r, 1, "in conflict with the host, so apply wrote nothing")
	if got := readFile(t, filepath.Join(ws, "b.txt")); got != "b\n" {
		t.Errorf("an apply with a conflict wrote b.txt: %q", got)
	}

	// The other change has no conflict.
	d.MustRun(t, "apply", name, "b.txt")
	if got := readFile(t, filepath.Join(ws, "b.txt")); got != "new\n" {
		t.Errorf("b.txt after its apply: %q", got)
	}

	// --overwrite writes over the host version. A program in the sandbox has
	// the file open for writing, so the sandbox keeps its version after the
	// apply.
	d.Sh(t, name, "cd "+ws+" && (exec 3>>a.txt; echo ready >/tmp/writer; exec sleep 600) >/dev/null 2>&1 </dev/null &\n"+
		"until [ -s /tmp/writer ]; do sleep 0.1; done")
	r = d.MustRun(t, "apply", name, "a.txt", "--overwrite")
	if !regexp.MustCompile(`(?m)^applied +write +a\.txt \(overwrite of a conflict: the host file changed after the sandbox read it\)$`).MatchString(r.Stdout) {
		t.Errorf("the output of apply --overwrite:\n%s", r.Stdout)
	}
	if got := readFile(t, filepath.Join(ws, "a.txt")); got != "host 1\nguest\n" {
		t.Errorf("a.txt after apply --overwrite: %q", got)
	}
	if got := d.nameOnly(t, name); len(got) != 0 {
		t.Errorf("changes after the apply: %v", got)
	}

	// A host change after the apply: the sandbox still has the applied
	// version, so the diff shows a change that would undo the host
	// change, and marks it as a conflict.
	writeFile(t, filepath.Join(ws, "a.txt"), "host 3\n")
	df = d.reviewDiff(t, name)
	if len(df.Changes) != 1 || df.Changes[0].Path != "a.txt" || str(df.Changes[0].Conflict) != "the host file changed after the last apply" {
		t.Errorf("the diff after a host change of an applied file: %+v", df.Changes)
	}
	wantFail(t, d.Run(t, "apply", name, "a.txt"), 1, "in conflict with the host")
	if got := readFile(t, filepath.Join(ws, "a.txt")); got != "host 3\n" {
		t.Errorf("an apply with a conflict wrote a.txt: %q", got)
	}

	// When no program writes the file any more, the sandbox gets the host
	// version, and the change is gone.
	d.Sh(t, name, "pkill -x sleep")
	Poll(t, 30*time.Second, "the host version in the sandbox", func() error {
		if got := d.Sh(t, name, "cat "+ws+"/a.txt"); got != "host 3\n" {
			return fmt.Errorf("the sandbox has %q", got)
		}
		return nil
	})
	if got := d.nameOnly(t, name); len(got) != 0 {
		t.Errorf("changes after the sandbox got the host version: %v", got)
	}
}

// waitReview waits until the command script in the sandbox gives the output
// want. The refresh of the review overlay comes a short time after a host
// change.
func waitReview(t testing.TB, d *Daemon, name, script, want string) {
	t.Helper()
	start := time.Now()
	Poll(t, 10*time.Second, fmt.Sprintf("the guest output %q", want), func() error {
		if r := d.Exec(t, name, "sh", "-c", script); r.Stdout != want {
			return fmt.Errorf("%s: %s", script, r)
		}
		return nil
	})
	t.Logf("the guest saw the host change after %v", time.Since(start).Round(time.Millisecond))
}

// TestReviewHostChanges checks that a sandbox in review mode sees the host
// changes of the files that it did not change, while programs in the sandbox
// use other files. The open files, the removals and the changes of the
// sandbox must stay, and only they are in the diff. It also checks the host
// changes after a restart of the daemon.
func TestReviewHostChanges(t *testing.T) {
	d := NewDaemon(t)
	ws := NewWorkspace(t)
	for _, n := range []string{"a.txt", "b.txt", "edited.txt", "removed.txt", "open.txt", "dir/x.txt", "gone/y.txt"} {
		writeFile(t, filepath.Join(ws, n), "old\n")
	}
	sb := d.createReview(t, ws)
	name := sb.Name
	// The background program holds a host file, a new file and a removed
	// file open until the file stop.txt comes.
	d.Sh(t, name, `cd `+ws+`
echo sandbox > edited.txt
rm removed.txt
nohup sh -c '
exec 3<open.txt 4>>log.txt 5<>tmp.txt
echo kept >&5
rm tmp.txt
echo first >&4
until test -e /tmp/stop; do sleep 0.1; done
cat <&3 >&4
cat /proc/self/fd/5 >&4
echo last >&4
exec 3<&- 4>&- 5>&-
echo ok > /tmp/done
' >/dev/null 2>&1 &
until test -s log.txt; do sleep 0.1; done
cat a.txt b.txt dir/x.txt gone/y.txt
test ! -e new.txt && test ! -e removed.txt
`)
	want := []string{"edited.txt", "removed.txt", "log.txt"}

	for _, n := range []string{"a.txt", "edited.txt", "removed.txt", "open.txt", "dir/x.txt"} {
		replaceFile(t, filepath.Join(ws, n), "host\n")
	}
	writeFile(t, filepath.Join(ws, "new.txt"), "new\n")
	if err := os.RemoveAll(filepath.Join(ws, "gone")); err != nil {
		t.Fatal(err)
	}
	waitReview(t, d, name, "cd "+ws+" && cat a.txt b.txt dir/x.txt new.txt && test ! -e gone && echo ok", "host\nold\nhost\nnew\nok\n")
	// The changes of the sandbox hide the host changes.
	if got := d.Sh(t, name, "cd "+ws+" && cat edited.txt && test ! -e removed.txt && echo removed"); got != "sandbox\nremoved\n" {
		t.Errorf("the changes of the sandbox after the host changes: %q", got)
	}
	samePaths(t, "the changes after the host changes", d.nameOnly(t, name), want)
	// The open files still work.
	d.Sh(t, name, "touch /tmp/stop; until test -e /tmp/done; do sleep 0.1; done")
	if got := d.Sh(t, name, "cat "+ws+"/log.txt"); got != "first\nold\nkept\nlast\n" {
		t.Errorf("the output of the program with open files: %q", got)
	}
	// The name of a file that was open leads to the host file after the
	// next host change.
	writeFile(t, filepath.Join(ws, "other.txt"), "other\n")
	waitReview(t, d, name, "cat "+ws+"/open.txt", "host\n")

	d.Restart(t)
	d.Sh(t, name, "cat "+ws+"/b.txt && test ! -e "+ws+"/later.txt")
	replaceFile(t, filepath.Join(ws, "b.txt"), "host\n")
	writeFile(t, filepath.Join(ws, "later.txt"), "later\n")
	waitReview(t, d, name, "cat "+ws+"/b.txt "+ws+"/later.txt", "host\nlater\n")
	samePaths(t, "the changes at the end", d.nameOnly(t, name), want)
}

// TestReviewDiscard checks apply --discard: the discarded changes leave the
// diff at once, the host does not change, and the next start removes them
// from the sandbox, so that the sandbox sees the host files again. At the
// end, it checks the questions of apply -i in a terminal.
func TestReviewDiscard(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	writeFile(t, filepath.Join(ws, "a.txt"), "host a\n")
	writeFile(t, filepath.Join(ws, "d", "x.txt"), "x\n")
	writeFile(t, filepath.Join(ws, "keep.txt"), "keep\n")
	before := snapshotTree(t, ws)
	sb := d.createReview(t, ws)
	name := sb.Name
	d.Sh(t, name, "cd "+ws+" && echo changed > a.txt && echo new > new.txt && rm -r d")
	samePaths(t, "the changes", d.nameOnly(t, name), []string{"a.txt", "d", "d/x.txt", "new.txt"})

	wantFail(t, d.Run(t, "apply", name, "--discard", "--overwrite", "a.txt"), 125, "--overwrite does not work with --discard")
	r := d.Run(t, "apply", name, "--discard")
	wantFail(t, r, 1, "this command needs a confirmation", "Run: sandpit apply "+name+" --discard -f")

	// A dry run discards nothing.
	r = d.MustRun(t, "apply", name, "--discard", "--dry-run", "a.txt")
	if !regexp.MustCompile(`(?m)^planned +discard +a\.txt$`).MatchString(r.Stdout) || !strings.Contains(r.Stderr, "Dry run: apply would discard 1 change.") {
		t.Errorf("the output of a dry run of a discard: %s", r)
	}
	samePaths(t, "the changes after a dry run", d.nameOnly(t, name), []string{"a.txt", "d", "d/x.txt", "new.txt"})

	r = d.MustRun(t, "apply", name, "--discard", "a.txt", "new.txt")
	if !strings.Contains(r.Stderr, "Discarded 2 changes. The next start of sandbox "+name+" removes them from the sandbox.") {
		t.Errorf("the output of the discard: %s", r)
	}
	samePaths(t, "the changes after the discard", d.nameOnly(t, name), []string{"d", "d/x.txt"})
	unchangedTree(t, ws, before, "after the discard")
	// The sandbox keeps its files until the next start.
	if got := d.Sh(t, name, "cat "+ws+"/a.txt "+ws+"/new.txt"); got != "changed\nnew\n" {
		t.Errorf("the guest after the discard: %q", got)
	}

	d.MustRun(t, "stop", "-t", "1", name)
	d.MustRun(t, "start", name)
	if got := d.Sh(t, name, "cd "+ws+" && cat a.txt && test ! -e new.txt && test ! -e d && echo ok"); got != "host a\nok\n" {
		t.Errorf("the guest after the start:\n%s", got)
	}
	samePaths(t, "the changes after the start", d.nameOnly(t, name), []string{"d", "d/x.txt"})
	// The sandbox has no copy of a.txt any more, so it sees the host
	// changes of the file.
	writeFile(t, filepath.Join(ws, "a.txt"), "host a2\n")
	if got := d.Sh(t, name, "cat "+ws+"/a.txt"); got != "host a2\n" {
		t.Errorf("the guest does not see a host change of a discarded file: %q", got)
	}
	// The sandbox also sees a file that the host replaces with a rename, and
	// a new file with a name that the sandbox looked for before.
	d.Sh(t, name, "cat "+ws+"/keep.txt && test ! -e "+ws+"/later.txt")
	replaceFile(t, filepath.Join(ws, "keep.txt"), "replaced by a rename\n")
	writeFile(t, filepath.Join(ws, "later.txt"), "later\n")
	waitReview(t, d, name, "cat "+ws+"/keep.txt "+ws+"/later.txt", "replaced by a rename\nlater\n")
	if err := os.Remove(filepath.Join(ws, "later.txt")); err != nil {
		t.Fatal(err)
	}
	waitReview(t, d, name, "test -e "+ws+"/later.txt || echo gone", "gone\n")
	samePaths(t, "the changes after the host changes", d.nameOnly(t, name), []string{"d", "d/x.txt"})

	// A discard of the removal of a folder.
	d.MustRun(t, "apply", name, "--discard", "d")
	if got := d.nameOnly(t, name); len(got) != 0 {
		t.Errorf("changes after the last discard: %v", got)
	}
	d.MustRun(t, "stop", "-t", "1", name)
	d.MustRun(t, "start", name)
	if got := d.Sh(t, name, "cat "+ws+"/d/x.txt"); got != "x\n" {
		t.Errorf("the guest after the discard of a removed folder: %q", got)
	}

	// apply -i asks about each change, and applies only the accepted
	// changes.
	d.Sh(t, name, "cd "+ws+" && echo one > i1.txt && echo two > i2.txt")
	tm := d.StartTerm(t, "apply", name, "-i")
	tm.Expect("Apply A i1.txt? [y,n,d,q,?] ", 30*time.Second)
	tm.Send("d\r")
	tm.Expect("+one", 30*time.Second)
	tm.Expect("Apply A i1.txt? [y,n,d,q,?] ", 30*time.Second)
	tm.Send("y\r")
	tm.Expect("Apply A i2.txt? [y,n,d,q,?] ", 30*time.Second)
	tm.Send("n\r")
	tm.Expect("Applied 1 change to "+ws, 30*time.Second)
	if code := tm.Wait(30 * time.Second); code != 0 {
		t.Errorf("apply -i: exit code %d; output:\n%q", code, tm.Output())
	}
	if got := readFile(t, filepath.Join(ws, "i1.txt")); got != "one\n" {
		t.Errorf("i1.txt after apply -i: %q", got)
	}
	if err := mustNotExist(filepath.Join(ws, "i2.txt")); err != nil {
		t.Errorf("apply -i wrote a change that the user did not accept: %v", err)
	}
	samePaths(t, "the changes after apply -i", d.nameOnly(t, name), []string{"i2.txt"})
}

// TestReviewStopped checks diff and apply of a stopped sandbox. The
// daemon reads the upper layer of a stopped gVisor sandbox on the host. A
// microVM backend cannot, and gives the start hint. After the apply, the
// next start removes the applied entry from the upper layer, so the
// sandbox sees the host file again.
func TestReviewStopped(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	writeFile(t, filepath.Join(ws, "a.txt"), "host\n")
	writeFile(t, filepath.Join(ws, "b.txt"), "b\n")
	sb := d.createReview(t, ws)
	name := sb.Name
	d.Sh(t, name, "cd "+ws+" && echo guest > a.txt && echo new > new.txt")

	// The stop counts the changes.
	d.MustRun(t, "stop", "-t", "1", name)
	stopped := d.WaitState(t, name, api.SandboxStateStopped, time.Minute)
	if stopped.Review == nil || stopped.Review.Pending != 2 || stopped.Review.CheckedAt == nil {
		t.Errorf("the review summary after the stop: %+v", stopped.Review)
	}

	if Backend() != backendGVisor {
		r := d.Run(t, "diff", name)
		wantFail(t, r, 125, "cannot read the changes of a stopped sandbox", "Hint: Start the sandbox: sandpit start "+name)
		t.Skipf("the %s backend keeps the upper layer in the disk of the sandbox, so diff of a stopped sandbox gives the start hint", Backend())
	}

	samePaths(t, "the changes of the stopped sandbox", d.nameOnly(t, name), []string{"a.txt", "new.txt"})
	if p := d.MustRun(t, "diff", name, "a.txt").Stdout; !strings.Contains(p, "-host\n+guest\n") {
		t.Errorf("the patch of the stopped sandbox:\n%s", p)
	}
	d.MustRun(t, "apply", name, "a.txt")
	if got := readFile(t, filepath.Join(ws, "a.txt")); got != "guest\n" {
		t.Errorf("a.txt after the apply: %q", got)
	}
	if got := d.Inspect(t, name); got.State != api.SandboxStateStopped || got.Review == nil || got.Review.Pending != 1 {
		t.Errorf("the sandbox after the apply: state %s, review %+v", got.State, got.Review)
	}
	samePaths(t, "the changes after the apply", d.nameOnly(t, name), []string{"new.txt"})

	// The start removes the applied entry from the upper layer: the guest
	// then sees a host change of the file.
	d.MustRun(t, "start", name)
	writeFile(t, filepath.Join(ws, "a.txt"), "host 2\n")
	if got := d.Sh(t, name, "cat "+ws+"/a.txt "+ws+"/new.txt"); got != "host 2\nnew\n" {
		t.Errorf("the guest after the start: %q", got)
	}
	samePaths(t, "the changes after the start", d.nameOnly(t, name), []string{"new.txt"})
}

// TestReviewRemove checks that rm asks before it removes a sandbox with
// changes that are not applied, and that a shadow folder is not in the
// diff.
func TestReviewRemove(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	writeFile(t, filepath.Join(ws, "a.txt"), "host\n")
	before := snapshotTree(t, ws)
	sb := d.createReview(t, ws, "--shadow", "node_modules")
	name := sb.Name
	d.Sh(t, name, "cd "+ws+" && mkdir -p node_modules/pkg && echo x > node_modules/pkg/index.js && echo guest > a.txt && echo new > new.txt")
	samePaths(t, "the changes", d.nameOnly(t, name), []string{"a.txt", "new.txt"})
	if got := d.Inspect(t, name); got.Review == nil || got.Review.Pending != 2 {
		t.Errorf("the review summary after the diff: %+v", got.Review)
	}
	d.MustRun(t, "stop", "-t", "1", name)

	// With no terminal, and with --no-input, rm stops with the command
	// that removes the sandbox with no question.
	wantFail(t, d.Run(t, "rm", name), 1, "this command needs a confirmation", "Run: sandpit rm -f "+name)
	wantFail(t, d.Run(t, "--no-input", "rm", name), 1, "Run: sandpit rm -f "+name)

	// In a terminal, rm asks. No keeps the sandbox.
	tm := d.StartTerm(t, "rm", name)
	tm.Expect("Sandbox "+name+" has 2 changes that you did not apply. Remove it and lose them? [y/N] ", 30*time.Second)
	tm.Send("n\r")
	if code := tm.Wait(30 * time.Second); code != 1 {
		t.Errorf("rm with the answer no: exit code %d; output:\n%q", code, tm.Output())
	}
	if _, err := d.get(name); err != nil {
		t.Fatalf("the sandbox is gone after the answer no: %v", err)
	}

	tm = d.StartTerm(t, "rm", name)
	tm.Expect("Remove it and lose them? [y/N] ", 30*time.Second)
	tm.Send("y\r")
	tm.Expect("At the last check, sandbox "+name+" had 2 changes in review mode that you did not apply.", time.Minute)
	if code := tm.Wait(time.Minute); code != 0 {
		t.Errorf("rm with the answer yes: exit code %d; output:\n%q", code, tm.Output())
	}
	if _, err := d.get(name); err == nil {
		t.Errorf("the sandbox exists after rm")
	}
	unchangedTree(t, ws, before, "after rm")

	// rm -f asks nothing.
	sb2 := d.createReview(t, ws)
	d.Sh(t, sb2.Name, "echo guest > "+ws+"/a.txt")
	samePaths(t, "the changes of the second sandbox", d.nameOnly(t, sb2.Name), []string{"a.txt"})
	r := d.MustRun(t, "rm", "-f", sb2.Name)
	if !strings.Contains(r.Stderr, "had 1 change in review mode that you did not apply") {
		t.Errorf("rm -f of a sandbox with changes: %s", r)
	}
	if err := errors.Join(mustNotExist(filepath.Join(ws, "node_modules")), mustNotExist(filepath.Join(ws, "new.txt"))); err != nil {
		t.Error(err)
	}
	unchangedTree(t, ws, before, "after rm -f")
}
