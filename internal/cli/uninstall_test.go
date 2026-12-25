package cli

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/editor"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// putFile writes a file and its folders.
func putFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

const testIndex = `{"version":1,"backend":"file","entries":[
{"scope":"global","name":"anthropic","updated_at":"2026-01-02T03:04:05Z"},
{"scope":"system","name":"ca-key","updated_at":"2026-01-02T03:04:05Z"}]}`

// installed gives h the folders and the files of a Sandpit that was in use,
// with a service, and starts a fake daemon in it. In the folders of this
// test, only the runtime folder has another name than the default one.
func installed(t *testing.T, h *harness) *fakeService {
	t.Helper()
	noSocket(t, h)
	base := t.TempDir()
	run := filepath.Join(h.paths.RuntimeDir, "sandpit")
	h.paths = paths.Paths{
		ConfigDir:  filepath.Join(base, "config", "sandpit"),
		DataDir:    filepath.Join(base, "share", "sandpit"),
		StateDir:   filepath.Join(base, "state", "sandpit"),
		RuntimeDir: run,
	}
	sock := h.paths.Socket()
	h.env["SANDPIT_HOST"] = socketHost(sock)
	p := h.paths
	putFile(t, p.SettingsFile(), "{}\n")
	putFile(t, p.SecretsFile(), "{}\n")
	putFile(t, p.SecretsIndexFile(), testIndex)
	putFile(t, filepath.Join(p.HooksDir(), "start.sh"), "#!/bin/sh\n")
	putFile(t, filepath.Join(p.ConfigDir, "notes.txt"), "mine\n")
	putFile(t, filepath.Join(p.TemplatesDir(), "rootfs", "a", "file"), "x")
	putFile(t, filepath.Join(p.SandboxDataDir("aaaaaaaaaaaa"), "sandbox.json"), `{"version":1,"sandbox":{"id":"aaaaaaaaaaaa","name":"box"}}`)
	putFile(t, p.AuditLog(), "{}\n")
	for _, f := range p.LockFiles() {
		putFile(t, f, "")
	}
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	files := editor.DefaultFiles(p)
	line, err := files.IncludePath()
	if err != nil {
		t.Fatal(err)
	}
	h.env["USERPROFILE"] = h.env["HOME"]
	putFile(t, filepath.Join(h.env["HOME"], ".ssh", "config"), editor.IncludeLine(line)+"\n\nHost mine\n")

	f := &fakeService{t: t, kind: service.KindSystemd, installed: true, sock: sock}
	useService(t, f)
	h.probes = newFakeHost(t).probes(t)
	return f
}

// startInstalled starts the daemon of installed, with two sandboxes.
func startInstalled(t *testing.T, h *harness, f *fakeService) *clienttest.Server {
	t.Helper()
	if err := f.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	f.srv.AddSandbox(api.Sandbox{Name: "web", Agent: "claude", Mode: api.Review, State: api.SandboxStateRunning, Review: &api.ReviewInfo{Pending: 3}})
	f.srv.Lock()
	f.srv.Templates = []api.Template{{Id: "0fc1a1000000", Ref: mustOfficialRef(t, "claude-code", officialtemplates.DefaultBaseImage()), SizeBytes: 1 << 30, Agent: ptr("claude")}}
	f.srv.Unlock()
	f.srv.AddSandbox(api.Sandbox{Name: "api", Agent: "claude", Mode: api.Clone, State: api.SandboxStateStopped})
	f.srv.SetCheckpoints("api", api.Checkpoint{Id: "cp-00000001", Reason: api.CheckpointReasonManual})
	f.srv.AddSandbox(api.Sandbox{Name: "sandpit-build-0a0b0c", Agent: "shell", State: api.SandboxStateRunning, Builder: &api.SandboxBuilder{Cache: ptr("docker"), InUse: true}})
	return f.srv
}

