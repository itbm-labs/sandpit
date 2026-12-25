package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/editor"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// fakeEditorRunner records the editor programs that the CLI runs.
type fakeEditorRunner struct {
	mu      sync.Mutex
	started [][]string
	listed  [][]string
	// exts is the output of --list-extensions.
	exts string
	// listErr is the error of --list-extensions.
	listErr error
}

func (r *fakeEditorRunner) Start(_ context.Context, name string, args ...string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started = append(r.started, append([]string{name}, args...))
	return nil
}

func (r *fakeEditorRunner) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listed = append(r.listed, append([]string{name}, args...))
	if r.listErr != nil {
		return nil, r.listErr
	}
	return []byte(r.exts), nil
}

func (r *fakeEditorRunner) starts() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.started)
}

// editorEnv is a harness for sandpit editor: fake editor programs in a bin
// folder, the path of the sandpit program, and a client that uses the fake
// daemon for the local daemon.
type editorEnv struct {
	*harness
	runner *fakeEditorRunner
	// code, cursor and zed are the paths of the fake editor programs; "" for
	// none.
	code, cursor, zed string
	// other are the paths of more fake editor programs, by their names.
	other      map[string]string
	cli        string
	files      editor.Files
	userConfig string
	// proxyIn and proxyOut replace stdin and stdout when they are not nil.
	proxyIn  io.Reader
	proxyOut io.Writer
}

func newEditorEnv(t *testing.T) *editorEnv {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake editor programs are shell files")
	}
	h := newHarness(t)
	// The local daemon: no SANDPIT_HOST. NewClient in deps uses the fake.
	delete(h.env, "SANDPIT_HOST")
	bin := filepath.Join(h.wd, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	e := &editorEnv{
		harness:    h,
		runner:     &fakeEditorRunner{exts: "ms-python.python\nms-vscode-remote.remote-ssh@0.120.0\n"},
		code:       fakeProgram(t, bin, "code"),
		cli:        filepath.Join(bin, "sandpit"),
		files:      editor.DefaultFiles(h.paths),
		userConfig: filepath.Join(h.wd, ".ssh", "config"),
	}
	// The policy allows the hosts of the editor servers, so that open
	// shows no warning.
	h.srv.CheckResult = &api.PolicyCheckResult{Decision: api.PolicyCheckResultDecisionAllow, RuleId: "r1"}
	return e
}

// addPath adds a folder or a file to the sandboxes of the fake daemon.
func (e *editorEnv) addPath(path string, typ byte) {
	e.t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	if err := errors.Join(w.WriteHeader(&tar.Header{Name: filepath.Base(path), Typeflag: typ, Mode: 0o755}), w.Close()); err != nil {
		e.t.Fatal(err)
	}
	e.srv.Lock()
	defer e.srv.Unlock()
	e.srv.Files["*:"+path] = b.Bytes()
}

// fakeProgram writes a program that does nothing, and returns its path.
func fakeProgram(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func (e *editorEnv) deps() Deps {
	d := e.harness.deps()
	d.Executable = func() (string, error) { return e.cli, nil }
	d.LookPath = func(name string) (string, error) {
		switch {
		case name == "code" && e.code != "":
			return e.code, nil
		case name == "cursor" && e.cursor != "":
			return e.cursor, nil
		case e.other[name] != "":
			return e.other[name], nil
		case name == "zed" && e.zed != "":
			return e.zed, nil
		}
		return "", exec.ErrNotFound
	}
	d.EditorRunner = e.runner
	d.NewClient = func(host string) (*client.Client, error) {
		if host == "" {
			host = e.srv.Host()
		}
		return client.New(host, client.WithPollInterval(2*time.Millisecond, 10*time.Millisecond))
	}
	if e.proxyIn != nil {
		d.Stdin = e.proxyIn
	}
	if e.proxyOut != nil {
		d.Stdout = e.proxyOut
	}
	return d
}

// run runs the CLI with the deps of the editor harness, and returns the
// exit code.
func (e *editorEnv) run(args ...string) int {
	e.t.Helper()
	for _, b := range []*lockedBuffer{e.stdout, e.stderr} {
		b.mu.Lock()
		b.buf.Reset()
		b.mu.Unlock()
	}
	a := newApp(e.deps())
	root := a.rootCmd()
	root.SetArgs(args)
	return a.report(root.Execute())
}

func (e *editorEnv) mustRun(want int, args ...string) {
	e.t.Helper()
	if got := e.run(args...); got != want {
		e.t.Fatalf("sandpit %s: exit %d, want %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), got, want, e.out(), e.errs())
	}
}

// read returns the content of a file, or "" when it does not exist.
func (e *editorEnv) read(path string) string {
	e.t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

// hostKey returns the host key of the fake daemon, in the authorized_keys
// form.
func (e *editorEnv) hostKey() string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(e.srv.SSHHostKey().PublicKey())))
}

