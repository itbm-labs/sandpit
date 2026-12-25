//go:build linux

package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// sharedTestDir makes a folder that every user can write, for hooks and
// workloads that run as another user. t.TempDir is not open to other
// users.
func sharedTestDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "spk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	if err := os.Chmod(d, 0o777); err != nil {
		t.Fatal(err)
	}
	return d
}

// waitTestFile waits until the file p exists and returns its content.
func waitTestFile(t *testing.T, p string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if b, err := os.ReadFile(p); err == nil {
			return string(b)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear", p)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// checkTestFile checks the content, the mode and, as root, the owner of a
// file.
func checkTestFile(t *testing.T, p, content string, mode os.FileMode, uid int) {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := readTestFile(t, p); got != content {
		t.Errorf("%s has %q, want %q", p, got, content)
	}
	if fi.Mode().Perm() != mode || !fi.Mode().IsRegular() {
		t.Errorf("%s has the mode %v, want %v", p, fi.Mode(), mode)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && os.Geteuid() == 0 && int(st.Uid) != uid {
		t.Errorf("%s belongs to %d, want %d", p, st.Uid, uid)
	}
}

// TestKitStart checks OpKitStart: the files, the startup hooks, a
// background hook, the agent session that waits for the kits, the launch
// command and the runtime variables.
func TestKitStart(t *testing.T) {
	_, uid, _ := agentUserForTest()
	m := sharedTestDir(t)
	user := kitHookUserForTest()
	cfg := guestproto.Config{Kit: &guestproto.KitConfig{
		RuntimeEnv: map[string]string{"KIT_RT": "rt"},
		Files: []guestproto.KitFile{
			{Path: "/home/agent/.config/kit/new.txt", Content: []byte("new"), Overwrite: true},
			{Path: "/home/agent/keep.txt", Content: []byte("kit"), Overwrite: false},
			{Path: "/home/agent/replace.txt", Content: []byte("kit"), Overwrite: true},
			{Path: "/home/agent/run.sh", Content: []byte("#!/bin/sh\n"), Mode: 0o750, Overwrite: true},
		},
		Startup: []guestproto.KitHook{
			{Kit: "example.com/kit:1", Name: "first", Argv: []string{"/bin/sh", "-c", "echo s0 >> " + m + "/startup"}, User: user},
			{Kit: "example.com/kit:1", Argv: []string{"/bin/sh", "-c", "echo bg > " + m + "/bg.tmp && mv " + m + "/bg.tmp " + m + "/bg; exec sleep 60"}, User: user, Background: true},
			{Kit: "example.com/kit:1", Name: "third", Argv: []string{"/bin/sh", "-c", "echo s2 >> " + m + "/startup"}, User: user},
		},
		Launch:      []string{"/bin/sh", "-c", "echo launched-$0-$1-$KIT_RT-$REQ; read x", "zero"},
		Interactive: []string{"tail-arg"},
	}}
	g := startGuest(t, cfg, func(o *options) {
		writeTestFile(t, o.root.path("/home/agent/keep.txt"), "user", 0o644)
		writeTestFile(t, o.root.path("/home/agent/replace.txt"), "user", 0o644)
	})

	// The workload waits for the kits.
	_, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: guestproto.AgentExecID})
	if err == nil || !strings.Contains(err.Error(), "did not start yet") {
		t.Fatalf("agent session before kit.start: %v", err)
	}

	resp := g.kitCall(guestproto.OpKitStart)
	if !resp.OK || len(resp.Kit) != 2 {
		t.Fatalf("kit.start = %+v", resp)
	}
	if resp.Kit[0].Name != "first" || resp.Kit[1].Name != "third" || resp.Kit[0].Exit != 0 || resp.Kit[1].Exit != 0 {
		t.Errorf("results %+v", resp.Kit)
	}
	if got := readTestFile(t, filepath.Join(m, "startup")); got != "s0\ns2\n" {
		t.Errorf("startup hooks wrote %q", got)
	}
	if got := waitTestFile(t, filepath.Join(m, "bg")); got != "bg\n" {
		t.Errorf("background hook wrote %q", got)
	}

	home := g.opts.root.path("/home/agent")
	checkTestFile(t, filepath.Join(home, ".config/kit/new.txt"), "new", 0o600, uid)
	checkTestFile(t, filepath.Join(home, "keep.txt"), "user", 0o644, 0)
	checkTestFile(t, filepath.Join(home, "replace.txt"), "kit", 0o600, uid)
	checkTestFile(t, filepath.Join(home, "run.sh"), "#!/bin/sh\n", 0o750, uid)
	if fi, err := os.Stat(filepath.Join(home, ".config/kit")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("new folder: %v %v", fi, err)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 4 {
		t.Errorf("the home folder has %d entries: %v", len(entries), entries)
	}

	// The agent session runs the launch command with the tail. The
	// runtime variables come after the variables of the request.
	g.start(guestproto.Request{ExecID: guestproto.AgentExecID, Env: map[string]string{"REQ": "req", "KIT_RT": "request"}})
	a := g.attach(guestproto.AgentExecID)
	a.waitFor("launched-zero-tail-arg-rt-req")
	a.send(guestproto.FrameStdin, []byte("\n"))
	if code := a.wait(); code != 0 {
		t.Errorf("workload exit code %d", code)
	}

	// An exec gets the runtime variables too.
	g.start(guestproto.Request{ExecID: "e", Argv: []string{"/bin/sh", "-c", "echo $KIT_RT"}, User: execUser()})
	if e := g.attach("e"); e.wait() != 0 || e.out.String() != "rt\n" {
		t.Errorf("exec output %q", e.out.String())
	}

	// A second kit.start in the same boot runs nothing.
	resp = g.kitCall(guestproto.OpKitStart)
	if !resp.OK || len(resp.Kit) != 0 {
		t.Errorf("second kit.start = %+v", resp)
	}
	if got := readTestFile(t, filepath.Join(m, "startup")); got != "s0\ns2\n" {
		t.Errorf("startup hooks ran again: %q", got)
	}

	log := g.log.String()
	for _, s := range []string{".config", "keep.txt", "launched", "echo", m} {
		if strings.Contains(log, s) {
			t.Errorf("the guest log has %q:\n%s", s, log)
		}
	}
}

// TestKitStartFails checks that a failed startup hook stops kit.start, and
// that the workload then cannot start.
func TestKitStartFails(t *testing.T) {
	m := sharedTestDir(t)
	user := kitHookUserForTest()
	cfg := guestproto.Config{Kit: &guestproto.KitConfig{
		Startup: []guestproto.KitHook{
			{Kit: "example.com/kit:1", Argv: []string{"/bin/sh", "-c", "echo out; exit 5"}, User: user},
			{Kit: "example.com/kit:1", Argv: []string{"/bin/sh", "-c", "touch " + m + "/second"}, User: user},
		},
		Launch: []string{"/bin/sh", "-c", "sleep 30"},
	}}
	g := startGuest(t, cfg, nil)
	resp := g.kitCall(guestproto.OpKitStart)
	if resp.OK || len(resp.Kit) != 1 || resp.Kit[0].Exit != 5 || string(resp.Kit[0].Output) != "out\n" {
		t.Fatalf("kit.start = %+v", resp)
	}
	if strings.Contains(resp.Error, "out") {
		t.Errorf("the error has the output: %q", resp.Error)
	}
	if _, err := os.Stat(filepath.Join(m, "second")); err == nil {
		t.Error("the second hook ran")
	}
	if _, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: guestproto.AgentExecID}); err == nil {
		t.Error("the agent session started after a failed kit.start")
	}
}

