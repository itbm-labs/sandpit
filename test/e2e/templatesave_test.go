//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of template save. A save makes a new template from the changes
// on the disk of a stopped sandbox: the template of the sandbox and one new
// layer. The tests run on each backend: the gVisor driver exports the upper
// layer on the host, and a microVM driver exports its disk in an export VM.

// saveTimeout limits one "sandpit template save" command. An export VM of
// a microVM backend boots before the export.
const saveTimeout = 15 * time.Minute

// savedRE is the output of a template save that succeeded. The new template
// shares the layers of the template of the sandbox.
var savedRE = regexp.MustCompile(`^Saved (\S+) \(template [0-9a-f]{12}, sha256:[0-9a-f]{64}, [0-9.]+ [KMGT]?i?B(?:, of which other templates share [0-9.]+ [KMGT]?i?B)?\)\.\n$`)

// saveRef returns a new TEMPLATE name for a save and its normal form. The
// cleanup removes the template. Call it before the test makes a sandbox
// of the template, so that the cleanup of the sandbox runs first.
func (d *Daemon) saveRef(t testing.TB, prefix string) (ref, norm string) {
	t.Helper()
	ref = UniqueName(prefix) + ":1"
	norm = "docker.io/library/" + ref
	t.Cleanup(func() {
		if !d.Running() {
			return
		}
		if r := d.run(RunOptions{}, "template", "rm", norm); r.Code != 0 && !strings.Contains(r.Stderr, "no template") {
			t.Errorf("remove the template %s: %s", norm, r)
		}
	})
	return ref, norm
}

// saveTemplate runs "sandpit template save ARGS..." with the time limit of
// a save.
func (d *Daemon) saveTemplate(t testing.TB, args ...string) Result {
	t.Helper()
	return d.RunWith(t, RunOptions{Timeout: saveTimeout}, append([]string{"template", "save"}, args...)...)
}

// findTemplate returns the template with the reference norm from
// "sandpit template ls", or nil.
func (d *Daemon) findTemplate(t testing.TB, norm string) *api.Template {
	t.Helper()
	r := d.MustRun(t, "--format", "json", "template", "ls")
	var list []api.Template
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
		t.Fatalf("read the output of template ls: %v\n%s", err, r)
	}
	for i := range list {
		if list[i].Ref == norm {
			return &list[i]
		}
	}
	return nil
}