func TestEditorOpen(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/home/agent/workspace")})

	e.mustRun(0, "editor", "open", "box", "--yes")
	want := [][]string{{e.code, "--folder-uri", "vscode-remote://ssh-remote+box.sandpit/home/agent/workspace"}}
	if got := e.runner.starts(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("started %q, want %q", got, want)
	}
	if !slices.EqualFunc(e.runner.listed, [][]string{{e.code, "--list-extensions"}}, slices.Equal) {
		t.Errorf("listed %q", e.runner.listed)
	}
	cfg := e.read(e.files.Config)
	for _, s := range []string{
		"\nHost box.sandpit\n",
		"\n  User agent\n",
		"\n  ProxyCommand \"" + e.cli + "\" --host \"local\" editor proxy box\n",
		"\n  HostKeyAlias box.sandpit\n",
		"\n  UserKnownHostsFile \"" + e.files.KnownHosts + "\"\n",
		"\n  StrictHostKeyChecking yes\n",
		"\n  ForwardAgent no\n",
	} {
		if !strings.Contains(cfg, s) {
			t.Errorf("the config has no %q:\n%s", s, cfg)
		}
	}
	if kh := e.read(e.files.KnownHosts); !strings.Contains(kh, "\nbox.sandpit "+e.hostKey()+"\n") {
		t.Errorf("known_hosts:\n%s", kh)
	}
	for _, p := range []string{e.files.Config, e.files.KnownHosts} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", p, fi, err)
		}
	}
	if fi, err := os.Stat(e.files.Dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("%s: %v, %v", e.files.Dir, fi, err)
	}
	wantUser := editor.IncludeComment + "\n" + editor.IncludeLine(e.files.Config) + "\n"
	if got := e.read(e.userConfig); got != wantUser {
		t.Errorf("~/.ssh/config = %q, want %q", got, wantUser)
	}
	if strings.Contains(e.errs(), "Warning") || !strings.Contains(e.errs(), "Opened box in VS Code. The SSH host is box.sandpit.") {
		t.Errorf("stderr: %s", e.errs())
	}

	// A second open asks no question: the Include line is there.
	e.addPath("/srv/data", tar.TypeDir)
	e.mustRun(0, "editor", "open", "box", "--path", "/srv/My App/../data", "--format", "json")
	var out map[string]string
	if err := json.Unmarshal([]byte(e.out()), &out); err != nil {
		t.Fatalf("%v: %s", err, e.out())
	}
	if out["uri"] != "vscode-remote://ssh-remote+box.sandpit/srv/data" || out["alias"] != "box.sandpit" || out["editor"] != "code" {
		t.Errorf("JSON: %v", out)
	}
	if got := e.read(e.userConfig); got != wantUser {
		t.Errorf("~/.ssh/config = %q, want %q", got, wantUser)
	}
}

func TestEditorOpenInclude(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/home/agent/workspace")})

	// No terminal: open stops before the editor starts.
	e.mustRun(125, "editor", "open", "box")
	line := editor.IncludeLine(e.files.Config)
	if !strings.Contains(e.errs(), "Hint: Run: sandpit editor setup --yes. Or add this line at the top of "+e.userConfig+": "+line) {
		t.Errorf("stderr: %s", e.errs())
	}
	if len(e.runner.starts()) != 0 || e.read(e.userConfig) != "" {
		t.Fatal("open went on with no answer")
	}
	// --no-input stops too, also with a terminal.
	e.term.isTerm = true
	e.mustRun(125, "editor", "open", "box", "--no-input")

	// No: the file does not change, and the editor starts.
	e.harness.stdin = strings.NewReader("n\n")
	e.mustRun(0, "editor", "open", "box")
	if !strings.Contains(e.errs(), editor.IncludeQuestion(e.userConfig, e.files.Config)+"[y/N] ") ||
		!strings.Contains(e.errs(), e.userConfig+" did not change") {
		t.Errorf("stderr: %s", e.errs())
	}
	if e.read(e.userConfig) != "" || len(e.runner.starts()) != 1 {
		t.Fatal("the answer no changed the file, or the editor did not start")
	}

	// Yes: the line goes at the top, and the old lines stay.
	old := "Host *\r\n  ServerAliveInterval 60\r\n"
	if err := os.MkdirAll(filepath.Dir(e.userConfig), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.userConfig, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	e.harness.stdin = strings.NewReader("y\n")
	e.mustRun(0, "editor", "open", "box")
	want := editor.IncludeComment + "\r\n" + line + "\r\n\r\n" + old
	if got := e.read(e.userConfig); got != want {
		t.Errorf("~/.ssh/config = %q, want %q", got, want)
	}
	if fi, err := os.Stat(e.userConfig); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("the mode of ~/.ssh/config changed: %v, %v", fi, err)
	}
	if !strings.Contains(e.errs(), "Added the Include line of sandpit editor to "+e.userConfig) {
		t.Errorf("stderr: %s", e.errs())
	}
}