// TestKitNoKit checks the kit operations in a sandbox with no kits.
func TestKitNoKit(t *testing.T) {
	g := startGuest(t, guestproto.Config{AgentCommand: []string{"/bin/sh", "-c", "echo plain; read x"}}, nil)
	for _, op := range []string{guestproto.OpKitInstall, guestproto.OpKitStart} {
		if resp := g.kitCall(op); resp.OK || !strings.Contains(resp.Error, "no kits") {
			t.Errorf("%s = %+v", op, resp)
		}
	}
	// Without kits, the agent session needs no kit.start.
	g.start(guestproto.Request{ExecID: guestproto.AgentExecID})
	a := g.attach(guestproto.AgentExecID)
	a.waitFor("plain")
}

// sbxTestRoot writes the users, the group and the shells of an sbx@1 image
// below the guest root of o.
func sbxTestRoot(t *testing.T, o *options, shells ...string) {
	t.Helper()
	writeTestFile(t, o.root.path("/etc/passwd"), "root:x:0:0:root:/root:/bin/sh\nsbxuser:x:1234:1234:kit:/home/sbxuser:/bin/sh\n", 0o644)
	writeTestFile(t, o.root.path("/etc/group"), "root:x:0:\nsbxuser:x:1234:\ntools:x:3000:sbxuser\n", 0o644)
	for _, sh := range shells {
		writeTestFile(t, o.root.path(sh), "#!/bin/sh\n", 0o755)
	}
}

