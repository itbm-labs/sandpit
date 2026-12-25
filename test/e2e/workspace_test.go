//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// fileOwner returns the UID and GID of a host file.
func fileOwner(t testing.TB, path string) (int, int) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fileOwnerIDs(fi)
}

// nameDelay is the longest time that a microVM guest keeps a name of a
// shared folder after a host change of that name: 5 seconds in the guest
// kernel. docs/workspaces.md tells it.
const nameDelay = 5 * time.Second

// replaceFile writes data to a new file and renames it over p, as most
// editors save a file.
func replaceFile(t testing.TB, p, data string) {
	t.Helper()
	tmp := p + ".tmp"
	writeFile(t, tmp, data)
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
}

// waitGuest checks that script prints want in the sandbox name after a host
// change of a name. With gVisor, the guest must see the change at once. A
// microVM guest has nameDelay and some time for the command.
func waitGuest(t testing.TB, d *Daemon, name, script, want string) {
	t.Helper()
	if Backend() == backendGVisor {
		if out := d.Sh(t, name, script); out != want {
			t.Errorf("%s: %q, want %q", script, out, want)
		}
		return
	}
	start := time.Now()
	Poll(t, nameDelay+5*time.Second, fmt.Sprintf("the guest output %q", want), func() error {
		if r := d.Exec(t, name, "sh", "-c", script); r.Stdout != want {
			return fmt.Errorf("%s: %s", script, r)
		}
		return nil
	})
	t.Logf("the guest saw the host change after %v", time.Since(start).Round(time.Millisecond))
}

// wantHostWrite checks that script prints want in the sandbox name after a
// host program wrote to a file, with no change of a name. The guest must
// see the new data at once with gVisor and libkrun. The file server of
// macOS lets the guest keep the size of a file for a short time, so a read
// can give the new data with the old size. docs/workspaces.md tells it.
func wantHostWrite(t testing.TB, d *Daemon, name, script, want string) {
	t.Helper()
	if Backend() == backendVZ {
		waitGuest(t, d, name, script, want)
		return
	}
	if out := d.Sh(t, name, script); out != want {
		t.Errorf("%s after a host change: %q, want %q", script, out, want)
	}
}

func TestWorkspaceDirect(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	writeFile(t, filepath.Join(ws, "from-host", "h.txt"), "host\n")
	sb := d.CreateShell(t, ws)

	// The guest sees the host files at the same path.
	if out := d.Sh(t, sb.Name, "cat "+ws+"/from-host/h.txt"); out != "host\n" {
		t.Errorf("guest read %q", out)
	}
	// A guest write shows at once on the host, and the host user owns it.
	d.Sh(t, sb.Name, "mkdir -p "+ws+"/from-guest && echo guest > "+ws+"/from-guest/g.txt")
	if got := readFile(t, filepath.Join(ws, "from-guest", "g.txt")); got != "guest\n" {
		t.Errorf("host read %q", got)
	}
	for _, p := range []string{"from-guest", "from-guest/g.txt"} {
		if uid, gid := fileOwner(t, filepath.Join(ws, p)); uid != suite.uid || gid != suite.gid {
			t.Errorf("%s belongs to %d:%d on the host, want %d:%d", p, uid, gid, suite.uid, suite.gid)
		}
	}
	// A host change shows in the guest.
	writeFile(t, filepath.Join(ws, "from-host", "h.txt"), "changed\n")
	wantHostWrite(t, d, sb.Name, "cat "+ws+"/from-host/h.txt", "changed\n")
	if err := os.Rename(filepath.Join(ws, "from-host", "h.txt"), filepath.Join(ws, "from-host", "moved.txt")); err != nil {
		t.Fatal(err)
	}
	if out := d.Sh(t, sb.Name, "ls "+ws+"/from-host"); out != "moved.txt\n" {
		t.Errorf("guest list after a host rename: %q", out)
	}
	// Most editors save a file with a rename of a new file over the old
	// one. A microVM guest can keep the old name for up to nameDelay (see
	// "Host changes in a microVM" in docs/workspaces.md). The replay of the file
	// event usually ends that earlier.
	moved := filepath.Join(ws, "from-host", "moved.txt")
	d.Sh(t, sb.Name, "cat "+moved)
	replaceFile(t, moved, "replaced by a rename\n")
	waitGuest(t, d, sb.Name, "cat "+moved, "replaced by a rename\n")
	if err := os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	waitGuest(t, d, sb.Name, "test -e "+moved+" || echo gone", "gone\n")
	d.Sh(t, sb.Name, "rm -r "+ws+"/from-guest")
	if err := mustNotExist(filepath.Join(ws, "from-guest")); err != nil {
		t.Errorf("a guest removal does not show on the host: %v", err)
	}
	// The mode bits pass through.
	d.Sh(t, sb.Name, "printf '#!/bin/sh\\necho run\\n' > "+ws+"/tool.sh && chmod 0750 "+ws+"/tool.sh")
	if fi, err := os.Stat(filepath.Join(ws, "tool.sh")); err != nil || fi.Mode().Perm() != 0o750 {
		t.Errorf("mode of tool.sh on the host: %v %v", fi.Mode(), err)
	}
}