func TestEditorOpenLinkedConfig(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
	real := filepath.Join(e.wd, "dotfiles-ssh-config")
	if err := os.WriteFile(real, []byte("Host *\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(e.userConfig), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, e.userConfig); err != nil {
		t.Fatal(err)
	}
	e.mustRun(0, "editor", "open", "box", "--yes")
	if !strings.Contains(e.errs(), "is a symbolic link, so sandpit editor did not change it") ||
		!strings.Contains(e.errs(), editor.IncludeLine(e.files.Config)) {
		t.Errorf("stderr: %s", e.errs())
	}
	if e.read(real) != "Host *\n" {
		t.Error("open changed the target of the link")
	}
}

func TestEditorOpenStartsSandbox(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped, Workdir: ptr("/w")})
	e.mustRun(0, "editor", "open", "box", "--yes")
	if !strings.Contains(e.errs(), "Starting sandbox box...") {
		t.Errorf("stderr: %s", e.errs())
	}
	e.srv.Lock()
	state := e.srv.Sandboxes[firstID(e.srv.Sandboxes)].State
	e.srv.Unlock()
	if state != api.SandboxStateRunning {
		t.Errorf("state %s", state)
	}
	if len(e.runner.starts()) != 1 {
		t.Error("the editor did not start")
	}
}

// firstID returns the one key of m.
func firstID(m map[string]*api.Sandbox) string {
	for k := range m {
		return k
	}
	return ""
}

func TestEditorOpenWarnings(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
	e.runner.exts = "ms-python.python\n"
	e.srv.CheckResult = &api.PolicyCheckResult{Decision: api.PolicyCheckResultDecisionAsk, RuleId: "preset:ask"}
	e.mustRun(0, "editor", "open", "box", "--yes")
	for _, s := range []string{
		"Warning: VS Code does not have the extension ms-vscode-remote.remote-ssh",
		"code --install-extension ms-vscode-remote.remote-ssh",
		"Warning: the network policy of sandbox box does not allow update.code.visualstudio.com and vscode.download.prss.microsoft.com on port 443",
		"\n  sandpit policy allow network update.code.visualstudio.com --sandbox box\n",
		"\n  sandpit policy allow network vscode.download.prss.microsoft.com --sandbox box\n",
		"Or set remote.SSH.localServerDownload to always in VS Code",
	} {
		if !strings.Contains(e.errs(), s) {
			t.Errorf("stderr has no %q:\n%s", s, e.errs())
		}
	}
	if len(e.runner.starts()) != 1 {
		t.Error("a warning stopped open")
	}

	// An error of --list-extensions gives no warning: the CLI does not
	// know.
	e.runner.listErr = errors.New("no display")
	e.srv.CheckResult.Decision = api.PolicyCheckResultDecisionAllow
	e.mustRun(0, "editor", "open", "box")
	if strings.Contains(e.errs(), "Warning") {
		t.Errorf("stderr: %s", e.errs())
	}
}

func TestEditorOpenCursor(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
	e.code = ""
	e.cursor = fakeProgram(t, filepath.Dir(e.cli), "cursor")
	e.runner.exts = "anysphere.remote-ssh\n"
	e.srv.CheckResult = nil
	e.srv.Rules = append(e.srv.Rules, api.PolicyRule{Id: "r1", Decision: api.RuleDecisionAllow, Hosts: []string{"downloads.cursor.com"}})

	// With no --editor, open finds Cursor.
	e.addPath("/srv/My App", tar.TypeDir)
	e.mustRun(0, "editor", "open", "box", "--yes", "--path", "/srv/My App")
	want := []string{e.cursor, "--folder-uri", "vscode-remote://ssh-remote+box.sandpit/srv/My%20App"}
	if got := e.runner.starts(); len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("started %q, want %q", got, want)
	}
	if strings.Contains(e.errs(), "extension") ||
		!strings.Contains(e.errs(), "does not allow cursor.blob.core.windows.net on port 443") ||
		strings.Contains(e.errs(), "localServerDownload") {
		t.Errorf("stderr: %s", e.errs())
	}

	// --editor code with no VS Code fails.
	e.mustRun(125, "editor", "open", "box", "--editor", "code")
	if !strings.Contains(e.errs(), "cannot find VS Code on this computer") {
		t.Errorf("stderr: %s", e.errs())
	}
	e.cursor = ""
	e.mustRun(125, "editor", "open", "box")
	if !strings.Contains(e.errs(), "Hint: Install one of the editors, for example VS Code, Cursor or Zed") {
		t.Errorf("stderr: %s", e.errs())
	}
	if len(e.runner.starts()) != 1 {
		t.Error("an editor started after an error")
	}
}