// TestKitSbxImageUser checks that with sbx@1 the image user runs the
// workload, the hooks of the image user and the execs, that bash starts
// the workload with BASH_ENV, and that the runtime variables come last.
func TestKitSbxImageUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the image user needs root")
	}
	m := sharedTestDir(t)
	bashEnv := filepath.Join(m, "bash_env")
	writeTestFile(t, bashEnv, "export FROM_BASH_ENV=yes\n", 0o644)
	cfg := guestproto.Config{
		Name: "kit-sbx",
		Sudo: true,
		Env:  map[string]string{"WORKSPACE_DIR": "/from-config", "SANDBOX_NAME": "config"},
		Kit: &guestproto.KitConfig{
			ImageUser:  true,
			User:       "sbxuser",
			Shell:      "/bin/bash",
			RuntimeEnv: map[string]string{"IS_SANDBOX": "1", "SANDBOX_NAME": "kit-sbx"},
			Install: []guestproto.KitHook{
				{Kit: "example.com/kit:1", Argv: []string{"/bin/sh", "-c", "id -u > " + m + "/install-id"}, User: guestproto.KitUserRoot},
			},
			Startup: []guestproto.KitHook{
				{Kit: "example.com/kit:1", Argv: []string{"/bin/sh", "-c", "id -u > " + m + "/image-id; id -G > " + m + "/image-groups"}, User: guestproto.KitUserImage},
				{Kit: "example.com/kit:1", Argv: []string{"/bin/sh", "-c", "id -u > " + m + "/agent-id"}, User: guestproto.KitUserAgent},
			},
			Files: []guestproto.KitFile{{Path: "/home/sbxuser/.kit/f", Content: []byte("x"), Overwrite: true}},
			Launch: []string{"/bin/sh", "-c",
				`echo "env-$FROM_BASH_ENV-$IS_SANDBOX-${WORKSPACE_DIR:-none}-$SANDBOX_NAME-$(id -u)-$SHELL"; read x`},
		},
	}
	g := startGuest(t, cfg, func(o *options) {
		sbxTestRoot(t, o, "/bin/sh", "/bin/bash")
		if err := os.MkdirAll(o.root.path("/etc/sudoers.d"), 0o755); err != nil {
			t.Fatal(err)
		}
		o.imageEnv = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "BASH_ENV=" + bashEnv}
	})
	if resp := g.kitCall(guestproto.OpKitInstall); !resp.OK {
		t.Fatalf("kit.install = %+v", resp)
	}
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	for file, want := range map[string]string{
		"install-id":   "0\n",
		"image-id":     "1234\n",
		"image-groups": "1234 3000\n",
		// The image has no user with the name of the agent user.
		"agent-id": "1234\n",
	} {
		if got := readTestFile(t, filepath.Join(m, file)); got != want {
			t.Errorf("%s = %q, want %q", file, got, want)
		}
	}
	checkTestFile(t, g.opts.root.path("/home/sbxuser/.kit/f"), "x", 0o600, 1234)

	// The guest agent does not make the agent user.
	passwd := readTestFile(t, g.opts.root.path("/etc/passwd"))
	if strings.Contains(passwd, "agent:") || !strings.Contains(passwd, "sbxuser:x:1234:1234:kit:/home/sbxuser:/bin/sh") {
		t.Errorf("/etc/passwd changed:\n%s", passwd)
	}
	if sudo := readTestFile(t, g.opts.root.path(sudoersFile)); !strings.Contains(sudo, "sbxuser ") {
		t.Errorf("sudo rule %q", sudo)
	}

	g.start(guestproto.Request{ExecID: guestproto.AgentExecID})
	a := g.attach(guestproto.AgentExecID)
	a.waitFor("env-yes-1-none-kit-sbx-1234-/bin/bash")
	a.send(guestproto.FrameStdin, []byte("\n"))
	if code := a.wait(); code != 0 {
		t.Errorf("workload exit code %d", code)
	}

	// An exec with no user runs as the image user.
	g.start(guestproto.Request{ExecID: "e", Argv: []string{"/bin/sh", "-c", "id -u; echo ${WORKSPACE_DIR:-none}"}})
	if e := g.attach("e"); e.wait() != 0 || e.out.String() != "1234\nnone\n" {
		t.Errorf("exec output %q", e.out.String())
	}
}

