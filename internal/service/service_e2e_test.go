//go:build servicee2e

package service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestServiceE2E installs, starts, stops and removes the real per-user
// service with a real sandpitd. It needs a session with a service manager
// (a systemd user manager on Linux, launchd on macOS), and it uses the
// folders of the user who runs it. It never changes a service that is
// installed already. Run it as a normal user:
//
//	go test -tags servicee2e -run TestServiceE2E -v ./internal/service
//
// SANDPIT_SERVICE_E2E_DAEMON names a sandpitd to use; else the test builds
// one. With SANDPIT_SERVICE_E2E_REQUIRE=1, a host with no service manager
// fails the test instead of skipping it.
func TestServiceE2E(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the service is never installed for root; run the test as a normal user")
	}
	bin := os.Getenv("SANDPIT_SERVICE_E2E_DAEMON")
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "sandpitd")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		out, err := exec.Command("go", "build", "-o", bin, "github.com/itbm-labs/sandpit/cmd/sandpitd").CombinedOutput()
		if err != nil {
			t.Fatalf("build sandpitd: %v\n%s", err, out)
		}
	}
	c, err := client.New("")
	if err != nil {
		t.Fatal(err)
	}
	healthy := func(ctx context.Context) bool {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		_, err := c.Health(ctx)
		return err == nil
	}
	m, err := New(Options{
		DaemonPath: bin,
		Stop:       c.ShutdownDaemon,
		Running:    healthy,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if m.Kind() == KindProcess {
		st, _ := m.Status(ctx)
		if os.Getenv("SANDPIT_SERVICE_E2E_REQUIRE") == "1" {
			t.Fatalf("no service manager: %s", st.Detail)
		}
		t.Skipf("no service manager: %s", st.Detail)
	}
	if st, err := m.Status(ctx); err != nil || st.Installed {
		t.Skipf("a daemon service is installed already (%+v, %v); the test does not change it", st, err)
	}
	if healthy(ctx) {
		t.Skip("a daemon runs already; stop it first")
	}
	t.Cleanup(func() {
		if err := m.Uninstall(context.Background()); err != nil {
			t.Errorf("Uninstall at the end: %v", err)
		}
	})

	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := m.Status(ctx)
	if err != nil || !st.Installed || !st.Enabled {
		t.Fatalf("status after Install: %+v, %v", st, err)
	}
	t.Logf("installed: %+v", st)

	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the daemon to answer", 60*time.Second, func() bool { return healthy(ctx) })
	if st, err = m.Status(ctx); err != nil || !st.Running {
		t.Errorf("status after Start: %+v, %v", st, err)
	}

	if err := m.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the daemon to stop", 30*time.Second, func() bool { return !healthy(ctx) })
	if st, err = m.Status(ctx); err != nil || st.Running {
		t.Errorf("status after Stop: %+v, %v", st, err)
	}

	// Start again, then Uninstall: it also stops the daemon.
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the daemon to answer again", 60*time.Second, func() bool { return healthy(ctx) })
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	if m.Kind() != KindStartup {
		waitFor(t, "Uninstall to stop the daemon", 30*time.Second, func() bool { return !healthy(ctx) })
	}
	if st, err = m.Status(ctx); err != nil || st.Installed || st.Enabled {
		t.Errorf("status after Uninstall: %+v, %v", st, err)
	}
	if m.Kind() == KindStartup {
		_ = m.Stop(ctx)
	}
}

func waitFor(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(d); !ok(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", d, what)
		}
	}
}
