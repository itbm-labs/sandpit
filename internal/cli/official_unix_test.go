//go:build unix

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

func TestLockFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	unlock, err := lockFile(context.Background(), p, func() { t.Error("the first lock waits") })
	if err != nil {
		t.Fatal(err)
	}
	var waited atomic.Bool
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := lockFile(ctx, p, func() { waited.Store(true) }); err == nil || !waited.Load() {
		t.Fatalf("second lock: %v, waited %v", err, waited.Load())
	}
	unlock()
	unlock2, err := lockFile(context.Background(), p, func() { t.Error("the lock waits after unlock") })
	if err != nil {
		t.Fatal(err)
	}
	unlock2()
}

// A second command waits for the build of the first one, and then does
// not build.
func TestFirstUseWaitsForLock(t *testing.T) {
	h := newHarness(t)
	base := officialtemplates.DefaultBaseImage()
	ref := mustOfficialRef(t, "claude-code", base)
	b, _ := firstUse(t, h, base, ref)

	// The other command holds the lock.
	if err := os.MkdirAll(h.paths.RuntimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(ref))
	p := filepath.Join(h.paths.RuntimeDir, "template-build-"+hex.EncodeToString(sum[:8])+".lock")
	unlock, err := lockFile(context.Background(), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { done <- h.run("create", "claude", "--mode", "mountless", "--name", "c1", "--no-start") }()
	waitUntil(t, "the wait message", func() bool {
		return strings.Contains(h.errs(), "Another sandpit command builds the claude-code template. This command waits until that build ends.")
	})
	// The other command imports the template and ends.
	h.srv.Lock()
	h.srv.Templates = append(h.srv.Templates, api.Template{Id: "0fc1a1000001", Ref: ref, Digest: "sha256:" + strings.Repeat("cd", 32)})
	h.srv.Unlock()
	unlock()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the create does not end")
	}
	if len(b.commands()) != 0 || len(builderCreates(t, h)) != 0 {
		t.Errorf("the create builds: %q", h.errs())
	}
	var got api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &got)
	if got.Name == nil || *got.Name != "c1" {
		t.Errorf("create body = %+v", got)
	}

	// A signal stops the wait.
	unlock, err = lockFile(context.Background(), filepath.Join(h.paths.RuntimeDir, "template-build-"+hex.EncodeToString(sha256Of(mustOfficialRef(t, "codex", base))[:8])+".lock"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	go func() { done <- h.run("create", "codex", "--mode", "mountless", "--name", "x1", "--no-start") }()
	waitUntil(t, "the wait message", func() bool { return strings.Contains(h.errs(), "builds the codex template") })
	waitUntil(t, "the signal", func() bool { return h.signal(os.Interrupt) })
	select {
	case code := <-done:
		if code != 130 || !strings.Contains(h.errs(), "cancelled") {
			t.Fatalf("exit %d: %s", code, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the create does not end")
	}
}

func sha256Of(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}
