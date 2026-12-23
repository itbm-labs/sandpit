//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// startOpenURLGuest starts a guest with the config cfg and a short root
// path (see startBrowserGuest), and waits for the boot steps.
func startOpenURLGuest(t *testing.T, cfg guestproto.Config) (*testGuest, sysRoot) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := sysRoot(dir)
	writeTestFile(t, s.path("/etc/passwd"), "root:x:0:0:root:/root:/bin/sh\n", 0o644)
	writeTestFile(t, s.path("/etc/group"), "root:x:0:\n", 0o644)
	g := startGuest(t, cfg, func(o *options) { o.root = s })
	waitBoot(t, g)
	return g, s
}

// TestKitOpenURLBoot checks that the boot makes the helper before the
// install hooks, that the hooks get its folder first in their PATH, and
// that a sandbox with no open-url setting or no BROWSER socket gets no
// helper.
func TestKitOpenURLBoot(t *testing.T) {
	kc := &guestproto.KitConfig{
		OpenURL: &guestproto.KitOpenURL{Isolated: true, Budget: 3},
		Install: []guestproto.KitHook{{
			Kit:  "example.com/kit:1",
			Name: "install hook 0: path",
			Argv: []string{"/bin/sh", "-c", `printf '%s\n' "$PATH"`},
			User: kitHookUserForTest(),
			Env:  []string{"BROWSER=" + guestproto.KitOpenURLHelper},
		}},
	}
	g, s := startOpenURLGuest(t, guestproto.Config{Browser: true, Kit: kc})
	helper := s.path(guestproto.KitOpenURLHelper)
	target, err := os.Readlink(helper)
	if err != nil || target != "../"+filepath.Base(guestproto.BrowserShim) {
		t.Fatalf("helper link %q, %v", target, err)
	}
	// The link names the shim, which exists.
	if _, err := os.Stat(helper); err != nil {
		t.Fatalf("the helper does not lead to the shim: %v", err)
	}
	fi, err := os.Lstat(s.path(guestproto.KitOpenURLDir))
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Fatalf("helper folder %v, %v", fi.Mode(), err)
	}
	resp := g.kitCall(guestproto.OpKitInstall)
	if !resp.OK || len(resp.Kit) != 1 {
		t.Fatalf("kit.install = %+v", resp)
	}
	out := string(resp.Kit[0].Output)
	if !strings.HasPrefix(out, guestproto.KitOpenURLDir+":") {
		t.Errorf("the PATH of the hook does not start with the helper folder: %q", out)
	}
	// kit.start makes a helper again that a hook removed.
	if err := os.Remove(helper); err != nil {
		t.Fatal(err)
	}
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	if target, err := os.Readlink(helper); err != nil || target != "../"+filepath.Base(guestproto.BrowserShim) {
		t.Errorf("kit.start did not make the helper again: %q, %v", target, err)
	}

	for name, cfg := range map[string]guestproto.Config{
		"no open-url": {Browser: true, Kit: &guestproto.KitConfig{}},
		"no socket":   {Kit: &guestproto.KitConfig{OpenURL: &guestproto.KitOpenURL{}}},
		"no kit":      {Browser: true},
	} {
		_, s := startOpenURLGuest(t, cfg)
		if _, err := os.Lstat(s.path(guestproto.KitOpenURLHelper)); !os.IsNotExist(err) {
			t.Errorf("%s: the helper exists (%v)", name, err)
		}
	}
}

// TestKitOpenURLNoHelper checks that with the open-url setting and no
// BROWSER socket, kit.install and kit.start fail before a hook runs.
func TestKitOpenURLNoHelper(t *testing.T) {
	kc := &guestproto.KitConfig{
		OpenURL: &guestproto.KitOpenURL{},
		Install: []guestproto.KitHook{{
			Kit:  "example.com/kit:1",
			Name: "install hook 0: mark",
			Argv: []string{"/bin/sh", "-c", "echo ran"},
			User: kitHookUserForTest(),
		}},
		Startup: []guestproto.KitHook{{
			Kit:  "example.com/kit:1",
			Name: "startup hook 0: mark",
			Argv: []string{"/bin/sh", "-c", "echo ran"},
			User: kitHookUserForTest(),
		}},
	}
	g, _ := startOpenURLGuest(t, guestproto.Config{Kit: kc})
	for _, op := range []string{guestproto.OpKitInstall, guestproto.OpKitStart} {
		resp := g.kitCall(op)
		if resp.OK || len(resp.Kit) != 0 || !strings.Contains(resp.Error, "xdg-open helper") {
			t.Errorf("%s = %+v", op, resp)
		}
	}
}

