//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of sandpit move (docs/remote.md). Each test has two daemons
// on this computer: the source and the target. The CLI of one daemon names
// the other daemon as HOST: with its unix:// address, which needs no
// token, or with a saved host over SSH or TLS. Because the two daemons are
// on the same computer, a workspace path exists on both.

// moveTimeout limits one sandpit move. A move copies the disk of the
// sandbox, and the template when the target does not have it.
const moveTimeout = 10 * time.Minute

// movedTemplatePrefix starts the reference of the template that the
// target makes from the changes of a moved sandbox.
const movedTemplatePrefix = "sandpit.invalid/moved-"

// moveResult is the JSON output of sandpit move.
type moveResult struct {
	Sandbox       api.Sandbox `json:"sandbox"`
	Target        string      `json:"target"`
	Warnings      []string    `json:"warnings"`
	SourceRemoved bool        `json:"source_removed"`
}

// runMove runs "sandpit --format json ARGS..." through the CLI cli with
// the options o, and returns the result. args has the move command, and
// can start with global flags. The test fails when the move fails. The
// cleanup of the daemon dst removes the moved sandbox.
func runMove(t testing.TB, cli, dst *Daemon, o RunOptions, args ...string) moveResult {
	t.Helper()
	if o.Timeout <= 0 {
		o.Timeout = moveTimeout
	}
	r := cli.RunWith(t, o, append([]string{"--format", "json"}, args...)...)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	var res moveResult
	if err := json.Unmarshal([]byte(r.Stdout), &res); err != nil || res.Sandbox.Id == "" {
		t.Fatalf("read the output of move: %v\n%s", err, r)
	}
	dst.CleanupSandbox(t, res.Sandbox.Id)
	return res
}

// moveWithTimeout returns the options of a move that fails.
func moveWithTimeout() RunOptions { return RunOptions{Timeout: moveTimeout} }

// wantProblem checks that the move r stopped at the check of the target
// with the problem code, so that nothing moved.
func wantProblem(t testing.TB, r Result, name, host, code string) {
	t.Helper()
	wantFail(t, r, 125, "host "+host+" cannot take sandbox "+name+", so nothing moved", "("+code+")",
		"Correct the problems above, then run the move again.")
}

// wantWarning checks that the warnings of a move have a warning with the
// text want.
func wantWarning(t testing.TB, res moveResult, want string) {
	t.Helper()
	if !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.Contains(w, want) }) {
		t.Errorf("no warning with %q in %q", want, res.Warnings)
	}
}

// wantNoSandbox checks that the daemon d has no sandbox name.
func wantNoSandbox(t testing.TB, d *Daemon, name string) {
	t.Helper()
	sb, err := d.get(name)
	var ce *client.Error
	switch {
	case err == nil:
		t.Errorf("daemon %s still has sandbox %s (%s)", d.Name, name, sb.State)
	case !errors.As(err, &ce) || ce.Code != client.CodeNotFound:
		t.Errorf("get sandbox %s on daemon %s: %v", name, d.Name, err)
	}
}

// daemonID returns the daemon ID of d.
func daemonID(t testing.TB, d *Daemon) string {
	t.Helper()
	info, err := d.Client().SystemInfo(Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if str(info.DaemonId) == "" {
		t.Fatalf("daemon %s has no daemon ID", d.Name)
	}
	return str(info.DaemonId)
}

// wantMovedTemplate checks the template of the moved sandbox sb on the
// daemon d. In layer form, the target commits the changes of the sandbox
// on the template, as a template with a moved reference and the labels of
// the move. With the disk image of a microVM backend, the changes stay on
// the disk, so the sandbox keeps the template of the source: src.Template.
// When the target did not have that template, the import stores it with a
// moved reference, and it has the digest and the labels of the source and
// no labels of the move. srcID is the daemon ID of the source, and src is
// the sandbox there.
func wantMovedTemplate(t testing.TB, d *Daemon, sb api.Sandbox, srcID string, src api.Sandbox) {
	t.Helper()
	got := sb.Template.Ref
	if !strings.HasPrefix(got, movedTemplatePrefix) {
		if got != src.Template.Ref {
			t.Errorf("the moved sandbox has the template %s, want %s or a template %s...", got, src.Template.Ref, movedTemplatePrefix)
		}
		return
	}
	if !strings.HasSuffix(got, ":"+sb.Id[:8]) {
		t.Errorf("the moved template %s does not have the tag of the sandbox ID %s", got, sb.Id)
	}
	list, err := d.Client().ListTemplates(Context(t))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(tp api.Template) bool { return tp.Ref == got })
	if i < 0 {
		t.Fatalf("the target does not list the template %s of the moved sandbox", got)
	}
	labels := map[string]string{}
	if list[i].Labels != nil {
		labels = *list[i].Labels
	}
	movedSandbox, movedFrom := labels["io.sandpit.moved.sandbox"], labels["io.sandpit.moved.from"]
	if Backend() == backendGVisor {
		if movedSandbox != sb.Id || movedFrom != srcID+"/"+src.Name {
			t.Errorf("the labels of the moved template: %v", labels)
		}
	} else {
		if movedSandbox != "" || movedFrom != "" {
			t.Errorf("the template of a moved disk image has labels of a commit: %v", labels)
		}
		if got, want := str(sb.Template.Digest), str(src.Template.Digest); got == "" || got != want {
			t.Errorf("the template of a moved disk image has the digest %q, want the digest of the source %q", got, want)
		}
	}
	if !list[i].InUse {
		t.Errorf("the moved template %s is not in use", got)
	}
}

