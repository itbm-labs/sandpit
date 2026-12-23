package services

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/opener"
	"github.com/itbm-labs/sandpit/internal/editor"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeFile is the information of a fake executable file.
type fakeFile struct{ fs.FileInfo }

func (fakeFile) Mode() fs.FileMode { return 0o755 }
func (fakeFile) IsDir() bool       { return false }

// fakeCLIPath is the path of the sandpit program in the SSH tests.
var fakeCLIPath = fakeProgram("sandpit")

// sshEnv is an env for "Open in an editor" over SSH: the editors code and
// zed are files in the folder of fakeProgram, the sandpit program is fakeCLIPath, and the
// home folder is a new temporary folder.
func sshEnv(t *testing.T, mod ...func(*Deps)) (*env, string) {
	t.Helper()
	home := t.TempDir()
	base := func(d *Deps) {
		d.Opener.Stat = func(p string) (fs.FileInfo, error) {
			if p == fakeProgram("code") || p == fakeProgram("zed") {
				return fakeFile{}, nil
			}
			return os.Stat(p)
		}
		d.Opener.Getenv = func(k string) string {
			if k == "HOME" || k == "USERPROFILE" {
				return home
			}
			return ""
		}
		d.Locate = func(name string) (string, error) {
			if name == "sandpit" {
				return fakeCLIPath, nil
			}
			return "", errors.New("not found")
		}
	}
	e := newEnv(t, append([]func(*Deps){base}, mod...)...)
	return e, home
}

// hostKey returns the host key that the fake daemon gives for a sandbox.
func (e *env) hostKey(t *testing.T, id string) string {
	t.Helper()
	ep, err := e.set.Sandbox.d.Client.SandboxSSH(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return ep.HostKey
}

func TestOpenEditorSSH(t *testing.T) {
	e, home := sshEnv(t)
	e.dialogs.answer = true
	e.srv.AddSandbox(api.Sandbox{Id: "sb1", Name: "claude-my-app", Agent: "claude-code", Workdir: ptr("/home/agent/my project")})
	ctx := context.Background()

	res, err := e.set.Sandbox.OpenEditor(ctx, "sb1")
	if err != nil {
		t.Fatal(err)
	}
	if !res.SSH || res.Editor != "VS Code" || res.Alias != "claude-my-app.sandpit" {
		t.Fatalf("OpenEditor = %+v", res)
	}
	uri := "vscode-remote://ssh-remote+claude-my-app.sandpit/home/agent/my%20project"
	want := [][]string{{fakeProgram("code"), "--folder-uri", uri}}
	if got := e.runner.all(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("runs = %q, want %q", got, want)
	}

	// The SSH files of package editor have the entry of the sandbox.
	files := editor.DefaultFiles(e.paths)
	entries, err := editor.ReadEntries(files)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ReadEntries = %+v, %v", entries, err)
	}
	if en := entries[0]; en.Alias != "claude-my-app.sandpit" || en.Sandbox != "claude-my-app" || en.Host != "" || en.User != "agent" || en.CLI != fakeCLIPath {
		t.Fatalf("entry = %+v", en)
	}
	key := e.hostKey(t, "sb1")
	known, err := os.ReadFile(files.KnownHosts)
	if err != nil || !strings.Contains(string(known), strings.Fields(key)[1]) {
		t.Fatalf("known_hosts = %q, %v", known, err)
	}

	// The app asked in a native dialog, then added the Include line.
	userCfg := filepath.Join(home, ".ssh", "config")
	path, _ := files.IncludePath()
	line := editor.IncludeLine(path)
	if e.dialogs.confirms() != 1 || e.dialogs.titles[0] != "Change the SSH configuration" || !strings.Contains(e.dialogs.messages[0], line) {
		t.Fatalf("dialogs = %q, %q", e.dialogs.titles, e.dialogs.messages)
	}
	data, err := os.ReadFile(userCfg)
	if err != nil || !strings.Contains(string(data), line) {
		t.Fatalf("~/.ssh/config = %q, %v", data, err)
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "added the Include line") {
		t.Fatalf("notes = %q", res.Notes)
	}
	// The policy of the fake allows no host, so a note tells how to allow
	// the hosts of the VS Code server.
	if !slices.ContainsFunc(res.Notes, func(n string) bool {
		return strings.Contains(n, "update.code.visualstudio.com") && strings.Contains(n, "sandpit policy allow network update.code.visualstudio.com --sandbox claude-my-app")
	}) {
		t.Fatalf("notes = %q, want a note about the server hosts", res.Notes)
	}
	for _, n := range res.Notes {
		if strings.Contains(n, strings.Fields(key)[1]) {
			t.Fatalf("a note has the host key: %q", n)
		}
	}

	// The second time, the line is there: no question.
	if _, err := e.set.Sandbox.OpenEditor(ctx, "sb1"); err != nil {
		t.Fatal(err)
	}
	if e.dialogs.confirms() != 1 {
		t.Fatalf("the app asked again: %q", e.dialogs.messages)
	}
	if n := len(e.runner.all()); n != 2 {
		t.Fatalf("runs = %q", e.runner.all())
	}

	// OpenInEditor does the same, without the notes.
	if err := e.set.Sandbox.OpenInEditor(ctx, "sb1"); err != nil {
		t.Fatal(err)
	}
	if n := len(e.runner.all()); n != 3 {
		t.Fatalf("runs = %q", e.runner.all())
	}
}