// TestWorkspaceIsolation checks that the guest sees only the workspace of
// the host, and that links in the workspace do not lead to host files.
func TestWorkspaceIsolation(t *testing.T) {
	d := Shared(t)
	parent := NewWorkspace(t)
	ws := filepath.Join(parent, "project")
	mkdir(t, ws)
	secret := filepath.Join(parent, "secret.txt")
	writeFile(t, secret, "host secret\n")
	if err := os.Symlink(secret, filepath.Join(ws, "abs-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../secret.txt", filepath.Join(ws, "rel-link")); err != nil {
		t.Fatal(err)
	}
	sb := d.CreateShell(t, ws)
	for _, p := range []string{secret, ws + "/abs-link", ws + "/rel-link"} {
		r := d.Exec(t, sb.Name, "cat", p)
		if r.Code == 0 || strings.Contains(r.Stdout, "host secret") {
			t.Errorf("the guest can read a host file out of the workspace through %s: %s", p, r)
		}
	}
	if out := d.Sh(t, sb.Name, "ls -A "+parent); strings.TrimSpace(out) != "project" {
		t.Errorf("the guest sees other files in the parent folder of the workspace: %q", out)
	}
}

// TestWorkspaceOwnerAsRoot checks that a daemon that runs as root gives
// the agent the UID of the workspace owner.
func TestWorkspaceOwnerAsRoot(t *testing.T) {
	if !IsRoot() {
		t.Skip("the test needs root, to give the workspace to another user")
	}
	d := Shared(t)
	ws := NewWorkspace(t)
	const uid, gid = 23456, 23457
	if err := os.Chown(ws, uid, gid); err != nil {
		t.Fatal(err)
	}
	sb := d.CreateShell(t, ws)
	if out := d.Sh(t, sb.Name, "id -u; id -g"); out != fmt.Sprintf("%d\n%d\n", uid, gid) {
		t.Errorf("the agent has the IDs %q, want %d and %d", out, uid, gid)
	}
	d.Sh(t, sb.Name, "echo x > "+ws+"/made-by-agent")
	if u, g := fileOwner(t, filepath.Join(ws, "made-by-agent")); u != uid || g != gid {
		t.Errorf("a file of the agent belongs to %d:%d on the host, want %d:%d", u, g, uid, gid)
	}
}

// TestWorkspaceFilesOfGuestRoot checks that the user can delete the files that
// root in the sandbox made. With a rootless daemon on gVisor, they belong to a
// subordinate ID until the sandbox stops.
func TestWorkspaceFilesOfGuestRoot(t *testing.T) {
	if IsRoot() {
		t.Skip("the test needs a rootless daemon")
	}
	d := Shared(t)
	ws := NewWorkspace(t)
	sb := d.CreateShell(t, ws)
	script := `set -e; cd "$1"; mkdir -p build/sub; echo o > build/sub/o; ln -s /etc/passwd build/link; chmod 700 build`
	if r := d.Run(t, "exec", "--user", "root", sb.Name, "--", "sh", "-c", script, "sh", ws); r.Code != 0 {
		t.Fatalf("make files as guest root: %s", r)
	}
	d.MustRun(t, "stop", "-t", "1", sb.Name)
	for _, p := range []string{"build", "build/sub", "build/sub/o"} {
		if u, g := fileOwner(t, filepath.Join(ws, p)); u != os.Getuid() || g != os.Getgid() {
			t.Errorf("%s belongs to %d:%d after the stop, want %d:%d", p, u, g, os.Getuid(), os.Getgid())
		}
	}
	if err := os.RemoveAll(filepath.Join(ws, "build")); err != nil {
		t.Errorf("the user cannot delete the files: %v", err)
	}
}

func TestWorkspaceMountless(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, "")
	if sb.Mode != api.Mountless || (sb.Workspace != nil && *sb.Workspace != "") || len(sb.Mounts) != 0 {
		t.Errorf("a mountless sandbox: mode %s, workspace %v, mounts %+v", sb.Mode, sb.Workspace, sb.Mounts)
	}
	const workdir = "/home/agent/workspace"
	if sb.Workdir == nil || *sb.Workdir != workdir {
		t.Errorf("workdir %v, want %s", sb.Workdir, workdir)
	}
	// The agent starts in the working folder, and can write there.
	if out := d.Sh(t, sb.Name, "pwd; touch made-here && ls"); out != workdir+"\nmade-here\n" {
		t.Errorf("in the working folder: %q", out)
	}
	if out := d.Sh(t, sb.Name, "stat -c %U "+workdir); out != "agent\n" {
		t.Errorf("the working folder belongs to %q, want agent", out)
	}
	r := d.MustRun(t, "inspect", sb.Name)
	if !strings.Contains(r.Stdout, "mountless") {
		t.Errorf("inspect does not show the mode:\n%s", r.Stdout)
	}
}