// TestKitSbxAgentName checks that a hook of the agent user runs as the
// user of the image with the name of the agent user, when there is one.
func TestKitSbxAgentName(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the image user needs root")
	}
	m := sharedTestDir(t)
	cfg := guestproto.Config{Kit: &guestproto.KitConfig{
		ImageUser: true,
		User:      "1234",
		Startup: []guestproto.KitHook{
			{Kit: "example.com/kit:1", Argv: []string{"/bin/sh", "-c", "id -u > " + m + "/agent-id"}, User: guestproto.KitUserAgent},
		},
	}}
	g := startGuest(t, cfg, func(o *options) {
		sbxTestRoot(t, o, "/bin/sh", "/bin/bash")
		writeTestFile(t, o.root.path("/etc/passwd"), "root:x:0:0:root:/root:/bin/sh\nsbxuser:x:1234:1234:kit:/home/sbxuser:/bin/sh\nagent:x:1000:1000::/home/agent:/bin/sh\n", 0o644)
	})
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	if got := readTestFile(t, filepath.Join(m, "agent-id")); got != "1000\n" {
		t.Errorf("agent hook ran as %q", got)
	}
}

// TestKitSbxFails checks the sbx@1 checks of the guest: a user that the
// image does not have, and a missing /bin/bash.
func TestKitSbxFails(t *testing.T) {
	tests := []struct {
		name   string
		user   string
		shells []string
		want   string
	}{
		{name: "unknown user", user: "nobody-here", shells: []string{"/bin/sh", "/bin/bash"}, want: "not a valid user"},
		{name: "no bash", user: "sbxuser", shells: []string{"/bin/sh"}, want: "needs /bin/bash"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := guestproto.Config{Kit: &guestproto.KitConfig{
				ImageUser: true,
				User:      tt.user,
				Install:   []guestproto.KitHook{{Kit: "example.com/kit:1", Argv: []string{"true"}, User: guestproto.KitUserRoot}},
				Launch:    []string{"/bin/sh"},
			}}
			g := startGuest(t, cfg, func(o *options) { sbxTestRoot(t, o, tt.shells...) })
			for _, op := range []string{guestproto.OpKitInstall, guestproto.OpKitStart} {
				resp := g.kitCall(op)
				if resp.OK || len(resp.Kit) != 0 || !strings.Contains(resp.Error, tt.want) {
					t.Errorf("%s = %+v", op, resp)
				}
			}
			if _, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: guestproto.AgentExecID}); err == nil {
				t.Error("the workload started")
			}
			if strings.Contains(readTestFile(t, g.opts.root.path("/etc/passwd")), "agent:") {
				t.Error("the guest agent made the agent user")
			}
		})
	}
}

// TestWriteKitFileOwner checks the folders of other users: root writes to
// them, for example to /home/agent when the image user of a kit is root.
// Another user does not.
func TestWriteKitFileOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("only root can make the folder of another user")
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(home, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	f := guestproto.KitFile{Path: "/home/sub/.tool.cfg", Content: []byte("kit")}
	if _, err := writeKitFile(root, 1001, 1001, f); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Errorf("a user in the folder of another user: %v", err)
	}
	if ok, err := writeKitFile(root, 0, 0, f); err != nil || !ok {
		t.Errorf("root in the folder of another user: %v %v", ok, err)
	}
	if got := readTestFile(t, filepath.Join(home, "sub", ".tool.cfg")); got != "kit" {
		t.Errorf("the file has %q", got)
	}
}