// TestEditorOpenPath checks the folder of --path in the sandbox before the
// editor starts.
func TestEditorOpenPath(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
	e.addPath("/w/docs", tar.TypeDir)
	e.addPath("/w/README.md", tar.TypeReg)
	for _, tc := range []struct{ path, want, hint string }{
		{"/w/dosc", "the folder /w/dosc does not exist in sandbox box", "sandpit exec box -- mkdir -p FOLDER"},
		{"/w/README.md", "/w/README.md in sandbox box is not a folder", "Give the folder of the file with --path."},
	} {
		e.mustRun(125, "editor", "open", "box", "--yes", "--path", tc.path)
		if !strings.Contains(e.errs(), tc.want) || !strings.Contains(e.errs(), tc.hint) {
			t.Errorf("--path %s: stderr %s", tc.path, e.errs())
		}
	}
	if len(e.runner.starts()) != 0 {
		t.Fatal("an editor started after an error")
	}
	e.mustRun(0, "editor", "open", "box", "--yes", "--path", "/w/docs")
	if got := e.runner.starts(); len(got) != 1 || got[0][2] != "vscode-remote://ssh-remote+box.sandpit/w/docs" {
		t.Errorf("started %q", got)
	}
}

// TestEditorOpenOtherEditors opens a sandbox in each editor that is not VS
// Code or Cursor, with a fake program.
func TestEditorOpenOtherEditors(t *testing.T) {
	for _, tc := range []struct{ name, title, program, exts, warn string }{
		{"code-insiders", "VS Code Insiders", "code-insiders", "ms-vscode-remote.remote-ssh\n", ""},
		{"codium", "VSCodium", "codium", "ms-vscode-remote.remote-ssh\n", "jeanp413.open-remote-ssh"},
		{"codium", "VSCodium", "codium", "jeanp413.open-remote-ssh\n", ""},
		{"windsurf", "Windsurf (Devin Desktop)", "devin-desktop", "", ""},
		{"windsurf", "Windsurf (Devin Desktop)", "windsurf", "", ""},
	} {
		t.Run(tc.program, func(t *testing.T) {
			e := newEditorEnv(t)
			e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
			e.runner.exts = tc.exts
			e.other = map[string]string{tc.program: fakeProgram(t, filepath.Dir(e.code), tc.program)}
			e.mustRun(0, "editor", "open", "box", "--yes", "--editor", tc.name)
			want := []string{e.other[tc.program], "--folder-uri", "vscode-remote://ssh-remote+box.sandpit/w"}
			if got := e.runner.starts(); len(got) != 1 || !slices.Equal(got[0], want) {
				t.Errorf("started %q, want %q", got, want)
			}
			if !strings.Contains(e.errs(), "Opened box in "+tc.title+".") {
				t.Errorf("stderr: %s", e.errs())
			}
			if warned := strings.Contains(e.errs(), "Warning"); warned != (tc.warn != "") || !strings.Contains(e.errs(), tc.warn) {
				t.Errorf("want a warning with %q, stderr: %s", tc.warn, e.errs())
			}
		})
	}
}

// Zed runs ssh itself: it gets an ssh:// URL, and it needs no extension. With
// no --editor, open uses Zed when no other editor is on this computer.
func TestEditorOpenZed(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
	e.code = ""
	e.zed = fakeProgram(t, filepath.Dir(e.cli), "zed")
	e.runner.exts = ""
	e.addPath("/srv/My App", tar.TypeDir)
	for _, args := range [][]string{nil, {"--editor", "zed"}} {
		e.mustRun(0, append([]string{"editor", "open", "box", "--yes", "--path", "/srv/My App"}, args...)...)
		want := []string{e.zed, "ssh://box.sandpit/srv/My%20App"}
		if got := e.runner.starts(); !slices.Equal(got[len(got)-1], want) {
			t.Fatalf("started %q, want %q", got, want)
		}
		if strings.Contains(e.errs(), "extension") {
			t.Errorf("stderr: %s", e.errs())
		}
	}
}

// proxyMain is the sandpit program of TestEditorNewSandboxSSH.
func proxyMain(args []string) int {
	dir := os.Getenv("SANDPIT_TEST_DIR")
	return Run(Deps{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Getenv:     func(string) string { return "" },
		Getwd:      os.Getwd,
		NewClient:  func(string) (*client.Client, error) { return client.New(os.Getenv("SANDPIT_TEST_DAEMON")) },
		Terminal:   &fakeTerm{},
		Notify:     func(chan<- os.Signal, ...os.Signal) {},
		StopNotify: func(chan<- os.Signal) {},
		Executable: func() (string, error) { return os.Getenv("SANDPIT_TEST_CLI"), nil },
		Paths: func() (paths.Paths, error) {
			return paths.Paths{ConfigDir: filepath.Join(dir, "config"), DataDir: filepath.Join(dir, "data"), StateDir: filepath.Join(dir, "state"), RuntimeDir: filepath.Join(dir, "run")}, nil
		},
	}, args)
}

