package sandbox

import (
	"context"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"testing"
)

// TestStartPrivacy checks that a start stops with the name of the setting
// when macOS does not let the daemon read the workspace.
func TestStartPrivacy(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "private")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws})
	withPrivacyProtection(t)
	old := openSource
	t.Cleanup(func() { openSource = old })
	refuse := func(errno syscall.Errno) {
		openSource = func(name string) (*os.File, error) {
			return nil, &fs.PathError{Op: "open", Path: name, Err: errno}
		}
	}

	refuse(syscall.EPERM)
	op, err := te.m.Start(context.Background(), sb.ID)
	if err == nil {
		op = te.wait(op)
		if op.State != OpFailed || op.Err == nil {
			t.Fatalf("the start: %+v", op)
		}
		err = op.Err
	}
	if xerr := asError(err, CodeInternal); xerr.Code != CodeForbidden || !strings.Contains(xerr.Message, "does not let Sandpit read") ||
		!strings.Contains(xerr.Hint, "Privacy & Security") || !strings.Contains(xerr.Hint, "Terminal") {
		t.Errorf("error = %+v", xerr)
	}
	// The mode of a folder does not stop the start.
	refuse(syscall.EACCES)
	te.mustOp(te.m.Start(context.Background(), sb.ID))
}

// withPrivacyProtection turns the check of macOS on.
func withPrivacyProtection(t *testing.T) {
	old := privacyProtection
	t.Cleanup(func() { privacyProtection = old })
	privacyProtection = true
}

func TestCheckPrivacy(t *testing.T) {
	withPrivacyProtection(t)
	dir := t.TempDir()
	file := dir + "/f"
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, t.TempDir(), file, dir + "/none"} {
		if xerr := checkPrivacy(p); xerr != nil {
			t.Errorf("%s: %v", p, xerr)
		}
	}
}