// TestWriteKitFile checks that a kit file never follows a symbolic link
// and never replaces a folder.
func TestWriteKitFile(t *testing.T) {
	root := t.TempDir()
	uid, gid := os.Getuid(), os.Getgid()
	outside := filepath.Join(t.TempDir(), "outside")
	writeTestFile(t, outside, "outside", 0o644)
	if err := os.MkdirAll(filepath.Join(root, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "real", "to-outside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "real", "keep-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "real", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}

	write := func(p string, overwrite bool) (bool, error) {
		return writeKitFile(root, uid, gid, guestproto.KitFile{Path: p, Content: []byte("kit"), Overwrite: overwrite})
	}
	if _, err := write("/link/f", true); err == nil {
		t.Error("a symbolic link in the path worked")
	}
	if _, err := os.Stat(filepath.Join(root, "real", "f")); err == nil {
		t.Error("the file went through the link")
	}
	// A link at the path is replaced, never followed.
	if ok, err := write("/real/to-outside", true); err != nil || !ok {
		t.Errorf("replace a link: %v %v", ok, err)
	}
	if fi, err := os.Lstat(filepath.Join(root, "real", "to-outside")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the link is not replaced: %v", err)
	}
	// With Overwrite false, a link at the path stays.
	if ok, err := write("/real/keep-link", false); err != nil || ok {
		t.Errorf("keep a link: %v %v", ok, err)
	}
	if got := readTestFile(t, outside); got != "outside" {
		t.Errorf("the file outside has %q", got)
	}
	if _, err := write("/real/dir", true); err == nil || !strings.Contains(err.Error(), "folder") {
		t.Errorf("a folder at the path: %v", err)
	}
	for _, p := range []string{"real/f", "/real/../f", "/real//f", "/"} {
		if _, err := write(p, true); err == nil {
			t.Errorf("the path %q worked", p)
		}
	}
	// No temporary file stays.
	entries, err := os.ReadDir(filepath.Join(root, "real"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".sandpit-kit-file-") {
			t.Errorf("a temporary file stays: %s", e.Name())
		}
	}

	if os.Geteuid() == 0 {
		// A folder of another user is refused.
		other := filepath.Join(root, "other")
		if err := os.Mkdir(other, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(other, 4242, 4242); err != nil {
			t.Fatal(err)
		}
		if _, err := writeKitFile(root, 30033, 30033, guestproto.KitFile{Path: "/other/f", Content: []byte("kit"), Overwrite: true}); err == nil {
			t.Error("a folder of another user worked")
		}
		// A new folder belongs to the user.
		if _, err := writeKitFile(root, 30033, 30033, guestproto.KitFile{Path: "/new/sub/f", Content: []byte("kit"), Mode: 0o640, Overwrite: true}); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(filepath.Join(root, "new", "sub"))
		if err != nil {
			t.Fatal(err)
		}
		if st := fi.Sys().(*syscall.Stat_t); st.Uid != 30033 || fi.Mode().Perm() != 0o700 {
			t.Errorf("new folder %v owned by %d", fi.Mode(), st.Uid)
		}
		checkTestFile(t, filepath.Join(root, "new", "sub", "f"), "kit", 0o640, 30033)
	}
}

// TestExecutableBy checks the execute check of sbx@1 for each class of
// user.
func TestExecutableBy(t *testing.T) {
	dir := t.TempDir()
	owner, group := os.Getuid(), os.Getgid()
	if os.Geteuid() == 0 {
		owner, group = 4242, 4343
	}
	other := owner + 1
	file := func(name string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		writeTestFile(t, p, "#!/bin/sh\n", 0o600)
		if os.Geteuid() == 0 {
			if err := os.Chown(p, owner, group); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ownerOnly := file("owner", 0o700)
	groupOnly := file("group", 0o070)
	otherOnly := file("other", 0o001)
	none := file("none", 0o644)
	if err := os.Symlink(ownerOnly, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		p    string
		u    userInfo
		want bool
	}{
		{ownerOnly, userInfo{UID: owner, GID: 99999}, true},
		{groupOnly, userInfo{UID: owner, GID: group}, false},
		{groupOnly, userInfo{UID: other, GID: group}, true},
		{groupOnly, userInfo{UID: other, GID: 99999, Groups: []uint32{uint32(group)}}, true},
		{groupOnly, userInfo{UID: other, GID: 99999}, false},
		{otherOnly, userInfo{UID: other, GID: 99999}, true},
		{ownerOnly, userInfo{UID: other, GID: group}, false},
		{otherOnly, userInfo{UID: 0, GID: 0}, true},
		{none, userInfo{UID: 0, GID: 0}, false},
		{none, userInfo{UID: owner, GID: group}, false},
		{filepath.Join(dir, "link"), userInfo{UID: owner, GID: group}, true},
		{dir, userInfo{UID: 0}, false},
		{filepath.Join(dir, "missing"), userInfo{UID: 0}, false},
	}
	for _, tt := range tests {
		err := executableBy(tt.p, tt.u)
		if (err == nil) != tt.want {
			t.Errorf("executableBy(%s, %+v) = %v, want %v", filepath.Base(tt.p), tt.u, err, tt.want)
		}
	}
}

var kitStepOnce sync.Once

// TestRegisterKitStep checks that a kit step runs after the kit files and
// before the startup hooks, that its error stops kit.start, and that a
// name can be registered only once.
func TestRegisterKitStep(t *testing.T) {
	kitStepOnce.Do(func() {
		registerKitStep("zz-test-step", func(a *agent, kc *guestproto.KitConfig) error {
			switch a.cfg.Name {
			case "kit-step-test":
				// The kit file is there; the startup hook did not run.
				if _, err := os.Stat(a.sys.path("/home/agent/kit-file")); err != nil {
					return errors.New("the kit file is not there")
				}
				return os.WriteFile(filepath.Join(kc.Startup[0].Env[0][len("M="):], "step"), []byte("step\n"), 0o644)
			case "kit-step-fail":
				return errors.New("the step fails")
			}
			return nil
		})
	})
	m := sharedTestDir(t)
	cfg := guestproto.Config{Name: "kit-step-test", Kit: &guestproto.KitConfig{
		Files: []guestproto.KitFile{{Path: "/home/agent/kit-file", Content: []byte("x"), Overwrite: true}},
		Startup: []guestproto.KitHook{{
			Kit: "example.com/kit:1", User: kitHookUserForTest(), Env: []string{"M=" + m},
			Argv: []string{"/bin/sh", "-c", `test -f "$M/step" && echo hook >> "$M/step"`},
		}},
	}}
	g := startGuest(t, cfg, nil)
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	if got := readTestFile(t, filepath.Join(m, "step")); got != "step\nhook\n" {
		t.Errorf("order %q", got)
	}

	cfg.Name = "kit-step-fail"
	g = startGuest(t, cfg, nil)
	if resp := g.kitCall(guestproto.OpKitStart); resp.OK || !strings.Contains(resp.Error, "the kit step zz-test-step failed") {
		t.Errorf("kit.start = %+v", resp)
	}

	for _, name := range []string{"zz-test-step", ""} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("registerKitStep(%q) did not panic", name)
				}
			}()
			registerKitStep(name, func(*agent, *guestproto.KitConfig) error { return nil })
		}()
	}
}