// After one setup, the ssh program connects to a sandbox that the user made
// later, and to a new sandbox with the name of an old one.
func TestEditorNewSandboxSSH(t *testing.T) {
	prog, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no ssh program")
	}
	if _, err := user.LookupId(strconv.Itoa(os.Getuid())); err != nil {
		t.Skip("the ssh program needs an account for the user ID: ", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e := newEditorEnv(t)
	script := fmt.Sprintf("#!/bin/sh\nexec env %s=proxy SANDPIT_TEST_DAEMON='%s' SANDPIT_TEST_DIR='%s' SANDPIT_TEST_CLI='%s' '%s' \"$@\"\n", fakeDaemonEnv, e.srv.Host(), e.wd, e.cli, self)
	if err := os.WriteFile(e.cli, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	e.mustRun(0, "editor", "setup", "--yes")
	connect := func(host string) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, prog, "-F", e.files.Config, host, "whoami").CombinedOutput()
		return string(out), err
	}

	e.srv.AddSandbox(api.Sandbox{Name: "new-box", Agent: "claude"})
	e.srv.AddSandbox(api.Sandbox{Name: "Box", Agent: "claude"})
	e.srv.SetSSHHandler(sshServer(t, e.srv.SSHHostKey()))
	for alias, name := range map[string]string{"new-box": "new-box", "Box": "Box"} {
		host, err := editor.Alias("", alias)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := connect(host); err != nil || out != "agent@"+name+": whoami\n" {
			t.Fatalf("ssh %s: %v\n%s", host, err, out)
		}
	}

	// The new key of the daemon replaces the old one.
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	e.srv.SetSSHHandler(sshServer(t, key))
	if out, err := connect("new-box.sandpit"); err == nil {
		t.Fatalf("ssh took a key that the daemon does not have:\n%s", out)
	}
	e.srv.SetSSHHostKey(key)
	if out, err := connect("new-box.sandpit"); err != nil || out != "agent@new-box: whoami\n" {
		t.Fatalf("ssh to the new sandbox: %v\n%s", err, out)
	}

	if out, err := connect("other.sandpit"); err == nil || !strings.Contains(out, "no sandbox has the SSH host name other.sandpit") {
		t.Errorf("ssh to no sandbox: %v\n%s", err, out)
	}
	// A host name is never a part of a shell command.
	for _, host := range []string{"$(touch hit).sandpit", "`touch hit`.sandpit", "a;touch hit;.sandpit", "a'$(touch hit)'.sandpit"} {
		if _, err := connect(host); err == nil {
			t.Errorf("ssh to %q worked", host)
		}
	}
	if _, err := os.Stat("hit"); err == nil {
		_ = os.Remove("hit")
		t.Error("a host name ran a command")
	}
}

func TestEditorOpenErrors(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	e.srv.AddSandbox(api.Sandbox{Name: "box-mcp", Agent: "mcp", Helper: &api.SandboxHelper{Kind: "mcp", Parent: "box", Server: "user/x"}})
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"editor", "open", "box", "--editor", "vim"}, 125, `unknown editor "vim": use code, cursor, code-insiders, codium, windsurf or zed`},
		{[]string{"editor", "open", "box", "--path", "work"}, 125, `--path "work" is not an absolute folder`},
		{[]string{"editor", "open", "box", "--yes"}, 125, "sandbox box has no working folder"},
		{[]string{"editor", "open", "box-mcp", "--yes"}, 125, "box-mcp is a helper sandbox"},
		{[]string{"editor", "open", "nope", "--yes"}, 125, "nope"},
		{[]string{"editor", "open"}, 125, "one sandbox NAME"},
	} {
		e.mustRun(tc.code, tc.args...)
		if !strings.Contains(e.errs(), tc.want) {
			t.Errorf("sandpit %s: stderr %s", strings.Join(tc.args, " "), e.errs())
		}
	}
	if len(e.runner.starts()) != 0 {
		t.Error("an editor started after an error")
	}
}

func TestEditorRemoteHost(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
	host := e.srv.Host()
	e.mustRun(0, "--host", host, "editor", "open", "box", "--yes")
	alias, err := editor.Alias(host, "box")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(alias, "box.unix-") || !strings.HasSuffix(alias, ".sandpit") {
		t.Fatalf("alias %s", alias)
	}
	if got := e.runner.starts(); len(got) != 1 || got[0][2] != "vscode-remote://ssh-remote+"+alias+"/w" {
		t.Fatalf("started %q", got)
	}
	if cfg := e.read(e.files.Config); !strings.Contains(cfg, "ProxyCommand \""+e.cli+"\" --host \""+host+"\" editor proxy box\n") {
		t.Errorf("config:\n%s", cfg)
	}
}