func TestWorkspaceExtraMounts(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	extra := NewWorkspace(t)
	ref := NewWorkspace(t)
	writeFile(t, filepath.Join(ref, "README"), "reference\n")
	sb := d.CreateShell(t, ws, extra, "--mount", ref+":/reference:ro")

	// More PATHs are at the same path, with write access.
	d.Sh(t, sb.Name, "echo extra > "+extra+"/e.txt")
	if got := readFile(t, filepath.Join(extra, "e.txt")); got != "extra\n" {
		t.Errorf("extra mount: host read %q", got)
	}
	// --mount SRC:DST:ro is read-only at DST.
	if out := d.Sh(t, sb.Name, "cat /reference/README"); out != "reference\n" {
		t.Errorf("read-only mount: %q", out)
	}
	if r := d.Exec(t, sb.Name, "sh", "-c", "echo x > /reference/new"); r.Code == 0 {
		t.Errorf("a write to a read-only mount worked: %s", r)
	}
	if err := mustNotExist(filepath.Join(ref, "new")); err != nil {
		t.Error(err)
	}
	// The primary workspace is the working folder.
	if out := d.Sh(t, sb.Name, "pwd"); out != ws+"\n" {
		t.Errorf("workdir %q, want %q", out, ws)
	}
}

func TestWorkspaceShadow(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	writeFile(t, filepath.Join(ws, "node_modules", "host-only"), "host\n")
	sb := d.CreateShell(t, ws, "--shadow", "node_modules")

	// The guest sees an empty folder, and its files stay in the sandbox.
	if out := d.Sh(t, sb.Name, "ls -A "+ws+"/node_modules"); out != "" {
		t.Errorf("the shadow folder is not empty in the guest: %q", out)
	}
	d.Sh(t, sb.Name, "echo guest > "+ws+"/node_modules/guest-only")
	if err := mustNotExist(filepath.Join(ws, "node_modules", "guest-only")); err != nil {
		t.Errorf("a guest file in a shadow folder is on the host: %v", err)
	}
	if got := readFile(t, filepath.Join(ws, "node_modules", "host-only")); got != "host\n" {
		t.Errorf("the host file changed: %q", got)
	}
	// The shadow data stays on the sandbox disk after a stop and a start.
	d.MustRun(t, "stop", "-t", "1", sb.Name)
	d.MustRun(t, "start", sb.Name)
	if out := d.Sh(t, sb.Name, "cat "+ws+"/node_modules/guest-only"); out != "guest\n" {
		t.Errorf("after a restart, the shadow file has %q", out)
	}
}