// runSaved runs "sandpit run -d shell --mode mountless" with the template
// ref and returns the name of the new sandbox. The cleanup removes it.
func (d *Daemon) runSaved(t testing.TB, ref string) string {
	t.Helper()
	name := UniqueName("saved")
	d.MustRun(t, "run", "-d", "shell", "--mode", "mountless", "--template", ref, "--name", name)
	d.CleanupSandbox(t, name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	return name
}

// rootSh runs script with "sh -c SCRIPT sh ARGS..." as root in the
// sandbox. It fails the test when the exit code is not 0, and returns the
// stdout.
func (d *Daemon) rootSh(t testing.TB, name, script string, args ...string) string {
	t.Helper()
	r := d.Run(t, append([]string{"exec", "-u", "root", name, "--", "sh", "-c", script, "sh"}, args...)...)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	return r.Stdout
}

// homeWorkspace makes an empty workspace folder in the home folder of the
// user that runs the tests, and returns its real path. A save leaves out
// /tmp in all cases, so a test of what a save leaves out needs a workspace
// out of /tmp, where NewWorkspace makes it. When the home folder cannot
// hold it, it returns NewWorkspace. The cleanup removes the folder.
func homeWorkspace(t testing.TB) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || home == "/" {
		t.Logf("no home folder for the workspace (%v), so it is in the temporary folder", err)
		return NewWorkspace(t)
	}
	dir, err := os.MkdirTemp(home, "sandpit-e2e-ws-")
	if err != nil {
		t.Logf("cannot make the workspace in %s (%v), so it is in the temporary folder", home, err)
		return NewWorkspace(t)
	}
	t.Cleanup(func() {
		if err := removeTree(dir); err != nil {
			t.Logf("cannot remove the workspace %s: %v", dir, err)
		}
	})
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

// TestTemplateSave saves a sandbox as a template: a new file and a removed
// template file go into the template; a file with a placeholder stops the
// save and the error names it; the history files, an --exclude path and
// the removed file are not in the template; a sandbox of the template has
// the right files; and the first sandbox runs again after each save with
// --stop.
func TestTemplateSave(t *testing.T) {
	d := Shared(t)
	ref, norm := d.saveRef(t, "saved")
	// A secret of the sandbox scope for the github service of the shell
	// agent, so that the guest gets the placeholder in GH_TOKEN. The
	// remove of the sandbox removes the secret.
	sb := d.CreateShell(t, "", "--no-start")
	name := sb.Name
	d.setSecret(t, "github", fakeSecret("ghp_e2e"), "--sandbox", name)
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	home := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$HOME"`))
	if !strings.HasPrefix(home, "/") || home == "/" {
		t.Fatalf("the home folder of the agent user is %q", home)
	}

	// The changes on the disk of the sandbox. The template has /etc/issue.
	d.rootSh(t, name, `set -e
test -f /etc/issue
rm /etc/issue
mkdir -p /opt/saved
printf 'kept\n' > /opt/saved/file.txt
printf 'ls\n' > /root/.bash_history`)
	d.Sh(t, name, `set -e
printf 'note\n' > "$HOME/note.txt"
printf 'ls\n' > "$HOME/.bash_history"
mkdir -p "$HOME/.cache/tool"
printf 'cache\n' > "$HOME/.cache/tool/data"`)

	// A file with a placeholder: the save stops, and names the file but
	// not the placeholder.
	ph := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$GH_TOKEN"`))
	if !strings.HasPrefix(ph, "ghp_sandpit") {
		t.Fatalf("GH_TOKEN in the guest is %q, want a placeholder ghp_sandpit<32 characters>", ph)
	}
	d.Sh(t, name, `printf 'token=%s\n' "$GH_TOKEN" > "$HOME/token.txt"`)
	r := d.saveTemplate(t, "--stop", "--exclude", "~/.cache", name, ref)
	wantFail(t, r, 125, "secret material", home+"/token.txt",
		"Hint: Remove these files in the sandbox, or exclude them with --exclude PATH.")
	if strings.Contains(r.Stdout+r.Stderr, ph) {
		t.Errorf("the refused save shows the placeholder: %s", r)
	}
	if tp := d.findTemplate(t, norm); tp != nil {
		t.Fatalf("a refused save made the template %s", tp.Ref)
	}
	// The save stopped the sandbox, so it started it again.
	if got := d.Inspect(t, name); got.State != api.SandboxStateRunning {
		t.Fatalf("after the refused save, sandbox %s is %s, want running", name, got.State)
	}

	// Without the file, the save succeeds.
	d.Sh(t, name, `rm "$HOME/token.txt"`)
	r = d.saveTemplate(t, "--stop", "--exclude", "~/.cache", name, ref)
	if r.Code != 0 {
		t.Fatalf("save: %s", r)
	}
	t.Logf("the save:\n%s", r)
	if m := savedRE.FindStringSubmatch(r.Stdout); m == nil || m[1] != ref {
		t.Errorf("the output of the save: %q, want %q", r.Stdout, "Saved "+ref+" (template ID, DIGEST, SIZE).")
	}
	if !strings.Contains(r.Stderr, "Saving sandbox "+name+" as "+ref+"...") {
		t.Errorf("the save does not show its start: %s", r)
	}
	if got := d.Inspect(t, name); got.State != api.SandboxStateRunning {
		t.Errorf("after the save, sandbox %s is %s, want running", name, got.State)
	}
	if out := d.rootSh(t, name, `cat /opt/saved/file.txt; test ! -e /etc/issue && echo removed`); out != "kept\nremoved\n" {
		t.Errorf("the files of the first sandbox after the save: %q", out)
	}

	// template ls shows the new template, with its base.
	tp := d.findTemplate(t, norm)
	if tp == nil {
		t.Fatalf("template ls does not show %s", norm)
	}
	var labels map[string]string
	if tp.Labels != nil {
		labels = *tp.Labels
	}
	if sb.Template.Digest != nil && labels["org.opencontainers.image.base.digest"] != *sb.Template.Digest {
		t.Errorf("the base digest label of the new template is %q, want %q", labels["org.opencontainers.image.base.digest"], *sb.Template.Digest)
	}
	if labels["org.opencontainers.image.base.name"] == "" {
		t.Errorf("the new template has no base name label: %v", labels)
	}
	if ls := d.MustRun(t, "template", "ls"); !strings.Contains(ls.Stdout, norm) {
		t.Errorf("template ls does not show %s:\n%s", norm, ls.Stdout)
	}

	// A sandbox of the new template has the files of the save, and no
	// history, no excluded files and no file with secret material.
	saved := d.runSaved(t, ref)
	out := d.rootSh(t, saved, `cat /opt/saved/file.txt "$1/note.txt"
for f in /etc/issue /root/.bash_history "$1/.bash_history" "$1/.cache/tool/data" "$1/token.txt"; do
	if [ -e "$f" ]; then echo "has $f"; fi
done`, home)
	if out != "kept\nnote\n" {
		t.Errorf("the files of a sandbox of the saved template: %q, want %q", out, "kept\nnote\n")
	}
}

// TestTemplateSaveRunning checks that a save of a running sandbox without
// --stop gives a conflict, and that the sandbox runs on.
func TestTemplateSaveRunning(t *testing.T) {
	d := Shared(t)
	ref, norm := d.saveRef(t, "running")
	sb := d.CreateShell(t, "")
	r := d.saveTemplate(t, sb.Name, ref)
	wantFail(t, r, 125, "sandbox "+sb.Name+" is running", "Hint: Stop it first, or use --stop.")
	if got := d.Inspect(t, sb.Name); got.State != api.SandboxStateRunning {
		t.Errorf("after the refused save, sandbox %s is %s, want running", sb.Name, got.State)
	}
	if _, err := d.Client().SaveTemplate(Context(t), api.TemplateSave{Sandbox: sb.Name, Ref: ref}); !client.IsConflict(err) {
		t.Errorf("the API save of a running sandbox: %v, want the code conflict", err)
	}
	if tp := d.findTemplate(t, norm); tp != nil {
		t.Errorf("a refused save made the template %s", tp.Ref)
	}
}

// TestTemplateSaveReview saves a sandbox in review mode that has changes
// that are not applied. The template holds none of them, the changes stay
// in the review of the sandbox, and the host workspace does not change.
func TestTemplateSaveReview(t *testing.T) {
	d := Shared(t)
	ref, _ := d.saveRef(t, "review")
	ws := homeWorkspace(t)
	writeFile(t, filepath.Join(ws, "README.md"), "host\n")
	sb := d.createReview(t, ws)
	name := sb.Name

	// Changes in the workspace that wait for a review, and a change out
	// of the workspace.
	d.shArgs(t, name, `set -e
cd "$1"
printf 'sandbox\n' > README.md
printf 'new\n' > review-new.txt
mkdir review-dir
printf 'x\n' > review-dir/file.txt`, ws)
	d.rootSh(t, name, `mkdir -p /opt/review && printf 'kept\n' > /opt/review/file.txt`)
	before := d.nameOnly(t, name)
	for _, p := range []string{"README.md", "review-new.txt", "review-dir/file.txt"} {
		if !slices.Contains(before, p) {
			t.Fatalf("the diff before the save does not have %s: %q", p, before)
		}
	}

	if r := d.saveTemplate(t, "--stop", name, ref); r.Code != 0 {
		t.Fatalf("save: %s", r)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	// The changes still wait for a review, and the host has none of them.
	samePaths(t, "the diff after the save", d.nameOnly(t, name), before)
	if got := readFile(t, filepath.Join(ws, "README.md")); got != "host\n" {
		t.Errorf("README.md on the host after the save: %q", got)
	}
	if err := mustNotExist(filepath.Join(ws, "review-new.txt")); err != nil {
		t.Error(err)
	}

	// A sandbox of the template has the change out of the workspace, and
	// none of the review changes.
	saved := d.runSaved(t, ref)
	out := d.rootSh(t, saved, `cat /opt/review/file.txt
if [ -e "$1" ]; then echo "has the workspace $1"; fi
find / \( -path /proc -o -path /sys -o -path /dev \) -prune -o \( -name review-new.txt -o -name review-dir \) -print`, ws)
	if out != "kept\n" {
		t.Errorf("a sandbox of the template of a review sandbox: %q, want only %q", out, "kept\n")
	}
}