func TestEditorSetup(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
	e.srv.AddSandbox(api.Sandbox{Name: "Big", Agent: "codex", State: api.SandboxStateStopped})
	e.srv.AddSandbox(api.Sandbox{Name: "box-mcp", Agent: "mcp", Helper: &api.SandboxHelper{Kind: "mcp", Parent: "box", Server: "user/x"}})
	// An entry of another daemon stays; an entry of this daemon for a
	// sandbox that does not exist goes.
	other, err := editor.NewEntry("prod", "api", "root", e.hostKey(), e.cli)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := editor.NewEntry("", "gone", "agent", e.hostKey(), e.cli)
	if err != nil {
		t.Fatal(err)
	}
	if err := editor.WriteEntries(e.files, []editor.Entry{other, gone}); err != nil {
		t.Fatal(err)
	}

	e.mustRun(0, "editor", "setup", "--yes")
	bigAlias, err := editor.Alias("", "Big")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"ALIAS", "box.sandpit", bigAlias} {
		if !strings.Contains(e.out(), s) {
			t.Errorf("stdout has no %q:\n%s", s, e.out())
		}
	}
	if strings.Contains(e.out(), "box-mcp") {
		t.Errorf("setup wrote an entry for a helper sandbox:\n%s", e.out())
	}
	got, err := editor.ReadEntries(e.files)
	if err != nil {
		t.Fatal(err)
	}
	var aliases []string
	for _, x := range got {
		aliases = append(aliases, x.Alias)
	}
	slices.Sort(aliases)
	if want := []string{other.Alias, bigAlias, "box.sandpit"}; !slices.Equal(aliases, sortedCopy(want)) {
		t.Errorf("aliases %q, want %q", aliases, sortedCopy(want))
	}
	if !strings.HasPrefix(e.read(e.userConfig), editor.IncludeComment+"\n") {
		t.Errorf("~/.ssh/config: %q", e.read(e.userConfig))
	}
	if !strings.Contains(e.errs(), "Wrote 2 SSH entries to "+e.files.Config) {
		t.Errorf("stderr: %s", e.errs())
	}

	// JSON and --quiet.
	e.mustRun(0, "editor", "setup", "--format", "json")
	var list []editorEntryJSON
	if err := json.Unmarshal([]byte(e.out()), &list); err != nil || len(list) != 2 {
		t.Fatalf("%v: %s", err, e.out())
	}
	if list[0].HostKey != e.hostKey() || list[0].User != "agent" {
		t.Errorf("JSON %+v", list[0])
	}
	e.mustRun(0, "editor", "setup", "-q")
	if lines := strings.Fields(e.out()); !slices.Equal(sortedCopy(lines), sortedCopy([]string{"box.sandpit", bigAlias})) {
		t.Errorf("-q: %q", e.out())
	}

	// With no terminal and no Include line, setup writes the entries and
	// stops with the command to run.
	if err := os.Remove(e.userConfig); err != nil {
		t.Fatal(err)
	}
	e.mustRun(125, "editor", "setup")
	if !strings.Contains(e.errs(), "Hint: Run: sandpit editor setup --yes.") {
		t.Errorf("stderr: %s", e.errs())
	}
}

func sortedCopy(s []string) []string {
	c := slices.Clone(s)
	slices.Sort(c)
	return c
}

func TestEditorAliasClash(t *testing.T) {
	e := newEditorEnv(t)
	// "Big" has the alias big-HASH.sandpit, and a sandbox can have the
	// name big-HASH.
	alias, err := editor.Alias("", "Big")
	if err != nil {
		t.Fatal(err)
	}
	e.srv.AddSandbox(api.Sandbox{Name: "Big", Agent: "claude", Workdir: ptr("/w")})
	e.srv.AddSandbox(api.Sandbox{Name: strings.TrimSuffix(alias, editor.Suffix), Agent: "claude", Workdir: ptr("/w")})
	e.srv.AddSandbox(api.Sandbox{Name: "two", Agent: "claude", Workdir: ptr("/w")})

	// Setup writes the entries of one of the two, and of two.
	e.mustRun(0, "editor", "setup", "--yes")
	if !strings.Contains(e.errs(), "Warning: no SSH entry for sandbox ") || !strings.Contains(e.errs(), "the SSH alias "+alias+" is in use for the sandbox ") {
		t.Errorf("stderr: %s", e.errs())
	}
	entries, err := editor.ReadEntries(e.files)
	if err != nil || len(entries) != 2 {
		t.Fatalf("%v %v", entries, err)
	}
	var owner, loser string
	for _, x := range entries {
		if x.Alias == alias {
			owner = x.Sandbox
		}
	}
	if owner == "Big" {
		loser = strings.TrimSuffix(alias, editor.Suffix)
	} else {
		loser = "Big"
	}

	// Open of the other sandbox fails, and the entry stays.
	e.mustRun(125, "editor", "open", loser, "--yes")
	if !strings.Contains(e.errs(), "Hint: sandpit editor setup removes the entries") {
		t.Errorf("stderr: %s", e.errs())
	}
	if len(e.runner.starts()) != 0 {
		t.Error("the editor started")
	}
	after, err := editor.ReadEntries(e.files)
	if err != nil || !slices.Equal(after, entries) {
		t.Errorf("the entries changed: %v %v", after, err)
	}
}