// sandboxRules returns the rules of the scope of sandbox name from
// "sandpit policy ls --sandbox NAME".
func (d *Daemon) sandboxRules(t testing.TB, name string) []api.PolicyRule {
	t.Helper()
	r := d.MustRun(t, "--format", "json", "policy", "ls", "--sandbox", name)
	var rules []api.PolicyRule
	if err := json.Unmarshal([]byte(r.Stdout), &rules); err != nil {
		t.Fatalf("read the output of policy ls: %v\n%s", err, r)
	}
	var out []api.PolicyRule
	for _, rule := range rules {
		if str(rule.Sandbox) == name {
			out = append(out, rule)
		}
	}
	return out
}

// TestMove moves a running mountless sandbox to another daemon and back.
// It checks the refusals that change nothing, the text output, the files
// and the new ID on the target, the secrets of the sandbox scope that ask
// for --force, the quiet output, and a move with --host as the source and
// local as the target.
func TestMove(t *testing.T) {
	src, dst := NewDaemon(t), NewDaemon(t)
	srcHost, dstHost := hostURL(src.Paths.Socket()), hostURL(dst.Paths.Socket())
	srcID := daemonID(t, src)
	sb := src.CreateShell(t, "")
	name := sb.Name
	src.Sh(t, name, `echo moved > "$HOME/moved.txt"`)

	// Refusals that change nothing.
	wantFail(t, src.Run(t, "move", name, srcHost), 125, "sandbox "+name+" is on the daemon of "+srcHost+" already")
	if r := src.Run(t, "move", "no-such-sandbox", dstHost); r.Code != 125 || !strings.Contains(r.Stderr, "no-such-sandbox") {
		t.Errorf("move of a sandbox that does not exist: %s", r)
	}
	wantFail(t, src.Run(t, "move", name, dstHost, "--start", "--no-start"), 125, "give --start or --no-start, not both")
	wantFail(t, src.Run(t, "move", name, "no-such-host"), 125, `no saved host has the name "no-such-host"`, "sandpit host ls")
	wantFail(t, src.Run(t, "move", name), 125, "a sandbox NAME and a target HOST")
	if got := src.Inspect(t, name); got.State != api.SandboxStateRunning || got.Id != sb.Id {
		t.Fatalf("the sandbox after the refused moves: %s, %s", got.Id, got.State)
	}
	wantNoSandbox(t, dst, name)

	// The move in text form. The sandbox ran, so it runs on the target.
	r := src.RunWith(t, moveWithTimeout(), "move", name, dstHost)
	if r.Code != 0 {
		t.Fatalf("%s", r)
	}
	moved := dst.Inspect(t, name)
	dst.CleanupSandbox(t, moved.Id)
	if want := fmt.Sprintf("Sandbox %s moved to %s (running).\n", name, dstHost); r.Stdout != want {
		t.Errorf("the output of move: %q, want %q", r.Stdout, want)
	}
	for _, want := range []string{
		"Moving sandbox " + name + " to " + dstHost + "...", "Checking the sandbox on the target...",
		"Stopping the sandbox on the source...", "Copying the sandbox to the target...",
		"Removing the sandbox on the source...",
	} {
		if !strings.Contains(r.Stderr, want) {
			t.Errorf("no %q in the progress of move:\n%s", want, r.Stderr)
		}
	}
	if moved.Id == sb.Id || moved.State != api.SandboxStateRunning || moved.Mode != api.Mountless || moved.Agent != "shell" {
		t.Errorf("the moved sandbox: ID %s (source %s), state %s, mode %s, agent %s", moved.Id, sb.Id, moved.State, moved.Mode, moved.Agent)
	}
	wantNoSandbox(t, src, name)
	if got := dst.Sh(t, name, `cat "$HOME/moved.txt"`); got != "moved\n" {
		t.Errorf("the file of the sandbox on the target: %q", got)
	}
	wantMovedTemplate(t, dst, moved, srcID, sb)

	// A secret of the sandbox scope does not move. Move asks first, and
	// with no terminal it stops and gives the command with --force.
	value := "ghp_" + strings.Repeat("mv", 18)
	if r := dst.RunWith(t, RunOptions{Stdin: strings.NewReader(value)}, "secret", "set", "github", "--sandbox", name, "--value-stdin"); r.Code != 0 {
		t.Fatalf("%s", r)
	}
	r = dst.RunWith(t, moveWithTimeout(), "move", name, srcHost)
	wantFail(t, r, 125, "github", "this command needs a confirmation", "sandpit move "+name+" "+srcHost+" --force")
	if got := dst.Inspect(t, name); got.State != api.SandboxStateRunning || got.Id != moved.Id {
		t.Errorf("the sandbox after the question: %s, %s", got.Id, got.State)
	}
	wantNoSandbox(t, src, name)
	res := runMove(t, dst, src, RunOptions{}, "move", name, srcHost, "--force")
	if !res.SourceRemoved || res.Target != srcHost || res.Sandbox.Name != name || res.Sandbox.State != api.SandboxStateRunning {
		t.Errorf("the result of the move back: %+v", res)
	}
	wantWarning(t, res, "Set the secrets of the sandbox scope again on this host: github")
	wantNoSandbox(t, dst, name)
	if out := dst.MustRun(t, "secret", "ls").Stdout; strings.Contains(out, name) {
		t.Errorf("the secret of the removed sandbox is still on the source:\n%s", out)
	}
	if got := src.Sh(t, name, `cat "$HOME/moved.txt"`); got != "moved\n" {
		t.Errorf("the file of the sandbox after the move back: %q", got)
	}

	// --host names the source, and local is the daemon of this CLI.
	r = dst.RunWith(t, moveWithTimeout(), "-q", "--host", srcHost, "move", name, "local")
	if r.Code != 0 || r.Stdout != name+"\n" {
		t.Fatalf("move -q with --host: %s", r)
	}
	back := dst.Inspect(t, name)
	dst.CleanupSandbox(t, back.Id)
	if back.State != api.SandboxStateRunning {
		t.Errorf("the sandbox after the move with --host is %s", back.State)
	}
	wantNoSandbox(t, src, name)
	noSecretIn(t, []string{src.LogPath, src.Paths.DaemonLog(), dst.LogPath, dst.Paths.DaemonLog()}, value)
}