func TestUninstall(t *testing.T) {
	for _, args := range [][]string{{"uninstall"}, {"reset", "--all"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			h := newHarness(t)
			f := installed(t, h)
			srv := startInstalled(t, h, f)
			ssh := filepath.Join(h.env["HOME"], ".ssh", "config")
			run := func(extra ...string) int { return h.run(append(slices.Clone(args), extra...)...) }

			// With no terminal, it names the command that asks no question.
			if code := run(); code != exitSandpit || !strings.Contains(h.errs(), "Run: sandpit "+strings.Join(args, " ")+" -f") {
				t.Errorf("exit %d, %q", code, h.errs())
			}
			h.term.isTerm = true
			h.stdin = strings.NewReader("n\n")
			if code := run(); code != exitFailed || !strings.Contains(h.errs(), "cancelled") {
				t.Errorf("answer no: exit %d, %q", code, h.errs())
			}
			for _, want := range []string{
				"  - 2 sandboxes with the disks: api, web\n",
				"Running now: web.",
				"3 changes of review mode that you did not apply are lost (web: 3).",
				"    1 checkpoint that you made is lost (api: 1).\n",
				"The commits of clone mode that you did not fetch are lost (api).",
				"  - 1 template\n",
				"  - the build cache\n",
				"  - 1 secret: global/anthropic\n",
				"the network policy",
				"  - the user service of the daemon",
				"  - the Include line of sandpit editor in " + ssh + "\n",
				"  - the folders of Sandpit (",
				"      " + h.paths.ConfigDir + "\n      " + h.paths.DataDir + "\n      " + h.paths.StateDir + "\n      " + h.paths.RuntimeDir + "\n",
				"The folders of your projects stay.",
				"Remove all of this? You cannot undo it. [y/N] ",
			} {
				if !strings.Contains(h.errs(), want) {
					t.Errorf("no %q in\n%s", want, h.errs())
				}
			}
			if len(srv.RequestsTo("DELETE", "/v1/sandboxes/web")) != 0 || len(f.calls) != 0 || !exists(h.paths.SettingsFile()) {
				t.Fatal("it removed something with no answer")
			}

			h.stdin = strings.NewReader("y\n")
			if code := run(); code != 0 {
				t.Fatalf("exit %d, %q", code, h.errs())
			}
			for _, name := range []string{"web", "api", "sandpit-build-0a0b0c"} {
				if len(srv.RequestsTo("DELETE", "/v1/sandboxes/"+name)) != 1 {
					t.Errorf("the daemon did not remove %s", name)
				}
			}
			if got := strings.Join(f.calls, ","); got != "stop,uninstall" {
				t.Errorf("service calls %q", got)
			}
			for _, d := range []string{h.paths.ConfigDir, h.paths.DataDir, h.paths.StateDir, h.paths.RuntimeDir} {
				if exists(d) || !exists(filepath.Dir(d)) {
					t.Errorf("%s stays, or its parent is gone", d)
				}
			}
			if b, err := os.ReadFile(ssh); err != nil || strings.Contains(string(b), "Include") || !strings.Contains(string(b), "Host mine") {
				t.Errorf("the SSH configuration: %q, %v", b, err)
			}
			if !strings.Contains(h.errs(), "The programs of Sandpit stay.") {
				t.Errorf("stderr = %q", h.errs())
			}

			f.installed = false
			h.mustRun(0, args...)
			if !strings.Contains(h.errs(), "There is nothing to remove.") {
				t.Errorf("second time: %q", h.errs())
			}
			for _, f := range h.paths.LockFiles() {
				if exists(f) {
					t.Errorf("the second time made %s", f)
				}
			}
		})
	}
}

func TestUninstallDryRun(t *testing.T) {
	h := newHarness(t)
	f := installed(t, h)
	h.mustRun(0, "uninstall", "--dry-run")
	if !strings.Contains(h.out(), "1 sandbox with the disks: box") || !strings.Contains(h.out(), h.paths.DataDir) {
		t.Errorf("stdout = %q", h.out())
	}
	if len(f.calls) != 0 || !exists(h.paths.SettingsFile()) || !exists(filepath.Join(h.paths.ConfigDir, "notes.txt")) {
		t.Errorf("the dry run changed something: calls %q", f.calls)
	}
}

// With a folder of the user, only the files of Sandpit go. The service can
// belong to another daemon.
func TestUninstallCustomFolders(t *testing.T) {
	h := newHarness(t)
	f := installed(t, h)
	srv := startInstalled(t, h, f)
	h.env["SANDPIT_CONFIG_DIR"] = h.paths.ConfigDir
	h.mustRun(0, "uninstall", "-f")
	if len(srv.RequestsTo("POST", "/v1/system/shutdown")) != 1 || len(f.calls) != 0 {
		t.Errorf("service calls %q; the command must stop the daemon with the API", f.calls)
	}
	entries, err := os.ReadDir(h.paths.ConfigDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "notes.txt" {
		t.Errorf("the config folder has %v, %v", entries, err)
	}
	if exists(h.paths.DataDir) {
		t.Error("the data folder stays")
	}
	for _, want := range []string{"does not remove the user service of the daemon, because", "The folder " + h.paths.ConfigDir + " stays", "notes.txt"} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("no %q in %q", want, h.errs())
		}
	}
}

