//go:build e2e

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestSetuidInGuest checks that a setuid program changes the effective user
// ID in the guest, so that sudo works for the agent user. gVisor applies the
// setuid bit itself (runsc --allow-suid).
func TestSetuidInGuest(t *testing.T) {
	d := Shared(t)
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("the test builds a small program and needs the go command")
	}
	bin := filepath.Join(t.TempDir(), "euid")
	build := exec.Command(goTool, "build", "-o", bin, "./testdata/euid")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the test program: %v\n%s", err, out)
	}

	sb := d.CreateShell(t, "")
	if uid := strings.TrimSpace(d.Sh(t, sb.Name, "id -u")); uid == "0" {
		t.Fatalf("the agent user is root, so the test cannot check setuid")
	}
	d.MustRun(t, "cp", bin, sb.Name+":/tmp/euid")
	r := d.Run(t, "exec", "--user", "root", sb.Name, "--", "sh", "-c", "chown 0:0 /tmp/euid && chmod 4755 /tmp/euid")
	if r.Code != 0 {
		t.Fatalf("make the program setuid root: %s", r)
	}
	if out := d.Sh(t, sb.Name, "/tmp/euid"); out != "0\n" {
		t.Errorf("a setuid-root program has the effective user ID %q in the guest, want 0", strings.TrimSpace(out))
	}
	// Without the setuid bit, the program has the ID of the agent.
	d.MustRun(t, "exec", "--user", "root", sb.Name, "--", "chmod", "0755", "/tmp/euid")
	if out := d.Sh(t, sb.Name, "/tmp/euid"); out == "0\n" {
		t.Errorf("the program has the effective user ID 0 with no setuid bit")
	}
}