func TestEditorConfig(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
	e.srv.AddSandbox(api.Sandbox{Name: "two", Agent: "claude", Workdir: ptr("/w")})
	e.mustRun(0, "editor", "config", "box")
	if !strings.HasPrefix(e.out(), "Host box.sandpit\n  User agent\n  ProxyCommand ") || strings.Contains(e.out(), "two.sandpit") {
		t.Errorf("stdout:\n%s", e.out())
	}
	// Config writes the entries and the host keys that the blocks use, and
	// does not change ~/.ssh/config.
	if !strings.Contains(e.read(e.files.KnownHosts), "box.sandpit "+e.hostKey()) {
		t.Error("config did not write the host key")
	}
	if e.read(e.userConfig) != "" {
		t.Error("config changed ~/.ssh/config")
	}
	e.mustRun(0, "editor", "config", "-q")
	if got := strings.Fields(e.out()); !slices.Equal(got, []string{"box.sandpit", "two.sandpit"}) {
		t.Errorf("-q: %q", got)
	}
	e.mustRun(125, "editor", "config", "nope")
	if !strings.Contains(e.errs(), "nope") {
		t.Errorf("stderr: %s", e.errs())
	}
}

func TestEditorRemove(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
	if err := os.MkdirAll(filepath.Dir(e.userConfig), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.userConfig, []byte("Host work\n  User me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.mustRun(0, "editor", "setup", "--yes")

	// No terminal: remove asks, so it stops.
	e.mustRun(125, "editor", "remove")
	if !strings.Contains(e.errs(), "Hint: Run: sandpit editor remove --yes") || e.read(e.files.Config) == "" {
		t.Errorf("stderr: %s", e.errs())
	}
	// The answer no stops.
	e.term.isTerm = true
	e.harness.stdin = strings.NewReader("n\n")
	e.mustRun(1, "editor", "remove")
	if e.read(e.files.Config) == "" || !strings.Contains(e.read(e.userConfig), "Include") {
		t.Fatal("remove went on after no")
	}

	// remove does not need the daemon.
	e.env["SANDPIT_HOST"] = "unix://" + filepath.Join(e.wd, "no-daemon.sock")
	e.harness.stdin = strings.NewReader("y\n")
	e.mustRun(0, "editor", "remove")
	if got := e.read(e.userConfig); got != "Host work\n  User me\n" {
		t.Errorf("~/.ssh/config = %q", got)
	}
	if _, err := os.Stat(e.files.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder stays: %v", err)
	}
	// A second remove has nothing to do.
	e.mustRun(0, "editor", "remove")
}

func TestEditorRemoveLinkedConfig(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
	real := filepath.Join(e.wd, "dotfiles-ssh-config")
	data := editor.IncludeLine(e.files.Config) + "\n"
	if err := os.WriteFile(real, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(e.userConfig), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, e.userConfig); err != nil {
		t.Fatal(err)
	}
	e.mustRun(0, "editor", "setup", "--yes")
	e.mustRun(0, "editor", "remove", "--yes")
	if !strings.Contains(e.errs(), "is a symbolic link, so sandpit editor did not change it. Remove this line") {
		t.Errorf("stderr: %s", e.errs())
	}
	if e.read(real) != data {
		t.Error("remove changed the target of the link")
	}
	if _, err := os.Stat(e.files.Config); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the config stays: %v", err)
	}
}

// proxy runs "sandpit editor proxy" with args on one end of a pipe, and
// returns the other end and a channel with the exit code.
func (e *editorEnv) proxy(args ...string) (net.Conn, <-chan int) {
	e.t.Helper()
	local, remote := net.Pipe()
	e.proxyIn, e.proxyOut = remote, remote
	a := newApp(e.deps())
	e.proxyIn, e.proxyOut = nil, nil
	root := a.rootCmd()
	root.SetArgs(append([]string{"--host", "local", "editor", "proxy"}, args...))
	code := make(chan int, 1)
	go func() {
		code <- a.report(root.Execute())
		_ = remote.Close()
	}()
	e.t.Cleanup(func() { _ = local.Close() })
	return local, code
}

func waitCode(t *testing.T, code <-chan int) int {
	t.Helper()
	select {
	case c := <-code:
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("the proxy did not end")
		return 0
	}
}

func TestEditorProxySSH(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/w")})
	e.srv.SetSSHHandler(sshServer(t, e.srv.SSHHostKey()))
	e.mustRun(0, "editor", "setup", "--yes")
	entries, err := editor.ReadEntries(e.files)
	if err != nil || len(entries) != 1 {
		t.Fatalf("%v %v", entries, err)
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(entries[0].HostKey))
	if err != nil {
		t.Fatal(err)
	}

	conn, code := e.proxy("box")
	cc, chans, reqs, err := ssh.NewClientConn(conn, entries[0].Alias, &ssh.ClientConfig{
		User:            entries[0].User,
		HostKeyCallback: ssh.FixedHostKey(key),
		Timeout:         10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	c := ssh.NewClient(cc, chans, reqs)
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Output("whoami")
	if err != nil || string(out) != "agent@box: whoami\n" {
		t.Fatalf("output %q, %v", out, err)
	}
	_ = c.Close()
	if got := waitCode(t, code); got != 0 {
		t.Fatalf("exit %d: %s", got, e.errs())
	}
	if got := e.srv.SSHDials(); !slices.Equal(got, []string{"box"}) {
		t.Errorf("dials %q", got)
	}
	if strings.Contains(e.errs(), "Error") {
		t.Errorf("stderr: %s", e.errs())
	}
}

// sshServer returns an SSH handler for the fake daemon. It accepts the
// none authentication, and answers an exec request with the user, the
// sandbox and the command.
func sshServer(t *testing.T, key ssh.Signer) func(string, net.Conn) {
	return func(sandbox string, c net.Conn) {
		cfg := &ssh.ServerConfig{NoClientAuth: true}
		cfg.AddHostKey(key)
		sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
		if err != nil {
			t.Logf("SSH server: %v", err)
			return
		}
		defer sc.Close()
		go ssh.DiscardRequests(reqs)
		for nc := range chans {
			if nc.ChannelType() != "session" {
				_ = nc.Reject(ssh.UnknownChannelType, "no")
				continue
			}
			ch, creqs, err := nc.Accept()
			if err != nil {
				return
			}
			go func() {
				defer ch.Close()
				for r := range creqs {
					if r.Type != "exec" {
						_ = r.Reply(false, nil)
						continue
					}
					var p struct{ Command string }
					_ = ssh.Unmarshal(r.Payload, &p)
					_ = r.Reply(true, nil)
					_, _ = io.WriteString(ch, sc.User()+"@"+sandbox+": "+p.Command+"\n")
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					return
				}
			}()
		}
	}
}

func TestEditorProxyStart(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped})

	// --no-start fails for a stopped sandbox.
	conn, code := e.proxy("box", "--no-start")
	if got := waitCode(t, code); got != 255 {
		t.Fatalf("exit %d", got)
	}
	_ = conn.Close()
	if !strings.Contains(e.errs(), "Error: sandbox box is not running") || !strings.Contains(e.errs(), "Hint: Start it with: sandpit --host local start box") {
		t.Errorf("stderr: %s", e.errs())
	}
	if len(e.srv.SSHDials()) != 0 {
		t.Fatal("the proxy connected")
	}

	// With no --no-start, the proxy starts the sandbox. The default handler
	// of the fake sends the bytes back.
	conn, code = e.proxy("box")
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("read %q, %v", buf, err)
	}
	_ = conn.Close()
	if got := waitCode(t, code); got != 0 {
		t.Fatalf("exit %d: %s", got, e.errs())
	}
	if !strings.Contains(e.errs(), "Starting sandbox box...") {
		t.Errorf("stderr: %s", e.errs())
	}
}