// A data folder on another disk is often a link. The files and the link go.
func TestUninstallLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need rights on Windows")
	}
	h := newHarness(t)
	f := installed(t, h)
	startInstalled(t, h, f)
	disk := filepath.Join(t.TempDir(), "disk")
	if err := os.Rename(h.paths.DataDir, disk); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(disk, h.paths.DataDir); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "uninstall", "-f")
	if exists(disk) || exists(h.paths.DataDir) {
		t.Error("the files behind the link stay, or the link stays")
	}
}

// The daemon removes the sandboxes, so the command starts it.
func TestUninstallStartsDaemon(t *testing.T) {
	h := newHarness(t)
	f := installed(t, h)
	delete(h.env, envAutostart)
	h.mustRun(0, "uninstall", "-f")
	if got := strings.Join(f.calls, ","); got != "start,stop,uninstall" {
		t.Errorf("service calls %q", got)
	}
	if exists(h.paths.DataDir) {
		t.Error("the data folder stays")
	}

	// A daemon that does not start must not keep the user from the remove.
	h = newHarness(t)
	f = installed(t, h)
	delete(h.env, envAutostart)
	f.startErr = errors.New("broken settings")
	h.mustRun(0, "uninstall", "-f")
	if !strings.Contains(h.errs(), "the daemon did not start") || !strings.Contains(h.errs(), "broken settings") || exists(h.paths.DataDir) {
		t.Errorf("stderr = %q", h.errs())
	}
}

// Without the daemon, nobody can stop the sandboxes.
func TestUninstallLiveSandbox(t *testing.T) {
	h := newHarness(t)
	installed(t, h)
	dir := h.paths.SandboxRuntimeDir("aaaaaaaaaaaa")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(dir, vmmconf.SocketFile))
	if err != nil {
		t.Skip("no unix socket with this path: ", err)
	}
	defer l.Close()
	if code := h.run("uninstall", "-f"); code != exitSandpit || !strings.Contains(h.errs(), "aaaaaaaaaaaa") || !strings.Contains(h.errs(), "sandpit daemon start") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	if !exists(h.paths.SettingsFile()) || !exists(h.paths.SandboxDataDir("aaaaaaaaaaaa")) {
		t.Error("it removed files")
	}
}

// The helper of a sandbox can run in the runtime folder of an earlier version.
func TestUninstallLiveSandboxEarlier(t *testing.T) {
	h := newHarness(t)
	installed(t, h)
	h.paths.Earlier = []string{filepath.Join(filepath.Dir(h.paths.RuntimeDir), "old")}
	dir := h.paths.EarlierSandboxRuntimeDirs("aaaaaaaaaaaa")[0]
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(dir, vmmconf.SocketFile))
	if err != nil {
		t.Skip("no unix socket with this path: ", err)
	}
	defer l.Close()
	if code := h.run("uninstall", "-f"); code != exitSandpit || !strings.Contains(h.errs(), "that run (aaaaaaaaaaaa)") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	if !exists(h.paths.SettingsFile()) || !exists(h.paths.SandboxDataDir("aaaaaaaaaaaa")) {
		t.Error("it removed files")
	}
}

// The runtime folder of macOS is in a folder that Sandpit made too.
func TestUninstallMacRuntimeFolder(t *testing.T) {
	for _, other := range []bool{false, true} {
		h := newHarness(t)
		installed(t, h)
		up := filepath.Join(t.TempDir(), ".sandpit")
		h.paths.RuntimeDir = filepath.Join(up, "run")
		h.env["SANDPIT_HOST"] = socketHost(h.paths.Socket())
		putFile(t, filepath.Join(h.paths.SandboxRuntimeDir("aaaaaaaaaaaa"), "helper.log"), "x")
		if other {
			putFile(t, filepath.Join(up, "notes.txt"), "mine\n")
		}
		h.mustRun(0, "uninstall", "-f")
		if exists(h.paths.RuntimeDir) || exists(up) != other {
			t.Errorf("other file %v: the runtime folder is there: %v, its parent: %v", other, exists(h.paths.RuntimeDir), exists(up))
		}
	}
}