func TestOpenEditorSSHDeclined(t *testing.T) {
	e, home := sshEnv(t)
	e.dialogs.answer = false
	e.srv.AddSandbox(api.Sandbox{Id: "sb1", Name: "box", Agent: "claude-code", Workdir: ptr("/home/agent/workspace")})
	res, err := e.set.Sandbox.OpenEditor(context.Background(), "sb1")
	if err != nil {
		t.Fatal(err)
	}
	// The editor opens, and a note gives the line to add.
	if len(e.runner.all()) != 1 || !res.SSH {
		t.Fatalf("runs = %q, result = %+v", e.runner.all(), res)
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "did not change") || !strings.Contains(res.Notes[0], `Include "`) {
		t.Fatalf("notes = %q", res.Notes)
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh", "config")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("~/.ssh/config exists after a no: %v", err)
	}
}

func TestOpenEditorSSHLinkedConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need a privilege on Windows")
	}
	e, home := sshEnv(t)
	e.srv.AddSandbox(api.Sandbox{Id: "sb1", Name: "box", Agent: "claude-code", Workdir: ptr("/home/agent/workspace")})
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "dotfiles-config")
	if err := os.WriteFile(target, []byte("Host *\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(home, ".ssh", "config")); err != nil {
		t.Fatal(err)
	}
	res, err := e.set.Sandbox.OpenEditor(context.Background(), "sb1")
	if err != nil {
		t.Fatal(err)
	}
	if e.dialogs.confirms() != 0 {
		t.Fatalf("the app asked about a linked file: %q", e.dialogs.messages)
	}
	if len(res.Notes) == 0 || !strings.Contains(res.Notes[0], "symbolic link") {
		t.Fatalf("notes = %q", res.Notes)
	}
	if data, _ := os.ReadFile(target); string(data) != "Host *\n" {
		t.Fatalf("the linked file changed: %q", data)
	}
}

func TestOpenEditorSSHStartsSandbox(t *testing.T) {
	e, _ := sshEnv(t)
	e.dialogs.answer = true
	e.srv.AddSandbox(api.Sandbox{Id: "sb1", Name: "box", Agent: "claude-code", State: api.SandboxStateStopped, Workdir: ptr("/home/agent/workspace")})
	if _, err := e.set.Sandbox.OpenEditor(context.Background(), "sb1"); err != nil {
		t.Fatal(err)
	}
	sb, err := e.set.Sandbox.Get(context.Background(), "sb1")
	if err != nil || sb.State != api.SandboxStateRunning {
		t.Fatalf("Get = %+v, %v, want a running sandbox", sb, err)
	}
	if len(e.runner.all()) != 1 {
		t.Fatalf("runs = %q", e.runner.all())
	}
}

func TestOpenEditorSSHRefusals(t *testing.T) {
	ctx := context.Background()
	t.Run("helper sandbox", func(t *testing.T) {
		e, _ := sshEnv(t)
		e.srv.AddSandbox(api.Sandbox{Id: "h1", Name: "mcp-helper", Agent: "shell", Workdir: ptr("/w"),
			Helper: &api.SandboxHelper{Kind: "mcp", Parent: "box", Server: "user/files"}})
		if _, err := e.set.Sandbox.OpenEditor(ctx, "h1"); errCode(err) != CodeInvalid || !strings.Contains(err.Error(), "helper sandbox") {
			t.Fatalf("OpenEditor = %v, want invalid_argument", err)
		}
		if len(e.runner.all()) != 0 {
			t.Fatalf("runs = %q", e.runner.all())
		}
	})
	t.Run("sandbox changes its state", func(t *testing.T) {
		e, _ := sshEnv(t)
		e.dialogs.answer = true
		e.srv.AddSandbox(api.Sandbox{Id: "sb1", Name: "box", Agent: "claude-code", State: api.SandboxStateStopping, Workdir: ptr("/w")})
		if _, err := e.set.Sandbox.OpenEditor(ctx, "sb1"); errCode(err) != CodeConflict {
			t.Fatalf("OpenEditor = %v, want conflict", err)
		}
		if len(e.runner.all()) != 0 || e.dialogs.confirms() != 0 {
			t.Fatalf("runs = %q, dialogs = %q", e.runner.all(), e.dialogs.messages)
		}
		if _, err := os.Stat(editor.DefaultFiles(e.paths).Config); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the SSH files changed: %v", err)
		}
	})
	t.Run("no sandpit program", func(t *testing.T) {
		e, _ := sshEnv(t, func(d *Deps) {
			d.Locate = func(string) (string, error) { return "", errors.New("not found") }
		})
		e.srv.AddSandbox(api.Sandbox{Id: "sb1", Name: "box", Agent: "claude-code", Workdir: ptr("/w")})
		if _, err := e.set.Sandbox.OpenEditor(ctx, "sb1"); errCode(err) != CodeUnavailable {
			t.Fatalf("OpenEditor = %v, want unavailable", err)
		}
	})
	t.Run("no dialogs", func(t *testing.T) {
		e, _ := sshEnv(t, func(d *Deps) { d.Dialogs = nil })
		e.srv.AddSandbox(api.Sandbox{Id: "sb1", Name: "box", Agent: "claude-code", Workdir: ptr("/w")})
		if _, err := e.set.Sandbox.OpenEditor(ctx, "sb1"); errCode(err) != CodeUnavailable {
			t.Fatalf("OpenEditor = %v, want unavailable", err)
		}
		if len(e.runner.all()) != 0 {
			t.Fatalf("runs = %q", e.runner.all())
		}
	})
	t.Run("named editor is missing", func(t *testing.T) {
		e, _ := sshEnv(t)
		e.writePrefs(t, "editor: cursor\n")
		e.srv.AddSandbox(api.Sandbox{Id: "sb1", Name: "box", Agent: "claude-code", Workdir: ptr("/w")})
		if _, err := e.set.Sandbox.OpenEditor(ctx, "sb1"); errCode(err) != CodeInvalid || AsError(err).Hint == "" {
			t.Fatalf("OpenEditor = %#v, want invalid_argument with a hint", err)
		}
	})
	t.Run("bad ID", func(t *testing.T) {
		e, _ := sshEnv(t)
		for _, id := range []string{"", "a\nb", strings.Repeat("x", 300)} {
			if _, err := e.set.Sandbox.OpenEditor(ctx, id); errCode(err) != CodeInvalid {
				t.Errorf("OpenEditor(%q) = %v, want invalid_argument", id, err)
			}
		}
	})
}