// TestMoveMountless moves a stopped mountless sandbox with labels, a rule
// of its scope and a published port to a daemon that does not have the
// template. It checks the files on the target, a file of the template that
// the sandbox removed, the labels that move and the labels of an
// environment file that do not, the rule with a new ID, the port, and the
// moved template. The subtest clone moves a sandbox in clone mode, which
// becomes mountless.
func TestMoveMountless(t *testing.T) {
	src := NewDaemon(t)
	dst := NewDaemon(t, WithoutTemplate())
	dstHost := hostURL(dst.Paths.Socket())
	srcID := daemonID(t, src)

	name := UniqueName("ml")
	tmpl := Template()
	mountless := api.Mountless
	labels := map[string]string{
		"e2e.move/kind":       "mountless",
		"io.sandpit.env.file": filepath.Join(t.TempDir(), "sandpit.yaml"),
		"io.sandpit.env.key":  "web",
	}
	op, err := src.Client().CreateSandbox(Context(t), api.SandboxCreate{Agent: "shell", Name: &name, Mode: &mountless, Template: &tmpl, Labels: &labels})
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	src.CleanupSandbox(t, name)
	if _, err := src.Client().Wait(Context(t), op.Id); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	sb := src.WaitState(t, name, api.SandboxStateRunning, stateTimeout)

	// Changes to the disk: files of root and of the agent user, a link,
	// and a file of the template that the sandbox removes.
	src.rootSh(t, name, "echo conf > /etc/moved.conf && chmod 0640 /etc/moved.conf")
	src.Sh(t, name, `mkdir -p "$HOME/sub" && echo data > "$HOME/sub/file.txt" && ln -s sub/file.txt "$HOME/link"`)
	removed := strings.TrimSpace(src.rootSh(t, name, `for f in /etc/issue /etc/motd /etc/shells; do if [ -f "$f" ]; then rm "$f" && echo "$f" && break; fi; done`))
	rule := src.addRule(t, "allow", "network", "example.com", "--sandbox", name)
	hostPort := freeHostPort(t, "127.0.0.1")
	if _, r := src.publishPort(t, name, publishSpec("127.0.0.1", hostPort, 8080)); r.Code != 0 {
		t.Fatalf("%s", r)
	}
	src.MustRun(t, "stop", name)
	src.WaitState(t, name, api.SandboxStateStopped, stateTimeout)

	res := runMove(t, src, dst, RunOptions{}, "move", name, dstHost)
	moved := res.Sandbox
	if !res.SourceRemoved || res.Target != dstHost || moved.Name != name || moved.Id == sb.Id {
		t.Errorf("the result of the move: %+v", res)
	}
	// The sandbox did not run, so it does not run on the target.
	if moved.State != api.SandboxStateStopped || moved.Mode != api.Mountless {
		t.Errorf("the moved sandbox: state %s, mode %s", moved.State, moved.Mode)
	}
	wantNoSandbox(t, src, name)
	wantWarning(t, res, "The labels of the environment file do not move.")
	wantWarning(t, res, "MCP servers of the sandbox scope do not move.")
	if got := moved.Labels; got == nil || !maps.Equal(*got, map[string]string{"e2e.move/kind": "mountless"}) {
		t.Errorf("the labels of the moved sandbox: %v", got)
	}
	wantMovedTemplate(t, dst, moved, srcID, sb)

	// The rule of the sandbox scope moves. The target gives it its ID.
	rules := dst.sandboxRules(t, name)
	if len(rules) != 1 || !strings.HasPrefix(rules[0].Id, "r-") || rules[0].Source != api.PolicyRuleSourceUser ||
		rules[0].Decision != rule.Decision || !slices.Equal(rules[0].Hosts, []string{"example.com"}) {
		t.Errorf("the rules of the moved sandbox: %+v (the source rule %+v)", rules, rule)
	}
	if got := src.sandboxRules(t, name); len(got) != 0 {
		t.Errorf("the source still has the rules of the moved sandbox: %+v", got)
	}

	// The port is published again on the target.
	if moved.Ports == nil || !slices.ContainsFunc(*moved.Ports, func(p api.Port) bool { return p.HostPort == hostPort && p.GuestPort == 8080 }) {
		t.Errorf("the ports of the moved sandbox: %+v", moved.Ports)
	}
	dst.MustRun(t, "start", name)
	dst.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(hostPort)), 10*time.Second)
	if err != nil {
		t.Errorf("the published port of the moved sandbox: %v", err)
	} else {
		conn.Close()
	}

	// The files of the sandbox.
	if got := dst.rootSh(t, name, `cat /etc/moved.conf && stat -c %a /etc/moved.conf`); got != "conf\n640\n" {
		t.Errorf("the file of root on the target: %q", got)
	}
	if got := dst.Sh(t, name, `cat "$HOME/sub/file.txt" && readlink "$HOME/link"`); got != "data\nsub/file.txt\n" {
		t.Errorf("the files of the agent user on the target: %q", got)
	}
	if removed == "" {
		t.Log("the template has none of the files that the test removes; the check of a removed file is skipped")
	} else if r := dst.Exec(t, name, "test", "-e", removed); r.Code == 0 {
		t.Errorf("%s, which the sandbox removed, is back on the target", removed)
	}

	t.Run("clone", func(t *testing.T) {
		moveClone(t, src, dst, srcID)
	})
}