// Another daemon, for example of another runtime folder, uses the folders.
func TestUninstallLocked(t *testing.T) {
	old := folderLockWait
	folderLockWait = 50 * time.Millisecond
	t.Cleanup(func() { folderLockWait = old })
	h := newHarness(t)
	installed(t, h)
	lock := h.paths.LockFiles()[0]
	putFile(t, lock, `{"pid":4711,"socket":"/other/sandpitd.sock"}`)
	unlock, err := lockFile(t.Context(), lock, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if code := h.run("uninstall", "-f"); code != exitSandpit || !strings.Contains(h.errs(), h.paths.DataDir) ||
		runtime.GOOS != "windows" && !strings.Contains(h.errs(), "the PID 4711 and the socket /other/sandpitd.sock") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	if !exists(h.paths.SettingsFile()) {
		t.Error("it removed files")
	}
}

// A sandbox that does not stop keeps its files, and all other parts.
func TestUninstallSandboxStays(t *testing.T) {
	h := newHarness(t)
	f := installed(t, h)
	srv := startInstalled(t, h, f)
	srv.Lock()
	srv.FailRemove = map[string]*api.Error{"web": {Code: "internal", Message: "the helper does not stop"}}
	srv.Unlock()
	if code := h.run("uninstall", "-f"); code == 0 || !strings.Contains(h.errs(), "the helper does not stop") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	if len(f.calls) != 0 || !exists(h.paths.SettingsFile()) {
		t.Errorf("it went on: calls %q", f.calls)
	}
}

// Files that stay do not stop the remove of the others. The secret index
// stays when the keychain can still have secrets.
func TestUninstallProblems(t *testing.T) {
	h := newHarness(t)
	f := installed(t, h)
	startInstalled(t, h, f)
	putFile(t, h.paths.SecretsIndexFile(), "{")
	old := removeAllTree
	t.Cleanup(func() { removeAllTree = old })
	removeAllTree = func(ctx context.Context, p paths.Paths, tree string) error {
		if tree == p.TemplatesDir() {
			return errors.New("permission denied")
		}
		return old(ctx, p, tree)
	}
	if code := h.run("uninstall", "-f"); code != exitSandpit {
		t.Errorf("exit %d", code)
	}
	for _, want := range []string{
		"cannot remove " + h.paths.TemplatesDir() + ": permission denied",
		`some secrets stay in the keychain, as items of "sandpit"`,
		"secrets-index.json",
		"some parts of Sandpit stay",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("no %q in %q", want, h.errs())
		}
	}
	if runtime.GOOS != "windows" && !strings.Contains(h.errs(), "sudo rm -rf "+h.paths.TemplatesDir()) {
		t.Errorf("stderr = %q", h.errs())
	}
	if !exists(h.paths.SecretsIndexFile()) || exists(h.paths.SecretsFile()) || exists(h.paths.StateDir) || exists(h.paths.SandboxesDir()) {
		t.Error("the wrong files stay")
	}
}

func TestUninstallRemote(t *testing.T) {
	h := newHarness(t)
	h.env["SANDPIT_HOST"] = "ssh://user@example.com"
	if code := h.run("uninstall", "-f"); code != exitSandpit || !strings.Contains(h.errs(), "manages only the local daemon") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
}

func TestRemovePrograms(t *testing.T) {
	h := newHarness(t)
	host := newFakeHost(t)
	manager, query := "rpm", "-qf"
	host.run = func(name string, args ...string) (string, error) {
		if name == manager && len(args) == 2 && args[0] == query {
			return "sandpit-1.0", nil
		}
		return "", errors.New("exit status 1")
	}
	a, _ := h.testApp()
	a.probes = host.probes(t)
	a.probes.executable = func() (string, error) { return "/usr/bin/sandpit", nil }
	a.probes.lookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	for goos, want := range map[string]string{"linux": "sudo dnf remove sandpit", "darwin": "docs/install.md", "windows": "winget uninstall"} {
		a.probes.goos = goos
		if got := a.removePrograms(); !strings.Contains(got, want) {
			t.Errorf("%s: %q", goos, got)
		}
	}
	a.probes.goos, manager, query = "linux", "pacman", "-Qo"
	if got := a.removePrograms(); !strings.Contains(got, "sudo pacman -R sandpit-bin") {
		t.Errorf("Arch Linux: %q", got)
	}
}