func TestOpenEditorHostFolder(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()

	// zed cannot use SSH: it opens the host folder.
	e, _ := sshEnv(t)
	e.writePrefs(t, "editor: zed\n")
	e.srv.AddSandbox(api.Sandbox{Id: "ws1", Name: "good", Agent: "claude-code", Workspace: ptr(ws), Workdir: ptr("/w")})
	res, err := e.set.Sandbox.OpenEditor(ctx, "ws1")
	if err != nil || res.SSH {
		t.Fatalf("OpenEditor = %+v, %v", res, err)
	}
	// With editor_remote off, code also opens the host folder.
	e.writePrefs(t, "editor: code\neditor_remote: false\n")
	if _, err := e.set.Sandbox.OpenEditor(ctx, "ws1"); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{fakeProgram("zed"), ws}, {fakeProgram("code"), ws}}
	if got := e.runner.all(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("runs = %q, want %q", got, want)
	}

	// A sandbox with no host folder: the hint names the way to SSH.
	e.srv.AddSandbox(api.Sandbox{Id: "ml1", Name: "mountless", Agent: "claude-code", Mode: api.Mountless, Workdir: ptr("/w")})
	_, err = e.set.Sandbox.OpenEditor(ctx, "ml1")
	if errCode(err) != CodeInvalid || !strings.Contains(AsError(err).Hint, "Open VS Code and Cursor in the sandbox") {
		t.Fatalf("OpenEditor(mountless) = %#v", err)
	}
	e.writePrefs(t, "editor: zed\n")
	_, err = e.set.Sandbox.OpenEditor(ctx, "ml1")
	if errCode(err) != CodeInvalid || !strings.Contains(AsError(err).Hint, "Only VS Code and Cursor") {
		t.Fatalf("OpenEditor(mountless, zed) = %#v", err)
	}
	if n := len(e.runner.all()); n != 2 {
		t.Fatalf("refused calls ran a program: %q", e.runner.all())
	}
}

// TestOpenEditorFakeCode opens a sandbox with a fake code program and the
// real runner. The program writes its arguments into a file, one for each
// line: the folder URI must arrive as one argument after --folder-uri.
func TestOpenEditorFakeCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake code program is a shell script")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "args")
	code := filepath.Join(dir, "code")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > " + out + ".tmp\nmv " + out + ".tmp " + out + "\n"
	if err := os.WriteFile(code, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	e, _ := sshEnv(t, func(d *Deps) {
		d.Opener.Runner = opener.ExecRunner{}
		d.Opener.Stat = nil
		d.Opener.LookPath = func(n string) (string, error) {
			if n == "code" {
				return code, nil
			}
			return "", errors.New("not found")
		}
	})
	e.dialogs.answer = true
	e.srv.AddSandbox(api.Sandbox{Id: "sb1", Name: "claude-my-app", Agent: "claude-code", Workdir: ptr("/home/agent/a b;$(touch pwned)")})
	if _, err := e.set.Sandbox.OpenEditor(context.Background(), "sb1"); err != nil {
		t.Fatal(err)
	}
	want := "--folder-uri\nvscode-remote://ssh-remote+claude-my-app.sandpit/home/agent/a%20b%3B$%28touch%20pwned%29\n"
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err := os.ReadFile(out)
		if err == nil {
			if string(b) != want {
				t.Fatalf("the fake code got %q, want %q", b, want)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fake code did not write its arguments: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