func TestEditorProxyErrors(t *testing.T) {
	e := newEditorEnv(t)
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})

	conn, code := e.proxy("nope")
	if got := waitCode(t, code); got != 255 {
		t.Fatalf("exit %d", got)
	}
	_ = conn.Close()

	e.srv.SetFailSSH(&api.Error{Code: "unavailable", Message: "the guest agent of sandbox box is too old for SSH"})
	conn, code = e.proxy("box")
	if got := waitCode(t, code); got != 255 {
		t.Fatalf("exit %d", got)
	}
	_ = conn.Close()
	if !strings.Contains(e.errs(), "too old for SSH") {
		t.Errorf("stderr: %s", e.errs())
	}
	e.srv.SetFailSSH(nil)

	// The server closes the connection: the proxy ends with 0.
	e.srv.SetSSHHandler(func(_ string, c net.Conn) { _, _ = io.WriteString(c, "bye") })
	conn, code = e.proxy("box")
	b, _ := io.ReadAll(conn)
	if string(b) != "bye" {
		t.Errorf("read %q", b)
	}
	if got := waitCode(t, code); got != 0 {
		t.Fatalf("exit %d: %s", got, e.errs())
	}
}

// errConn is a net.Conn whose reads fail.
type errConn struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func (c *errConn) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
func (c *errConn) Write(p []byte) (int, error) {
	<-c.closed
	return 0, net.ErrClosed
}

func (c *errConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func TestProxyCopy(t *testing.T) {
	// An error of the connection is an error.
	pr, pw := io.Pipe()
	defer pw.Close()
	err := proxyCopy(&errConn{closed: make(chan struct{})}, pr, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("err %v", err)
	}

	// The end of stdin is a normal end.
	a, b := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, b) }()
	var out bytes.Buffer
	if err := proxyCopy(a, strings.NewReader("data"), &out); err != nil {
		t.Errorf("err %v", err)
	}
	_ = b.Close()
}
