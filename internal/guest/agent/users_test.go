//go:build linux

package agent

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func writeTestFile(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const debianPasswd = `root:x:0:0:root:/root:/bin/bash
daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin
# a comment stays
ubuntu:x:1000:1000:Ubuntu:/home/ubuntu:/bin/bash
`

const debianGroup = `root:x:0:
sudo:x:27:ubuntu
ubuntu:x:1000:
docker:x:999:
`

func TestEnsureUserNew(t *testing.T) {
	root := t.TempDir()
	s := sysRoot(root)
	writeTestFile(t, s.path("/etc/passwd"), debianPasswd, 0o644)
	writeTestFile(t, s.path("/etc/group"), debianGroup, 0o644)
	writeTestFile(t, s.path("/etc/shadow"), "root:*:19000:0:99999:7:::\n", 0o640)
	writeTestFile(t, s.path("/bin/bash"), "", 0o755)

	spec := agentUserSpec{Name: "agent", UID: 1000, GID: 1000}
	ch, err := s.ensureUser(spec)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.Created || ch.Home != "/home/agent" {
		t.Fatalf("bad change %+v", ch)
	}
	passwd := readTestFile(t, s.path("/etc/passwd"))
	lines := strings.Split(passwd, "\n")
	// The new entry comes before "ubuntu", which has the same UID, so that
	// a lookup by UID finds "agent".
	if lines[3] != "agent:x:1000:1000:Sandpit agent:/home/agent:/bin/bash" || !strings.HasPrefix(lines[4], "ubuntu:") {
		t.Fatalf("bad passwd:\n%s", passwd)
	}
	if !strings.Contains(passwd, "# a comment stays\n") {
		t.Fatal("the comment is gone")
	}
	group := readTestFile(t, s.path("/etc/group"))
	if !strings.Contains(group, "agent:x:1000:\nubuntu:x:1000:\n") || !strings.Contains(group, "docker:x:999:agent\n") {
		t.Fatalf("bad group:\n%s", group)
	}
	shadow := readTestFile(t, s.path("/etc/shadow"))
	if !strings.Contains(shadow, "\nagent:*:") {
		t.Fatalf("bad shadow:\n%s", shadow)
	}
	if fi, _ := os.Stat(s.path("/etc/shadow")); fi.Mode().Perm() != 0o640 {
		t.Fatalf("shadow mode %v", fi.Mode())
	}

	u, err := s.lookupUser("agent")
	if err != nil {
		t.Fatal(err)
	}
	if u.UID != 1000 || u.GID != 1000 || u.Home != "/home/agent" || u.Shell != "/bin/bash" || !slices.Equal(u.Groups, []uint32{999}) {
		t.Fatalf("bad user %+v", u)
	}
	if name := s.userName(1000); name != "agent" {
		t.Fatalf("UID 1000 is %q", name)
	}

	// A second run changes nothing.
	ch, err = s.ensureUser(spec)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Created || len(ch.Changed) != 0 {
		t.Fatalf("second run changed %+v", ch)
	}
}

func TestEnsureUserChangesIDs(t *testing.T) {
	root := t.TempDir()
	s := sysRoot(root)
	writeTestFile(t, s.path("/etc/passwd"), "root:x:0:0:root:/root:/bin/sh\nagent:x:1000:1000::/home/agent:/bin/sh\n", 0o644)
	writeTestFile(t, s.path("/etc/group"), "root:x:0:\nagent:x:1000:\n", 0o644)
	ch, err := s.ensureUser(agentUserSpec{Name: "agent", UID: 501, GID: 20})
	if err != nil {
		t.Fatal(err)
	}
	if ch.Created || ch.OldUID != 1000 || ch.OldGID != 1000 {
		t.Fatalf("bad change %+v", ch)
	}
	if p := readTestFile(t, s.path("/etc/passwd")); !strings.Contains(p, "agent:x:501:20::/home/agent:/bin/sh") {
		t.Fatalf("bad passwd:\n%s", p)
	}
	if g := readTestFile(t, s.path("/etc/group")); !strings.Contains(g, "agent:x:20:") {
		t.Fatalf("bad group:\n%s", g)
	}
	if os.Geteuid() != 0 {
		t.Skip("the owner change needs root")
	}
	home := s.path("/home/agent")
	writeTestFile(t, filepath.Join(home, "a", "f"), "x", 0o644)
	writeTestFile(t, filepath.Join(home, "rootfile"), "x", 0o644)
	writeTestFile(t, filepath.Join(home, "skip", "g"), "x", 0o644)
	for _, p := range []string{home, filepath.Join(home, "a"), filepath.Join(home, "a", "f"), filepath.Join(home, "skip"), filepath.Join(home, "skip", "g")} {
		if err := os.Lchown(p, 1000, 1000); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	_ = os.Lchown(filepath.Join(home, "link"), 1000, 1000)

	n, err := chownTree(home, 1000, 1000, 501, 20, map[string]bool{filepath.Join(home, "skip"): true})
	if err != nil {
		t.Fatal(err)
	}
	owner := func(p string) (uint32, uint32) {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		return st.Uid, st.Gid
	}
	for _, p := range []string{home, filepath.Join(home, "a"), filepath.Join(home, "a", "f"), filepath.Join(home, "link")} {
		if u, g := owner(p); u != 501 || g != 20 {
			t.Fatalf("%s is %d:%d", p, u, g)
		}
	}
	if u, _ := owner(filepath.Join(home, "rootfile")); u != 0 {
		t.Fatalf("rootfile changed to %d", u)
	}
	if u, _ := owner(filepath.Join(home, "skip", "g")); u != 1000 {
		t.Fatalf("a file in a skipped mount changed to %d", u)
	}
	if u, _ := owner("/etc/passwd"); u != 0 {
		t.Fatal("the link target changed")
	}
	if n != 4 {
		t.Fatalf("changed %d files", n)
	}
}

func TestEnsureHomeNew(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	root := t.TempDir()
	s := sysRoot(root)
	writeTestFile(t, s.path("/etc/skel/.bashrc"), "# bashrc\n", 0o644)
	spec := agentUserSpec{Name: "agent", UID: 30033, GID: 30033}
	if err := s.ensureHome(spec, userChange{Created: true, Home: "/home/agent", OldUID: -1, OldGID: -1}, newLogger(io.Discard)); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(s.path("/home/agent"))
	if err != nil || fi.Mode().Perm() != 0o755 || fi.Sys().(*syscall.Stat_t).Uid != 30033 {
		t.Fatalf("bad home %v %v", fi, err)
	}
	fi, err = os.Stat(s.path("/home/agent/.bashrc"))
	if err != nil || fi.Sys().(*syscall.Stat_t).Uid != 30033 {
		t.Fatalf("bad skel copy %v", err)
	}
}

func TestEnsureUserNoFiles(t *testing.T) {
	// A minimal image with no /etc/passwd.
	root := t.TempDir()
	s := sysRoot(root)
	if err := os.MkdirAll(s.path("/etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ensureUser(agentUserSpec{Name: "agent", UID: 1000, GID: 1000}); err != nil {
		t.Fatal(err)
	}
	if p := readTestFile(t, s.path("/etc/passwd")); p != "agent:x:1000:1000:Sandpit agent:/home/agent:/bin/sh\n" {
		t.Fatalf("bad passwd %q", p)
	}
}

func TestEnsureUserBadInput(t *testing.T) {
	s := sysRoot(t.TempDir())
	for _, spec := range []agentUserSpec{
		{Name: "Agent:x", UID: 1000, GID: 1000},
		{Name: "agent\nroot", UID: 1000, GID: 1000},
		{Name: "agent", UID: 0, GID: 1000},
	} {
		if _, err := s.ensureUser(spec); err == nil {
			t.Fatalf("%+v: no error", spec)
		}
	}
}

func TestLookupUser(t *testing.T) {
	root := t.TempDir()
	s := sysRoot(root)
	writeTestFile(t, s.path("/etc/passwd"), debianPasswd+
		"wideuid:x:4294967296:1000::/:/bin/sh\nwidegid:x:1001:4294967296::/:/bin/sh\n", 0o644)
	writeTestFile(t, s.path("/etc/group"), debianGroup+"widegroup:x:4294967296:ubuntu\n", 0o644)
	tests := []struct {
		spec    string
		uid     int
		gid     int
		home    string
		groups  []uint32
		wantErr bool
	}{
		{spec: "root", uid: 0, gid: 0, home: "/root"},
		{spec: "ubuntu", uid: 1000, gid: 1000, home: "/home/ubuntu", groups: []uint32{27}},
		{spec: "1000", uid: 1000, gid: 1000, home: "/home/ubuntu", groups: []uint32{27}},
		{spec: "4242", uid: 4242, gid: 0, home: "/"},
		{spec: "ubuntu:docker", uid: 1000, gid: 999, home: "/home/ubuntu", groups: []uint32{27}},
		{spec: "0:27", uid: 0, gid: 27, home: "/root"},
		{spec: "nobody", wantErr: true},
		{spec: "root:nogroup", wantErr: true},
		{spec: "", wantErr: true},
		// The kernel keeps 32 bits of an ID, so these would be root. The ID
		// 4294967295 is -1, which tells the kernel to change nothing.
		{spec: "4294967296", wantErr: true},
		{spec: "4294967295", wantErr: true},
		{spec: "ubuntu:4294967296", wantErr: true},
		{spec: "ubuntu:4294967295", wantErr: true},
		{spec: "wideuid", wantErr: true},
		{spec: "widegid", wantErr: true},
		{spec: "ubuntu:widegroup", wantErr: true},
	}
	for _, tt := range tests {
		u, err := s.lookupUser(tt.spec)
		if tt.wantErr {
			if err == nil {
				t.Errorf("%q: no error", tt.spec)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", tt.spec, err)
			continue
		}
		if u.UID != tt.uid || u.GID != tt.gid || u.Home != tt.home || !slices.Equal(u.Groups, tt.groups) {
			t.Errorf("%q: got %+v", tt.spec, u)
		}
	}
}

func TestEnsureSudo(t *testing.T) {
	root := t.TempDir()
	s := sysRoot(root)
	// No /etc/sudoers.d: nothing to do.
	if changed, err := s.ensureSudo("agent", true); err != nil || changed {
		t.Fatalf("%v %v", changed, err)
	}
	if err := os.MkdirAll(s.path("/etc/sudoers.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.ensureSudo("agent", true); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	p := s.path(sudoersFile)
	if c := readTestFile(t, p); !strings.HasSuffix(c, "\nagent ALL=(ALL) NOPASSWD:ALL\n") {
		t.Fatalf("bad sudoers %q", c)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o440 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if changed, _ := s.ensureSudo("agent", true); changed {
		t.Fatal("second run changed the file")
	}
	if changed, err := s.ensureSudo("agent", false); err != nil || !changed {
		t.Fatalf("remove: %v %v", changed, err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("the rule is still there")
	}
}

func TestUnescapeMountPath(t *testing.T) {
	if got := unescapeMountPath(`/home/a\040b\134c`); got != `/home/a b\c` {
		t.Fatalf("got %q", got)
	}
	if got := unescapeMountPath(`/x\04`); got != `/x\04` {
		t.Fatalf("got %q", got)
	}
}