// TestApplyConfine checks that kit.start applies the confinement before
// the startup hooks, and only when the confinement changes something.
func TestApplyConfine(t *testing.T) {
	m := sharedTestDir(t)
	var got []guestproto.KitConfine
	old := applyConfine
	applyConfine = func(c *guestproto.KitConfine) error {
		if _, err := os.Stat(filepath.Join(m, "hook")); err == nil {
			return errors.New("the hook ran first")
		}
		got = append(got, *c)
		if slices0(c.Caps) == "CAP_SYS_PTRACE" {
			return errors.New("refused")
		}
		return nil
	}
	t.Cleanup(func() { applyConfine = old })
	hook := []guestproto.KitHook{{Kit: "example.com/kit:1", User: kitHookUserForTest(), Argv: []string{"/bin/sh", "-c", "touch " + m + "/hook"}}}

	g := startGuest(t, guestproto.Config{Kit: &guestproto.KitConfig{Startup: hook}}, nil)
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK || len(got) != 0 {
		t.Fatalf("kit.start with no confinement = %+v, %d calls", resp, len(got))
	}
	os.Remove(filepath.Join(m, "hook"))

	g = startGuest(t, guestproto.Config{Kit: &guestproto.KitConfig{Startup: hook, Confine: guestproto.KitConfine{Caps: []string{"CAP_NET_ADMIN"}}}}, nil)
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK || len(got) != 1 || got[0].Caps[0] != "CAP_NET_ADMIN" {
		t.Fatalf("kit.start = %+v, calls %+v", resp, got)
	}
	os.Remove(filepath.Join(m, "hook"))

	g = startGuest(t, guestproto.Config{Kit: &guestproto.KitConfig{Startup: hook, Confine: guestproto.KitConfine{Caps: []string{"CAP_SYS_PTRACE"}}}}, nil)
	if resp := g.kitCall(guestproto.OpKitStart); resp.OK || !strings.Contains(resp.Error, "confinement") {
		t.Fatalf("kit.start = %+v", resp)
	}
	if _, err := os.Stat(filepath.Join(m, "hook")); err == nil {
		t.Error("the hook ran after a failed confinement")
	}
}

// slices0 returns the first item of s, or "".
func slices0(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}