// moveCloneWorkspace makes an empty folder for the repository of
// moveClone, and returns its real path. Clone mode refuses a workspace in
// /tmp, and a move leaves out the files in /tmp and /var/tmp of the
// sandbox, so the folder is in /opt for root and else in the home folder.
func moveCloneWorkspace(t testing.TB) string {
	t.Helper()
	parent := "/opt"
	if os.Geteuid() != 0 {
		parent = moveCloneHome(t)
	}
	dir, err := os.MkdirTemp(parent, "sandpit-e2e-clone-")
	if err != nil {
		t.Skipf("no folder for the clone workspace in %s: %v", parent, err)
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

// moveCloneHome returns the home folder for the clone workspace of a user
// that is not root: HOME, or else the home folder in the user database.
// scripts/e2e-rootless.sh sets HOME to a folder in /tmp, which clone mode
// refuses. The test skips when neither folder is outside /tmp and
// /var/tmp.
func moveCloneHome(t testing.TB) string {
	t.Helper()
	var homes []string
	if home, err := os.UserHomeDir(); err == nil {
		homes = append(homes, home)
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		homes = append(homes, u.HomeDir)
	}
	for _, home := range homes {
		real, err := filepath.EvalSymlinks(home)
		if err != nil {
			continue
		}
		if !inTmpFolder(real) {
			return real
		}
	}
	t.Skipf("no folder for the clone workspace: the home folders %q are missing or in /tmp or /var/tmp", homes)
	return ""
}

// inTmpFolder tells if the absolute path p is in /tmp or /var/tmp.
func inTmpFolder(p string) bool {
	for _, tmp := range []string{"/tmp", "/var/tmp"} {
		if p == tmp || strings.HasPrefix(p, tmp+"/") {
			return true
		}
	}
	return false
}

// moveClone moves a sandbox in clone mode from src to dst. On the target
// it is a mountless sandbox with the clone and its history at the same
// path. The remove on the source removes the Git remote of the sandbox
// from the host repository.
func moveClone(t *testing.T, src, dst *Daemon, srcID string) {
	tpl := GitTemplate()
	src.PullTemplateRef(t, tpl)
	dstHost := hostURL(dst.Paths.Socket())
	ws := moveCloneWorkspace(t)
	git := newHostGit(t, src, ws)
	git.must("init", "-q", "-b", "main")
	writeFile(t, filepath.Join(ws, "a.txt"), "hello\n")
	git.must("add", "a.txt")
	git.must("-c", "user.name=Host", "-c", "user.email=host@example.com", "commit", "-q", "-m", "first")

	name := UniqueName("cl")
	sb := src.Create(t, "shell", ws, "--name", name, "--mode", "clone", "--template", tpl)
	src.Sh(t, name, "cd "+ws+" && echo guest > b.txt && git add b.txt && git -c user.name=Guest -c user.email=guest@example.com commit -q -m second")
	head := strings.TrimSpace(src.Sh(t, name, "cd "+ws+" && git rev-parse HEAD"))
	if _, _, err := git.run("config", "--get", "remote.sandpit-"+name+".url"); err != nil {
		t.Fatalf("the host repository has no remote of the sandbox: %v", err)
	}

	res := runMove(t, src, dst, RunOptions{}, "move", name, dstHost)
	if res.Sandbox.Mode != api.Mountless || res.Sandbox.State != api.SandboxStateRunning || res.Sandbox.Clone != nil {
		t.Errorf("the moved sandbox of clone mode: mode %s, state %s, clone %+v", res.Sandbox.Mode, res.Sandbox.State, res.Sandbox.Clone)
	}
	wantWarning(t, res, "The sandbox was in clone mode. On this host it is a mountless sandbox")
	wantMovedTemplate(t, dst, res.Sandbox, srcID, sb)
	// The clone keeps the owner of the source. The guest user of a sandbox
	// in clone mode can differ from the agent user of a mountless sandbox,
	// so root reads the clone. When the clone does not belong to root (a
	// daemon that is not root), git refuses the repository of another
	// user without safe.directory.
	if got := dst.rootSh(t, name, "cd "+ws+" && git -c safe.directory='*' rev-parse HEAD && cat a.txt b.txt"); got != head+"\nhello\nguest\n" {
		t.Errorf("the clone on the target:\n%s", got)
	}
	wantNoSandbox(t, src, name)
	if out, _, err := git.run("config", "--get", "remote.sandpit-"+name+".url"); err == nil {
		t.Errorf("the host repository still has the remote of the moved sandbox: %s", out)
	}
}

// TestMoveDirect moves a sandbox in direct mode. The target uses the same
// workspace path, or the folder of --workspace. It checks the problems of
// a missing workspace, a workspace that another sandbox uses on the
// target and a missing extra mount, then --drop-mounts and --start.
func TestMoveDirect(t *testing.T) {
	src, dst := NewDaemon(t), NewDaemon(t)
	srcHost, dstHost := hostURL(src.Paths.Socket()), hostURL(dst.Paths.Socket())
	ws := NewWorkspace(t)
	extra := NewWorkspace(t)
	writeFile(t, filepath.Join(extra, "ref.txt"), "ref\n")
	sb := src.CreateShell(t, ws, "--mount", extra+":/ref:ro")
	name := sb.Name
	gws := GuestPath(t, ws)
	src.Sh(t, name, "echo guest > "+gws+`/guest.txt && echo disk > "$HOME/disk.txt" && cat /ref/ref.txt`)

	// The workspace must exist on the target.
	missing := filepath.Join(t.TempDir(), "missing")
	wantProblem(t, src.RunWith(t, moveWithTimeout(), "move", name, dstHost, "--workspace", missing), name, dstHost, "workspace_missing")
	// No other sandbox of the agent may use the workspace on the target.
	other := dst.CreateShell(t, ws, "--no-start")
	r := src.RunWith(t, moveWithTimeout(), "move", name, dstHost)
	wantProblem(t, r, name, dstHost, "workspace_in_use")
	if !strings.Contains(r.Stderr, "sandbox "+other.Name+" of the agent shell uses the workspace") {
		t.Errorf("the problem does not name the other sandbox: %s", r)
	}
	dst.MustRun(t, "rm", "-f", other.Name)
	if got := src.Inspect(t, name); got.State != api.SandboxStateRunning {
		t.Fatalf("the sandbox after the refused moves is %s", got.State)
	}

	// The extra mount must exist on the target.
	src.MustRun(t, "stop", name)
	src.WaitState(t, name, api.SandboxStateStopped, stateTimeout)
	gone := extra + "-gone"
	if err := os.Rename(extra, gone); err != nil {
		t.Fatal(err)
	}
	r = src.RunWith(t, moveWithTimeout(), "move", name, dstHost)
	if err := os.Rename(gone, extra); err != nil {
		t.Fatal(err)
	}
	wantProblem(t, r, name, dstHost, "mount_missing")
	if !strings.Contains(r.Stderr, "--drop-mounts") {
		t.Errorf("the problem of the mount has no hint about --drop-mounts: %s", r)
	}

	// --drop-mounts leaves out the extra mount, and --start starts the
	// sandbox that did not run.
	res := runMove(t, src, dst, RunOptions{}, "move", name, dstHost, "--drop-mounts", "--start")
	moved := res.Sandbox
	if moved.Mode != api.Direct || str(moved.Workspace) != ws || moved.State != api.SandboxStateRunning || !res.SourceRemoved {
		t.Errorf("the moved sandbox: mode %s, workspace %s, state %s, source removed %t", moved.Mode, str(moved.Workspace), moved.State, res.SourceRemoved)
	}
	wantWarning(t, res, "The 1 extra mounts of the sandbox are left out.")
	if slices.ContainsFunc(moved.Mounts, func(m api.Mount) bool { return m.Destination == "/ref" }) {
		t.Errorf("the moved sandbox has the extra mount: %+v", moved.Mounts)
	}
	if got := dst.Sh(t, name, "cat "+gws+`/guest.txt "$HOME/disk.txt"`); got != "guest\ndisk\n" {
		t.Errorf("the files on the target: %q", got)
	}
	if r := dst.Exec(t, name, "test", "-e", "/ref/ref.txt"); r.Code == 0 {
		t.Error("the target has the extra mount after --drop-mounts")
	}
	wantNoSandbox(t, src, name)

	// --workspace gives the sandbox another folder on the target.
	ws2 := NewWorkspace(t)
	writeFile(t, filepath.Join(ws2, "other.txt"), "other\n")
	res = runMove(t, dst, src, RunOptions{}, "move", name, srcHost, "--workspace", ws2)
	if str(res.Sandbox.Workspace) != ws2 || res.Sandbox.State != api.SandboxStateRunning {
		t.Errorf("the sandbox after the move with --workspace: workspace %s, state %s", str(res.Sandbox.Workspace), res.Sandbox.State)
	}
	if got := src.Sh(t, name, "cat "+GuestPath(t, ws2)+`/other.txt "$HOME/disk.txt"`); got != "other\ndisk\n" {
		t.Errorf("the files after the move with --workspace: %q", got)
	}
	if got := readFile(t, filepath.Join(ws, "guest.txt")); got != "guest\n" {
		t.Errorf("the first workspace after the moves: %q", got)
	}
}

// TestMoveKeep copies a running sandbox with --keep and --no-start. The
// source keeps the sandbox, stopped, and the target has a stopped copy
// with a new ID. A second copy to the same target needs --name.
func TestMoveKeep(t *testing.T) {
	src, dst := NewDaemon(t), NewDaemon(t)
	dstHost := hostURL(dst.Paths.Socket())
	sb := src.CreateShell(t, "")
	name := sb.Name
	src.Sh(t, name, `echo one > "$HOME/copy.txt"`)

	res := runMove(t, src, dst, RunOptions{}, "move", name, dstHost, "--keep", "--no-start")
	if res.SourceRemoved || res.Sandbox.Name != name || res.Sandbox.Id == sb.Id || res.Sandbox.State != api.SandboxStateStopped {
		t.Errorf("the result of move --keep --no-start: %+v", res)
	}
	wantWarning(t, res, "Sandbox "+name+" on the source daemon is stopped. Start it with: sandpit start "+name)
	if got := src.Inspect(t, name); got.Id != sb.Id || got.State != api.SandboxStateStopped {
		t.Errorf("the kept sandbox: ID %s, state %s", got.Id, got.State)
	}

	// The name is taken on the target now.
	wantProblem(t, src.RunWith(t, moveWithTimeout(), "move", name, dstHost, "--keep"), name, dstHost, "name_taken")
	second := UniqueName("copy")
	res = runMove(t, src, dst, RunOptions{}, "move", name, dstHost, "--keep", "--name", second, "--start")
	if res.Sandbox.Name != second || res.Sandbox.State != api.SandboxStateRunning || res.SourceRemoved {
		t.Errorf("the result of move --keep --name --start: %+v", res)
	}

	// The copies are separate sandboxes.
	src.MustRun(t, "start", name)
	src.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	src.Sh(t, name, `echo two > "$HOME/copy.txt"`)
	dst.MustRun(t, "start", name)
	dst.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	for _, c := range []struct {
		d          *Daemon
		name, want string
	}{{src, name, "two\n"}, {dst, name, "one\n"}, {dst, second, "one\n"}} {
		if got := c.d.Sh(t, c.name, `cat "$HOME/copy.txt"`); got != c.want {
			t.Errorf("the file of %s on daemon %s: %q, want %q", c.name, c.d.Name, got, c.want)
		}
	}
}

// TestMoveReviewPending moves a sandbox in review mode. Changes that are
// not applied stop the move. After an apply and a discard the sandbox
// moves, and the target reviews the new changes.
func TestMoveReviewPending(t *testing.T) {
	src, dst := NewDaemon(t), NewDaemon(t)
	dstHost := hostURL(dst.Paths.Socket())
	ws := NewWorkspace(t)
	writeFile(t, filepath.Join(ws, "a.txt"), "host\n")
	sb := src.createReview(t, ws)
	name := sb.Name
	gws := GuestPath(t, ws)
	src.Sh(t, name, "cd "+gws+" && echo guest > a.txt && echo new > b.txt")

	r := src.RunWith(t, moveWithTimeout(), "move", name, dstHost)
	wantProblem(t, r, name, dstHost, "review_changes")
	if !strings.Contains(r.Stderr, "Apply or discard the changes on the source host first: sandpit diff "+name) {
		t.Errorf("no hint about the changes: %s", r)
	}
	if got := src.Inspect(t, name); got.State != api.SandboxStateRunning {
		t.Errorf("the sandbox after the refused move is %s", got.State)
	}

	src.MustRun(t, "apply", name, "a.txt")
	src.MustRun(t, "apply", name, "--discard", "-f")
	res := runMove(t, src, dst, RunOptions{}, "move", name, dstHost)
	moved := res.Sandbox
	if moved.Mode != api.Review || str(moved.Workspace) != ws || moved.State != api.SandboxStateRunning || !res.SourceRemoved {
		t.Errorf("the moved sandbox: mode %s, workspace %s, state %s, source removed %t", moved.Mode, str(moved.Workspace), moved.State, res.SourceRemoved)
	}
	if got := dst.Sh(t, name, "cat "+gws+"/a.txt; test -e "+gws+"/b.txt || echo no-b"); got != "guest\nno-b\n" {
		t.Errorf("the workspace in the moved sandbox: %q", got)
	}
	dst.Sh(t, name, "echo later > "+gws+"/c.txt")
	samePaths(t, "the changes on the target", dst.nameOnly(t, name), []string{"c.txt"})
	if _, err := os.Stat(filepath.Join(ws, "c.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the host has a change that is not applied: %v", err)
	}
}

// TestMoveOverSSH moves a sandbox to a daemon over SSH, and back with the
// saved host as the source. The target has no template, so the template
// moves too. A saved host with a token of the run scope cannot take a
// sandbox.
func TestMoveOverSSH(t *testing.T) {
	src := NewDaemon(t)
	dst := NewDaemon(t, WithoutTemplate())
	s := StartSSHD(t, dst)
	o := RunOptions{Env: s.Env}
	srcID := daemonID(t, src)
	sb := src.CreateShell(t, "")
	name := sb.Name
	src.Sh(t, name, `echo ssh > "$HOME/moved.txt"`)

	s.MustRun(t, src, "host", "add", "runner", s.URL+dst.Paths.RemoteSocket())
	r := s.Run(t, src, "move", name, "runner")
	wantFail(t, r, 125, "a move needs the admin scope; the token for the target daemon has the run scope")
	if got := src.Inspect(t, name); got.State != api.SandboxStateRunning {
		t.Errorf("the sandbox after the refused move is %s", got.State)
	}

	s.MustRun(t, src, "host", "add", "build", s.URL, "--scope", "admin")
	res := runMove(t, src, dst, o, "move", name, "build")
	if !res.SourceRemoved || res.Target != "build" || res.Sandbox.State != api.SandboxStateRunning {
		t.Errorf("the result of the move over SSH: %+v", res)
	}
	wantNoSandbox(t, src, name)
	wantMovedTemplate(t, dst, res.Sandbox, srcID, sb)
	if got := dst.Sh(t, name, `cat "$HOME/moved.txt"`); got != "ssh\n" {
		t.Errorf("the file of the sandbox on the target: %q", got)
	}

	// The saved host is the source, and local is the daemon of the CLI.
	res = runMove(t, src, src, o, "--host", "build", "move", name, "local")
	if !res.SourceRemoved || res.Sandbox.State != api.SandboxStateRunning {
		t.Errorf("the result of the move back over SSH: %+v", res)
	}
	wantNoSandbox(t, dst, name)
	if got := src.Sh(t, name, `cat "$HOME/moved.txt"`); got != "ssh\n" {
		t.Errorf("the file of the sandbox after the move back: %q", got)
	}
	noTokenIn(t, src.Paths.HostsFile(), src.LogPath, src.Paths.DaemonLog(), dst.LogPath, dst.Paths.DaemonLog())
}

// TestMoveOverTLS moves a sandbox to a daemon over TLS with a saved host
// of an admin bundle, and back with SANDPIT_TLS_BUNDLE for the source. A
// saved host of a run bundle cannot take a sandbox.
func TestMoveOverTLS(t *testing.T) {
	src := NewDaemon(t)
	dst, host := newTLSDaemon(t, WithoutTemplate())
	srcID := daemonID(t, src)
	admin := createBundle(t, dst, "mover", "admin")
	run := createBundle(t, dst, "runner", "run")
	adminBundle := readBundle(t, admin)
	src.MustRun(t, "host", "add", "lab", "--bundle", run)
	sb := src.CreateShell(t, "")
	name := sb.Name
	src.Sh(t, name, `echo tls > "$HOME/moved.txt"`)

	wantFail(t, src.Run(t, "move", name, "lab"), 125, "a move needs the admin scope; the token for the target daemon has the run scope")
	src.MustRun(t, "host", "rm", "lab")

	src.MustRun(t, "host", "add", "ops", "--bundle", admin)
	res := runMove(t, src, dst, RunOptions{}, "move", name, "ops")
	if !res.SourceRemoved || res.Target != "ops" || res.Sandbox.State != api.SandboxStateRunning {
		t.Errorf("the result of the move over TLS: %+v", res)
	}
	wantNoSandbox(t, src, name)
	wantMovedTemplate(t, dst, res.Sandbox, srcID, sb)
	if got := dst.Sh(t, name, `cat "$HOME/moved.txt"`); got != "tls\n" {
		t.Errorf("the file of the sandbox on the target: %q", got)
	}

	// SANDPIT_TLS_BUNDLE is for the source daemon. The target local does
	// not get it.
	src.MustRun(t, "host", "rm", "ops")
	res = runMove(t, src, src, RunOptions{Env: []string{"SANDPIT_TLS_BUNDLE=" + admin}}, "--host", host, "move", name, "local")
	if !res.SourceRemoved || res.Sandbox.State != api.SandboxStateRunning {
		t.Errorf("the result of the move back over TLS: %+v", res)
	}
	wantNoSandbox(t, dst, name)
	if got := src.Sh(t, name, `cat "$HOME/moved.txt"`); got != "tls\n" {
		t.Errorf("the file of the sandbox after the move back: %q", got)
	}
	noTokenIn(t, src.Paths.HostsFile(), src.LogPath, src.Paths.DaemonLog(), dst.LogPath, dst.Paths.DaemonLog())
	noSecretIn(t, []string{src.Paths.HostsFile(), src.LogPath, src.Paths.DaemonLog(), dst.LogPath, dst.Paths.DaemonLog()},
		tokenSecret(t, adminBundle.Token.Value), adminBundle.KeyPem)
}

// TestMoveKit moves a kit sandbox to a daemon that has the kit but no
// grant for its permissions, and approvals are off there: the check stops
// the move with kit_approval_required. After a grant on the target, the
// sandbox moves with its kits, its lock and its kit rules. The kit comes
// from an in-memory registry that the FakeNet serves as ghcr.io.
func TestMoveKit(t *testing.T) {
	f := NewFakeNet(t)
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	f.Handle("ghcr.io", reg)
	proxy := []string{"HTTPS_PROXY=" + f.ProxyURL, "https_proxy=" + f.ProxyURL, "NO_PROXY=", "no_proxy=", "SSL_CERT_FILE=" + f.CAFile}
	// The source pulls the template of the tests with no proxy, because the
	// FakeNet has no Docker Hub. Then it starts again with the proxy.
	src := NewDaemon(t)
	src.extraEnv = append(src.extraEnv, proxy...)
	src.Restart(t)
	dst := NewDaemon(t, WithoutTemplate(), WithEnv(proxy...))
	dstHost := hostURL(dst.Paths.Socket())
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()

	img := kitImage(t, templateImage(t, src), "Move kit", e2eKit{caps: []spec.Capability{kitNetCap(t, "network-policy@2", kitNetConfig())}})
	pushKitImages(t, reg, map[string]v1.Image{"move:1": img})
	ref := kitRepo + "/move:1"
	refs := []api.KitRefArgs{{Ref: ref}}
	if err := waitKitPull(ctx, src.Client(), ref); err != nil {
		t.Fatalf("pull %s on the source: %v", ref, err)
	}
	if _, err := src.Client().PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant on the source: %v", err)
	}
	name := UniqueName("kitmv")
	if err := createKitSandbox(ctx, t, src, name, "", true, refs...); err != nil {
		t.Fatalf("create a kit sandbox: %v", err)
	}
	src.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	src.Sh(t, name, `echo kit > "$HOME/kit-marker"`)
	lock := sandboxKit(ctx, t, src, name).Lock

	// The target has the kit, but no grant covers its permissions.
	if err := waitKitPull(ctx, dst.Client(), ref); err != nil {
		t.Fatalf("pull %s on the target: %v", ref, err)
	}
	r := src.RunWith(t, moveWithTimeout(), "move", name, dstHost)
	wantProblem(t, r, name, dstHost, "kit_approval_required")
	if got := src.Inspect(t, name); got.State != api.SandboxStateRunning {
		t.Errorf("the kit sandbox after the refused move is %s", got.State)
	}

	if _, err := dst.Client().PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant on the target: %v", err)
	}
	res := runMove(t, src, dst, RunOptions{}, "move", name, dstHost)
	if !res.SourceRemoved || res.Sandbox.State != api.SandboxStateRunning || res.Sandbox.Kit == nil {
		t.Errorf("the result of the move of a kit sandbox: %+v", res)
	}
	wantWarning(t, res, "Kit options do not move")
	wantNoSandbox(t, src, name)
	kit := sandboxKit(ctx, t, dst, name)
	if kit.Lock != lock || len(kit.Refs) != 1 || kit.Refs[0].Ref != ref {
		t.Errorf("the kit state on the target: refs %+v, the same lock %t", kit.Refs, kit.Lock == lock)
	}
	if got := dst.Sh(t, name, `cat "$HOME/kit-marker"`); got != "kit\n" {
		t.Errorf("the file of the kit sandbox on the target: %q", got)
	}
	dst.wantKitRules(t, name, api.PolicyRuleKitPhaseRuntime)
	dst.wantKitCheck(t, "allow", api.PolicyRuleKitPhaseRuntime, "https://example.com/", "--sandbox", name)
}