// TestWorkspaceShadowFile checks that --shadow hides a file such as .env,
// also after a host program replaces the file, as many editors do.
func TestWorkspaceShadowFile(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	env, key := filepath.Join(ws, ".env"), filepath.Join(ws, "config", "key.pem")
	writeFile(t, env, "SECRET=1\n")
	writeFile(t, key, "SECRET=1\n")
	writeFile(t, filepath.Join(ws, "node_modules", "host-only"), "host\n")
	sb := d.CreateShell(t, ws, "--shadow", ".env", "--shadow", "config/key.pem", "--shadow", "node_modules", "--shadow", "later.env:file")

	see := func(when, want string) {
		t.Helper()
		out := d.Sh(t, sb.Name, "cd "+ws+" && cat .env config/key.pem later.env && ls -A node_modules")
		if out != want {
			t.Errorf("%s: the sandbox sees %q, want %q", when, out, want)
		}
	}
	see("at the start", "")
	d.Sh(t, sb.Name, "echo OWN=1 > "+ws+"/.env")
	see("after a write", "OWN=1\n")
	// The sandbox cannot replace or delete the file of the host.
	d.Sh(t, sb.Name, "cd "+ws+" && echo x > new && ! mv -f new .env && ! rm -f .env")
	if got := readFile(t, env); got != "SECRET=1\n" {
		t.Errorf("the file of the host is %q", got)
	}

	replace := func(p, content string) {
		t.Helper()
		writeFile(t, p+".tmp", content)
		if err := os.Rename(p+".tmp", p); err != nil {
			t.Fatal(err)
		}
	}
	replace(env, "SECRET=2\n")
	replace(key, "SECRET=2\n")
	replace(filepath.Join(ws, "later.env"), "SECRET=2\n")
	if err := os.RemoveAll(filepath.Join(ws, "node_modules")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(ws, "node_modules", "host-only"), "host\n")
	// In a microVM, the guest kernel keeps a name for some seconds, so look
	// for longer than that.
	for range 8 {
		time.Sleep(time.Second)
		see("after a change on the host", "OWN=1\n")
	}

	d.MustRun(t, "stop", "-t", "1", sb.Name)
	d.MustRun(t, "start", sb.Name)
	see("after a restart", "OWN=1\n")
	if got := readFile(t, env); got != "SECRET=2\n" {
		t.Errorf("the file of the host is %q", got)
	}
}

// TestWorkspaceShadowPattern checks that --shadow with a pattern hides each
// file that matches, and that the first create tells about the files with
// secrets.
func TestWorkspaceShadowPattern(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	for _, f := range []string{".env", ".env.local", ".env.example", "web/.env", "web/tls.pem"} {
		writeFile(t, filepath.Join(ws, filepath.FromSlash(f)), f+"\n")
	}
	r := d.MustRun(t, "create", "shell", "--template", suite.template, ws, "--name", UniqueName("sh"), "--no-start")
	if !strings.Contains(r.Stderr, "Tip: the agent can read 4 files that can have secrets") || !strings.Contains(r.Stderr, "--shadow web/tls.pem") {
		t.Errorf("stderr %q", r.Stderr)
	}
	d.CleanupSandbox(t, strings.TrimSpace(r.Stdout))

	sb := d.CreateShell(t, ws, "--shadow", ".env*", "--shadow", "web/*.pem")
	const want = ".env.example\n"
	if out := d.Sh(t, sb.Name, "cd "+ws+" && cat .env .env.local .env.example web/.env web/tls.pem"); out != want {
		t.Errorf("the sandbox sees %q, want %q", out, want)
	}
}
