//go:build unix

package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
)

// TestStartFIFOSource checks a guest that replaces the source of a mount
// with a named pipe. An open of the pipe waits for a writer, and a start that
// waits holds the sandbox: a stop and a removal would wait too.
func TestStartFIFOSource(t *testing.T) {
	withPrivacyProtection(t)
	te := newTestEnv(t)
	ws := workspaceDir(t, "app")
	src := filepath.Join(ws, "data.txt")
	if err := os.WriteFile(src, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Mounts: []backend.Mount{{Source: src, Destination: "/opt/data.txt"}}})
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(src, 0o644); err != nil {
		t.Fatal(err)
	}
	// A blocked open does not end when the test does.
	t.Cleanup(func() {
		if f, err := os.OpenFile(src, os.O_WRONLY|unix.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	})
	op, err := te.m.Start(t.Context(), sb.ID)
	if err == nil {
		op = te.wait(op)
		if op.State != OpFailed || op.Err == nil {
			t.Fatalf("the start: %+v", op)
		}
		err = op.Err
	}
	if xerr := asError(err, CodeInternal); xerr.Code != CodeForbidden || !strings.Contains(xerr.Message, "is not a folder or a regular file any more") || xerr.Hint == "" {
		t.Errorf("error = %+v", xerr)
	}
	te.mustOp(te.m.Remove(t.Context(), sb.ID, true))
}

// TestCheckPrivacyFIFO checks the open itself: the guest can replace the
// source between the check of its type and the open.
func TestCheckPrivacyFIFO(t *testing.T) {
	withPrivacyProtection(t)
	p := filepath.Join(t.TempDir(), "pipe")
	if err := unix.Mkfifo(p, 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan *Error, 1)
	go func() { done <- checkPrivacy(p) }()
	select {
	case xerr := <-done:
		if xerr != nil {
			t.Errorf("error = %+v", xerr)
		}
	case <-time.After(10 * time.Second):
		t.Error("checkPrivacy waits for a writer of the pipe")
		if f, err := os.OpenFile(p, os.O_WRONLY|unix.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	}
}