func TestMakeKitOpenURL(t *testing.T) {
	dir := t.TempDir()
	if err := makeKitOpenURL(dir); err == nil {
		t.Fatal("made a helper with no shim")
	}
	writeTestFile(t, filepath.Join(dir, filepath.Base(guestproto.BrowserShim)), "#!/bin/sh\necho shim \"$@\"\n", 0o755)
	helper := filepath.Join(dir, filepath.Base(guestproto.KitOpenURLDir), filepath.Base(guestproto.KitOpenURLHelper))
	for i := range 2 {
		if err := makeKitOpenURL(dir); err != nil {
			t.Fatalf("make %d: %v", i, err)
		}
		if target, err := os.Readlink(helper); err != nil || target != "../sandpit-browser" {
			t.Fatalf("make %d: link %q, %v", i, target, err)
		}
	}
	// An old regular file is replaced.
	if err := os.Remove(helper); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, helper, "old", 0o755)
	if err := makeKitOpenURL(dir); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(helper); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the old file stays: %v, %v", fi.Mode(), err)
	}
	// A folder in the place of the helper stays.
	if err := os.Remove(helper); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(helper, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := makeKitOpenURL(dir); err == nil {
		t.Error("replaced a folder")
	}
	// A symbolic link in the place of the folder of the helper is refused.
	other := t.TempDir()
	writeTestFile(t, filepath.Join(other, filepath.Base(guestproto.BrowserShim)), "x", 0o755)
	bin := filepath.Join(other, filepath.Base(guestproto.KitOpenURLDir))
	if err := os.Symlink(t.TempDir(), bin); err != nil {
		t.Fatal(err)
	}
	if err := makeKitOpenURL(other); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Errorf("a linked folder: %v", err)
	}
}

func TestKitOpenURLPath(t *testing.T) {
	on := &guestproto.KitConfig{OpenURL: &guestproto.KitOpenURL{}}
	dir := guestproto.KitOpenURLDir
	tests := []struct {
		kc   *guestproto.KitConfig
		path string
		want string
	}{
		{nil, "/usr/bin", "/usr/bin"},
		{&guestproto.KitConfig{}, "/usr/bin", "/usr/bin"},
		{on, "/usr/bin:/bin", dir + ":/usr/bin:/bin"},
		{on, "", dir + ":" + defaultPath},
		{on, "/a:" + dir + ":/b", dir + ":/a:/b"},
		{on, dir, dir},
	}
	for _, tt := range tests {
		env := map[string]string{"PATH": tt.path}
		if tt.path == "" {
			delete(env, "PATH")
		}
		kitOpenURLPath(tt.kc, env)
		if got, ok := env["PATH"]; tt.want != "" && got != tt.want || tt.want == "" && ok {
			t.Errorf("PATH %q with %+v: got %q, want %q", tt.path, tt.kc, got, tt.want)
		}
	}
	// kitExecEnv applies it after the runtime variables.
	got := kitExecEnv(&guestproto.KitConfig{OpenURL: &guestproto.KitOpenURL{}, RuntimeEnv: map[string]string{"PATH": "/kit", "BROWSER": guestproto.KitOpenURLHelper}},
		[]string{"PATH=/usr/bin", "HOME=/root"})
	want := []string{"BROWSER=" + guestproto.KitOpenURLHelper, "HOME=/root", "PATH=" + dir + ":/kit"}
	if !slices.Equal(got, want) {
		t.Errorf("kitExecEnv = %q, want %q", got, want)
	}
}
